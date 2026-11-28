package httpapi

import (
	"database/sql"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
)

// A share link is read-only by design: it opens one album for browsing and
// downloading and nothing else. Uploading is a member capability, so anyone who
// wants to add photos joins through an invite instead.
func (a *API) createShare(w http.ResponseWriter, r *http.Request) {
	var input struct {
		AlbumID    string `json:"album_id"`
		ExpiryDays int    `json:"expiry_days"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	var exists int
	if err := a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM albums WHERE id=? AND deleted_at IS NULL`, input.AlbumID).Scan(&exists); err != nil || exists == 0 {
		writeError(w, http.StatusNotFound, "ALBUM_NOT_FOUND", T(r)("album_not_found"))
		return
	}
	if input.ExpiryDays < 0 || input.ExpiryDays > 365 {
		writeError(w, http.StatusBadRequest, "INVALID_EXPIRY", T(r)("invalid_expiry"))
		return
	}
	id := randomToken()
	var expiry any
	if input.ExpiryDays > 0 {
		expiry = time.Now().Add(time.Duration(input.ExpiryDays) * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	_, err := a.db.ExecContext(r.Context(), `INSERT INTO shares(id,album_id,token_hash,created_by,expires_at,created_at) VALUES(?,?,?,?,?,?)`, id, input.AlbumID, id, principal(r).Hash, expiry, now())
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"id": id, "url": a.cfg.PublicURL + "/guest/share/" + id})
}

func (a *API) listShares(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), `SELECT s.id,s.album_id,a.name,
	 COALESCE(NULLIF(a.cover_key,''),(SELECT p.thumb_key FROM photos p WHERE p.album_id=a.id AND p.deleted_at IS NULL ORDER BY p.taken_at DESC,p.id DESC LIMIT 1)),
	 (SELECT COUNT(*) FROM photos p WHERE p.album_id=a.id AND p.deleted_at IS NULL),s.expires_at,s.created_at,s.view_count
	 FROM shares s JOIN albums a ON a.id=s.album_id WHERE s.revoked_at IS NULL ORDER BY s.created_at DESC`)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	items := make([]map[string]any, 0)
	for rows.Next() {
		var id, albumID, name, created string
		var cover, expires sql.NullString
		var views, photoCount int
		if err := rows.Scan(&id, &albumID, &name, &cover, &photoCount, &expires, &created, &views); err != nil {
			a.internal(w, err)
			return
		}
		coverURL := ""
		if cover.Valid && cover.String != "" {
			coverURL, _ = a.store.SignRead(r.Context(), cover.String, "")
		}
		items = append(items, map[string]any{"id": id, "album_id": albumID, "album_name": name, "album_cover_url": coverURL, "photo_count": photoCount, "expires_at": expires.String, "created_at": created, "view_count": views, "url": a.cfg.PublicURL + "/guest/share/" + id})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) revokeShare(w http.ResponseWriter, r *http.Request) {
	var createdBy string
	err := a.db.QueryRowContext(r.Context(), `SELECT created_by FROM shares WHERE id=?`, chi.URLParam(r, "shareID")).Scan(&createdBy)
	if err != nil {
		writeError(w, http.StatusNotFound, "SHARE_NOT_FOUND", T(r)("share_not_found"))
		return
	}
	if principal(r).Role != "admin" && createdBy != principal(r).Hash {
		writeError(w, http.StatusForbidden, "FORBIDDEN", T(r)("revoke_own_share"))
		return
	}
	_, err = a.db.ExecContext(r.Context(), `UPDATE shares SET revoked_at=? WHERE id=?`, now(), chi.URLParam(r, "shareID"))
	if err != nil {
		a.internal(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) guestAlbum(w http.ResponseWriter, r *http.Request) {
	var albumID string
	if err := a.db.QueryRowContext(r.Context(), `SELECT album_id FROM shares WHERE id=?`, principal(r).ScopeID).Scan(&albumID); err != nil {
		writeError(w, http.StatusNotFound, "LINK_UNAVAILABLE", T(r)("link_unavailable"))
		return
	}
	_, _ = a.db.ExecContext(r.Context(), `UPDATE shares SET view_count=view_count+1 WHERE id=?`, principal(r).ScopeID)
	album, ok := a.albumByID(r, albumID, true)
	if !ok {
		writeError(w, http.StatusNotFound, "ALBUM_NOT_FOUND", T(r)("album_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, album)
}
