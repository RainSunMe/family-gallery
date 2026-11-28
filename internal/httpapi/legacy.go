package httpapi

// Legacy support for the collection feature that used to sit between a guest
// upload and the album.
//
// Collections are gone: a share link is read-only and uploading requires family
// membership. What remains here is a one-shot startup reconciliation so an
// upgrade neither breaks links already in the wild nor strands photos that were
// uploaded but never imported.
//
// Everything below is additive and idempotent: it only ever creates share rows
// that do not exist yet and only imports items still marked pending.

import (
	"context"
	"strings"
)

// submissionItem is a collected photo sitting under the collection's own key
// prefix, ready to be moved into the album it belongs to.
type submissionItem struct {
	id, name, key, preview, thumb, mime, contributor, hash, takenAt string
	size                                                            int64
	width, height                                                   int
}

// importSubmissionItem copies one collected photo into the album and records the
// result. It returns "imported", "duplicate" or "failed"; "failed" leaves the
// item pending so a later run can retry it.
func (a *API) importSubmissionItem(ctx context.Context, albumID string, item submissionItem) (string, error) {
	// Guests could not be told about existing photos, so the duplicate check
	// happened server-side. It still runs here for the same reason: the person
	// who uploaded never saw the library.
	if a.cfg.DedupEnabled && item.hash != "" {
		found, err := findDuplicate(ctx, a.db, albumID, item.hash)
		if err != nil {
			return "failed", err
		}
		if found != nil {
			_, err := a.db.ExecContext(ctx, `UPDATE submission_items SET status='duplicate',imported_at=? WHERE id=? AND status='pending'`, now(), item.id)
			return "duplicate", err
		}
	}
	photoID := newID()
	dest := "photos/originals/" + photoID + "/original"
	destPreview := "photos/previews/" + photoID + ".webp"
	destThumb := "photos/thumbs/" + photoID + ".webp"
	if err := a.store.Copy(ctx, item.key, dest); err != nil {
		return "failed", err
	}
	if err := a.store.Copy(ctx, item.preview, destPreview); err != nil {
		return "failed", err
	}
	if err := a.store.Copy(ctx, item.thumb, destThumb); err != nil {
		return "failed", err
	}
	timestamp := now()
	// Keep the capture time the guest's file carried, if any.
	takenAt := item.takenAt
	if takenAt == "" {
		takenAt = timestamp
	}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "failed", err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO photos(id,album_id,name,original_key,preview_key,thumb_key,mime,size,width,height,contributor,content_hash,dedup_key,taken_at,created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, photoID, albumID, item.name, dest, destPreview, destThumb, item.mime, item.size, item.width, item.height, item.contributor, item.hash, dedupKeyFor(item.hash, false), takenAt, timestamp)
	if err != nil {
		if isUniqueViolation(err) {
			// A concurrent upload of the same bytes won the race; the album
			// already holds this photo, so record it as a duplicate.
			tx.Rollback()
			_, _ = a.db.ExecContext(ctx, `UPDATE submission_items SET status='duplicate',imported_at=? WHERE id=? AND status='pending'`, now(), item.id)
			return "duplicate", nil
		}
		return "failed", err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE submission_items SET status='imported',photo_id=?,imported_at=? WHERE id=? AND status='pending'`, photoID, timestamp, item.id); err != nil {
		return "failed", err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE albums SET cover_key=CASE WHEN cover_key='' THEN ? ELSE cover_key END,updated_at=? WHERE id=?`, destThumb, timestamp, albumID); err != nil {
		return "failed", err
	}
	if err := tx.Commit(); err != nil {
		return "failed", err
	}
	return "imported", nil
}

// MigrateLegacy turns every collection into a read-only share (reusing the id,
// so a link already sent out keeps working), imports anything still pending,
// and abandons collection-scoped upload sessions that can no longer be finished.
//
// It is safe to run on every boot; each step is a no-op once it has been applied.
func (a *API) MigrateLegacy(ctx context.Context) {
	if _, err := a.db.ExecContext(ctx, `INSERT INTO shares(id,album_id,token_hash,created_by,expires_at,created_at)
		SELECT c.id,c.album_id,c.id,c.created_by,c.expires_at,c.created_at FROM collections c
		WHERE c.id NOT IN (SELECT id FROM shares)`); err != nil {
		a.log.Warn("migrate collections to shares failed", "error", err)
	}

	// Upload sessions scoped to a collection can no longer be completed: the
	// guest upload endpoints are gone. Free their objects now instead of leaving
	// them for the stale-upload sweep, which only looks at unfinished sessions.
	rows, err := a.db.QueryContext(ctx, `SELECT id,original_key,cos_upload_id FROM upload_sessions WHERE scope_type='collection' AND status='pending'`)
	if err == nil {
		type legacyUpload struct{ id, key, multipartID string }
		items := make([]legacyUpload, 0, 8)
		for rows.Next() {
			var item legacyUpload
			if err := rows.Scan(&item.id, &item.key, &item.multipartID); err == nil {
				items = append(items, item)
			}
		}
		rows.Close()
		for _, item := range items {
			if item.multipartID != "" {
				_ = a.store.AbortMultipart(ctx, item.key, item.multipartID)
			}
			for _, key := range []string{item.key, strings.Replace(item.key, "/originals/", "/thumbs/", 1) + ".webp", strings.Replace(item.key, "/originals/", "/previews/", 1) + ".webp"} {
				if err := a.store.Delete(ctx, key); err != nil {
					a.log.Warn("delete legacy collection object failed", "key", key, "error", err)
				}
			}
			_, _ = a.db.ExecContext(ctx, `UPDATE upload_sessions SET status='aborted' WHERE id=? AND status='pending'`, item.id)
		}
	}

	// Photos that arrived through a collection but were never imported join the
	// album now, so an upgrade does not silently lose someone's upload.
	importRows, err := a.db.QueryContext(ctx, `SELECT s.id,c.album_id,s.name,s.original_key,s.preview_key,s.thumb_key,s.mime,s.size,s.width,s.height,s.contributor,s.content_hash,s.taken_at
		FROM submission_items s JOIN collections c ON c.id=s.collection_id
		WHERE s.status='pending'`)
	if err != nil {
		a.log.Warn("load pending submissions failed", "error", err)
		return
	}
	type pendingItem struct {
		albumID string
		item    submissionItem
	}
	pending := make([]pendingItem, 0, 16)
	for importRows.Next() {
		var row pendingItem
		if err := importRows.Scan(&row.item.id, &row.albumID, &row.item.name, &row.item.key, &row.item.preview, &row.item.thumb, &row.item.mime, &row.item.size, &row.item.width, &row.item.height, &row.item.contributor, &row.item.hash, &row.item.takenAt); err != nil {
			a.log.Warn("scan pending submission failed", "error", err)
			break
		}
		pending = append(pending, row)
	}
	importRows.Close()
	imported, skipped, failed := 0, 0, 0
	for _, row := range pending {
		status, err := a.importSubmissionItem(ctx, row.albumID, row.item)
		switch status {
		case "imported":
			imported++
		case "duplicate":
			skipped++
		default:
			failed++
			a.log.Warn("import legacy submission failed", "item", row.item.id, "error", err)
		}
	}
	if imported+skipped+failed > 0 {
		a.log.Info("legacy collections reconciled", "imported", imported, "duplicates", skipped, "failed", failed)
	}
}
