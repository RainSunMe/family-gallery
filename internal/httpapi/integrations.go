package httpapi

// Integration surface for the optional analysis worker (docs/11-ai-analysis.md).
//
// The dependency direction is worker -> main server. The main server never
// pushes work, never proxies image bytes and never learns that a worker exists.
// Everything below is inert unless INTEGRATION_TOKEN is configured, in which
// case the routes are not even registered.
//
// Two rules are enforced here rather than trusted to the worker:
//  1. Ids for people and burst groups are minted by this server.
//  2. An automated write may only touch rows with origin='ai' and locked=0, and
//     may never resurrect a pair a human rejected.

import (
	"crypto/subtle"
	"database/sql"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

var errInvalidNumber = errors.New("invalid number")

const (
	// maxResultsItems caps one results batch. It is deliberately far above
	// ANALYSIS_BATCH: a first run reports every photo it measured, and refusing
	// that with an ambiguous 400 turns into a retry loop the worker cannot escape.
	maxResultsItems = 50000
	// maxResultsBytes must hold that many rows. The generic 1 MiB body limit is
	// sized for browser calls, not for a worker's batch.
	maxResultsBytes = 32 << 20
)

func (a *API) integrationRoutes(r chi.Router) {
	r.Route("/api/v1/integrations", func(r chi.Router) {
		r.Use(a.integrationAuth)
		r.Get("/health", a.integrationHealth)
		r.Get("/photos", a.integrationPhotos)
		r.Post("/media/sign-read", a.integrationSignRead)
		r.Get("/people", a.integrationPeople)
		r.Get("/photo-people", a.integrationPhotoPeople)
		r.Post("/people", a.integrationClaimPeople)
		r.Post("/results", a.integrationResults)
		r.Post("/lease", a.integrationLease)
	})
}

// integrationAuth compares the bearer token in constant time. Server-to-server
// calls carry no Origin header, so securityHeaders leaves them alone.
func (a *API) integrationAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := ""
		if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
			token = strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
		}
		if a.cfg.IntegrationToken == "" || subtle.ConstantTimeCompare([]byte(token), []byte(a.cfg.IntegrationToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", T(r)("unauthenticated"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *API) integrationHealth(w http.ResponseWriter, r *http.Request) {
	var photos, analyzed, people int
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM photos`).Scan(&photos)
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM photo_analysis`).Scan(&analyzed)
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM people WHERE deleted_at IS NULL AND merged_into=''`).Scan(&people)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "photos": photos, "analyzed": analyzed, "people": people})
}

type integrationPhoto struct {
	ID              string `json:"id"`
	AlbumID         string `json:"album_id"`
	Name            string `json:"name"`
	Mime            string `json:"mime"`
	Size            int64  `json:"size"`
	Width           int    `json:"width"`
	Height          int    `json:"height"`
	TakenAt         string `json:"taken_at"`
	CreatedAt       string `json:"created_at"`
	ContentHash     string `json:"content_hash"`
	DeletedAt       string `json:"deleted_at"`
	AnalyzerVersion string `json:"analyzer_version"`
}

// integrationPhotos returns an incremental catalogue ordered by created_at.
//
// The cursor is (created_at, id), never taken_at: capture time comes from EXIF,
// so an old photo uploaded today would carry a 2019 timestamp and be skipped
// forever. Soft-deleted rows are included with deleted_at set so the worker can
// drop their embeddings from its centroids without losing the mapping.
func (a *API) integrationPhotos(w http.ResponseWriter, r *http.Request) {
	limit := a.cfg.AnalysisBatch
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, err := parsePositiveInt(raw); err == nil && parsed > 0 && parsed <= a.cfg.AnalysisBatch {
			limit = parsed
		}
	}
	where := "1=1"
	args := []any{}
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		parts := strings.SplitN(cursor, "|", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			writeError(w, http.StatusBadRequest, "INVALID_CURSOR", T(r)("invalid_cursor"))
			return
		}
		where = "(p.created_at>? OR (p.created_at=? AND p.id>?))"
		args = append(args, parts[0], parts[0], parts[1])
	}
	args = append(args, limit+1)
	rows, err := a.db.QueryContext(r.Context(), `SELECT p.id,p.album_id,p.name,p.mime,p.size,p.width,p.height,
	 p.taken_at,p.created_at,p.content_hash,COALESCE(p.deleted_at,''),COALESCE(pa.analyzer_version,'')
	 FROM photos p LEFT JOIN photo_analysis pa ON pa.photo_id=p.id
	 WHERE `+where+` ORDER BY p.created_at,p.id LIMIT ?`, args...)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	items := make([]integrationPhoto, 0, limit)
	next := ""
	lastCreated, lastID := "", ""
	for rows.Next() {
		var item integrationPhoto
		if err := rows.Scan(&item.ID, &item.AlbumID, &item.Name, &item.Mime, &item.Size, &item.Width,
			&item.Height, &item.TakenAt, &item.CreatedAt, &item.ContentHash, &item.DeletedAt, &item.AnalyzerVersion); err != nil {
			a.internal(w, err)
			return
		}
		if len(items) >= limit {
			continue
		}
		items = append(items, item)
		lastCreated, lastID = item.CreatedAt, item.ID
	}
	if len(items) == limit {
		next = lastCreated + "|" + lastID
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
}

// integrationSignRead hands out short-lived URLs for the 1600px preview and the
// 480px thumbnail. Bytes travel browser->bucket and worker->bucket only; the
// application server signs and forgets.
//
// `via: "internal"` signs against S3_ENDPOINT instead of S3_PUBLIC_ENDPOINT.
// SigV4 covers the Host header, so a worker inside the private network must
// receive a URL signed for the host it will actually reach — rewriting the host
// afterwards fails with "Invalid signature".
func (a *API) integrationSignRead(w http.ResponseWriter, r *http.Request) {
	var input struct {
		IDs []string `json:"ids"`
		Via string   `json:"via"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	ids := uniqueStrings(input.IDs)
	if len(ids) == 0 || len(ids) > a.cfg.AnalysisBatch {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	internal := input.Via == "internal"
	sign := func(key string) string {
		if internal {
			url, _ := a.store.SignReadInternal(r.Context(), key, "")
			return url
		}
		url, _ := a.store.SignRead(r.Context(), key, "")
		return url
	}
	query := `SELECT id,preview_key,thumb_key FROM photos WHERE id IN (` + placeholders(len(ids)) + `)`
	rows, err := a.db.QueryContext(r.Context(), query, toArgs(ids)...)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	type signed struct {
		ID       string `json:"id"`
		URL      string `json:"url"`
		ThumbURL string `json:"thumb_url"`
	}
	items := make([]signed, 0, len(ids))
	for rows.Next() {
		var id, preview, thumb string
		if err := rows.Scan(&id, &preview, &thumb); err != nil {
			a.internal(w, err)
			return
		}
		item := signed{ID: id, URL: sign(preview), ThumbURL: sign(thumb)}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "expires_in": int(a.cfg.ReadSignTTL.Seconds()), "via": map[bool]string{true: "internal", false: "public"}[internal]})
}

