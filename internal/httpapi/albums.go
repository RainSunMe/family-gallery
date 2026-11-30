package httpapi

import (
	"database/sql"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

type Album struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	CoverURL     string `json:"cover_url"`
	CoverPhotoID string `json:"cover_photo_id"`
	PhotoCount   int    `json:"photo_count"`
	Shared       bool   `json:"shared"`
	CreatedAt    string `json:"created_at"`
	UpdatedAt    string `json:"updated_at"`
	// Earliest and latest capture time across the album; empty when it has no photos.
	TakenFrom string `json:"taken_from"`
	TakenTo   string `json:"taken_to"`
}
type Photo struct {
	ID          string `json:"id"`
	AlbumID     string `json:"album_id"`
	Name        string `json:"name"`
	Mime        string `json:"mime"`
	Size        int64  `json:"size"`
	Width       int    `json:"width"`
	Height      int    `json:"height"`
	TakenAt     string `json:"taken_at"`
	Contributor string `json:"contributor,omitempty"`
	Status      string `json:"status,omitempty"`
	// Burst fields stay zero until the optional analysis module has grouped this
	// photo. A size of 0 means "not part of a burst", and the grid renders it
	// exactly as before, so the feature is invisible when it is off.
	BurstSize int  `json:"burst_size,omitempty"`
	BurstRank int  `json:"burst_rank,omitempty"`
	BurstBest bool `json:"burst_best,omitempty"`
}

