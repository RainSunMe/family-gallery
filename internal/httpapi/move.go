package httpapi

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
)

// movePhotos relocates a selection from wherever it is into one target album.
//
// It exists for the one mistake the upload flow cannot prevent: photos landing
// in the wrong album. A move rewrites `photos.album_id` and nothing about the
// photo itself — object keys embed the photo id, not the album, so not a single
// byte moves in the bucket and the originals stay byte-identical.
//
// Three things have to be repaired along with the row, because each of them
// would otherwise state something false:
//
//   - `dedup_key` is unique per album. If the target already holds the same
//     bytes, the moved row's key is cleared (exactly what "add it anyway" does)
//     so the move succeeds instead of colliding with the unique index.
//   - the source album may have used this photo as its cover. It falls back.
//   - burst groups are album-scoped derived data. A moved frame leaves its
//     group, and a group that lost its pick re-picks from what is left.
//
// Photos already in the target are skipped rather than "moved" onto themselves,
// which makes a selection taken from the all-photos page harmless.
func (a *API) movePhotos(w http.ResponseWriter, r *http.Request) {
	var input struct {
		IDs     []string `json:"ids"`
		AlbumID string   `json:"album_id"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	targetID := strings.TrimSpace(input.AlbumID)
	if targetID == "" {
		writeError(w, http.StatusBadRequest, "ALBUM_REQUIRED", T(r)("album_required"))
		return
	}
	// cleanIDs trims, drops empties and removes duplicates so one id cannot be
	// counted twice.
	ids := cleanIDs(input.IDs)
	// Same bound as the trash: a larger selection is a mistake, not an intent.
	if len(ids) == 0 || len(ids) > maxTrashBatch {
		writeError(w, http.StatusBadRequest, "INVALID_SELECTION", T(r)("invalid_selection"))
		return
	}
	var live int
	if err := a.db.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM albums WHERE id=? AND deleted_at IS NULL`, targetID).Scan(&live); err != nil {
		a.internal(w, err)
		return
	}
	if live == 0 {
		// Moving into a deleted album would hide the photos, so it is refused
		// rather than silently succeeding.
		writeError(w, http.StatusNotFound, "ALBUM_NOT_FOUND", T(r)("target_album_missing"))
		return
	}
	moved, skipped, err := a.relocatePhotos(r.Context(), ids, targetID)
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"moved": moved, "skipped": skipped})
}

// relocatePhotos does the work in one transaction: either the whole selection
// changes album or none of it does. A half-moved selection would be worse than
// the original mistake, because the person would have to hunt for the rest.
//
// It returns how many rows changed album and how many were already in the
// target.
func (a *API) relocatePhotos(ctx context.Context, ids []string, targetID string) (int, int, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback()

	type candidate struct {
		id, albumID string
		dedup       sql.NullString
	}
	// Read inside the transaction: the album and dedup key a row is validated
	// against must still be the ones the update writes.
	rows, err := tx.QueryContext(ctx,
		`SELECT id,album_id,dedup_key FROM photos
		 WHERE id IN (`+placeholders(len(ids))+`) AND deleted_at IS NULL`, toArgs(ids)...)
	if err != nil {
		return 0, 0, err
	}
	found := make([]candidate, 0, len(ids))
	for rows.Next() {
		var item candidate
		if err := rows.Scan(&item.id, &item.albumID, &item.dedup); err != nil {
			rows.Close()
			return 0, 0, err
		}
		found = append(found, item)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}

	timestamp := now()
	movedIDs := make([]string, 0, len(found))
	// Every album that loses or gains a photo needs its updated_at touched: the
	// album list sorts by it, and a move is a change to both ends.
	affected := map[string]bool{targetID: true}
	skipped := 0
	for _, item := range found {
		if item.albumID == targetID {
			skipped++
			continue
		}
		key := item.dedup
		if key.Valid {
			var clash int
			if err := tx.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM photos WHERE album_id=? AND dedup_key=? AND deleted_at IS NULL AND id<>?`,
				targetID, key.String, item.id).Scan(&clash); err != nil {
				return 0, 0, err
			}
			if clash > 0 {
				// Clearing the key is the same state an explicit duplicate
				// upload produces; both photos stay visible, which is the
				// honest outcome of asking for this move.
				key = sql.NullString{}
			}
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE photos SET album_id=?,dedup_key=? WHERE id=? AND deleted_at IS NULL`,
			targetID, key, item.id); err != nil {
			return 0, 0, err
		}
		movedIDs = append(movedIDs, item.id)
		affected[item.albumID] = true
	}
	if len(movedIDs) > 0 {
		if err := a.detachFromBursts(ctx, tx, movedIDs); err != nil {
			return 0, 0, err
		}
		// A photo that just left an album cannot stay its cover.
		if _, err := tx.ExecContext(ctx,
			`UPDATE albums SET cover_key='',cover_photo_id='',updated_at=?
			 WHERE cover_photo_id IN (`+placeholders(len(movedIDs))+`)`,
			append([]any{timestamp}, toArgs(movedIDs)...)...); err != nil {
			return 0, 0, err
		}
		albumIDs := make([]string, 0, len(affected))
		for albumID := range affected {
			albumIDs = append(albumIDs, albumID)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE albums SET updated_at=? WHERE id IN (`+placeholders(len(albumIDs))+`)`,
			append([]any{timestamp}, toArgs(albumIDs)...)...); err != nil {
			return 0, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	return len(movedIDs), skipped, nil
}

// detachFromBursts removes the moved frames from their burst groups and repairs
// whatever those groups were saying about them.
//
// Only the membership goes. Faces, tags and quality scores describe the
// photograph, not the album it sits in, so they travel with it untouched.
func (a *API) detachFromBursts(ctx context.Context, tx *sql.Tx, ids []string) error {
	timestamp := now()
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM photo_burst WHERE photo_id IN (`+placeholders(len(ids))+`)`, toArgs(ids)...); err != nil {
		return err
	}
	// A group whose pick just left has to choose again: keeping a best_photo_id
	// that is no longer in the album would hide every remaining member from the
	// "best frame" view. manual=0 because the human's pick is no longer there,
	// so keeping the flag would claim a decision nobody made.
	if _, err := tx.ExecContext(ctx,
		`UPDATE burst_groups SET manual=0,updated_at=?,
		   best_photo_id=COALESCE((SELECT pb.photo_id FROM photo_burst pb
		     JOIN photos p ON p.id=pb.photo_id
		     WHERE pb.group_id=burst_groups.id AND p.deleted_at IS NULL
		     ORDER BY pb.rank,pb.photo_id LIMIT 1),'')
		 WHERE best_photo_id IN (`+placeholders(len(ids))+`)`,
		append([]any{timestamp}, toArgs(ids)...)...); err != nil {
		return err
	}
	// A group with no members left is not a group. analysisStatus counts them,
	// and an empty one would make the burst views appear with nothing in them.
	_, err := tx.ExecContext(ctx,
		`DELETE FROM burst_groups WHERE NOT EXISTS (SELECT 1 FROM photo_burst pb WHERE pb.group_id=burst_groups.id)`)
	return err
}
