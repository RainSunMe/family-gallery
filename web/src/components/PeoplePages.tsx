import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate } from '@tanstack/react-router';
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query';
import { Check, Pencil, Users } from 'lucide-react';
import {
  deletePerson, keepPerson, listPeople, listPhotos, mergePerson, renamePerson, setPersonCover,
  type Person, type Photo,
} from '../lib/api';
import { useT } from '../lib/i18n';
import { Empty, Loading, Dialog } from './ui';
import { PageHeading } from './LibraryPages';
import { useHeaderBack, useHeaderMore, usePageTitleScroll } from './HeaderTitleContext';
import { PhotoGrid, PhotoViewer } from './PhotoGrid';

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
  .person-placeholder{display:grid;place-items:center;width:100%;aspect-ratio:1;background:var(--color-soft);color:var(--color-muted)}
  .person-meta{display:block;padding:9px 11px 11px}
  .person-name{display:block;font-size:12.5px;font-weight:500;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .person-count{display:block;font-size:10.5px;color:var(--color-muted);margin-top:3px}
  .person-check{position:absolute;top:8px;right:8px;z-index:2;width:28px;height:28px;display:grid;place-items:center;padding:0;border-radius:999px;border:1px solid #ffffffcc;background:color-mix(in srgb,var(--color-surface) 78%,transparent);backdrop-filter:blur(12px);cursor:pointer;color:var(--color-secondary)}
  /* The server crops a square portrait from the original photograph, so the card
     is a plain cover fit and the crop geometry lives in one place instead of
     being reproduced in CSS. */
  .person-crop{position:relative;display:block;width:100%;aspect-ratio:1;overflow:hidden;background:var(--color-soft)}
  /* The 480px tile is painted underneath, blurred, so a card is not an empty
     square while the portrait arrives. It is never the sharp layer: a face is a
     few percent of a frame and does not survive that scale up. */
  .person-cover-under{position:absolute;inset:0;width:100%;height:100%;object-fit:cover;filter:blur(2px);transform:scale(1.05);opacity:.9}
  .person-cover-over{position:absolute;inset:0;width:100%;height:100%;object-fit:cover}
  .person-card.is-selected .person-check{background:var(--color-accent);color:var(--color-canvas);border-color:transparent}
  .people-bar{position:sticky;bottom:18px;z-index:20;display:flex;align-items:center;gap:10px;margin-top:22px;padding:9px 10px 9px 16px;border:1px solid var(--color-line);border-radius:14px;background:color-mix(in srgb,var(--color-surface) 86%,transparent);backdrop-filter:blur(20px) saturate(160%);box-shadow:0 10px 28px -12px #10182830}
  /* The mobile dock is fixed at 12px + safe area with a 54px height, so a bar at
     bottom:18px sits behind it and the merge buttons become unreachable. Lift it
     clear of the dock: 12 + 54 + 12 breathing room. */
  @media (max-width: 1023px){.people-bar{bottom:calc(78px + env(safe-area-inset-bottom))}}
  .people-bar span{font-size:12px;color:var(--color-secondary)}
  .people-bar .grow{flex:1}
  .people-bar-actions{display:flex;gap:8px}
`;

export function PeoplePage({ onToast }: { onToast: (message: string) => void }) {
  const t = useT();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { data, isLoading, error } = useQuery({ queryKey: ['people'], queryFn: async () => (await listPeople()).items });
  // Kept apart from the roster: these are the clusters the worker thinks are
  // passers-by. Loading them is a separate request so the roster stays small and
  // the extra list is only fetched when it is asked for.
  const { data: strangerData } = useQuery({ queryKey: ['people', 'suspect'], queryFn: async () => (await listPeople('suspect')).items });
  const strangers = useMemo(() => strangerData ?? [], [strangerData]);
  const [showStrangers, setShowStrangers] = useState(false);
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

    {/* A separate door rather than a filter on the grid: these are not people the
        household failed to name, they are faces the worker thinks are strangers,
        and mixing them in would make the roster's own count untrustworthy. */}
    {strangers.length > 0 && <div className="mt-6">
      <button type="button" className="btn btn-secondary" onClick={() => setShowStrangers(true)}>
        <Users className="w-4 h-4" />
        {t('people.strangersOpen', { count: strangers.length })}
      </button>
    </div>}

    {showStrangers && <StrangersDialog people={strangers} onClose={() => setShowStrangers(false)} onKept={message => {
      void queryClient.invalidateQueries({ queryKey: ['people'] });
      void queryClient.invalidateQueries({ queryKey: ['people', 'suspect'] });
      onToast(message);
    }} />}
  </div>;
}

// StrangersDialog lists the bystander candidates so one can be pulled back onto
// the roster. Nothing here deletes: the row and its centroid stay, which is what
// lets the same face be recognised again later.
function StrangersDialog({ people, onClose, onKept }: { people: Person[]; onClose: () => void; onKept: (message: string) => void }) {
  const t = useT();
  const [busy, setBusy] = useState('');
  const keep = async (person: Person) => {
    setBusy(person.id);
    try {
      await keepPerson(person.id);
      onKept(t('people.strangersKept'));
    } finally {
      setBusy('');
    }
  };
  return <Dialog title={t('people.strangersTitle')} description={t('people.strangersDescription')} onClose={() => { if (!busy) onClose(); }}>
    {people.length === 0
      ? <p className="text-[12.5px] text-muted">{t('people.strangersEmpty')}</p>
      : <div className="people-grid">
        {people.map(person => <div key={person.id} className="person-card">
          {person.cover_url ? <PersonCover person={person} /> : <span className="person-placeholder"><Users className="w-7 h-7" /></span>}
          <span className="person-meta">
            <span className="person-count">{t('people.photoCount', { count: person.photo_count })}</span>
          </span>
          <button type="button" className="btn btn-secondary w-full mt-2" disabled={busy === person.id}
            onClick={() => void keep(person)}>{t('people.strangersKeep')}</button>
        </div>)}
      </div>}
    <div className="dialog-actions">
      <button className="btn btn-secondary" onClick={onClose} disabled={!!busy}>{t('common.close')}</button>
    </div>
  </Dialog>;
}

function PersonCover({ person }: { person: Person }) {
  return <span className="person-crop">
    {person.cover_thumb_url && <img className="person-cover-under" src={person.cover_thumb_url} alt="" loading="lazy" aria-hidden="true" />}
    <img className="person-cover-over" src={person.cover_url} alt="" loading="lazy" />
  </span>;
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
  // Choosing a portrait by hand has to be undoable, or the only way back to the
  // automatic pick is to remember which photo it used to be.
  const resetCover = async () => {
    setBusy(true);
    setError('');
    try {
      await setPersonCover(person.id, '');
      onSaved(t('people.coverReset'));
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
    {person.cover_photo_id && <button className="btn btn-secondary w-full mt-3" onClick={() => void resetCover()} disabled={busy}>
      {t('people.coverAuto')}
    </button>}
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
  const [viewer, setViewer] = useState<number | null>(null);
  const selected = useMemo(() => new Set<string>(), []);

  // The topbar carries the back arrow, the title and the actions, exactly as it
  // does for an album. A second in-page back link made the same page offer two
  // ways out, and on a phone the dock is hidden as soon as `back` is set, which
  // is the behaviour a second-level page should have.
  useHeaderBack('/people');
  const titleRef = usePageTitleScroll(person?.label || t('people.unlabeled'));
  const openRename = useCallback(() => setRenaming(true), []);
  const openDelete = useCallback(() => setConfirming(true), []);
  useHeaderMore({
    onEdit: person ? openRename : undefined,
    editLabel: t('people.rename'),
    editHint: t('people.renameHint'),
    onDelete: person && canDelete ? openDelete : undefined,
    deleteLabel: t('people.deleteShort'),
    deleteHint: t('people.deleteHint'),
  });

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

  // Setting the portrait uses the same server call as renaming, so the two
  // cannot disagree about which photo the roster crops.
  const useAsCover = async (photo: Photo) => {
    try {
      await setPersonCover(personID, photo.id);
      await queryClient.invalidateQueries({ queryKey: ['people'] });
      onToast(t('people.coverSaved'));
    } catch { onToast(t('people.coverFailed')); }
  };

  const removePerson = async () => {
    if (!person) return;
    setDeleting(true);
    try {
      await deletePerson(person.id);
      await queryClient.invalidateQueries({ queryKey: ['people'] });
      onToast(t('people.deleted'));
      void navigate({ to: '/people' });
    } catch {
      setDeleting(false);
      onToast(t('people.failed'));
    }
  };

  return <div className="page">
    <style>{styles}</style>
    <div className="flex items-start sm:items-center justify-between gap-5 mb-7"><div className="min-w-0" ref={titleRef}>
      <h1 className="page-title">{person?.label || t('people.unlabeled')}<span className="text-accent">.</span></h1>
      <p className="page-description">{person ? t('people.photoCount', { count: person.photo_count }) : ''}</p>
    </div></div>
    {isLoading ? <Loading /> : photos.length === 0
      ? <Empty icon={<Users className="w-8 h-8" />} title={t('people.emptyTitle')} description={t('people.noPhotos')} />
      : <PhotoGrid photos={photos} urls={urls} selecting={false} selected={selected}
        onSelect={() => { }} onStartSelection={() => { }} onOpen={index => setViewer(index)}
        onSetCover={useAsCover} coverLabel={t('people.setCover')} />}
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
        <button className="btn btn-danger" disabled={deleting} onClick={() => void removePerson()}>{deleting ? t('common.saving') : t('people.delete')}</button>
      </div>
    </Dialog>}

    {/* The same viewer as the album grid: same gestures, same info sheet, same
        action bar. A hand-rolled lightbox lost zoom, swipe and keyboard, and the
        two looked subtly different for no reason. */}
    {viewer !== null && <PhotoViewer photos={photos} initialIndex={viewer} onClose={() => setViewer(null)}
      onSetCover={useAsCover} coverLabel={t('people.setCover')} />}
  </div>;
}
