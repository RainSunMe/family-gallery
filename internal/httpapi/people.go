package httpapi

// Family-facing endpoints for the optional analysis module. These are the
// views the shell shows when FACE_ENABLED is on; they read only the small
// results the worker projects into the main database.
//
// The rule the whole feature rests on lives here: a human action (rename,
// merge, delete) writes to the main database and is never undone by a later
// automated run. Merging keeps a tombstone (`merged_into`) instead of deleting
// the row, because the worker still holds a centroid and embedding mappings for
// that id and needs to observe the redirect. Because the links are never moved,
// undoing a merge is a single UPDATE rather than a rebuild.

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

type Person struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	CoverURL string `json:"cover_url"`
	// CoverThumbURL is the 480px tile, offered as a low-resolution placeholder
	// while the preview that the crop actually uses is still downloading.
	CoverThumbURL string `json:"cover_thumb_url,omitempty"`
	CoverPhotoID  string `json:"cover_photo_id"`
	// CoverBBox is the face in the cover photo, as "x,y,w,h" fractions. The
	// roster shows faces, not whole photos: without it every card is a picture of
	// a room with a person somewhere in it. Empty means "no box recorded", and
	// the interface falls back to the plain thumbnail.
	CoverBBox  string `json:"cover_bbox,omitempty"`
	PhotoCount int    `json:"photo_count"`
	// Suspect is the worker's opinion that this cluster is a bystander rather
	// than a family member. The roster hides those by default; `?include=suspect`
	// lists only them, which is where a person goes to rescue one.
	Suspect   bool   `json:"suspect"`
	UpdatedAt string `json:"updated_at"`
}

// personPhotoCount counts distinct photos attributed to this person, including
// anyone merged into them, ignoring rejected matches and trashed photos.
//
// A hidden photograph still counts. Hiding says "do not put this on the page",
// not "this is not them", so subtracting it here would make a cluster whose
// only photograph was hidden look empty — and an unnamed one would drop off the
// roster entirely, which reads as a deletion.
// Merging writes only a tombstone, so the links of an absorbed person stay
// exactly where they were and are reached by joining through the owner.
const personPhotoCount = `(SELECT COUNT(DISTINCT pp.photo_id) FROM photo_people pp
   JOIN people owner ON owner.id=pp.person_id
   JOIN photos ph ON ph.id=pp.photo_id
   WHERE (pp.person_id=p.id OR owner.merged_into=p.id)
     AND pp.state!='rejected' AND ph.deleted_at IS NULL)`

// personCoverExpr resolves one person's cover as "photo_id|bbox". It is a single
// subquery on purpose: two subqueries could pick different photos and crop one
// photo's coordinates out of another. A cover chosen by a person wins over any
// automatic pick, and its own box is still preferred inside that photo, so a
// human choice does not lose the face position along with the photo.
//
// The automatic pick is ranked by cover_score, not by the match score. The match
// score answers "how sure was the matcher", which is a different question from
// "is this a good photograph of the person": a confident match on the back of a
// head outranked a fine frontal portrait, and the roster filled with shoulders
// and profiles. Rows analysed before cover_score existed carry 0 and fall back to
// the old ordering, so an upgrade never makes the roster worse before the
// re-analysis reaches them.
const personCoverExpr = `COALESCE((SELECT pp.photo_id || '|' || pp.bbox FROM photo_people pp
   JOIN people owner ON owner.id=pp.person_id
   JOIN photos ph ON ph.id=pp.photo_id
   WHERE (pp.person_id=p.id OR owner.merged_into=p.id)
     AND pp.state NOT IN ('rejected','hidden') AND ph.deleted_at IS NULL
   ORDER BY (pp.photo_id = NULLIF(p.cover_photo_id,'')) DESC,
            (pp.bbox<>'') DESC, pp.cover_score DESC, pp.score DESC, pp.updated_at DESC LIMIT 1),'')`

