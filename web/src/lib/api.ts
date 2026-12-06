import { currentLocale, translate } from './i18n';
import { getDisplayName } from './identity';

export type Role = 'family' | 'admin';
export type Album = {
  id: string; name: string; description: string; cover_url: string; cover_photo_id: string;
  photo_count: number; shared: boolean; created_at: string; updated_at: string;
  taken_from: string; taken_to: string;
};
export type Photo = {
  id: string; album_id: string; name: string; mime: string; size: number;
  width: number; height: number; taken_at: string; contributor?: string; status?: string;
  // Set only when the optional analysis module has grouped this photo into a
  // burst. Zero/undefined means "no group", and the grid renders as before.
  burst_size?: number; burst_rank?: number; burst_best?: boolean;
};
export type Person = {
  id: string; label: string; cover_url: string; cover_thumb_url?: string; cover_photo_id: string;
  /** Face box in the cover photo, "x,y,w,h" as fractions. Absent = show the whole thumbnail. */
  cover_bbox?: string;
  photo_count: number;
  /**
   * The worker believes this cluster is a bystander rather than a family member.
   * The roster hides those; they are listed separately so one can be rescued.
   */
  suspect?: boolean;
  updated_at: string;
};
export type AnalysisStatus = {
  configured: boolean; photos: number; analyzed: number; burst_groups: number;
  burst_photos: number; people: number; unnamed: number; suggestions: number;
  rejected: number; lease_owner: string; lease_expires_at: string;
  last_analyzed_at: string; analyzer_version: string; faces_disabled: boolean;
};
export type BurstMember = {
  id: string; name: string; taken_at: string; url: string;
  width: number; height: number; mime: string; is_best: boolean;
};
export type BurstGroup = { group_id: string; best_photo_id: string; members: BurstMember[] };
export type TagCount = { tag: string; count: number };
export type PhotoPage = { items: Photo[]; urls: Record<string, string>; next_cursor: string };
export type Share = { id: string; album_id: string; album_name: string; album_cover_url: string; photo_count: number; expires_at: string; created_at: string; view_count: number; url: string };
// An invite link grants a family session. `valid` is computed by the server so
// the UI never has to re-implement the expiry rule.
export type Invite = { id: string; url: string; expires_at: string; revoked_at: string; use_count: number; created_at: string; valid: boolean };
export type DownloadPackage = { id: string; part: number; size: string; file_count: number };
export type DownloadJob = { id: string; status: 'queued' | 'running' | 'succeeded' | 'failed' | 'cancelled'; progress: number; error: string; packages: DownloadPackage[]; expires_at: string };
export type UploadGrant = { id: string; key: string; url: string; thumb_url: string; preview_url: string; multipart_upload_id: string; part_size: number };
// A session the server still holds for this browser: it was started and never
// completed. Used to rebuild the upload queue after a refresh.
export type PendingUpload = {
  id: string; album_id: string; key: string; name: string; size: number; mime: string;
  content_hash: string; client_mtime: number; taken_at: string; multipart: boolean; created_at: string;
};
// A part the bucket already holds. The server is the authority here: the browser
// cannot be trusted to remember what it sent across a refresh.
export type UploadPart = { part_number: number; etag: string; size: number };
export type ExistingPhoto = { id: string; name: string; contributor: string; taken_at: string; thumb_url: string };
export type DuplicateCheck = { duplicates: Record<string, ExistingPhoto>; new: string[]; legacy_photos: number };
export type TrashItem = {
  id: string; album_id: string; album_name: string; album_deleted: boolean; name: string;
  size: number; width: number; height: number; contributor: string;
  deleted_by: string; deleted_at: string; thumb_url: string;
};
export type TrashPage = {
  items: TrashItem[]; next_cursor: string; total_count: number; total_bytes: number;
  retention_days: number; expires_at: string;
};

export class ApiError extends Error {
  // `details` carries the parsed error body so a caller can react to fields
  // beyond code/message, such as the photo a duplicate upload collided with.
  constructor(public status: number, public code: string, message: string, public details?: unknown) { super(message); }
}
export async function api<T>(path: string, options: RequestInit = {}): Promise<T> {
  const separator = path.includes('?') ? '&' : '?';
  const url = `/api/v1${path}${separator}lang=${currentLocale()}`;
  const response = await fetch(url, {
    ...options,
    credentials: 'same-origin',
    headers: { ...(options.body ? { 'Content-Type': 'application/json' } : {}), ...options.headers },
  });
  if (!response.ok) {
    let message = translate(currentLocale(), 'api.requestFailed'); let code = 'REQUEST_FAILED'; let details: unknown;
    try { const data = await response.json(); message = data.error?.message || message; code = data.error?.code || code; details = data; } catch { /* non-json error */ }
    throw new ApiError(response.status, code, message, details);
  }
  if (response.status === 204) return undefined as T;
  return response.json();
}