type integrationPerson struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	CoverPhotoID string `json:"cover_photo_id"`
	MergedInto   string `json:"merged_into"`
	DeletedAt    string `json:"deleted_at"`
	PhotoCount   int    `json:"photo_count"`
	// Suspect marks a cluster the worker believes is a bystander. The interface
	// shows those in a separate place, and the worker reads the flag back so a
	// decision a person overrode is not made again.
	Suspect bool `json:"suspect"`
	// CentroidEpoch changes whenever a human edits this person's links. The worker
	// compares it with the value its local average was built from, so a correction
	// forces that average to be recomputed instead of being silently ignored.
	CentroidEpoch int `json:"centroid_epoch"`
	// SuspectBy is 'user' when a person made the call. The worker reads it back so
	// it stops recomputing a decision that is not its to make.
	SuspectBy string `json:"suspect_by"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// integrationPeople returns the whole roster. Household scale is tens of people,
// so a full list is smaller and safer than an incremental cursor that can miss a
// rename landing in the same second.
func (a *API) integrationPeople(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(), `SELECT p.id,p.label,p.cover_photo_id,p.merged_into,
	 COALESCE(p.deleted_at,''),p.created_at,p.updated_at, `+personPhotoCount+`, p.suspect, p.centroid_epoch, p.suspect_by
	 FROM people p ORDER BY p.created_at`)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	items := make([]integrationPerson, 0)
	for rows.Next() {
		var item integrationPerson
		if err := rows.Scan(&item.ID, &item.Label, &item.CoverPhotoID, &item.MergedInto,
			&item.DeletedAt, &item.CreatedAt, &item.UpdatedAt, &item.PhotoCount, &item.Suspect,
			&item.CentroidEpoch, &item.SuspectBy); err != nil {
			a.internal(w, err)
			return
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (a *API) integrationPhotoPeople(w http.ResponseWriter, r *http.Request) {
	limit := a.cfg.AnalysisBatch
	where := "1=1"
	args := []any{}
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		parts := strings.SplitN(cursor, "|", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			writeError(w, http.StatusBadRequest, "INVALID_CURSOR", T(r)("invalid_cursor"))
			return
		}
		where = "(updated_at>? OR (updated_at=? AND photo_id>?))"
		args = append(args, parts[0], parts[0], parts[1])
	}
	args = append(args, limit+1)
	rows, err := a.db.QueryContext(r.Context(), `SELECT photo_id,person_id,origin,state,score,bbox,locked,updated_at
	 FROM photo_people WHERE `+where+` ORDER BY updated_at,photo_id LIMIT ?`, args...)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	type link struct {
		PhotoID   string  `json:"photo_id"`
		PersonID  string  `json:"person_id"`
		Origin    string  `json:"origin"`
		State     string  `json:"state"`
		Score     float64 `json:"score"`
		BBox      string  `json:"bbox"`
		Locked    bool    `json:"locked"`
		UpdatedAt string  `json:"updated_at"`
	}
	items := make([]link, 0, limit)
	next := ""
	lastUpdated, lastPhoto := "", ""
	for rows.Next() {
		var item link
		if err := rows.Scan(&item.PhotoID, &item.PersonID, &item.Origin, &item.State, &item.Score,
			&item.BBox, &item.Locked, &item.UpdatedAt); err != nil {
			a.internal(w, err)
			return
		}
		if len(items) >= limit {
			continue
		}
		items = append(items, item)
		lastUpdated, lastPhoto = item.UpdatedAt, item.PhotoID
	}
	if len(items) == limit {
		next = lastUpdated + "|" + lastPhoto
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "next_cursor": next})
}

// integrationClaimPeople mints person ids. The worker discovers clusters, it
// does not invent identities: a self-generated id would become an unexplained
// reference the moment the worker's database was lost.
func (a *API) integrationClaimPeople(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Count    int    `json:"count"`
		Producer string `json:"producer"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	if input.Count <= 0 {
		input.Count = 1
	}
	if input.Count > 50 {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	timestamp := now()
	ids := make([]string, 0, input.Count)
	for i := 0; i < input.Count; i++ {
		id := newID()
		if _, err := a.db.ExecContext(r.Context(), `INSERT INTO people(id,label,created_at,updated_at) VALUES(?,'',?,?)`, id, timestamp, timestamp); err != nil {
			a.internal(w, err)
			return
		}
		ids = append(ids, id)
	}
	writeJSON(w, http.StatusCreated, map[string]any{"items": ids})
}