func (a *API) listPeople(w http.ResponseWriter, r *http.Request) {
	// The roster shows family; `?include=suspect` shows only the clusters the
	// worker thinks are bystanders, which is the place a person goes to rescue one.
	// Both are visible in the integration listing, so a flag never hides a row
	// from the worker that produced it.
	suspectsOnly := strings.TrimSpace(r.URL.Query().Get("include")) == "suspect"
	suspectClause := `AND p.suspect=0`
	if suspectsOnly {
		suspectClause = `AND p.suspect=1`
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT p.id,p.label,p.updated_at,
	 `+personPhotoCount+`,
	 `+personCoverExpr+`, p.suspect
	 FROM people p
	 WHERE p.deleted_at IS NULL AND p.merged_into=''
	   -- A person that was claimed but never got a photo is a leftover from an
	   -- interrupted run: the worker asks for an id before it knows whether the
	   -- write will succeed. Showing empty shells would make the roster look
	   -- broken, so they are hidden until they hold something. They stay in the
	   -- integration listing, where the worker can still claim them back.
	   AND (p.label<>'' OR EXISTS(SELECT 1 FROM photo_people pp2 WHERE pp2.person_id=p.id
	     OR pp2.person_id IN (SELECT id FROM people m WHERE m.merged_into=p.id)))
	   `+suspectClause+`
	 ORDER BY (p.label=''), p.label, p.created_at`)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	items := make([]Person, 0)
	coverIDs := make([]string, 0)
	for rows.Next() {
		var item Person
		var coverRef string
		if err := rows.Scan(&item.ID, &item.Label, &item.UpdatedAt, &item.PhotoCount, &coverRef, &item.Suspect); err != nil {
			a.internal(w, err)
			return
		}
		// coverRef is "photo_id|bbox"; the box may legitimately be empty.
		if photoID, bbox, found := strings.Cut(coverRef, "|"); found {
			item.CoverPhotoID, item.CoverBBox = photoID, bbox
		}
		items = append(items, item)
		coverIDs = append(coverIDs, item.CoverPhotoID)
	}
	// The sharp layer is a portrait the server cropped from the original
	// photograph (portraits.go). The 480px tile is only the blurred stand-in that
	// fills the square until it arrives.
	thumbs := a.photoKeys(r, coverIDs, "thumb_key")
	for index := range items {
		if items[index].CoverPhotoID != "" {
			items[index].CoverURL = portraitURL(items[index].ID, items[index].CoverPhotoID, items[index].CoverBBox)
		}
		if key := thumbs[items[index].CoverPhotoID]; key != "" {
			items[index].CoverThumbURL, _ = a.store.SignRead(r.Context(), key, "")
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// photoKeys resolves a batch of photo ids to one object-key column, so a long
// roster does not become N+1 round trips.
func (a *API) photoKeys(r *http.Request, ids []string, column string) map[string]string {
	out := make(map[string]string, len(ids))
	unique := uniqueStrings(ids)
	if len(unique) == 0 {
		return out
	}
	// The column is one of two literals chosen by the caller, never user input.
	args := toArgs(unique)
	rows, err := a.db.QueryContext(r.Context(),
		`SELECT id,`+column+` FROM photos WHERE id IN (`+placeholders(len(unique))+`) AND deleted_at IS NULL`, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, key string
		if rows.Scan(&id, &key) == nil {
			out[id] = key
		}
	}
	return out
}

func (a *API) renamePerson(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Label *string `json:"label"`
		// CoverPhotoID is optional. When set, the roster crops that photo instead
		// of the best-scoring face, which is what a person does when the automatic
		// pick is a photo where only half of the face is visible.
		CoverPhotoID *string `json:"cover_photo_id"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	// Both fields are optional and independent: the viewer's "use as portrait"
	// sends only cover_photo_id, and the rename dialog sends only label. Treating
	// an absent field as "clear it" made setting a portrait erase the name, which
	// looked like the person had been lost.
	var label string
	if input.Label != nil {
		label = strings.TrimSpace(*input.Label)
		if len([]rune(label)) > 40 {
			writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
			return
		}
	}
	if input.Label == nil && input.CoverPhotoID == nil {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	personID := chi.URLParam(r, "personID")
	if input.CoverPhotoID != nil {
		photoID := strings.TrimSpace(*input.CoverPhotoID)
		// An empty string clears the choice and falls back to the automatic pick.
		// A non-empty one must be a photo this person actually appears in, or the
		// roster would crop a stranger's face and call it their portrait.
		if photoID != "" {
			var exists int
			if err := a.db.QueryRowContext(r.Context(),
				`SELECT COUNT(*) FROM photo_people pp JOIN people owner ON owner.id=pp.person_id
				 WHERE pp.photo_id=? AND (pp.person_id=? OR owner.merged_into=?)
				   AND pp.state!='rejected'`, photoID, personID, personID).Scan(&exists); err != nil {
				a.internal(w, err)
				return
			}
			if exists == 0 {
				writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
				return
			}
		}
		result, err := a.db.ExecContext(r.Context(),
			`UPDATE people SET cover_photo_id=?,updated_at=? WHERE id=? AND deleted_at IS NULL AND merged_into=''`,
			photoID, now(), personID)
		if err != nil {
			a.internal(w, err)
			return
		}
		if rowsAffected(result) == 0 {
			writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
			return
		}
	}
	if input.Label != nil {
		// Naming someone is a person saying "this one is real", which also settles
		// the bystander question: leaving the flag on would keep the person they just
		// named in the discard pile.
		result, err := a.db.ExecContext(r.Context(),
			`UPDATE people SET label=?,suspect=0,suspect_by='user',updated_at=? WHERE id=? AND deleted_at IS NULL AND merged_into=''`,
			label, now(), personID)
		if err != nil {
			a.internal(w, err)
			return
		}
		if rowsAffected(result) == 0 {
			writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"updated": true})
}

// keepPerson rescues a cluster the worker flagged as a bystander. Only the flag
// changes: the row, the links and the centroid stay exactly where they are, so
// the same face is still matched to this person next time.
func (a *API) keepPerson(w http.ResponseWriter, r *http.Request) {
	personID := chi.URLParam(r, "personID")
	result, err := a.db.ExecContext(r.Context(),
		// suspect_by is the part that makes this stick: without it the worker
		// recomputes the flag from similarity on its next cycle and the person's
		// answer silently disappears.
		`UPDATE people SET suspect=0,suspect_by='user',updated_at=? WHERE id=? AND deleted_at IS NULL AND merged_into=''`,
		now(), personID)
	if err != nil {
		a.internal(w, err)
		return
	}
	if rowsAffected(result) == 0 {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"updated": true})
}

// markPerson moves a cluster to the passers-by list. It is the inverse of
// keepPerson and, deliberately, not a deletion: the row keeps its links and the
// worker keeps its centroid, so the same face is recognised again rather than
// minting a fresh stranger every time it walks past the camera. Deleting instead
// would lose the centroid, and the next sighting would create a new person.
func (a *API) markPerson(w http.ResponseWriter, r *http.Request) {
	personID := chi.URLParam(r, "personID")
	result, err := a.db.ExecContext(r.Context(),
		`UPDATE people SET suspect=1,suspect_by='user',updated_at=? WHERE id=? AND deleted_at IS NULL AND merged_into=''`,
		now(), personID)
	if err != nil {
		a.internal(w, err)
		return
	}
	if rowsAffected(result) == 0 {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"updated": true})
}

