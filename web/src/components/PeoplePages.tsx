import { useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate } from '@tanstack/react-router';
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query';
import { ArrowLeft, Check, Pencil, Trash2, Users } from 'lucide-react';
import {
  deletePerson, listPeople, listPhotos, mergePerson, renamePerson, signPhoto,
  type Person, type Photo,
} from '../lib/api';
import { useT } from '../lib/i18n';
import { Empty, Loading, Dialog } from './ui';
import { PageHeading } from './LibraryPages';
import { PhotoGrid } from './PhotoGrid';

// The people views are the family-facing half of the optional analysis module
// (docs/11-ai-analysis.md). They read only the small results the worker
// projected into the main database, so they keep working when the worker is
// offline or gone. Nothing here creates or invents a person: clustering mints
// them, and this page only names, merges and browses.

const styles = `
  .people-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(132px,1fr));gap:14px}
  .person-card{position:relative;display:block;width:100%;border:1px solid var(--color-line);border-radius:14px;background:var(--color-surface);overflow:hidden;transition:border-color .15s ease,box-shadow .15s ease}
  .person-card:hover{border-color:var(--color-muted)}
  .person-card.is-selected{border-color:var(--color-accent);box-shadow:0 0 0 2px var(--color-accent-soft)}
  .person-open{display:block;width:100%;padding:0;border:0;background:none;text-align:left;cursor:pointer;color:inherit;font:inherit}
  .person-cover{display:block;width:100%;aspect-ratio:1;object-fit:cover;background:var(--color-soft)}
  .person-placeholder{display:grid;place-items:center;width:100%;aspect-ratio:1;background:var(--color-soft);color:var(--color-muted)}
  .person-meta{display:block;padding:9px 11px 11px}
  .person-name{display:block;font-size:12.5px;font-weight:500;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .person-count{display:block;font-size:10.5px;color:var(--color-muted);margin-top:3px}
  .person-check{position:absolute;top:8px;right:8px;z-index:2;width:28px;height:28px;display:grid;place-items:center;padding:0;border-radius:999px;border:1px solid #ffffffcc;background:color-mix(in srgb,var(--color-surface) 78%,transparent);backdrop-filter:blur(12px);cursor:pointer;color:var(--color-secondary)}
  /* A roster of whole photos is unreadable: every card is a room with a person
     somewhere in it. The server sends the face box, so the image is oversized and
     offset until that box fills the square. Falls back to plain cover when the
     box is missing. */
  .person-crop{position:relative;display:block;width:100%;aspect-ratio:1;overflow:hidden;background:var(--color-soft)}
  .person-crop img{position:absolute;display:block;max-width:none}
  .person-card.is-selected .person-check{background:var(--color-accent);color:var(--color-canvas);border-color:transparent}
  .people-bar{position:sticky;bottom:18px;z-index:20;display:flex;align-items:center;gap:10px;margin-top:22px;padding:9px 10px 9px 16px;border:1px solid var(--color-line);border-radius:14px;background:color-mix(in srgb,var(--color-surface) 86%,transparent);backdrop-filter:blur(20px) saturate(160%);box-shadow:0 10px 28px -12px #10182830}
  .people-bar span{font-size:12px;color:var(--color-secondary)}
  .people-bar .grow{flex:1}
  .people-bar-actions{display:flex;gap:8px}
`;

