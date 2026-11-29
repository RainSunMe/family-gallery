import { useEffect, useRef, useState } from 'react';
import { Check, CheckSquare2, ImageIcon, ImageOff, Play, Trash2 } from 'lucide-react';
import type { Photo } from '../lib/api';
import { formatDate } from '../lib/api';
import { useT } from '../lib/i18n';

export { PhotoViewer } from './PhotoViewer';

export function PhotoGrid({ photos, urls, selecting, selected, onSelect, onSelectMany, onStartSelection, onOpen, onSetCover, onTrash }: {
  photos: Photo[]; urls: Record<string, string>; selecting: boolean; selected: Set<string>;
  onSelect: (id: string) => void;
  /** Select or clear a whole day at once. */
  onSelectMany?: (ids: string[], select: boolean) => void;
  onStartSelection: (id: string) => void; onOpen: (index: number) => void;
  onSetCover?: (photo: Photo) => void | Promise<void>;
  onTrash?: (photo: Photo) => void;
}) {
  const t = useT();
  const [context, setContext] = useState<{ x: number; y: number; index: number } | null>(null);
  const longPress = useRef<{ timer?: ReturnType<typeof setTimeout>; x: number; y: number; fired: boolean }>({ x: 0, y: 0, fired: false });
  // Which input opened the current gesture. A touch long-press means "start
  // selecting" and nothing else, so it must not fall through to the context
  // menu that follows the pointerdown on mobile browsers.
  const input = useRef<'mouse' | 'touch'>('mouse');
  const contextPhoto = context ? photos[context.index] : null;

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

  const openContext = (x: number, y: number, index: number) => {
    window.clearTimeout(longPress.current.timer);
    // Keep the menu on screen: each entry is ~44px, plus the panel padding.
    const entries = 2 + (onSetCover ? 1 : 0) + (onTrash ? 1 : 0);
    setContext({ x: Math.max(8, Math.min(x, window.innerWidth - 208)), y: Math.max(8, Math.min(y, window.innerHeight - (entries * 44 + 22))), index });
  };
  const groups = new Map<string, { photo: Photo; index: number }[]>();
  photos.forEach((photo, index) => { const date = formatDate(photo.taken_at); if (!groups.has(date)) groups.set(date, []); groups.get(date)!.push({ photo, index }); });
  return <div className={selecting ? 'selecting' : ''}>{[...groups.entries()].map(([date, items]) => {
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
      <div className="photo-grid">{items.map(({ photo, index }) => <button key={photo.id} className={`photo-tile ${selected.has(photo.id) ? 'selected' : ''}`}
      onClick={() => { if (longPress.current.fired) { longPress.current.fired = false; return; } if (selecting) onSelect(photo.id); else onOpen(index); }}
      onContextMenu={event => { event.preventDefault(); if (input.current !== 'mouse') return; openContext(event.clientX, event.clientY, index); }}
      onPointerDown={event => {
        input.current = event.pointerType === 'mouse' ? 'mouse' : 'touch';
        if (event.pointerType === 'mouse') return;
        longPress.current.fired = false;
        longPress.current.x = event.clientX; longPress.current.y = event.clientY;
        longPress.current.timer = setTimeout(() => { longPress.current.fired = true; if (navigator.vibrate) navigator.vibrate(20); onStartSelection(photo.id); }, 480);
      }}
      onPointerMove={event => { if (Math.hypot(event.clientX - longPress.current.x, event.clientY - longPress.current.y) > 10) clearTimeout(longPress.current.timer); }}
      onPointerUp={() => clearTimeout(longPress.current.timer)}
      onPointerCancel={() => clearTimeout(longPress.current.timer)}
      aria-label={t('grid.ariaPhoto', { action: selecting ? t('grid.actionSelect') : t('grid.actionView'), name: photo.name })}
      aria-pressed={selecting ? selected.has(photo.id) : undefined}>
      {urls[photo.id] ? <img src={urls[photo.id]} alt={photo.name} loading="lazy" draggable={false} /> : <span className="photo-fallback"><ImageOff className="icon" /></span>}
      {photo.mime.startsWith('video/') && <span className="photo-video-badge" aria-hidden="true"><Play className="icon" fill="currentColor" /></span>}
      {/* Transparent hit layer over the thumbnail. It is not an <img>, so the
          browser (and WeChat's in-app browser) has no image to long-press: the
          gesture stays in the app and only our own select mode fires. */}
      <span className="photo-shield" aria-hidden="true" />
      <span className="photo-select-mask" aria-hidden="true" />
      <span className="photo-check"><Check /></span>
    </button>)}</div>
  </section>; })}
  {context && contextPhoto && <div className="photo-context" role="menu" style={{ left: context.x, top: context.y }} onPointerDown={event => event.stopPropagation()}>
    <button role="menuitem" autoFocus onClick={() => { onStartSelection(contextPhoto.id); setContext(null); }}><CheckSquare2 className="icon" />{t('grid.multiSelect')}</button>
    <button role="menuitem" onClick={() => { onOpen(context.index); setContext(null); }}><ImageIcon className="icon" />{t('grid.viewPhoto')}</button>
    {onSetCover && <button role="menuitem" onClick={() => { void onSetCover(contextPhoto); setContext(null); }}><ImageIcon className="icon" />{t('grid.setCover')}</button>}
    {onTrash && <button role="menuitem" className="danger" onClick={() => { onTrash(contextPhoto); setContext(null); }}><Trash2 className="icon" />{t('grid.moveToTrash')}</button>}
  </div>}
  </div>;
}