func (a *API) listAlbums(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), `SELECT a.id,a.name,a.description,
	 COALESCE(NULLIF(a.cover_key,''),(SELECT p.thumb_key FROM photos p WHERE p.album_id=a.id AND p.deleted_at IS NULL ORDER BY p.taken_at DESC,p.id DESC LIMIT 1)),
	 COALESCE(a.cover_photo_id,''),a.created_at,a.updated_at,
	 (SELECT COUNT(*) FROM photos p WHERE p.album_id=a.id AND p.deleted_at IS NULL),
	 EXISTS(SELECT 1 FROM shares s WHERE s.album_id=a.id AND s.revoked_at IS NULL AND (s.expires_at IS NULL OR s.expires_at>?)),
	 COALESCE((SELECT MIN(p.taken_at) FROM photos p WHERE p.album_id=a.id AND p.deleted_at IS NULL),''),
	 COALESCE((SELECT MAX(p.taken_at) FROM photos p WHERE p.album_id=a.id AND p.deleted_at IS NULL),'')
	 FROM albums a WHERE a.deleted_at IS NULL ORDER BY a.updated_at DESC`, now())
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	albums := make([]Album, 0)
	for rows.Next() {
		var item Album
		var cover sql.NullString
		if err := rows.Scan(&item.ID, &item.Name, &item.Description, &cover, &item.CoverPhotoID, &item.CreatedAt, &item.UpdatedAt, &item.PhotoCount, &item.Shared, &item.TakenFrom, &item.TakenTo); err != nil {
			a.internal(w, err)
			return
		}
		if cover.Valid && cover.String != "" {
			item.CoverURL, _ = a.store.SignRead(r.Context(), cover.String, "")
		}
		albums = append(albums, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": albums})
}
func (a *API) createAlbum(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Description = strings.TrimSpace(input.Description)
	if input.Name == "" || len([]rune(input.Name)) > 40 || len([]rune(input.Description)) > 120 {
		writeError(w, http.StatusBadRequest, "INVALID_ALBUM", T(r)("album_invalid"))
		return
	}
	id := newID()
	timestamp := now()
	_, err := a.db.ExecContext(r.Context(), `INSERT INTO albums(id,name,description,created_at,updated_at) VALUES(?,?,?,?,?)`, id, input.Name, input.Description, timestamp, timestamp)
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, Album{ID: id, Name: input.Name, Description: input.Description, CreatedAt: timestamp, UpdatedAt: timestamp})
}
func (a *API) getAlbum(w http.ResponseWriter, r *http.Request) {
	album, ok := a.albumByID(r, chi.URLParam(r, "albumID"), principal(r).Role == "share")
	if !ok {
		writeError(w, http.StatusNotFound, "ALBUM_NOT_FOUND", T(r)("album_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, album)
}
func (a *API) albumByID(r *http.Request, id string, shared bool) (Album, bool) {
	var item Album
	var cover sql.NullString
	err := a.db.QueryRowContext(r.Context(), `SELECT a.id,a.name,a.description,
	 COALESCE(NULLIF(a.cover_key,''),(SELECT p.thumb_key FROM photos p WHERE p.album_id=a.id AND p.deleted_at IS NULL ORDER BY p.taken_at DESC,p.id DESC LIMIT 1)),
	 COALESCE(a.cover_photo_id,''),a.created_at,a.updated_at,
	 (SELECT COUNT(*) FROM photos p WHERE p.album_id=a.id AND p.deleted_at IS NULL),
	 EXISTS(SELECT 1 FROM shares s WHERE s.album_id=a.id AND s.revoked_at IS NULL AND (s.expires_at IS NULL OR s.expires_at>?)),
	 COALESCE((SELECT MIN(p.taken_at) FROM photos p WHERE p.album_id=a.id AND p.deleted_at IS NULL),''),
	 COALESCE((SELECT MAX(p.taken_at) FROM photos p WHERE p.album_id=a.id AND p.deleted_at IS NULL),'')
	 FROM albums a WHERE a.id=? AND a.deleted_at IS NULL`, now(), id).Scan(&item.ID, &item.Name, &item.Description, &cover, &item.CoverPhotoID, &item.CreatedAt, &item.UpdatedAt, &item.PhotoCount, &item.Shared, &item.TakenFrom, &item.TakenTo)
	if err != nil {
		return Album{}, false
	}
	if cover.Valid && cover.String != "" {
		item.CoverURL, _ = a.store.SignRead(r.Context(), cover.String, "")
	}
	return item, true
}
func (a *API) updateAlbum(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len([]rune(input.Name)) > 40 {
		writeError(w, http.StatusBadRequest, "INVALID_ALBUM", T(r)("album_invalid"))
		return
	}
	_, err := a.db.ExecContext(r.Context(), `UPDATE albums SET name=?,description=?,updated_at=? WHERE id=? AND deleted_at IS NULL`, input.Name, strings.TrimSpace(input.Description), now(), chi.URLParam(r, "albumID"))
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"updated": true})
}
func (a *API) setAlbumCover(w http.ResponseWriter, r *http.Request) {
	var input struct {
		PhotoID string `json:"photo_id"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	albumID := chi.URLParam(r, "albumID")
	var thumbKey string
	if err := a.db.QueryRowContext(r.Context(), `SELECT thumb_key FROM photos WHERE id=? AND album_id=? AND deleted_at IS NULL`, input.PhotoID, albumID).Scan(&thumbKey); err != nil {
		writeError(w, http.StatusNotFound, "PHOTO_NOT_FOUND", T(r)("photo_not_owned"))
		return
	}
	if _, err := a.db.ExecContext(r.Context(), `UPDATE albums SET cover_key=?,cover_photo_id=?,updated_at=? WHERE id=? AND deleted_at IS NULL`, thumbKey, input.PhotoID, now(), albumID); err != nil {
		a.internal(w, err)
		return
	}
	album, ok := a.albumByID(r, albumID, false)
	if !ok {
		writeError(w, http.StatusNotFound, "ALBUM_NOT_FOUND", T(r)("album_not_found"))
		return
	}
	writeJSON(w, http.StatusOK, album)
}
func (a *API) listPhotos(w http.ResponseWriter, r *http.Request) {
	albumID := chi.URLParam(r, "albumID")
	if albumID == "" {
		albumID = r.URL.Query().Get("album_id")
	}
	if principal(r).Role == "share" {
		var shareAlbum string
		if err := a.db.QueryRowContext(r.Context(), `SELECT album_id FROM shares WHERE id=?`, principal(r).ScopeID).Scan(&shareAlbum); err != nil {
			writeError(w, http.StatusNotFound, "LINK_UNAVAILABLE", T(r)("link_unavailable"))
			return
		}
		if albumID != "" && albumID != shareAlbum {
			writeError(w, http.StatusForbidden, "FORBIDDEN", T(r)("forbidden"))
			return
		}
		albumID = shareAlbum
	}
	limit := 60
	where := `p.deleted_at IS NULL`
	args := []any{}
	if albumID != "" {
		where += ` AND p.album_id=?`
		args = append(args, albumID)
	}
	if mime := r.URL.Query().Get("type"); mime == "photo" {
		where += ` AND p.mime LIKE 'image/%'`
	} else if mime == "video" {
		where += ` AND p.mime LIKE 'video/%'`
	}
	if search := strings.TrimSpace(r.URL.Query().Get("q")); search != "" {
		where += ` AND p.name LIKE ?`
		args = append(args, "%"+search+"%")
	}
	// Facets are how the analysis module reaches the UI without the photo query
	// having to know what a face or a tag is. `value` is an opaque identifier as
	// far as this file is concerned, which keeps the coupling to one string.
	if clause, facetArgs, ok := photoFacetClause(r.URL.Query()); !ok {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	} else if clause != "" {
		where += clause
		args = append(args, facetArgs...)
	}
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		parts := strings.SplitN(cursor, "|", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			writeError(w, http.StatusBadRequest, "INVALID_CURSOR", T(r)("invalid_cursor"))
			return
		}
		where += ` AND (p.taken_at<? OR (p.taken_at=? AND p.id<?))`
		args = append(args, parts[0], parts[0], parts[1])
	}
	args = append(args, limit+1)
	rows, err := a.db.QueryContext(r.Context(), `SELECT p.id,p.album_id,p.name,p.mime,p.size,p.width,p.height,p.taken_at,p.thumb_key,p.contributor,
	 COALESCE(bg.size,0),COALESCE(pb.rank,0),
	 CASE WHEN bg.best_photo_id<>'' AND bg.best_photo_id=p.id THEN 1 ELSE 0 END
	 FROM photos p
	 LEFT JOIN photo_burst pb ON pb.photo_id=p.id
	 LEFT JOIN burst_groups bg ON bg.id=pb.group_id
	 WHERE `+where+` ORDER BY p.taken_at DESC,p.id DESC LIMIT ?`, args...)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	photos, keys, next, err := collectPhotoPage(rows, limit)
	if err != nil {
		a.internal(w, err)
		return
	}
	urls := make(map[string]string, len(photos))
	for index, item := range photos {
		url, _ := a.store.SignRead(r.Context(), keys[index], "")
		urls[item.ID] = url
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": photos, "urls": urls, "next_cursor": next})
}

// collectPhotoPage reads at most `limit` photos and works out the next cursor.
//
// The query fetches limit+1 rows so the caller can tell "last page" from "more to
// come" without a second count query. The cursor must therefore come from the
// last row actually *returned*: taking it from the extra probe row made the next
// page resume past that row, so one photo vanished at every page boundary.
func collectPhotoPage(rows *sql.Rows, limit int) ([]Photo, []string, string, error) {
	photos := make([]Photo, 0, limit)
	keys := make([]string, 0, limit)
	lastTaken := ""
	lastID := ""
	for rows.Next() {
		var item Photo
		var key string
		var burstBest int
		if err := rows.Scan(&item.ID, &item.AlbumID, &item.Name, &item.Mime, &item.Size, &item.Width, &item.Height, &item.TakenAt, &key, &item.Contributor,
			&item.BurstSize, &item.BurstRank, &burstBest); err != nil {
			return nil, nil, "", err
		}
		item.BurstBest = burstBest == 1
		if len(photos) >= limit {
			// The probe row only proves there is another page.
			continue
		}
		photos = append(photos, item)
		keys = append(keys, key)
		lastTaken = item.TakenAt
		lastID = item.ID
	}
	next := ""
	if len(photos) == limit {
		next = lastTaken + "|" + lastID
	}
	return photos, keys, next, rows.Err()
}

// photoFacetClause turns the opaque facet/value pair from the query string into
// a SQL predicate. These predicates only ever narrow the result; a photo is
// never hidden by the analysis module unless the visitor asked for that view.
//
// ok=false means the pair was understood but unusable (a facet that needs a
// value got none), so the handler can answer 400 instead of silently ignoring
// a filter the user believes is active.
func photoFacetClause(query url.Values) (string, []any, bool) {
	facet := query.Get("facet")
	if facet == "" {
		return "", nil, true
	}
	value := strings.TrimSpace(query.Get("value"))
	switch facet {
	case "people":
		if value == "" {
			return "", nil, false
		}
		// Joining through the owner makes a merged person's photos reachable from
		// the person they were merged into, without moving a single row. Hidden
		// photographs are the ones a person chose not to see again on this page.
		return ` AND EXISTS(SELECT 1 FROM photo_people pp JOIN people owner ON owner.id=pp.person_id
		   WHERE pp.photo_id=p.id AND (pp.person_id=? OR owner.merged_into=?)
		     AND pp.state NOT IN ('rejected','hidden'))`,
			[]any{value, value}, true
	case "people-hidden":
		// The restore view: exactly the photographs the page is hiding. It exists
		// so hiding is a filter and never a one-way door.
		if value == "" {
			return "", nil, false
		}
		return ` AND EXISTS(SELECT 1 FROM photo_people pp JOIN people owner ON owner.id=pp.person_id
		   WHERE pp.photo_id=p.id AND (pp.person_id=? OR owner.merged_into=?)
		     AND pp.state='hidden')`,
			[]any{value, value}, true
	case "tag":
		if value == "" {
			return "", nil, false
		}
		return ` AND EXISTS(SELECT 1 FROM photo_tags pt WHERE pt.photo_id=p.id AND pt.tag=?)`, []any{value}, true
	case "burst":
		if value == "" {
			return "", nil, false
		}
		return ` AND EXISTS(SELECT 1 FROM photo_burst x WHERE x.photo_id=p.id AND x.group_id=?)`, []any{value}, true
	case "best":
		// Everything outside a burst, plus the chosen frame of each burst.
		return ` AND (NOT EXISTS(SELECT 1 FROM photo_burst x WHERE x.photo_id=p.id)
		   OR EXISTS(SELECT 1 FROM photo_burst x JOIN burst_groups g ON g.id=x.group_id
		     WHERE x.photo_id=p.id AND g.best_photo_id=p.id))`, nil, true
	case "dropped":
		// Frames a human or the ranker passed over. Nothing is deleted; this is
		// a view, which is why "open everything" always stays possible.
		return ` AND EXISTS(SELECT 1 FROM photo_burst x JOIN burst_groups g ON g.id=x.group_id
		   WHERE x.photo_id=p.id AND g.best_photo_id<>'' AND g.best_photo_id<>p.id)`, nil, true
	}
	return "", nil, true
}

func (a *API) signRead(w http.ResponseWriter, r *http.Request) {
	var input struct {
		PhotoID  string `json:"photo_id"`
		Variant  string `json:"variant"`
		Download bool   `json:"download"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	var key, name string
	var err error
	if principal(r).Role == "share" {
		err = a.db.QueryRowContext(r.Context(), `SELECT p.original_key,p.name FROM photos p JOIN shares s ON s.album_id=p.album_id WHERE p.id=? AND s.id=? AND p.deleted_at IS NULL`, input.PhotoID, principal(r).ScopeID).Scan(&key, &name)
	} else {
		err = a.db.QueryRowContext(r.Context(), `SELECT original_key,name FROM photos WHERE id=? AND deleted_at IS NULL`, input.PhotoID).Scan(&key, &name)
	}
	if err != nil {
		writeError(w, http.StatusNotFound, "PHOTO_NOT_FOUND", T(r)("photo_not_found"))
		return
	}
	if input.Variant == "thumb" || input.Variant == "preview" {
		err = a.db.QueryRowContext(r.Context(), `SELECT `+input.Variant+`_key FROM photos WHERE id=?`, input.PhotoID).Scan(&key)
		if err != nil {
			a.internal(w, err)
			return
		}
	}
	url, err := a.store.SignRead(r.Context(), key, func() string {
		if input.Download {
			return name
		}
		return ""
	}())
	if err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": url, "expires_at": time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)})
}
