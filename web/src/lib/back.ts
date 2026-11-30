import { useEffect, useRef } from 'react';

// Overlays that are not routes still have to answer the back gesture.
//
// A sheet and a selection mode are React state, so the browser has no idea they
// exist: on a phone, swiping back closed the whole page while a dialog was open,
// and the selection bar stayed behind on a screen the person had left. The fix is
// to give the gesture something to consume — one history entry per overlay — so
// back pops that entry, and a `popstate` listener turns the pop into a dismissal.
//
// Two details matter and both are easy to get wrong:
//
//   * a popstate arrives at every listener, including overlays that are still
//     open underneath. Each overlay therefore only dismisses when the state it
//     returned to is not its own marker; the entry below an overlay is the one
//     that carries its marker, so "not mine" is exactly "my entry was popped".
//   * closing from the interface (the X, or a completed action) has to walk the
//     entry off the stack too, or the next back gesture goes nowhere. That check
//     is guarded by the same marker read, because a dismissal that came from the
//     gesture has already consumed the entry.
let sequence = 0;

type Marker = { galleryOverlay?: number };

export function useBackDismiss(active: boolean, onDismiss: () => void) {
  const dismiss = useRef(onDismiss);
  dismiss.current = onDismiss;
  useEffect(() => {
    if (!active) return;
    const id = ++sequence;
    const here = location.href;
    // Spread the existing state: the router keeps its own keys there, and
    // replacing them wholesale would make the entry look foreign to it.
    history.pushState({ ...(history.state as Marker | null), galleryOverlay: id }, '');
    const popped = () => {
      if ((history.state as Marker | null)?.galleryOverlay === id) return;
      dismiss.current();
    };
    window.addEventListener('popstate', popped);
    return () => {
      window.removeEventListener('popstate', popped);
      // Closing from the interface leaves our entry on the stack; walk it off so
      // the next back gesture goes where the person expects.
      //
      // Both guards matter. The marker says "my entry is still on top" — if the
      // gesture already consumed it, going back again would skip a page. The href
      // says "we are still on the page that pushed it" — when the overlay
      // disappears because of a navigation, the entry is already the previous
      // page's and calling back() here would undo that navigation.
      if (location.href === here && (history.state as Marker | null)?.galleryOverlay === id) history.back();
    };
  }, [active]);
}
