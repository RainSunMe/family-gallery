import { useEffect, useRef, useState } from 'react';
import { Check, CheckSquare2, EyeOff, ImageIcon, ImageOff, Layers, Play, Star, Trash2, UserRoundCheck, UserX } from 'lucide-react';
import type { Photo } from '../lib/api';
import { formatDate } from '../lib/api';
import { useT } from '../lib/i18n';

export { PhotoViewer } from './PhotoViewer';

const burstStyles = `
  /* The badge only appears on a grouped frame, so a library without the
     analysis module looks exactly as it did before. */
  .photo-burst{position:absolute;top:6px;right:6px;z-index:2;display:inline-flex;align-items:center;gap:3px;padding:2px 6px;border-radius:999px;background:#172b32b8;border:1px solid #ffffff59;color:#fff;font-size:10px;line-height:1.4;letter-spacing:.02em;backdrop-filter:blur(8px);pointer-events:none}
  .photo-burst.is-best{background:#c9a227d9;border-color:#fff6d0;color:#241c00}
  .photo-burst svg{width:10px;height:10px}
  /* A face the matcher was not sure about. It is a hint, not a verdict: the point
     is that a person can find the uncertain ones without opening all of them. */
  .photo-unsure{position:absolute;left:6px;bottom:6px;z-index:2;padding:2px 6px;border-radius:999px;font-size:10px;line-height:1.6;background:rgba(255,255,255,.86);color:#7c5a1e;border:1px solid #ffffffcc;backdrop-filter:blur(8px)}
`;

