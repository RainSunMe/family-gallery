package httpapi

import (
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

// resetAnalysis discards every derived result while keeping the photos.
//
// Two things need this. A model change invalidates all embeddings at once, and a
// clustering bug produces results that are internally consistent but wrong:
// re-running would simply import them again as seed data. Deleting rows through
// SQL is not something an operator should have to do against a live database, so
// it is an admin action here.
//
// Photos, albums, names on people that were not derived from analysis (there are
// none by construction) and the bucket are untouched. What is dropped is exactly
// what a worker can rebuild.
func (a *API) resetAnalysis(w http.ResponseWriter, r *http.Request) {
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer tx.Rollback()
	counts := map[string]int{}
	// Child tables first: photo_burst references burst_groups and photo_people
	// references people, so deleting a parent first violates the foreign key.
	for _, table := range []string{"photo_people", "photo_burst", "burst_groups", "people", "photo_analysis", "photo_tags", "worker_lease"} {
		var before int
		if err := tx.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM `+table).Scan(&before); err != nil {
			a.internal(w, err)
			return
		}
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM `+table); err != nil {
			a.internal(w, err)
			return
		}
		counts[table] = before
	}
	if err := tx.Commit(); err != nil {
		a.internal(w, err)
		return
	}
	a.log.Info("analysis results reset", "counts", counts)
	writeJSON(w, http.StatusOK, map[string]any{"cleared": counts})
}

// analysisStatus is the family-facing summary of the optional module. It exists
// so the settings page can say "3 of 120 analysed" instead of showing nothing,
// and so a missing worker is visible as a stalled number rather than a mystery.
type AnalysisStatus struct {
	Configured    bool   `json:"configured"`
	Photos        int    `json:"photos"`
	Analyzed      int    `json:"analyzed"`
	BurstGroups   int    `json:"burst_groups"`
	BurstPhotos   int    `json:"burst_photos"`
	People        int    `json:"people"`
	Unnamed       int    `json:"unnamed"`
	Suggestions   int    `json:"suggestions"`
	Rejected      int    `json:"rejected"`
	LeaseOwner    string `json:"lease_owner"`
	LeaseExpires  string `json:"lease_expires_at"`
	LastAnalyzed  string `json:"last_analyzed_at"`
	AnalyzerVer   string `json:"analyzer_version"`
	FacesDisabled bool   `json:"faces_disabled"`
}

func (a *API) analysisStatus(w http.ResponseWriter, r *http.Request) {
	status := AnalysisStatus{Configured: a.cfg.IntegrationToken != "", FacesDisabled: !a.cfg.FaceEnabled}
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM photos WHERE deleted_at IS NULL`).Scan(&status.Photos)
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM photo_analysis`).Scan(&status.Analyzed)
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM burst_groups`).Scan(&status.BurstGroups)
	_ = a.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM photo_burst`).Scan(&status.BurstPhotos)
	_ = a.db.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM people WHERE deleted_at IS NULL AND merged_into=''`).Scan(&status.People)
	_ = a.db.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM people WHERE deleted_at IS NULL AND merged_into='' AND label=''`).Scan(&status.Unnamed)
	_ = a.db.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM photo_people WHERE state='suggested' AND locked=0`).Scan(&status.Suggestions)
	_ = a.db.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM photo_people WHERE state='rejected'`).Scan(&status.Rejected)
	_ = a.db.QueryRowContext(r.Context(),
		`SELECT analyzer_version, COALESCE(MAX(analyzed_at),'') FROM photo_analysis`).Scan(&status.AnalyzerVer, &status.LastAnalyzed)
	var owner, expires string
	if err := a.db.QueryRowContext(r.Context(),
		`SELECT owner,expires_at FROM worker_lease WHERE id='worker'`).Scan(&owner, &expires); err == nil && expires >= now() {
		status.LeaseOwner, status.LeaseExpires = owner, expires
	}
	writeJSON(w, http.StatusOK, status)
}

// setBurstBest lets a person overrule the ranker. It is the one action that
// flips `manual`, and from then on the worker may no longer move the choice —
// this is why a re-run can never "lose" a hand-picked frame.
func (a *API) setBurstBest(w http.ResponseWriter, r *http.Request) {
	photoID := chi.URLParam(r, "photoID")
	var input struct {
		Score float64 `json:"score"`
	}
	if !decodeOptionalJSON(w, r, &input) {
		return
	}
	var groupID string
	if err := a.db.QueryRowContext(r.Context(),
		`SELECT group_id FROM photo_burst WHERE photo_id=?`, photoID).Scan(&groupID); err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}
	result, err := a.db.ExecContext(r.Context(),
		`UPDATE burst_groups SET best_photo_id=?,best_score=?,manual=1,updated_at=? WHERE id=?`,
		photoID, input.Score, now(), groupID)
	if err != nil {
		a.internal(w, err)
		return
	}
	if rowsAffected(result) == 0 {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"group_id": groupID, "best_photo_id": photoID})
}