export function PeoplePage({ onToast }: { onToast: (message: string) => void }) {
  const t = useT();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { data, isLoading, error } = useQuery({ queryKey: ['people'], queryFn: async () => (await listPeople()).items });
  const [selected, setSelected] = useState<string[]>([]);
  const [renaming, setRenaming] = useState<Person | null>(null);
  const [merging, setMerging] = useState(false);
  // Keep the fallback array stable: a fresh `[]` on every render would retrigger
  // the cleanup effect below and loop.
  const people = useMemo(() => data ?? [], [data]);
  const selectedPeople = people.filter(person => selected.includes(person.id));

  useEffect(() => {
    setSelected(ids => {
      const next = ids.filter(id => people.some(person => person.id === id));
      return next.length === ids.length ? ids : next;
    });
  }, [people]);

  const toggle = (id: string) => setSelected(ids => ids.includes(id) ? ids.filter(item => item !== id) : [...ids, id]);
  const open = (person: Person) => { void navigate({ to: '/people/$personID', params: { personID: person.id } }); };

  return <div className="page">
    <style>{styles}</style>
    <PageHeading title={t('people.title')} description={t('people.description')} />
    {isLoading ? <Loading /> : error ? <Empty icon={<Users className="w-8 h-8" />} title={t('people.failed')} description={error.message} />
      : people.length === 0 ? <Empty icon={<Users className="w-8 h-8" />} title={t('people.emptyTitle')} description={t('people.emptyBody')} />
      : <div className="people-grid">
        {people.map(person => {
          const active = selected.includes(person.id);
          // The check button is a separate hit area: a tap on the cover opens the
          // person, a tap on the circle starts a merge. One button for both made
          // "select two people" unreachable, because the first tap navigated.
          return <div key={person.id} className={`person-card ${active ? 'is-selected' : ''}`}>
            <button type="button" className="person-check" aria-label={t('people.selectHint')} aria-pressed={active}
              onClick={() => toggle(person.id)}>{active ? <Check className="w-3.5 h-3.5" /> : null}</button>
            <button type="button" className="person-open" onClick={() => open(person)}>
              {person.cover_url ? <PersonCover person={person} /> : <span className="person-placeholder"><Users className="w-7 h-7" /></span>}
              <span className="person-meta">
                <span className="person-name">{person.label || t('people.unlabeled')}</span>
                <span className="person-count">{t('people.photoCount', { count: person.photo_count })}</span>
              </span>
            </button>
          </div>;
        })}
      </div>}

    {selected.length > 0 && <div className="people-bar">
      <span>{t('people.selected', { count: selected.length })}</span>
      <span className="grow" />
      <div className="people-bar-actions">
        <button className="btn btn-secondary" onClick={() => setSelected([])}>{t('people.clear')}</button>
        <button className="btn btn-primary" disabled={selected.length < 2} onClick={() => setMerging(true)}>{t('people.merge')}</button>
      </div>
    </div>}

    {renaming && <RenamePerson person={renaming} onClose={() => setRenaming(null)} onSaved={message => {
      setRenaming(null);
      void queryClient.invalidateQueries({ queryKey: ['people'] });
      onToast(message);
    }} />}
    {merging && <MergePeople people={selectedPeople} onClose={() => setMerging(false)} onDone={message => {
      setMerging(false);
      setSelected([]);
      void queryClient.invalidateQueries({ queryKey: ['people'] });
      onToast(message);
    }} />}

    {people.length > 0 && <div className="mt-8 flex items-center gap-2 text-[11px] text-muted">
      <Pencil className="w-3.5 h-3.5" />
      <span>{t('people.renameDescription')}</span>
    </div>}
  </div>;
}

function PersonCover({ person }: { person: Person }) {
  const box = parseBBox(person.cover_bbox);
  if (!box) {
    return <img className="person-cover" src={person.cover_url} alt="" loading="lazy" />;
  }
  // Grow the box a little so the card shows a head rather than a tight crop of
  // eyes and nose; keep it inside the frame so the offset stays valid.
  const pad = 0.35;
  const w = Math.min(1, box.w * (1 + pad * 2));
  const h = Math.min(1, box.h * (1 + pad * 2));
  const x = Math.max(0, Math.min(1 - w, box.x - box.w * pad));
  const y = Math.max(0, Math.min(1 - h, box.y - box.h * pad));
  // Percentages are relative to the container, so scaling the image by 1/w makes
  // the box exactly fill it, and the negative offset moves the box to the corner.
  return <span className="person-crop">
    <img src={person.cover_url} alt="" loading="lazy"
      style={{ width: `${100 / w}%`, height: `${100 / h}%`, left: `${(-x / w) * 100}%`, top: `${(-y / h) * 100}%` }} />
  </span>;
}

/** "x,y,w,h" as fractions, or null when the value is missing or unusable. */
function parseBBox(raw?: string): { x: number; y: number; w: number; h: number } | null {
  if (!raw) return null;
  const parts = raw.split(',').map(value => Number.parseFloat(value));
  if (parts.length !== 4 || parts.some(value => !Number.isFinite(value) || value < 0)) return null;
  const [x, y, w, h] = parts;
  if (w <= 0 || h <= 0 || x >= 1 || y >= 1) return null;
  return { x, y, w: Math.min(w, 1 - x), h: Math.min(h, 1 - y) };
}