export const listAlbums = () => api<{ items: Album[] }>('/albums');
export const getAlbum = (id: string) => api<Album>(`/albums/${id}`);
// Photos are cursor-paginated: the server returns one page plus the cursor of
// the next one. Cursors are keyset-based (`taken_at|id`), so a page stays stable
// even while an upload is still adding photos to the album.
export const listPhotos = (albumId = '', type = 'all', cursor = '', facet = '', value = '') => {
  const query = new URLSearchParams();
  if (type !== 'all') query.set('type', type);
  if (facet) query.set('facet', facet);
  if (value) query.set('value', value);
  if (cursor) query.set('cursor', cursor);
  const suffix = query.toString();
  return api<PhotoPage>(`${albumId ? `/albums/${albumId}/photos` : '/photos'}${suffix ? `?${suffix}` : ''}`);
};
// People are only populated when the optional analysis worker has run; an empty
// list is a normal state, not an error.
export const listPeople = (include?: 'suspect') => api<{ items: Person[] }>(include ? `/people?include=${include}` : '/people');
// Rescues a cluster the worker flagged as a bystander. Only the flag changes, so
// the same face is still matched to this person next time it appears.
export const keepPerson = (id: string) => api<{ updated: boolean }>(`/people/${id}/keep`, { method: 'POST', body: '{}' });
// The inverse: moves a cluster to the passers-by list. This is what "delete"
// means on the person page, because a real deletion would drop the centroid and
// the next sighting of the same face would become a brand new stranger.
export const markPerson = (id: string) => api<{ updated: boolean }>(`/people/${id}/mark`, { method: 'POST', body: '{}' });
export const renamePerson = (id: string, label: string) => api<{ updated: boolean }>(`/people/${id}`, { method: 'PATCH', body: JSON.stringify({ label }) });
// Overrides the automatic portrait. The server rejects a photo this person does
// not appear in, so a wrong id cannot make the roster show a stranger's face.
export const setPersonCover = (id: string, photoID: string) => api<{ updated: boolean }>(`/people/${id}`, { method: 'PATCH', body: JSON.stringify({ label: undefined, cover_photo_id: photoID }) });
// Per-photograph correction of a cluster: the automated pass cannot tell one
// person plus friends who resemble them from a real cluster, but a person can.
//
// `hidden` is not a rejection: the face still belongs to this person and still
// counts towards their average, the page just stops showing the photograph.
export type PersonLinkState = 'rejected' | 'confirmed' | 'hidden' | 'suggested';
export type PersonLink = { photo_id: string; state: string; score: number; confident: boolean };
export const listPersonLinks = (id: string) => api<{ items: PersonLink[] }>(`/people/${id}/links`);
export const setPersonLinkState = (id: string, photoID: string, state: PersonLinkState) =>
  api<{ updated: boolean }>(`/people/${id}/photos/${photoID}`, { method: 'PUT', body: JSON.stringify({ state }) });
// One verdict for a whole selection. The server does it in a single transaction
// so a dropped connection cannot leave half of a selection hidden and half not.
export const setPersonPhotosState = (id: string, photoIDs: string[], state: PersonLinkState) =>
  api<{ updated: boolean; count: number }>(`/people/${id}/photos`, { method: 'PUT', body: JSON.stringify({ photo_ids: photoIDs, state }) });
export const movePersonPhotos = (id: string, photoIDs: string[], to: string) =>
  api<{ updated: boolean; count: number }>(`/people/${id}/photos/move`, { method: 'POST', body: JSON.stringify({ photo_ids: photoIDs, person_id: to }) });