// burstGroup lets the viewer ask "what else was shot at the same moment" so it
// can show the comparison strip without the grid having to ship every member.
func (a *API) burstGroup(w http.ResponseWriter, r *http.Request) {
	photoID := chi.URLParam(r, "photoID")
	var groupID, best string
	var size int
	if err := a.db.QueryRowContext(r.Context(),
		`SELECT g.id,COALESCE(g.best_photo_id,''),g.size FROM photo_burst pb JOIN burst_groups g ON g.id=pb.group_id
		 WHERE pb.photo_id=?`, photoID).Scan(&groupID, &best, &size); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"group_id": "", "members": []any{}})
		return
	}
	rows, err := a.db.QueryContext(r.Context(),
		`SELECT pb.photo_id,p.name,p.taken_at,p.thumb_key,p.width,p.height,p.mime
		 FROM photo_burst pb JOIN photos p ON p.id=pb.photo_id
		 WHERE pb.group_id=? AND p.deleted_at IS NULL ORDER BY pb.rank,pb.photo_id`, groupID)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	type member struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		TakenAt  string `json:"taken_at"`
		URL      string `json:"url"`
		Width    int    `json:"width"`
		Height   int    `json:"height"`
		Mime     string `json:"mime"`
		IsBest   bool   `json:"is_best"`
		Selected bool   `json:"selected"`
	}
	members := make([]member, 0, size)
	for rows.Next() {
		var item member
		var key string
		if err := rows.Scan(&item.ID, &item.Name, &item.TakenAt, &key, &item.Width, &item.Height, &item.Mime); err != nil {
			a.internal(w, err)
			return
		}
		item.URL, _ = a.store.SignRead(r.Context(), key, "")
		item.IsBest = item.ID == best
		members = append(members, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"group_id": groupID, "best_photo_id": best, "members": members})
}

// tagList exposes the tags the worker has produced so the filter bar can offer
// them. Tags are cheap and few, so a full list beats a search endpoint.
func (a *API) tagList(w http.ResponseWriter, r *http.Request) {
	rows, err := a.db.QueryContext(r.Context(),
		`SELECT t.tag, COUNT(*) FROM photo_tags t JOIN photos p ON p.id=t.photo_id
		 WHERE p.deleted_at IS NULL GROUP BY t.tag ORDER BY COUNT(*) DESC, t.tag LIMIT 200`)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	type tag struct {
		Tag   string `json:"tag"`
		Count int    `json:"count"`
	}
	items := make([]tag, 0)
	for rows.Next() {
		var item tag
		if err := rows.Scan(&item.Tag, &item.Count); err == nil {
			items = append(items, item)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// setUserTag lets a family member type their own tag. It is created with
// origin='user', so no automated run will ever overwrite or remove it.
func (a *API) setUserTag(w http.ResponseWriter, r *http.Request) {
	photoID := chi.URLParam(r, "photoID")
	var input struct {
		Tag string `json:"tag"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	tag := strings.TrimSpace(input.Tag)
	if tag == "" || len([]rune(tag)) > 40 {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	if _, err := a.db.ExecContext(r.Context(),
		`INSERT INTO photo_tags(photo_id,tag,origin,confidence,created_at)
		 SELECT ?,?,'user',1,? WHERE EXISTS(SELECT 1 FROM photos WHERE id=? AND deleted_at IS NULL)
		 ON CONFLICT(photo_id,tag) DO UPDATE SET origin='user',confidence=1`,
		photoID, tag, now(), photoID); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"tag": tag})
}

func (a *API) deleteUserTag(w http.ResponseWriter, r *http.Request) {
	photoID := chi.URLParam(r, "photoID")
	tag := strings.TrimSpace(chi.URLParam(r, "tag"))
	if tag == "" {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	// Only a user tag may be removed by hand: an ai tag is the worker's to keep
	// or replace, and deleting it would just come back on the next run.
	if _, err := a.db.ExecContext(r.Context(),
		`DELETE FROM photo_tags WHERE photo_id=? AND tag=? AND origin='user'`, photoID, tag); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