// mergePerson folds `id` into `into`. Only a tombstone is written: the links
// stay where they are, so the operation is reversible and cannot lose a score,
// a rejection or a locked row.
func (a *API) mergePerson(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Into string `json:"into"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	source := chi.URLParam(r, "personID")
	target := strings.TrimSpace(input.Into)
	if source == "" || target == "" || source == target {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer tx.Rollback()

	// Both ends must be visible: merging into an absorbed person would create a
	// chain, and every count and filter assumes depth one.
	var keepLabel, keepCover, sourceLabel, sourceCover string
	if err := tx.QueryRowContext(r.Context(),
		`SELECT label,cover_photo_id FROM people WHERE id=? AND deleted_at IS NULL AND merged_into=''`, target).
		Scan(&keepLabel, &keepCover); err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}
	if err := tx.QueryRowContext(r.Context(),
		`SELECT label,cover_photo_id FROM people WHERE id=? AND deleted_at IS NULL AND merged_into=''`, source).
		Scan(&sourceLabel, &sourceCover); err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}

	// Everyone already folded into the source is re-pointed at the target, so a
	// chain can never form. The list is logged so an undo can put them back.
	flattened := make([]string, 0)
	rows, err := tx.QueryContext(r.Context(),
		`SELECT id FROM people WHERE merged_into=? AND deleted_at IS NULL`, source)
	if err != nil {
		a.internal(w, err)
		return
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			flattened = append(flattened, id)
		}
	}
	rows.Close()

	timestamp := now()
	for _, id := range flattened {
		if _, err := tx.ExecContext(r.Context(),
			`UPDATE people SET merged_into=?,updated_at=? WHERE id=?`, target, timestamp, id); err != nil {
			a.internal(w, err)
			return
		}
	}
	if keepLabel == "" {
		keepLabel = sourceLabel
	}
	if keepCover == "" {
		keepCover = sourceCover
	}
	if _, err := tx.ExecContext(r.Context(),
		`UPDATE people SET label=?,cover_photo_id=?,updated_at=? WHERE id=?`, keepLabel, keepCover, timestamp, target); err != nil {
		a.internal(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(),
		`UPDATE people SET merged_into=?,updated_at=? WHERE id=?`, target, timestamp, source); err != nil {
		a.internal(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(),
		`DELETE FROM people_links WHERE a=? OR b=? OR a=? OR b=?`, source, source, target, target); err != nil {
		a.internal(w, err)
		return
	}

	moved := 0
	if err := tx.QueryRowContext(r.Context(),
		`SELECT COUNT(DISTINCT photo_id) FROM photo_people WHERE person_id IN (SELECT id FROM people WHERE id=? OR merged_into=?)`,
		source, target).Scan(&moved); err != nil && err != sql.ErrNoRows {
		a.internal(w, err)
		return
	}
	ids := append([]string{source}, flattened...)
	encoded, _ := json.Marshal(ids)
	mergeID := newID()
	if _, err := tx.ExecContext(r.Context(),
		`INSERT INTO people_merge_log(id,merged_id,into_id,moved_rows,moved_ids,created_at) VALUES(?,?,?,?,?,?)`,
		mergeID, source, target, moved, string(encoded), timestamp); err != nil {
		a.internal(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"kept": target, "merged": source, "photos": moved, "merge_id": mergeID})
}

// undoMerge restores the absorbed person (and anyone folded into them) exactly
// as they were: the links were never moved, so clearing the tombstone is all it
// takes. Silent no-op rows are impossible because the ids came from the log.
func (a *API) undoMerge(w http.ResponseWriter, r *http.Request) {
	mergeID := chi.URLParam(r, "mergeID")
	var movedIDs string
	if err := a.db.QueryRowContext(r.Context(),
		`SELECT moved_ids FROM people_merge_log WHERE id=?`, mergeID).Scan(&movedIDs); err != nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}
	var ids []string
	if err := json.Unmarshal([]byte(movedIDs), &ids); err != nil || len(ids) == 0 {
		writeError(w, http.StatusConflict, "MERGE_NOT_UNDOABLE", T(r)("merge_not_undoable"))
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer tx.Rollback()
	timestamp := now()
	for _, id := range ids {
		if _, err := tx.ExecContext(r.Context(),
			`UPDATE people SET merged_into='',updated_at=? WHERE id=? AND deleted_at IS NULL`, timestamp, id); err != nil {
			a.internal(w, err)
			return
		}
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM people_merge_log WHERE id=?`, mergeID); err != nil {
		a.internal(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"restored": len(ids)})
}

// deletePerson removes a cluster the user does not want, together with anyone
// merged into it. The photos themselves are never touched: only the attribution
// rows go, exactly like removing a tag the user does not agree with.
func (a *API) deletePerson(w http.ResponseWriter, r *http.Request) {
	personID := chi.URLParam(r, "personID")
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer tx.Rollback()
	timestamp := now()
	if _, err := tx.ExecContext(r.Context(),
		`DELETE FROM photo_people WHERE person_id IN (SELECT id FROM people WHERE id=? OR merged_into=?)`,
		personID, personID); err != nil {
		a.internal(w, err)
		return
	}
	if _, err := tx.ExecContext(r.Context(),
		`UPDATE people SET deleted_at=?,merged_into='',updated_at=? WHERE merged_into=? AND deleted_at IS NULL`,
		timestamp, timestamp, personID); err != nil {
		a.internal(w, err)
		return
	}
	result, err := tx.ExecContext(r.Context(),
		`UPDATE people SET deleted_at=?,merged_into='',updated_at=? WHERE id=? AND deleted_at IS NULL`,
		timestamp, timestamp, personID)
	if err != nil {
		a.internal(w, err)
		return
	}
	if rowsAffected(result) == 0 {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}
	if err := tx.Commit(); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}