// integrationResults is the single write path. Everything is an UPSERT so a
// replayed batch converges instead of duplicating rows.
func (a *API) integrationResults(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Owner    string `json:"owner"`
		Producer string `json:"producer"`
		Version  string `json:"version"`
		Analysis []struct {
			PhotoID   string   `json:"photo_id"`
			FaceCount int      `json:"face_count"`
			Quality   *float64 `json:"quality"`
		} `json:"analysis"`
		Tags []struct {
			PhotoID    string  `json:"photo_id"`
			Tag        string  `json:"tag"`
			Confidence float64 `json:"confidence"`
		} `json:"tags"`
		Bursts []struct {
			AlbumID     string  `json:"album_id"`
			GroupKey    string  `json:"group_key"`
			BestPhotoID string  `json:"best_photo_id"`
			BestScore   float64 `json:"best_score"`
			Members     []struct {
				PhotoID string `json:"photo_id"`
				Rank    int    `json:"rank"`
			} `json:"members"`
		} `json:"bursts"`
		People []struct {
			PhotoID  string  `json:"photo_id"`
			PersonID string  `json:"person_id"`
			Score    float64 `json:"score"`
			BBox     string  `json:"bbox"`
			State    string  `json:"state"`
			// Frontal and CoverScore decide which of a person's photographs is their
			// portrait. Zero frontal means the worker did not report it, which is
			// different from a profile, so it is stored as-is and interpreted by the
			// ranking rather than here.
			Frontal    float64 `json:"frontal"`
			CoverScore float64 `json:"cover_score"`
		} `json:"people"`
		// Strangers is the worker's opinion about which clusters are bystanders,
		// sent whole on every batch rather than incrementally: it depends on the
		// names, so renaming one person can change the verdict for many others.
		// A person's own decision always wins, which is why `cleared` exists.
		Strangers []struct {
			PersonID string `json:"person_id"`
			Suspect  bool   `json:"suspect"`
		} `json:"strangers"`
	}
	if !decodeJSONLimit(w, r, &input, maxResultsBytes) {
		return
	}
	version := strings.TrimSpace(input.Version)
	if version == "" || len([]rune(version)) > 64 {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	total := len(input.Analysis) + len(input.Tags) + len(input.Bursts) + len(input.People) + len(input.Strangers)
	if total == 0 {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	// ANALYSIS_BATCH bounds how many ids one sign-read call may carry; it is not
	// a sensible limit for rows. Tying the two together meant a first run over
	// 2327 photos was rejected with a generic INVALID_REQUEST, and the worker, not
	// knowing which limit it broke, retried the same oversized payload forever.
	if total > maxResultsItems {
		writeError(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", T(r)("payload_too_large"))
		return
	}
	if held, ok := a.leaseHolder(r); ok && input.Owner != "" && input.Owner != held {
		writeError(w, http.StatusConflict, "LEASE_HELD", T(r)("lease_held"))
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer tx.Rollback()
	timestamp := now()
	applied := map[string]int{"analysis": 0, "tags": 0, "bursts": 0, "people": 0, "strangers": 0}

	for _, item := range input.Analysis {
		if item.PhotoID == "" {
			continue
		}
		res, err := tx.ExecContext(r.Context(), `INSERT INTO photo_analysis(photo_id,analyzer_version,face_count,quality,analyzed_at)
		 SELECT ?,?,?,?,? WHERE EXISTS(SELECT 1 FROM photos WHERE id=?)
		 ON CONFLICT(photo_id) DO UPDATE SET analyzer_version=excluded.analyzer_version,
		   face_count=excluded.face_count,quality=excluded.quality,analyzed_at=excluded.analyzed_at`,
			item.PhotoID, version, item.FaceCount, item.Quality, timestamp, item.PhotoID)
		if err != nil {
			a.internal(w, err)
			return
		}
		applied["analysis"] += rowsAffected(res)
	}
	for _, item := range input.Tags {
		tag := strings.TrimSpace(item.Tag)
		if item.PhotoID == "" || tag == "" || len([]rune(tag)) > 40 {
			continue
		}
		// A user tag is never overwritten by the worker.
		res, err := tx.ExecContext(r.Context(), `INSERT INTO photo_tags(photo_id,tag,origin,confidence,created_at)
		 SELECT ?,?,'ai',?,? WHERE EXISTS(SELECT 1 FROM photos WHERE id=?)
		 ON CONFLICT(photo_id,tag) DO UPDATE SET confidence=excluded.confidence
		 WHERE photo_tags.origin='ai'`,
			item.PhotoID, tag, item.Confidence, timestamp, item.PhotoID)
		if err != nil {
			a.internal(w, err)
			return
		}
		applied["tags"] += rowsAffected(res)
	}
	for _, item := range input.Bursts {
		if item.AlbumID == "" || item.GroupKey == "" {
			continue
		}
		groupID := ""
		err := tx.QueryRowContext(r.Context(), `SELECT id FROM burst_groups WHERE album_id=? AND group_key=?`, item.AlbumID, item.GroupKey).Scan(&groupID)
		if err == sql.ErrNoRows {
			groupID = newID()
			if _, err := tx.ExecContext(r.Context(), `INSERT INTO burst_groups(id,album_id,group_key,size,best_photo_id,best_score,created_at,updated_at)
			 VALUES(?,?,?,?,?,?,?,?)`, groupID, item.AlbumID, item.GroupKey, len(item.Members), item.BestPhotoID, item.BestScore, timestamp, timestamp); err != nil {
				a.internal(w, err)
				return
			}
			applied["bursts"]++
		} else if err != nil {
			a.internal(w, err)
			return
		} else {
			// manual=1 means a human picked the frame; the worker must not move it.
			if _, err := tx.ExecContext(r.Context(), `UPDATE burst_groups SET size=?,best_photo_id=CASE WHEN manual=1 THEN best_photo_id ELSE ? END,
			 best_score=CASE WHEN manual=1 THEN best_score ELSE ? END,updated_at=? WHERE id=?`,
				len(item.Members), item.BestPhotoID, item.BestScore, timestamp, groupID); err != nil {
				a.internal(w, err)
				return
			}
			applied["bursts"]++
		}
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM photo_burst WHERE group_id=?`, groupID); err != nil {
			a.internal(w, err)
			return
		}
		for _, member := range item.Members {
			if member.PhotoID == "" {
				continue
			}
			if _, err := tx.ExecContext(r.Context(), `INSERT INTO photo_burst(photo_id,group_id,rank)
			 SELECT ?,?,? WHERE EXISTS(SELECT 1 FROM photos WHERE id=?)
			 ON CONFLICT(photo_id) DO UPDATE SET group_id=excluded.group_id,rank=excluded.rank`,
				member.PhotoID, groupID, member.Rank, member.PhotoID); err != nil {
				a.internal(w, err)
				return
			}
		}
	}
	for _, item := range input.People {
		if item.PhotoID == "" || item.PersonID == "" {
			continue
		}
		state := item.State
		if state != "confirmed" && state != "rejected" {
			state = "suggested"
		}
		// A rejected, confirmed or hidden pair keeps the human's answer: the worker
		// re-proposing it after a rebuild must not ask the same question twice, must
		// not turn an explicit confirmation back into a suggestion, and must not
		// resurface a photograph the person chose not to look at. Only a `suggested`
		// row may be overwritten by a later automated pass.
		res, err := tx.ExecContext(r.Context(), `INSERT INTO photo_people(photo_id,person_id,origin,state,score,bbox,frontal,cover_score,locked,updated_at)
		 SELECT ?,?,'ai',?,?,?,?,?,0,?
		 WHERE EXISTS(SELECT 1 FROM photos WHERE id=?)
		   AND EXISTS(SELECT 1 FROM people WHERE id=? AND merged_into='' AND deleted_at IS NULL)
		 ON CONFLICT(photo_id,person_id) DO UPDATE SET
		   score=excluded.score,bbox=excluded.bbox,
		   frontal=excluded.frontal,cover_score=excluded.cover_score,
		   state=CASE WHEN photo_people.state IN ('rejected','confirmed','hidden') THEN photo_people.state ELSE excluded.state END,
		   updated_at=excluded.updated_at
		 WHERE photo_people.locked=0`,
			item.PhotoID, item.PersonID, state, item.Score, strings.TrimSpace(item.BBox),
			clampUnit(item.Frontal), clampUnit(item.CoverScore), timestamp,
			item.PhotoID, item.PersonID)
		if err != nil {
			a.internal(w, err)
			return
		}
		applied["people"] += rowsAffected(res)
	}
	// Bystander flags. Only unnamed clusters are eligible: a name is a person
	// saying "this one is real", and no similarity score outranks that.
	//
	// A named person is always cleared, so naming a stranger the worker flagged
	// removes the flag on the next batch instead of leaving it stuck.
	for _, item := range input.Strangers {
		if item.PersonID == "" {
			continue
		}
		suspect := 0
		if item.Suspect {
			suspect = 1
		}
		res, err := tx.ExecContext(r.Context(),
			`UPDATE people SET suspect=?,suspect_by='ai',updated_at=?
			  WHERE id=? AND deleted_at IS NULL AND merged_into='' AND label=''
			  AND suspect_by<>'user'`,
			suspect, timestamp, item.PersonID)
		if err != nil {
			a.internal(w, err)
			return
		}
		applied["strangers"] += rowsAffected(res)
	}
	// A burst that shrank below two frames is emptied by an explicit post with no
	// members; sweep those rows here so a shrinking group cannot linger as a
	// "1/7" badge with nothing behind it.
	if _, err := tx.ExecContext(r.Context(),
		`DELETE FROM burst_groups WHERE NOT EXISTS (SELECT 1 FROM photo_burst pb WHERE pb.group_id=burst_groups.id)`); err != nil {
		a.internal(w, err)
		return
	}
	// A worker claims a person id before it knows whether its batch will land, so
	// a rejected batch leaves shells behind. A person with no name and no link
	// carries no information, and the age guard keeps one that is about to be
	// filled from being swept.
	if _, err := tx.ExecContext(r.Context(),
		`DELETE FROM people WHERE label='' AND merged_into='' AND deleted_at IS NULL
		   AND created_at < ?
		   AND NOT EXISTS(SELECT 1 FROM photo_people pp WHERE pp.person_id=people.id)`,
		time.Now().UTC().Add(-10*time.Minute).Format(time.RFC3339)); err != nil {
		a.internal(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"applied": applied, "analyzer_version": version})
}

// integrationLease keeps two live workers from overwriting each other. It is a
// single row with a TTL, not an election: a worker that cannot acquire it may
// still read, it just must not write.
func (a *API) integrationLease(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Owner      string `json:"owner"`
		TTLSeconds int    `json:"ttl_seconds"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	input.Owner = strings.TrimSpace(input.Owner)
	if input.Owner == "" || len(input.Owner) > 80 {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	if input.TTLSeconds <= 0 || input.TTLSeconds > 3600 {
		input.TTLSeconds = 120
	}
	timestamp := now()
	expires := time.Now().UTC().Add(time.Duration(input.TTLSeconds) * time.Second).Format(time.RFC3339)
	res, err := a.db.ExecContext(r.Context(), `INSERT INTO worker_lease(id,owner,expires_at,updated_at) VALUES('worker',?,?,?)
	 ON CONFLICT(id) DO UPDATE SET owner=excluded.owner,expires_at=excluded.expires_at,updated_at=excluded.updated_at
	 WHERE worker_lease.owner=excluded.owner OR worker_lease.expires_at<excluded.updated_at`,
		input.Owner, expires, timestamp)
	if err != nil {
		a.internal(w, err)
		return
	}
	granted := rowsAffected(res) > 0
	status := http.StatusOK
	if !granted {
		status = http.StatusConflict
	}
	writeJSON(w, status, map[string]any{"granted": granted, "expires_at": expires})
}

// leaseHolder reports the owner of a live lease, if any.
func (a *API) leaseHolder(r *http.Request) (string, bool) {
	var owner, expires string
	if err := a.db.QueryRowContext(r.Context(), `SELECT owner,expires_at FROM worker_lease WHERE id='worker'`).Scan(&owner, &expires); err != nil {
		return "", false
	}
	if expires < now() {
		return "", false
	}
	return owner, true
}

func rowsAffected(result sql.Result) int {
	count, err := result.RowsAffected()
	if err != nil {
		return 0
	}
	return int(count)
}

func parsePositiveInt(raw string) (int, error) {
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0, errInvalidNumber
	}
	return value, nil
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		out = append(out, value)
	}
	return out
}

// clampUnit bounds a value the worker sent to 0..1. The worker is trusted to
// compute honestly but not to be correct: a NaN or an out-of-range number would
// corrupt a sort that the caller never sees, and a stored 1.9 would outrank every
// legitimate row forever.
func clampUnit(value float64) float64 {
	if math.IsNaN(value) || value <= 0 {
		return 0
	}
	if value >= 1 {
		return 1
	}
	return value
}
