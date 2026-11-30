import { useEffect, useRef } from 'react';

// Overlays that are not routes still have to answer the back gesture.
//
// A sheet and a selection mode are React state, so the browser has no idea they
// exist: on a phone, swiping back closed the whole page while a dialog was open,
// and the selection bar stayed behind on a screen the person had left. The fix is
// to give the gesture something to consume — one history entry per overlay — so
// back pops that entry, and a `popstate` listener turns the pop into a dismissal.
//
// One entry and one listener cover a whole *chain* of overlays, not one per
// overlay. That is not an optimisation, it is the only arrangement that works:
//
//   * a handoff (the photo viewer closing while the "who is this?" picker opens
//     in the same render) must not push a second entry. The old overlay's cleanup
//     walked its entry off, and because `history.back()` is asynchronous the
//     traversal landed after the new entry was pushed and popped *that* — the
//     sheet flashed open and shut and the photograph behind it vanished too;
//   * two hooks registering the same `popstate` function are one listener to the
//     browser (`addEventListener` dedupes by reference), so the first cleanup to
//     run removed the listener for everybody and the second back gesture did
//     nothing at all.
//
// The entry is popped only when the last overlay closes, and only if the page has
// not moved on: popping after a navigation would undo it.

type Marker = { galleryOverlay?: number };
type Overlay = { dismiss: () => void };

let sequence = 0;
// The id in the history entry currently guarding the open overlays; 0 means no
// entry is held.
let token = 0;
// Where the entry was pushed. A mismatch means the page navigated while an
// overlay was open, so the entry is stale and must be left alone.
let heldAt = '';
// Every overlay that is currently open, oldest first. The last one is the one a
// back gesture dismisses.
let owners: Overlay[] = [];
let listening = false;

function takeEntry() {
  token = ++sequence;
  heldAt = location.href;
  // Spread the existing state: the router keeps its own keys there, and
  // replacing them wholesale would make the entry look foreign to it.
  history.pushState({ ...(history.state as Marker | null), galleryOverlay: token }, '');
}

function onPopState() {
  if ((history.state as Marker | null)?.galleryOverlay === token) return;
  // The shared entry is gone. Dismiss whatever is on top, and take a fresh entry:
  // the dismissed overlay may be one layer of a single component (the viewer's
  // info sheet is not a mount of its own), so whatever is still on screen needs
  // the gesture to keep working. If the dismissal does unmount the last overlay,
  // its cleanup pops this entry straight back off, which costs one invisible
  // traversal and nothing else.
  token = 0;
  const top = owners[owners.length - 1];
  if (!top) return;
  top.dismiss();
  if (owners.length) takeEntry();
}

function listen() {
  if (listening) return;
  listening = true;
  window.addEventListener('popstate', onPopState);
}

function unlisten() {
  if (!listening) return;
  listening = false;
  window.removeEventListener('popstate', onPopState);
}

export function useBackDismiss(active: boolean, onDismiss: () => void) {
  const dismiss = useRef(onDismiss);
  dismiss.current = onDismiss;
  useEffect(() => {
    if (!active) return;
    const overlay: Overlay = { dismiss: () => dismiss.current() };
    owners.push(overlay);
    listen();
    if (!token) takeEntry();
    return () => {
      owners = owners.filter(item => item !== overlay);
      if (!owners.length) unlisten();
      // Closing from the interface leaves the entry on the stack; walk it off so
      // the next back gesture goes where the person expects. Three guards:
      //   - another overlay is still open, and it owns the entry now;
      //   - the gesture already consumed it (token is 0);
      //   - the page navigated while the overlay was open, so the entry belongs
      //     to a page that is no longer current.
      //
      // The check is deferred by one task on purpose. `history.back()` is
      // asynchronous, so called here during a handoff — where the next overlay
      // takes over the entry later in the same commit — its traversal would land
      // after that and pop the entry the new overlay is relying on.
      const mine = token;
      if (!mine || owners.length) return;
      window.setTimeout(() => {
        // Re-read everything: by now a handoff may have opened another overlay
        // that legitimately owns the entry.
        if (token !== mine || owners.length) return;
        token = 0;
        if (location.href === heldAt) history.back();
      }, 0);
    };
  }, [active]);
}
