import { useEffect, useState } from 'react';
import { createRootRoute, createRoute, createRouter, redirect, RouterProvider, useNavigate } from '@tanstack/react-router';
import { QueryClientProvider } from '@tanstack/react-query';
import { LoaderCircle, Search } from 'lucide-react';
import { FamilyApp, queryClient, useFamilyActions } from './FamilyApp';
import { AlbumsPage, PhotosPage } from './components/LibraryPages';
import { SharesPage } from './components/SharingPages';
import { TrashPage } from './components/TrashPage';
import { UploadQueuePage } from './components/UploadQueue';
import { PeoplePage, PersonPage } from './components/PeoplePages';
import { SettingsPage } from './components/SettingsPage';
import { InvitePage } from './components/InvitePage';
import { HeaderTitleProvider } from './components/HeaderTitleContext';
import { Empty } from './components/ui';
import { guestAlbum, guestPhotos, listAlbums } from './lib/api';
import type { Album } from './lib/api';
import { SiteProvider } from './lib/site';
import { I18nProvider, useT } from './lib/i18n';
import './index.css';
import './viewer.css';

const familyRoute = createRoute({ getParentRoute: () => rootRoute, id: 'family', component: FamilyApp });

function AlbumsRoute() {
  const actions = useFamilyActions();
  const navigate = useNavigate();
  // The banner is the one place that advertises invites, so it goes where they
  // are managed: the settings page, and only for an admin who can create them.
  return <AlbumsPage onNewAlbum={actions.onNewAlbum} onInvites={actions.role === 'admin' ? () => navigate({ to: '/settings' }) : undefined} />;
}
function PhotosRoute() { const actions = useFamilyActions(); return <PhotosPage onUpload={actions.onUpload} canTrash onTrash={actions.onTrash} onToast={actions.onToast} />; }
function AlbumRoute() {
  const { albumID } = albumDetailRoute.useParams();
  const actions = useFamilyActions();
  // Covers are a shared-space decision, not an administrative one: the server
  // does not gate the endpoint, and every member can already upload into the
  // album, so hiding the menu item only made the two disagree.
  return <PhotosPage albumID={albumID} onUpload={actions.onUpload} onShare={() => listAlbums().then(result => { const album = result.items.find(item => item.id === albumID); if (album) actions.onShare(album); })} canSetCover canEditAlbum={actions.role === 'admin'} canTrash onTrash={actions.onTrash} onDeleteAlbum={actions.role === 'admin' ? () => actions.onDeleteAlbum(albumID) : undefined} onToast={actions.onToast} />;
}
function SharesRoute() { const actions = useFamilyActions(); return <SharesPage onToast={actions.onToast} />; }
function TrashRoute() { const actions = useFamilyActions(); return <TrashPage canPurge={actions.role === 'admin'} onToast={actions.onToast} />; }
function UploadsRoute() {
  const actions = useFamilyActions();
  return <UploadQueuePage onAdd={actions.onUpload} onReattach={actions.onReattach} onToast={actions.onToast} />;
}
// The people views only render what the optional analysis worker has projected.
// An empty list is the normal state on an instance that never ran a worker.
function PeopleRoute() { const actions = useFamilyActions(); return <PeoplePage onToast={actions.onToast} />; }
function PersonRoute() {
  const { personID } = personDetailRoute.useParams();
  const actions = useFamilyActions();
  return <PersonPage personID={personID} canDelete={actions.role === 'admin'} onToast={actions.onToast} />;
}
function SettingsRoute() {
  const actions = useFamilyActions();
  return <SettingsPage role={actions.role} dark={actions.dark} onTheme={actions.onTheme} onLogout={actions.onLogout} />;
}
function GuestShareRoute() {
  const t = useT();
  const { token } = guestShareRoute.useParams();
  const [album, setAlbum] = useState<Album | null>(null);
  const [error, setError] = useState('');
  useEffect(() => { guestAlbum(token).then(setAlbum).catch(reason => setError(reason.message)); }, [token]);
  if (error) return <main className="min-h-dvh grid place-items-center p-6"><Empty icon={<Search className="w-8 h-8" />} title={t('guest.shareUnavailable')} description={t('guest.shareUnavailableHint')} /></main>;
  if (!album) return <main className="min-h-dvh grid place-items-center"><LoaderCircle className="w-7 h-7 animate-spin text-accent" /></main>;
  // PhotosPage drives the shared top bar (back/download/share), so it needs the
  // header provider the family shell would otherwise install. The guest route
  // sits outside the family layout, hence the provider here.
  return <HeaderTitleProvider><PhotosPage albumID={album.id} guestToken={token} guestAlbum={() => Promise.resolve(album)} guestPhotos={cursor => guestPhotos(token, album.id, cursor)} /></HeaderTitleProvider>;
}
const rootRoute = createRootRoute();
const albumsRoute = createRoute({ getParentRoute: () => familyRoute, path: '/', component: AlbumsRoute });
const albumsIndexRoute = createRoute({ getParentRoute: () => familyRoute, path: '/albums', component: AlbumsRoute });
const photosRoute = createRoute({ getParentRoute: () => familyRoute, path: '/photos', component: PhotosRoute });
const albumDetailRoute = createRoute({ getParentRoute: () => familyRoute, path: '/albums/$albumID', component: AlbumRoute });
const sharesRoute = createRoute({ getParentRoute: () => familyRoute, path: '/shares', component: SharesRoute });
const trashRoute = createRoute({ getParentRoute: () => familyRoute, path: '/trash', component: TrashRoute });
const uploadsRoute = createRoute({ getParentRoute: () => familyRoute, path: '/uploads', component: UploadsRoute });
const peopleRoute = createRoute({ getParentRoute: () => familyRoute, path: '/people', component: PeopleRoute });
const personDetailRoute = createRoute({ getParentRoute: () => familyRoute, path: '/people/$personID', component: PersonRoute });
const settingsRoute = createRoute({ getParentRoute: () => familyRoute, path: '/settings', component: SettingsRoute });
// Invite links put their token in the fragment; the route itself stays fixed at
// /invite so a copied URL never carries the token.
const inviteRoute = createRoute({ getParentRoute: () => rootRoute, path: '/invite', component: InvitePage });
const guestShareRoute = createRoute({ getParentRoute: () => rootRoute, path: '/guest/share/$token', component: GuestShareRoute });
// Old collection links keep working: upgrades turn every collection into a
// read-only share with the same id, so the redirect always has a target.
const legacyCollectRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: '/guest/collect/$token',
  beforeLoad: ({ params }) => { throw redirect({ to: '/guest/share/$token', params: { token: params.token }, replace: true }); },
});
const routeTree = rootRoute.addChildren([
  familyRoute.addChildren([albumsRoute, albumsIndexRoute, photosRoute, albumDetailRoute, sharesRoute, trashRoute, uploadsRoute, peopleRoute, personDetailRoute, settingsRoute]),
  inviteRoute, guestShareRoute, legacyCollectRoute,
]);
const router = createRouter({ routeTree });
declare module '@tanstack/react-router' { interface Register { router: typeof router } }

export function Root() { return <I18nProvider><SiteProvider><QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider></SiteProvider></I18nProvider>; }
