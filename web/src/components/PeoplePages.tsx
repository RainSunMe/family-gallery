import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useNavigate } from '@tanstack/react-router';
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query';
import { ChevronDown, EyeOff, ImageOff, Pencil, UserRound, UserRoundCheck, Users, X } from 'lucide-react';
import {
  keepPerson, listPeople, listPersonLinks, listPhotos, markPerson, mergePerson, movePersonPhotos,
  renamePerson, setPersonCover, setPersonPhotosState,
  type Person, type Photo,
} from '../lib/api';
import { useT } from '../lib/i18n';
import { useBackDismiss } from '../lib/back';
import { Empty, Loading, Dialog } from './ui';
import { PageHeading } from './LibraryPages';
import { useHeaderBack, useHeaderMore, useHeaderNoCreate, usePageTitleScroll } from './HeaderTitleContext';
import { PhotoGrid, PhotoViewer } from './PhotoGrid';
import { PhotoActionBar } from './PhotoActionBar';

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
  /* The hidden photographs are a small strip, not a second grid: they are a
     mistake-catcher, and the only thing a person does here is put one back. */
  .hidden-grid{display:grid;grid-template-columns:repeat(auto-fill,minmax(88px,1fr));gap:8px;max-width:640px}
  .hidden-card{position:relative;display:block;width:100%;aspect-ratio:1;padding:0;border:1px solid var(--color-line);border-radius:10px;overflow:hidden;background:var(--color-soft);cursor:pointer;color:inherit;font:inherit}
  .hidden-card img{display:block;width:100%;height:100%;object-fit:cover;opacity:.55;transition:opacity .15s ease}
  .hidden-card:hover img{opacity:.85}
  .hidden-card>span{position:absolute;inset:auto 0 0 0;padding:4px 6px;background:#000000a6;color:#fff;font-size:10.5px;line-height:1.6;text-align:center}
  .hidden-card>.icon{position:absolute;top:50%;left:50%;width:18px;height:18px;margin:-9px 0 0 -9px;color:var(--color-muted)}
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
  // Bulk selection. The page answers two questions per photograph — "is this the
  // right person" and "is this worth looking at" — and both are answered by
  // pointing at pictures, so the entry point has to be the picture itself:
  // long press on a phone, right click plus "multi-select" on a desktop.
  const [selecting, setSelecting] = useState(false);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  // The photographs the "is this someone else" dialog is about. An array, not a
  // single photo, because the same dialog serves one click in the viewer and a
  // whole selection in the grid.
  const [moving, setMoving] = useState<Photo[] | null>(null);
  const [hiddenOpen, setHiddenOpen] = useState(false);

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

  // The photographs this page is hiding. A separate request, so the normal grid
  // query can stay the simple "everything that belongs here" it has always been.
  const hiddenQuery = useQuery({
    queryKey: ['person-hidden', personID],
    queryFn: async () => listPhotos('', 'all', '', 'people-hidden', personID),
  });
  const hiddenPhotos = hiddenQuery.data?.items ?? [];

  // Every write below changes what one or more of these queries would return, and
  // the roster too: hiding a photograph changes the count on the card.
  const refreshPerson = () => Promise.all([
    queryClient.invalidateQueries({ queryKey: ['person-photos', personID] }),
    queryClient.invalidateQueries({ queryKey: ['person-links', personID] }),
    queryClient.invalidateQueries({ queryKey: ['person-hidden', personID] }),
    queryClient.invalidateQueries({ queryKey: ['people'] }),
  ]);

  const finishSelection = () => { setSelecting(false); setSelected(new Set()); };
  const startSelection = (id: string) => { setSelecting(true); setSelected(new Set([id])); };
  const select = (id: string) => setSelected(previous => {
    const next = new Set(previous);
    if (next.has(id)) next.delete(id); else next.add(id);
    return next;
  });
  // Sweeping across the grid adds without ever removing, so a drag over a row
  // cannot unselect the frames it already passed.
  const selectAdd = (id: string) => setSelected(previous => (previous.has(id) ? previous : new Set(previous).add(id)));
  const selectMany = (ids: string[], on: boolean) => setSelected(previous => {
    const next = new Set(previous);
    for (const id of ids) { if (on) next.add(id); else next.delete(id); }
    return next;
  });
  // The back gesture leaves selection mode on a phone. Without this the bar stayed
  // on screen after the person had already navigated away from the page.
  useBackDismiss(selecting, finishSelection);
  // Escape has to leave selection mode: the bar replaces the dock, and a person
  // who does not notice the small X otherwise feels stuck on the page.
  useEffect(() => {
    if (!selecting) return;
    const escape = (event: KeyboardEvent) => {
      if (event.key === 'Escape') { setSelecting(false); setSelected(new Set()); }
    };
    window.addEventListener('keydown', escape);
    return () => window.removeEventListener('keydown', escape);
  }, [selecting]);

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
  const rejectPhotos = async (ids: string[]) => {
    try {
      await setPersonPhotosState(personID, ids, 'rejected');
      // The photo is no longer this person's, so leaving the viewer open would
      // show a picture that has just been removed from the set behind it.
      setViewer(null);
      await refreshPerson();
      onToast(t('people.photoRejected'));
    } catch { onToast(t('people.failed')); }
    // The work is over either way: a failed request must not strand the page in
    // selection mode with nothing selected.
    finally { finishSelection(); }
  };

  // "This is them, but do not show it again." The link stays a link, so the
  // matcher keeps the face and never re-proposes it as a stranger; only the
  // page stops listing it.
  const hidePhotos = async (ids: string[]) => {
    try {
      await setPersonPhotosState(personID, ids, 'hidden');
      setViewer(null);
      await refreshPerson();
      onToast(t('people.photosHidden', { count: ids.length }));
    } catch { onToast(t('people.failed')); }
    finally { finishSelection(); }
  };

  // Restoring hands the pair back to the automated pass rather than confirming
  // it: "I was wrong to hide this" is not the same statement as "this is them".
  const restorePhoto = async (photo: Photo) => {
    try {
      await setPersonPhotosState(personID, [photo.id], 'suggested');
      await refreshPerson();
      onToast(t('people.photoRestored'));
    } catch { onToast(t('people.failed')); }
  };

  const movePhotos = async (targets: Photo[], to: string) => {
    try {
      await movePersonPhotos(personID, targets.map(photo => photo.id), to);
      setViewer(null);
      await refreshPerson();
      onToast(t('people.photoMoved'));
    } catch { onToast(t('people.failed')); }
    finally { finishSelection(); }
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
    {/* The selection header that used to sit here scrolled away with the grid,
        which is the opposite of what a selection needs: the count and the way out
        are consulted while looking at photos two screens down. Both moved into
        the floating bar, which never scrolls. */}
    {isLoading ? <Loading /> : photos.length === 0
      ? <Empty icon={<Users className="w-8 h-8" />} title={t('people.emptyTitle')}
        description={hiddenPhotos.length > 0 ? t('people.allHidden') : t('people.noPhotos')} />
      : <PhotoGrid photos={photos} urls={urls} selecting={selecting} selected={selected}
        onSelect={select} onSelectAdd={selectAdd} onSelectMany={selectMany} onStartSelection={startSelection}
        onOpen={index => setViewer(index)}
        onSetCover={useAsCover} coverLabel={t('people.setCover')}
        uncertain={uncertain}
        onNotThisPerson={photo => void rejectPhotos([photo.id])}
        onMoveToPerson={photo => setMoving([photo])}
        onHide={photo => void hidePhotos([photo.id])} />}
    <div ref={moreRef} />
    {hasNextPage && <div className="mt-7 flex justify-center">
      <button className="btn btn-secondary" disabled={isFetchingNextPage} onClick={() => void fetchNextPage()}>
        {isFetchingNextPage ? t('common.loading') : t('photos.loadMore')}
      </button>
    </div>}

    {selecting && <PhotoActionBar summary={t('photos.selected', { count: selected.size })} actions={[
      { key: 'cancel', label: t('photos.cancelSelection'), icon: X, onClick: finishSelection },
      { key: 'cover', label: t('people.setCover'), icon: UserRound, disabled: selected.size !== 1,
        onClick: () => {
          const [id] = [...selected];
          const photo = photos.find(item => item.id === id);
          if (!photo) { finishSelection(); return; }
          void useAsCover(photo).finally(finishSelection);
        } },
      { key: 'other', label: t('people.other'), icon: UserRoundCheck, disabled: !selected.size,
        onClick: () => setMoving(photos.filter(photo => selected.has(photo.id))) },
      { key: 'hide', label: t('people.hide'), icon: EyeOff, disabled: !selected.size,
        onClick: () => void hidePhotos([...selected]) },
    ]} />}

    {/* Hiding is a filter, never a one-way door, so the hidden ones are one tap
        away from being put back. */}
    {hiddenPhotos.length > 0 && <section className="strangers-fold">
      <button type="button" className="strangers-toggle" aria-expanded={hiddenOpen}
        onClick={() => setHiddenOpen(open => !open)}>
        <ChevronDown className={`icon ${hiddenOpen ? 'is-open' : ''}`} />
        <span>{t('people.hiddenOpen', { count: hiddenPhotos.length })}</span>
      </button>
      {hiddenOpen && <>
        <p className="strangers-note">{t('people.hiddenDescription')}</p>
        <div className="hidden-grid">
          {hiddenPhotos.map(photo => <button key={photo.id} type="button" className="hidden-card"
            onClick={() => void restorePhoto(photo)} title={t('people.restore')} aria-label={t('people.restore')}>
            {hiddenQuery.data?.urls[photo.id]
              ? <img src={hiddenQuery.data.urls[photo.id]} alt={photo.name} loading="lazy" />
              : <ImageOff className="icon" />}
            <span>{t('people.restore')}</span>
          </button>)}
        </div>
      </>}
    </section>}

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

    {moving && person && <Dialog title={t('people.moveTitle')} description={t('people.moveDescription')}
      onClose={() => setMoving(null)}>
      {/* "Nobody on the roster" is the other half of "this is someone else", and
          it belongs in the same dialog: a person who has just said the face is
          not this person should not have to go back and pick a second gesture. */}
      <button type="button" className="person-mode" style={{ width: '100%' }}
        onClick={() => { const targets = moving; setMoving(null); void rejectPhotos(targets.map(photo => photo.id)); }}>
        <strong>{t('people.moveStranger')}</strong>
        <small>{t('people.moveStrangerHint')}</small>
      </button>
      <div className="person-candidates" style={{ marginTop: 6 }}>
        {(people ?? []).filter(other => other.id !== person.id).sort((a, b) => b.photo_count - a.photo_count)
          .map(other => <button key={other.id} type="button" className="person-candidate"
            onClick={() => { const targets = moving; setMoving(null); void movePhotos(targets, other.id); }}>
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
      onNotThisPerson={photo => void rejectPhotos([photo.id])}
      // The picker is its own panel, so the viewer steps aside first: two stacked
      // modals fight over the scroll lock and the back gesture.
      onMoveToPerson={photo => { setViewer(null); setMoving([photo]); }} />}
  </div>;
}