export const mergePerson = (id: string, into: string) => api<{ kept: string; merged: string; photos: number; merge_id: string }>(`/people/${id}/merge`, { method: 'POST', body: JSON.stringify({ into }) });
export const undoMerge = (mergeId: string) => api<{ restored: number }>(`/people/merges/${mergeId}/undo`, { method: 'POST', body: '{}' });
export const deletePerson = (id: string) => api<void>(`/people/${id}`, { method: 'DELETE' });
export const analysisStatus = () => api<AnalysisStatus>('/analysis/status');
// Discards derived results (people, groups, scores, tags) and keeps the photos.
// Needed after a model change, or when a clustering bug has to be undone.
export const resetAnalysis = () => api<{ cleared: Record<string, number> }>('/analysis/results', { method: 'DELETE' });
export const listTags = () => api<{ items: TagCount[] }>('/tags');
export const burstGroup = (photoID: string) => api<BurstGroup>(`/photos/${photoID}/burst`);
export const setBurstBest = (photoID: string) => api<{ group_id: string; best_photo_id: string }>(`/photos/${photoID}/burst-best`, { method: 'PUT', body: '{}' });
export const addUserTag = (photoID: string, tag: string) => api<{ tag: string }>(`/photos/${photoID}/tags`, { method: 'PUT', body: JSON.stringify({ tag }) });
export const removeUserTag = (photoID: string, tag: string) => api<{ deleted: boolean }>(`/photos/${photoID}/tags/${encodeURIComponent(tag)}`, { method: 'DELETE' });
export const listShares = () => api<{ items: Share[] }>('/shares');
export const createAlbum = (input: { name: string; description: string }) => api<Album>('/albums', { method: 'POST', body: JSON.stringify(input) });
export const updateAlbum = (id: string, input: { name: string; description: string }) => api<{ updated: boolean }>(`/albums/${id}`, { method: 'PATCH', body: JSON.stringify(input) });
export const setAlbumCover = (albumID: string, photoID: string) => api<Album>(`/albums/${albumID}/cover`, { method: 'PUT', body: JSON.stringify({ photo_id: photoID }) });
export const createShare = (input: { album_id: string; expiry_days: number }) => api<{ id: string; url: string }>('/shares', { method: 'POST', body: JSON.stringify(input) });
export const revokeShare = (id: string) => api<void>(`/shares/${id}`, { method: 'DELETE' });
export const listInvites = () => api<{ items: Invite[] }>('/invites');
export const createInvite = (expiryDays = 0) => api<{ id: string; url: string; expires_at: string }>('/invites', { method: 'POST', body: JSON.stringify({ expiry_days: expiryDays }) });
export const revokeInvite = (id: string) => api<void>(`/invites/${id}`, { method: 'DELETE' });
export const inviteInfo = (token: string) => api<{ valid: boolean; expires_at: string }>(`/invites/${token}`);
export const acceptInvite = (token: string) => api<{ role: 'family' }>(`/invites/${token}/accept`, { method: 'POST', body: '{}' });
export const createDownload = (input: { album_id: string; photo_ids: string[]; mode: 'single' | 'batch' }, guestToken = '') => api<{ id: string }>(`${guestToken ? `/guest/shares/${guestToken}` : ''}/downloads`, { method: 'POST', body: JSON.stringify(input) });
export const getDownload = (id: string, guestToken = '') => api<DownloadJob>(`${guestToken ? `/guest/shares/${guestToken}` : ''}/downloads/${id}`);
export const signDownload = (id: string, packageID: string, guestToken = '') => api<{ url: string }>(`${guestToken ? `/guest/shares/${guestToken}` : ''}/downloads/${id}/sign`, { method: 'POST', body: JSON.stringify({ package_id: packageID }) });
export const guestAlbum = (token: string) => api<Album>(`/guest/shares/${token}/album`);
export const guestPhotos = (token: string, albumID: string, cursor = '') => api<PhotoPage>(`/guest/shares/${token}/photos?album_id=${encodeURIComponent(albumID)}${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`);
export const listTrash = (cursor = '') => api<TrashPage>(`/trash${cursor ? `?cursor=${encodeURIComponent(cursor)}` : ''}`);
// Moving a selection to another album. The server rewrites album_id only: object
// keys carry the photo id, so the bytes never move, and the originals stay
// byte-identical. Photos already in the target are reported as skipped.
export const movePhotos = (ids: string[], albumID: string) =>
  api<{ moved: number; skipped: number }>('/photos/move', { method: 'POST', body: JSON.stringify({ ids, album_id: albumID }) });
export const trashPhotos = (ids: string[]) => api<{ trashed: number; batch: string }>('/photos/trash', { method: 'POST', body: JSON.stringify({ ids, by: getDisplayName() }) });
export const restorePhotos = (ids: string[]) => api<{ restored: number; albums_restored: number }>('/trash/restore', { method: 'POST', body: JSON.stringify({ ids }) });
export const emptyTrash = () => api<{ purged: number; failed: number }>('/trash', { method: 'DELETE' });
export const deleteAlbum = (id: string) => api<{ deleted: boolean; photos: number }>(`/albums/${id}`, { method: 'DELETE', body: JSON.stringify({ by: getDisplayName() }) });
export const signPhoto = (id: string, variant = 'original', guestToken = '', download = false) =>
  api<{ url: string }>(`${guestToken ? `/guest/shares/${guestToken}` : ''}/media/sign-read`, { method: 'POST', body: JSON.stringify({ photo_id: id, variant, download }) });

// Upload queue. `pendingUploads` is what makes the queue survive a refresh: the
// browser asks the server which sessions are still open instead of trusting its
// own memory.
export const pendingUploads = () => api<{ items: PendingUpload[] }>('/uploads/pending');
export const uploadParts = (id: string) => api<{ parts: UploadPart[]; part_size: number }>(`/uploads/${id}/parts/list`, { method: 'POST', body: '{}' });
export const resignUpload = (id: string) => api<UploadGrant>(`/uploads/${id}/resign`, { method: 'POST', body: '{}' });

export async function copyText(text: string) {
  try { await navigator.clipboard.writeText(text); }
  catch { const field = document.createElement('textarea'); field.value = text; document.body.appendChild(field); field.select(); document.execCommand('copy'); field.remove(); }
}
export const formatDate = (value: string) => value ? new Intl.DateTimeFormat(currentLocale() === 'zh' ? 'zh-CN' : 'en-US', { year: 'numeric', month: 'long', day: 'numeric' }).format(new Date(value)) : '';
export const formatSize = (bytes: number) => bytes >= 1 << 20 ? `${(bytes / 1024 / 1024).toFixed(1)} MB` : `${Math.max(1, Math.round(bytes / 1024))} KB`;
