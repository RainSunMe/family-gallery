import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate } from '@tanstack/react-router';
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query';
import { ChevronDown, Pencil, Users } from 'lucide-react';
import {
  keepPerson, listPeople, listPersonLinks, listPhotos, markPerson, mergePerson, movePersonPhoto,
  renamePerson, setPersonCover, setPersonLinkState,
  type Person, type Photo,
} from '../lib/api';
import { useT } from '../lib/i18n';
import { Empty, Loading, Dialog } from './ui';
import { PageHeading } from './LibraryPages';
import { useHeaderBack, useHeaderMore, useHeaderNoCreate, usePageTitleScroll } from './HeaderTitleContext';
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
  .person-open{display:block;width:100%;padding:0;border:0;background:none;text-align:left;cursor:pointer;color:inherit;font:inherit}
  .person-placeholder{display:grid;place-items:center;width:100%;aspect-ratio:1;background:var(--color-soft);color:var(--color-muted)}
  .person-meta{display:block;padding:9px 11px 11px}
  .person-name{display:block;font-size:12.5px;font-weight:500;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
  .person-count{display:block;font-size:10.5px;color:var(--color-muted);margin-top:3px}
  /* The server crops a square portrait from the original photograph, so the card
     is a plain cover fit and the crop geometry lives in one place instead of
     being reproduced in CSS. */
  .person-crop{position:relative;display:block;width:100%;aspect-ratio:1;overflow:hidden;background:var(--color-soft)}
  /* The 480px tile is painted underneath, blurred, so a card is not an empty
     square while the portrait arrives. It is never the sharp layer: a face is a
     few percent of a frame and does not survive that scale up. */
  .person-cover-under{position:absolute;inset:0;width:100%;height:100%;object-fit:cover;filter:blur(2px);transform:scale(1.05);opacity:.9}
  .person-cover-over{position:absolute;inset:0;width:100%;height:100%;object-fit:cover}
  /* Two answers to "who is this", side by side so neither looks like the default
     and the wrong one is not one tap away in a hidden toggle. */
  .person-modes{display:grid;grid-template-columns:1fr 1fr;gap:8px}
  .person-mode{display:block;padding:10px 12px;text-align:left;border:1px solid var(--color-line);border-radius:11px;background:var(--color-surface);cursor:pointer;color:inherit;font:inherit;transition:border-color .15s ease,background .15s ease}
  .person-mode:hover{border-color:var(--color-muted)}
  .person-mode.is-active{border-color:var(--color-accent);background:var(--color-accent-soft)}
  .person-mode strong{display:block;font-size:12.5px;font-weight:550}
  .person-mode small{display:block;font-size:10.5px;color:var(--color-muted);margin-top:3px;line-height:1.5}
  .person-candidates{max-height:min(46vh,320px);overflow:auto;margin-top:10px;display:flex;flex-direction:column;gap:4px}
  .person-candidate{display:flex;align-items:center;gap:10px;width:100%;padding:7px 9px;border:1px solid transparent;border-radius:10px;background:transparent;color:inherit;font:inherit;text-align:left;cursor:pointer}
  .person-candidate:hover{background:var(--color-soft)}
  .person-candidate img{width:34px;height:34px;border-radius:8px;object-fit:cover;flex-shrink:0;background:var(--color-soft)}
  .person-candidate strong{display:block;font-size:12.5px;font-weight:500;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
  .person-candidate small{display:block;font-size:10.5px;color:var(--color-muted);margin-top:2px}
  .strangers-fold{margin-top:26px;border-top:1px solid var(--color-line);padding-top:16px}
  .strangers-toggle{display:flex;align-items:center;gap:8px;min-height:44px;padding:0;border:0;background:none;color:var(--color-secondary);font:inherit;font-size:12px;cursor:pointer}
  .strangers-toggle:hover{color:var(--color-ink)}
  .strangers-toggle .icon{width:15px;height:15px;transition:transform .18s ease}
  .strangers-toggle .icon.is-open{transform:rotate(180deg)}
  .strangers-note{margin:2px 0 14px;font-size:11px;line-height:1.9;color:var(--color-muted);max-width:56ch}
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
  const [keeping, setKeeping] = useState('');
  // Keep the fallback array stable: a fresh `[]` on every render would retrigger
  // effects that depend on it and loop.
  const people = useMemo(() => data ?? [], [data]);

  const open = (person: Person) => { void navigate({ to: '/people/$personID', params: { personID: person.id } }); };

  // Rescuing a cluster only clears a flag, so the roster and this list both have
  // to be refetched: the person moves from one to the other.
  const keepStranger = async (person: Person) => {
    setKeeping(person.id);
    try {
      await keepPerson(person.id);
      await queryClient.invalidateQueries({ queryKey: ['people'] });
      await queryClient.invalidateQueries({ queryKey: ['people', 'suspect'] });
      onToast(t('people.strangersKept'));
    } catch {
      onToast(t('people.failed'));
    } finally {
      setKeeping('');
    }
  };

  return <div className="page">
    <style>{styles}</style>
    <PageHeading title={t('people.title')} description={t('people.description')} />
    {isLoading ? <Loading /> : error ? <Empty icon={<Users className="w-8 h-8" />} title={t('people.failed')} description={error.message} />
      : people.length === 0 ? <Empty icon={<Users className="w-8 h-8" />} title={t('people.emptyTitle')} description={t('people.emptyBody')} />
      : <div className="people-grid">
        {people.map(person => <div key={person.id} className="person-card">
          {/* One tap target per card. Selecting two people to merge was a third
              piece of state to explain on a screen whose only job is "open a
              person": deciding that a face is a fragment of someone belongs on
              that person's own page, where their photos are visible. */}
          <button type="button" className="person-open" onClick={() => open(person)}>
            {person.cover_url ? <PersonCover person={person} /> : <span className="person-placeholder"><Users className="w-7 h-7" /></span>}
            <span className="person-meta">
              <span className="person-name">{person.label || t('people.unlabeled')}</span>
              <span className="person-count">{t('people.photoCount', { count: person.photo_count })}</span>
            </span>
          </button>
        </div>)}
      </div>}

    {people.length > 0 && <div className="mt-8 flex items-center gap-2 text-[11px] text-muted">
      <Pencil className="w-3.5 h-3.5" />
      <span>{t('people.renameDescription')}</span>
    </div>}

    {/* A fold, not a dialog. The roster and the passers-by are the same kind of
        thing laid out the same way, so opening a modal to see the second list made
        two views of one grid. It stays collapsed by default because the point of
        the split is that the roster's own count can be trusted. */}
    {strangers.length > 0 && <section className="strangers-fold">
      <button type="button" className="strangers-toggle" aria-expanded={showStrangers}
        onClick={() => setShowStrangers(open => !open)}>
        <ChevronDown className={`icon ${showStrangers ? 'is-open' : ''}`} />
        <span>{t('people.strangersOpen', { count: strangers.length })}</span>
      </button>
      {showStrangers && <>
        <p className="strangers-note">{t('people.strangersDescription')}</p>
        <div className="people-grid">
          {strangers.map(person => <div key={person.id} className="person-card">
            {person.cover_url ? <PersonCover person={person} /> : <span className="person-placeholder"><Users className="w-7 h-7" /></span>}
            <span className="person-meta">
              <span className="person-name">{person.label || t('people.unlabeled')}</span>
              <span className="person-count">{t('people.photoCount', { count: person.photo_count })}</span>
            </span>
            {/* Only the rescue action: a cluster here is either a stranger, in
                which case there is nothing to do, or a family member the worker
                misjudged, in which case this is the one useful tap. */}
            <button type="button" className="btn btn-secondary w-full" style={{ borderRadius: 0, borderWidth: '1px 0 0' }}
              disabled={keeping === person.id} onClick={() => void keepStranger(person)}>
              {t('people.strangersKeep')}
            </button>
          </div>)}
        </div>
      </>}
    </section>}
  </div>;
}

function PersonCover({ person }: { person: Person }) {
  return <span className="person-crop">
    {person.cover_thumb_url && <img className="person-cover-under" src={person.cover_thumb_url} alt="" loading="lazy" aria-hidden="true" />}
    <img className="person-cover-over" src={person.cover_url} alt="" loading="lazy" />
  </span>;
}

function RenamePerson({ person, others, onClose, onSaved }: {
  person: Person; others: Person[]; onClose: () => void;
  onSaved: (message: string, target?: string) => void;
}) {
  const t = useT();
  // Two questions, not one. "Who is this" has two very different answers: a face
  // nobody has named yet, or a face that belongs to someone already on the
  // roster. Asking for a name first made the second answer a two-step chore —
  // type the same name again, then find the duplicate on the roster and merge it
  // by hand.
  const [mode, setMode] = useState<'new' | 'existing'>('new');
  const [label, setLabel] = useState(person.label);
  const [query, setQuery] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  const candidates = useMemo(() => others
    .filter(other => other.label)
    .filter(other => !query.trim() || other.label.toLowerCase().includes(query.trim().toLowerCase()))
    .sort((a, b) => b.photo_count - a.photo_count), [others, query]);
  const anyNamed = others.some(other => other.label);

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

  const fold = async (into: Person) => {
    setBusy(true);
    setError('');
    try {
      await mergePerson(person.id, into.id);
      // The card that was open stops existing as its own entry, so land on the
      // person it was folded into rather than on a now-empty page.
      onSaved(t('people.merged'), into.id);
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
    <div className="person-modes" role="radiogroup">
      <button type="button" role="radio" aria-checked={mode === 'new'} disabled={busy}
        className={`person-mode ${mode === 'new' ? 'is-active' : ''}`} onClick={() => setMode('new')}>
        <strong>{t('people.renameNew')}</strong>
        <small>{t('people.renameNewHint')}</small>
      </button>
      <button type="button" role="radio" aria-checked={mode === 'existing'} disabled={busy}
        className={`person-mode ${mode === 'existing' ? 'is-active' : ''}`} onClick={() => setMode('existing')}>
        <strong>{t('people.renameExisting')}</strong>
        <small>{t('people.renameExistingHint')}</small>
      </button>
    </div>

    {mode === 'new'
      ? <input className="field mt-4" value={label} maxLength={40} autoFocus aria-label={t('people.rename')}
        onChange={event => setLabel(event.target.value)}
        onKeyDown={event => { if (event.key === 'Enter') { event.preventDefault(); void save(); } }} />
      : <div className="mt-4">
        <input className="field" value={query} autoFocus aria-label={t('people.renameExistingHint')}
          placeholder={t('people.renameExistingHint')} onChange={event => setQuery(event.target.value)} />
        <div className="person-candidates">
          {candidates.length === 0
            ? <p className="text-[12.5px] text-muted py-3">{anyNamed ? t('people.noMatch') : t('people.renameExistingEmpty')}</p>
            : candidates.map(other => <button key={other.id} type="button" className="person-candidate" disabled={busy}
              onClick={() => void fold(other)}>
              {other.cover_url && <img src={other.cover_url} alt="" loading="lazy" />}
              <span className="min-w-0">
                <strong>{other.label}</strong>
                <small>{t('people.photoCount', { count: other.photo_count })}</small>
              </span>
            </button>)}
        </div>
      </div>}

    {error && <p className="text-xs text-[#a25142] mt-3">{error}</p>}
    {person.cover_photo_id && mode === 'new' && <button className="btn btn-secondary w-full mt-3" onClick={() => void resetCover()} disabled={busy}>
      {t('people.coverAuto')}
    </button>}
    {/* Existing mode has no confirm: picking a name in the list *is* the action,
        so a button beside it would only offer a way to leave. */}
    {mode === 'new' && <div className="dialog-actions">
      <button className="btn btn-primary" onClick={() => void save()} disabled={busy || !label.trim()}>{busy ? t('common.saving') : t('common.save')}</button>
    </div>}
  </Dialog>;
}

export function PersonPage({ personID, onToast }: { personID: string; onToast: (message: string) => void }) {
  const t = useT();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const { data: people } = useQuery({ queryKey: ['people'], queryFn: async () => (await listPeople()).items });
  const person = people?.find(item => item.id === personID);
  const [renaming, setRenaming] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [marking, setMarking] = useState(false);
  const [viewer, setViewer] = useState<number | null>(null);
  const selected = useMemo(() => new Set<string>(), []);

  // The topbar carries the back arrow, the title and the actions, exactly as it
  // does for an album. A second in-page back link made the same page offer two
  // ways out, and on a phone the dock is hidden as soon as `back` is set, which
  // is the behaviour a second-level page should have.
  useHeaderBack('/people');
  // Nothing can be added to a person: their photos belong to albums. The button
  // was on every page because the shell owns it, and here it had nowhere to put
  // what it collected.
  useHeaderNoCreate();
  const titleRef = usePageTitleScroll(person?.label || t('people.unlabeled'));
  const openRename = useCallback(() => setRenaming(true), []);
  const openMark = useCallback(() => setConfirming(true), []);
  useHeaderMore({
    onEdit: person ? openRename : undefined,
    editLabel: t('people.rename'),
    editHint: t('people.renameHint'),
    // Not a deletion. A real one drops the worker's centroid along with the row,
    // so the next sighting of the same face becomes a brand new stranger. Moving
    // them to the passers-by list keeps the centroid, and the list is a place
    // things can be pulled back out of.
    onDelete: person ? openMark : undefined,
    deleteLabel: t('people.deleteShort'),
    deleteHint: t('people.deleteHint'),
  });

  // Which photographs the matcher was unsure about, and what each click would
  // change. Without this the uncertain faces are indistinguishable from the
  // certain ones, and the correction has nowhere to start.
  const { data: linkData } = useQuery({
    queryKey: ['person-links', personID],
    queryFn: async () => (await listPersonLinks(personID)).items,
  });
  const uncertain = useMemo(
    () => new Set((linkData ?? []).filter(link => !link.confident && link.state !== 'confirmed').map(link => link.photo_id)),
    [linkData],
  );
  const [movingPhoto, setMovingPhoto] = useState<Photo | null>(null);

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

  // "This photograph is not them." The pair is marked rejected, which every later
  // automated pass honours, and the server marks the person's average stale so
  // the friends who were pulled in are not pulled in again.
  const rejectPhoto = async (photo: Photo) => {
    try {
      await setPersonLinkState(personID, photo.id, 'rejected');
      // The photo is no longer this person's, so leaving the viewer open would
      // show a picture that has just been removed from the set behind it.
      setViewer(null);
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['person-photos', personID] }),
        queryClient.invalidateQueries({ queryKey: ['person-links', personID] }),
        queryClient.invalidateQueries({ queryKey: ['people'] }),
      ]);
      onToast(t('people.photoRejected'));
    } catch { onToast(t('people.failed')); }
  };

  const movePhoto = async (photo: Photo, to: string) => {
    try {
      await movePersonPhoto(personID, photo.id, to);
      setViewer(null);
      await Promise.all([
        queryClient.invalidateQueries({ queryKey: ['person-photos', personID] }),
        queryClient.invalidateQueries({ queryKey: ['person-links', personID] }),
        queryClient.invalidateQueries({ queryKey: ['people'] }),
      ]);
      onToast(t('people.photoMoved'));
    } catch { onToast(t('people.failed')); }
  };

  const markAsStranger = async () => {
    if (!person) return;
    setMarking(true);
    try {
      await markPerson(person.id);
      await queryClient.invalidateQueries({ queryKey: ['people'] });
      await queryClient.invalidateQueries({ queryKey: ['people', 'suspect'] });
      onToast(t('people.marked'));
      void navigate({ to: '/people' });
    } catch {
      setMarking(false);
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
        onSetCover={useAsCover} coverLabel={t('people.setCover')}
        uncertain={uncertain}
        longPressOpensMenu
        onNotThisPerson={rejectPhoto}
        onMoveToPerson={photo => setMovingPhoto(photo)} />}
    <div ref={moreRef} />
    {hasNextPage && <div className="mt-7 flex justify-center">
      <button className="btn btn-secondary" disabled={isFetchingNextPage} onClick={() => void fetchNextPage()}>
        {isFetchingNextPage ? t('common.loading') : t('photos.loadMore')}
      </button>
    </div>}

    {renaming && person && <RenamePerson person={person}
      others={(people ?? []).filter(other => other.id !== person.id)}
      onClose={() => setRenaming(false)} onSaved={(message, target) => {
        setRenaming(false);
        void queryClient.invalidateQueries({ queryKey: ['people'] });
        onToast(message);
        // A fold leaves this card absorbed into another one, so staying here
        // would show a page for an entry that no longer has its own id.
        if (target) void navigate({ to: '/people/$personID', params: { personID: target } });
      }} />}

    {movingPhoto && person && <Dialog title={t('people.moveTitle')} description={t('people.moveDescription')}
      onClose={() => setMovingPhoto(null)}>
      <div className="person-candidates" style={{ marginTop: 0 }}>
        {(people ?? []).filter(other => other.id !== person.id).sort((a, b) => b.photo_count - a.photo_count)
          .map(other => <button key={other.id} type="button" className="person-candidate"
            onClick={() => { const photo = movingPhoto; setMovingPhoto(null); void movePhoto(photo, other.id); }}>
            {other.cover_url && <img src={other.cover_url} alt="" loading="lazy" />}
            <span className="min-w-0">
              <strong>{other.label || t('people.unlabeled')}</strong>
              <small>{t('people.photoCount', { count: other.photo_count })}</small>
            </span>
          </button>)}
      </div>
    </Dialog>}

    {confirming && person && <Dialog title={t('people.markTitle')} description={t('people.markDescription')} onClose={() => { if (!marking) setConfirming(false); }}>
      <div className="dialog-actions">
        <button className="btn btn-primary" disabled={marking} onClick={() => void markAsStranger()}>{marking ? t('common.saving') : t('people.markTitle')}</button>
      </div>
    </Dialog>}

    {/* The same viewer as the album grid: same gestures, same info sheet, same
        action bar. A hand-rolled lightbox lost zoom, swipe and keyboard, and the
        two looked subtly different for no reason. */}
    {viewer !== null && <PhotoViewer photos={photos} initialIndex={viewer} onClose={() => setViewer(null)}
      onSetCover={useAsCover} coverLabel={t('people.setCover')}
      onNotThisPerson={rejectPhoto}
      // The picker is its own panel, so the viewer steps aside first: two stacked
      // modals fight over the scroll lock and the back gesture.
      onMoveToPerson={photo => { setViewer(null); setMovingPhoto(photo); }} />}
  </div>;
}