function RenamePerson({ person, onClose, onSaved }: { person: Person; onClose: () => void; onSaved: (message: string) => void }) {
  const t = useT();
  const [label, setLabel] = useState(person.label);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const save = async () => {
    setBusy(true);
    setError('');
    try {
      await renamePerson(person.id, label.trim());
      onSaved(t('people.renameSaved'));
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : t('people.failed'));
      setBusy(false);
    }
  };
  return <Dialog title={t('people.renameTitle')} description={t('people.renameDescription')} onClose={() => { if (!busy) onClose(); }}>
    <label className="field-label" htmlFor="person-name">{t('people.rename')}</label>
    <input id="person-name" className="field" value={label} maxLength={40} autoFocus
      onChange={event => setLabel(event.target.value)}
      onKeyDown={event => { if (event.key === 'Enter') { event.preventDefault(); void save(); } }} />
    {error && <p className="text-xs text-[#a25142] mt-3">{error}</p>}
    <div className="dialog-actions">
      <button className="btn btn-secondary" onClick={onClose} disabled={busy}>{t('common.cancel')}</button>
      <button className="btn btn-primary" onClick={() => void save()} disabled={busy}>{busy ? t('common.saving') : t('common.save')}</button>
    </div>
  </Dialog>;
}

function MergePeople({ people, onClose, onDone }: { people: Person[]; onClose: () => void; onDone: (message: string) => void }) {
  const t = useT();
  // Default to keeping a name that already exists, otherwise the larger cluster:
  // merging is the one action where guessing wrong forces the user to rename.
  const [keeper, setKeeper] = useState(() => {
    const named = people.find(person => person.label);
    if (named) return named.id;
    return [...people].sort((a, b) => b.photo_count - a.photo_count)[0]?.id ?? '';
  });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const confirm = async () => {
    if (!keeper) return;
    setBusy(true);
    setError('');
    try {
      for (const person of people) {
        if (person.id !== keeper) await mergePerson(person.id, keeper);
      }
      onDone(t('people.merged'));
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : t('people.failed'));
      setBusy(false);
    }
  };
  return <Dialog title={t('people.mergeTitle')} description={t('people.mergeDescription')} onClose={() => { if (!busy) onClose(); }}>
    <p className="field-label">{t('people.mergeKeep')}</p>
    <div className="flex flex-col gap-2">
      {people.map(person => <label key={person.id} className="flex items-center gap-3 p-2.5 rounded-[10px] border" style={{ borderColor: keeper === person.id ? 'var(--color-accent)' : 'var(--color-line)' }}>
        <input type="radio" name="keeper" checked={keeper === person.id} onChange={() => setKeeper(person.id)} />
        <span className="min-w-0">
          <strong className="block text-[13px] truncate">{person.label || t('people.unlabeled')}</strong>
          <small className="block text-[10.5px] text-muted mt-0.5">{t('people.photoCount', { count: person.photo_count })}</small>
        </span>
      </label>)}
    </div>
    {error && <p className="text-xs text-[#a25142] mt-3">{error}</p>}
    <div className="dialog-actions">
      <button className="btn btn-secondary" onClick={onClose} disabled={busy}>{t('common.cancel')}</button>
      <button className="btn btn-primary" onClick={() => void confirm()} disabled={busy}>{busy ? t('common.saving') : t('people.mergeConfirm')}</button>
    </div>
  </Dialog>;
}