export function PhotoGrid({ photos, urls, selecting, selected, onSelect, onSelectAdd, onSelectMany, onStartSelection, onOpen, onSetCover, coverLabel, onTrash, onSetBurstBest, onNotThisPerson, onMoveToPerson, onHide, uncertain }: {
  photos: Photo[]; urls: Record<string, string>; selecting: boolean; selected: Set<string>;
  onSelect: (id: string) => void;
  /**
   * Adds an id without toggling it. Used by the drag gesture: sliding over a
   * selected tile must not unselect it, or a sweep across a row would leave
   * every other photo behind.
   */
  onSelectAdd?: (id: string) => void;
  /** Select or clear a whole day at once. */
  onSelectMany?: (ids: string[], select: boolean) => void;
  onStartSelection: (id: string) => void; onOpen: (index: number) => void;
  onSetCover?: (photo: Photo) => void | Promise<void>;
  /** Overrides the "set as album cover" wording, e.g. for a person portrait. */
  coverLabel?: string;
  onTrash?: (photo: Photo) => void;
  /** Promote this frame to its burst's pick. Only offered when it is not the pick. */
  onSetBurstBest?: (photo: Photo) => void | Promise<void>;
  /** Correct the cluster this grid belongs to: this face is somebody else. */
  onNotThisPerson?: (photo: Photo) => void | Promise<void>;
  /** Correct the cluster: this face belongs to another person on the roster. */
  onMoveToPerson?: (photo: Photo) => void | Promise<void>;
  /**
   * Keep this photograph out of the cluster's page without forgetting it. On a
   * person's page a bad-but-correct photograph is a common annoyance, and there
   * is no other place to say "this one, but not for looking at".
   */
  onHide?: (photo: Photo) => void | Promise<void>;
  /** Photos the matcher was unsure about, marked so they are easy to find. */
  uncertain?: Set<string>;
}) {
  const t = useT();
  const [context, setContext] = useState<{ x: number; y: number; index: number } | null>(null);
  const longPress = useRef<{ timer?: ReturnType<typeof setTimeout>; x: number; y: number; fired: boolean }>({ x: 0, y: 0, fired: false });
  // Which input opened the current gesture. A touch long-press means "start
  // selecting" and nothing else, so it must not fall through to the context
  // menu that follows the pointerdown on mobile browsers.
  const input = useRef<'mouse' | 'touch'>('mouse');
  // A long press followed by a drag selects everything the finger crosses. This
  // is the one gesture a phone user already knows from the system photo picker,
  // and without it selecting twenty frames means twenty taps.
  const sweep = useRef<{ active: boolean; seen: Set<string> }>({ active: false, seen: new Set() });
  const [sweeping, setSweeping] = useState(false);
  const contextPhoto = context ? photos[context.index] : null;
  // Whether a tile has any actions behind a right click. It decides the
  // accessible name too: a tile that opens a menu must not announce itself as a
  // plain link.
  const hasMenu = !!(onSetCover || onTrash || onSetBurstBest || onNotThisPerson || onMoveToPerson || onHide);

  useEffect(() => {
    if (!context) return;
    const close = () => setContext(null);
    const keyboard = (event: KeyboardEvent) => { if (event.key === 'Escape') close(); };
    window.addEventListener('pointerdown', close);
    window.addEventListener('resize', close);
    window.addEventListener('keydown', keyboard);
    return () => { window.removeEventListener('pointerdown', close); window.removeEventListener('resize', close); window.removeEventListener('keydown', keyboard); };
  }, [context]);
  useEffect(() => () => window.clearTimeout(longPress.current.timer), []);
  // While a sweep is running the page must not scroll under the finger. The
  // listener is registered unconditionally and gated on the ref: registering it
  // when the gesture starts would be a frame too late, and the browser would
  // have already claimed the movement for panning.
  useEffect(() => {
    const block = (event: TouchEvent) => { if (sweep.current.active && event.cancelable) event.preventDefault(); };
    window.addEventListener('touchmove', block, { passive: false });
    return () => window.removeEventListener('touchmove', block);
  }, []);
  // The tile under the finger, found by hit-testing the point: with a touch
  // pointer the events keep arriving at the tile the gesture started on, so the
  // element itself says nothing about where the finger is now.
  const sweepTo = (x: number, y: number) => {
    if (!sweep.current.active || !onSelectAdd) return;
    const id = document.elementFromPoint(x, y)?.closest<HTMLElement>('[data-photo-id]')?.dataset.photoId;
    if (!id || sweep.current.seen.has(id)) return;
    sweep.current.seen.add(id);
    onSelectAdd(id);
  };
  const endSweep = () => {
    if (!sweep.current.active) return;
    sweep.current = { active: false, seen: new Set() };
    setSweeping(false);
  };

  const openContext = (x: number, y: number, index: number) => {
    window.clearTimeout(longPress.current.timer);
    // Keep the menu on screen: each entry is ~44px, plus the panel padding.
    const entries = 3 + (onSetCover ? 1 : 0) + (onTrash ? 1 : 0) + (onSetBurstBest ? 1 : 0)
      + (onNotThisPerson ? 1 : 0) + (onMoveToPerson ? 1 : 0) + (onHide ? 1 : 0);
    setContext({ x: Math.max(8, Math.min(x, window.innerWidth - 208)), y: Math.max(8, Math.min(y, window.innerHeight - (entries * 44 + 22))), index });
  };
  const groups = new Map<string, { photo: Photo; index: number }[]>();
  photos.forEach((photo, index) => { const date = formatDate(photo.taken_at); if (!groups.has(date)) groups.set(date, []); groups.get(date)!.push({ photo, index }); });
  return <div className={`${selecting ? 'selecting' : ''} ${sweeping ? 'is-sweeping' : ''}`}><style>{burstStyles}</style>{[...groups.entries()].map(([date, items]) => {
    // A day header doubles as a bulk toggle while selecting. It only appears in
    // selection mode: outside it there is nothing for it to act on, and the row
    // has to stay quiet enough to read as a date.
    const ids = items.map(item => item.photo.id);
    const allSelected = ids.every(id => selected.has(id));
    return <section key={date}>
      <h2 className="flex items-center gap-2.5 my-5 text-sm font-medium">{date}<small className="text-[11px] text-muted font-normal">{t('grid.moments', { count: items.length })}</small>
        {selecting && onSelectMany && <button type="button" className={`grid-day-select ${allSelected ? 'is-on' : ''}`} onClick={() => onSelectMany(ids, !allSelected)} aria-pressed={allSelected} aria-label={allSelected ? t('grid.deselectDay') : t('grid.selectDay')}>
          <CheckSquare2 className="w-3.5 h-3.5" />{allSelected ? t('grid.deselectDay') : t('grid.selectDay')}
        </button>}
      </h2>
      <div className="photo-grid">{items.map(({ photo, index }) => <button key={photo.id} data-photo-id={photo.id} className={`photo-tile ${selected.has(photo.id) ? 'selected' : ''}`}
      onClick={() => { if (longPress.current.fired) { longPress.current.fired = false; return; } if (selecting) onSelect(photo.id); else onOpen(index); }}
      onContextMenu={event => { event.preventDefault(); if (input.current !== 'mouse') return; openContext(event.clientX, event.clientY, index); }}
      onPointerDown={event => {
        input.current = event.pointerType === 'mouse' ? 'mouse' : 'touch';
        if (event.pointerType === 'mouse') return;
        longPress.current.fired = false;
        longPress.current.x = event.clientX; longPress.current.y = event.clientY;
        longPress.current.timer = setTimeout(() => {
          longPress.current.fired = true;
          if (navigator.vibrate) navigator.vibrate(20);
          // On a phone this is the only way into a bulk action: there is no right
          // button, and the actions live in the bar that selection mode owns.
          onStartSelection(photo.id);
          if (onSelectAdd) {
            sweep.current = { active: true, seen: new Set([photo.id]) };
            setSweeping(true);
          }
        }, 480);
      }}
      onPointerMove={event => {
        if (sweep.current.active) { sweepTo(event.clientX, event.clientY); return; }
        if (Math.hypot(event.clientX - longPress.current.x, event.clientY - longPress.current.y) > 10) clearTimeout(longPress.current.timer);
      }}
      onPointerUp={() => { clearTimeout(longPress.current.timer); endSweep(); }}
      onPointerCancel={() => { clearTimeout(longPress.current.timer); endSweep(); }}
      aria-label={t(hasMenu ? 'grid.ariaPhotoMenu' : 'grid.ariaPhoto', { action: selecting ? t('grid.actionSelect') : t('grid.actionView'), name: photo.name })}
      aria-pressed={selecting ? selected.has(photo.id) : undefined}>
      {urls[photo.id] ? <img src={urls[photo.id]} alt={photo.name} loading="lazy" draggable={false} /> : <span className="photo-fallback"><ImageOff className="icon" /></span>}
      {photo.mime.startsWith('video/') && <span className="photo-video-badge" aria-hidden="true"><Play className="icon" fill="currentColor" /></span>}
      {uncertain?.has(photo.id) && <span className="photo-unsure" aria-hidden="true">{t('grid.unsure')}</span>}
      {(photo.burst_size || 0) > 1 && <span className={`photo-burst ${photo.burst_best ? 'is-best' : ''}`} aria-hidden="true">
        {photo.burst_best ? <Star /> : <Layers />}{photo.burst_best ? t('grid.burstBest') : `${(photo.burst_rank || 0) + 1}/${photo.burst_size}`}
      </span>}
      {/* Transparent hit layer over the thumbnail. It is not an <img>, so the
          browser (and WeChat's in-app browser) has no image to long-press: the
          gesture stays in the app and only our own select mode fires. */}
      <span className="photo-shield" aria-hidden="true" />
      <span className="photo-select-mask" aria-hidden="true" />
      <span className="photo-check"><Check /></span>
    </button>)}</div>
  </section>; })}
  {context && contextPhoto && <div className="photo-context" role="menu" style={{ left: context.x, top: context.y }} onPointerDown={event => event.stopPropagation()}>
    {/* Bulk selection is always offered: both grids that use this component have
        somewhere for a selection to go, and on a phone the long press lands here
        rather than in a menu. */}
    <button role="menuitem" autoFocus onClick={() => { onStartSelection(contextPhoto.id); setContext(null); }}><CheckSquare2 className="icon" />{t('grid.multiSelect')}</button>
    <button role="menuitem" onClick={() => { onOpen(context.index); setContext(null); }}><ImageIcon className="icon" />{t('grid.viewPhoto')}</button>
    {onSetBurstBest && (contextPhoto.burst_size || 0) > 1 && !contextPhoto.burst_best && <button role="menuitem" onClick={() => { void onSetBurstBest(contextPhoto); setContext(null); }}><Star className="icon" />{t('grid.setBurstBest')}</button>}
    {onSetCover && <button role="menuitem" onClick={() => { void onSetCover(contextPhoto); setContext(null); }}><ImageIcon className="icon" />{coverLabel || t('grid.setCover')}</button>}
    {onNotThisPerson && <button role="menuitem" onClick={() => { void onNotThisPerson(contextPhoto); setContext(null); }}><UserX className="icon" />{t('grid.notThisPerson')}</button>}
    {onMoveToPerson && <button role="menuitem" onClick={() => { void onMoveToPerson(contextPhoto); setContext(null); }}><UserRoundCheck className="icon" />{t('grid.moveToPerson')}</button>}
    {onHide && <button role="menuitem" onClick={() => { void onHide(contextPhoto); setContext(null); }}><EyeOff className="icon" />{t('grid.hidePhoto')}</button>}
    {onTrash && <button role="menuitem" className="danger" onClick={() => { onTrash(contextPhoto); setContext(null); }}><Trash2 className="icon" />{t('grid.moveToTrash')}</button>}
  </div>}
  </div>;
}