export function PersonPage({ personID, canDelete = false, onToast }: { personID: string; canDelete?: boolean; onToast: (message: string) => void }) {
  const t = useT();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { data: people } = useQuery({ queryKey: ['people'], queryFn: async () => (await listPeople()).items });
  const person = people?.find(item => item.id === personID);
  const [renaming, setRenaming] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [viewer, setViewer] = useState<{ src: string } | null>(null);
  const selected = useMemo(() => new Set<string>(), []);

  const { data, isLoading, hasNextPage, fetchNextPage, isFetchingNextPage } = useInfiniteQuery({
    queryKey: ['person-photos', personID],
    queryFn: ({ pageParam }) => listPhotos('', 'all', pageParam, 'people', personID),
    initialPageParam: '',
    getNextPageParam: last => last.next_cursor || undefined,
  });
  const pages = data?.pages ?? [];
  const photos = useMemo(() => {
    const seen = new Set<string>();
    return pages.flatMap(page => page.items).filter(photo => (seen.has(photo.id) ? false : (seen.add(photo.id), true)));
  }, [pages]);
  const urls = useMemo(() => pages.reduce<Record<string, string>>((all, page) => Object.assign(all, page.urls), {}), [pages]);
  const moreRef = useRef<HTMLDivElement | null>(null);
  useEffect(() => {
    const node = moreRef.current;
    if (!node || !hasNextPage || isFetchingNextPage) return;
    const observer = new IntersectionObserver(entries => { if (entries[0]?.isIntersecting) void fetchNextPage(); }, { rootMargin: '800px 0px' });
    observer.observe(node);
    return () => observer.disconnect();
  }, [hasNextPage, isFetchingNextPage, fetchNextPage]);

  const open = async (index: number) => {
    const photo: Photo | undefined = photos[index];
    if (!photo) return;
    try {
      const { url } = await signPhoto(photo.id, 'preview');
      setViewer({ src: url });
    } catch { /* the grid thumbnail is still visible */ }
  };

  return <div className="page">
    <button className="inline-flex items-center gap-1.5 text-[12px] text-secondary mb-4" onClick={() => void navigate({ to: '/people' })}>
      <ArrowLeft className="w-3.5 h-3.5" />{t('people.title')}
    </button>
    <PageHeading title={person?.label || t('people.unlabeled')}
      description={person ? t('people.photoCount', { count: person.photo_count }) : ''}>
      {person && <button className="btn btn-secondary" onClick={() => setRenaming(true)}><Pencil className="icon" />{t('people.rename')}</button>}
      {person && canDelete && <button className="btn btn-secondary" onClick={() => setConfirming(true)}><Trash2 className="icon" />{t('people.delete')}</button>}
    </PageHeading>
    {isLoading ? <Loading /> : photos.length === 0
      ? <Empty icon={<Users className="w-8 h-8" />} title={t('people.emptyTitle')} description={t('people.noPhotos')} />
      : <PhotoGrid photos={photos} urls={urls} selecting={false} selected={selected}
        onSelect={() => { }} onStartSelection={() => { }} onOpen={index => void open(index)} />}
    <div ref={moreRef} />
    {hasNextPage && <div className="mt-7 flex justify-center">
      <button className="btn btn-secondary" disabled={isFetchingNextPage} onClick={() => void fetchNextPage()}>
        {isFetchingNextPage ? t('common.loading') : t('photos.loadMore')}
      </button>
    </div>}

    {renaming && person && <RenamePerson person={person} onClose={() => setRenaming(false)} onSaved={message => {
      setRenaming(false);
      void queryClient.invalidateQueries({ queryKey: ['people'] });
      onToast(message);
    }} />}

    {confirming && person && <Dialog title={t('people.delete')} description={t('people.deleteDescription')} onClose={() => { if (!deleting) setConfirming(false); }}>
      <div className="dialog-actions">
        <button className="btn btn-secondary" onClick={() => setConfirming(false)} disabled={deleting}>{t('common.cancel')}</button>
        <button className="btn btn-danger" disabled={deleting} onClick={async () => {
          setDeleting(true);
          try {
            await deletePerson(person.id);
            await queryClient.invalidateQueries({ queryKey: ['people'] });
            onToast(t('people.deleted'));
            void navigate({ to: '/people' });
          } catch { setDeleting(false); onToast(t('people.failed')); }
        }}>{deleting ? t('common.saving') : t('people.delete')}</button>
      </div>
    </Dialog>}

    {viewer && <div className="fixed inset-0 z-50 grid place-items-center bg-black/92 p-6" onClick={() => setViewer(null)}>
      <img src={viewer.src} alt="" className="max-w-full max-h-full object-contain" />
    </div>}
  </div>;
}
