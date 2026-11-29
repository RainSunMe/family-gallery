package httpapi

// Correcting a cluster by hand, one photograph at a time.
//
// The automated pass has one failure mode that a human can see instantly and the
// machine cannot: a cluster that is one real person plus a handful of people who
// merely resemble them. The match score says so — everything below the confident
// band is a question, not an answer — but until now there was no way to answer it,
// so the cluster could only be named or thrown away whole.
//
// Two operations fix that, and they are deliberately separate from deleting a
// person:
//
//   - reject: "this photograph is not them". The pair is marked rejected, which
//     every later automated pass honours, so the same face is not proposed again.
//   - move: "this photograph is that other person". One transaction, because a
//     half-applied move would leave the face belonging to both or neither.
//
// Neither removes the photograph from the library, and neither touches the row
// for the person it belongs to.

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

// linkState is one photograph's membership in one person, as the interface needs
// it: enough to mark the uncertain ones and to show what a click would change.
type linkState struct {
	PhotoID string  `json:"photo_id"`
	State   string  `json:"state"`
	Score   float64 `json:"score"`
	// Confident is the worker's own verdict on this pair, not a UI guess: it is
	// the band the matcher reported. The interface uses it to flag the pairs a
	// human should look at first.
	Confident bool `json:"confident"`
}

// highSimilarity mirrors analysis.HighSimilarity. The two are kept in step by the
// test next to this file rather than by importing the analysis package into the
// HTTP layer, which would make the main server depend on worker-only code.
const highSimilarity = 0.45

func (a *API) personLinks(w http.ResponseWriter, r *http.Request) {
	personID := chi.URLParam(r, "personID")
	rows, err := a.db.QueryContext(r.Context(),
		`SELECT pp.photo_id,pp.state,pp.score FROM photo_people pp
		   JOIN people owner ON owner.id=pp.person_id
		   JOIN photos ph ON ph.id=pp.photo_id
		  WHERE (pp.person_id=? OR owner.merged_into=?) AND ph.deleted_at IS NULL`,
		personID, personID)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer rows.Close()
	items := make([]linkState, 0, 64)
	for rows.Next() {
		var item linkState
		if err := rows.Scan(&item.PhotoID, &item.State, &item.Score); err != nil {
			a.internal(w, err)
			return
		}
		// A confirmed pair is confident by definition: a person said so.
		item.Confident = item.Score >= highSimilarity || item.State == "confirmed"
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// setPersonLinkState marks one photograph as belonging to this person or not.
//
// The epoch bump is what makes the change stick. The worker keeps an average of
// the faces it has filed here, and an average cannot have a face subtracted from
// it; without the bump the rejected face stays part of the arithmetic and keeps
// attracting the same friends into the cluster.
func (a *API) setPersonLinkState(w http.ResponseWriter, r *http.Request) {
	personID := chi.URLParam(r, "personID")
	photoID := chi.URLParam(r, "photoID")
	var input struct {
		State string `json:"state"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	state := strings.TrimSpace(input.State)
	if state != "rejected" && state != "confirmed" {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer tx.Rollback()
	// A human answer outranks the worker: locked stops the next automated pass
	// from overwriting the state, and origin records who decided.
	// The row may belong to a person absorbed into this one. The roster reaches
	// those rows through the tombstone and shows their photographs, so a click on
	// one of them has to resolve to the row that actually exists.
	result, err := tx.ExecContext(r.Context(),
		`UPDATE photo_people SET state=?,origin='user',locked=1,updated_at=?
		  WHERE photo_id=?
		    AND person_id IN (SELECT id FROM people WHERE id=? OR merged_into=?)`,
		state, now(), photoID, personID, personID)
	if err != nil {
		a.internal(w, err)
		return
	}
	if rowsAffected(result) == 0 {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}
	if err := bumpCentroidEpoch(r.Context(), tx, personID); err != nil {
		a.internal(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"updated": true})
}

// movePersonPhoto re-files one photograph under a different person.
//
// Both halves happen together: the face is rejected here and confirmed there, with
// the target link locked so no later pass can undo a statement a human made.
func (a *API) movePersonPhoto(w http.ResponseWriter, r *http.Request) {
	sourceID := chi.URLParam(r, "personID")
	photoID := chi.URLParam(r, "photoID")
	var input struct {
		PersonID string `json:"person_id"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	targetID := strings.TrimSpace(input.PersonID)
	if targetID == "" || targetID == sourceID {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer tx.Rollback()

	var live int
	if err := tx.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM people WHERE id=? AND deleted_at IS NULL AND merged_into=''`,
		targetID).Scan(&live); err != nil {
		a.internal(w, err)
		return
	}
	if live == 0 {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}

	timestamp := now()
	result, err := tx.ExecContext(r.Context(),
		`UPDATE photo_people SET state='rejected',origin='user',locked=1,updated_at=?
		  WHERE photo_id=?
		    AND person_id IN (SELECT id FROM people WHERE id=? OR merged_into=?)`,
		timestamp, photoID, sourceID, sourceID)
	if err != nil {
		a.internal(w, err)
		return
	}
	if rowsAffected(result) == 0 {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}
	if _, err := tx.ExecContext(r.Context(),
		`INSERT INTO photo_people(photo_id,person_id,origin,state,score,bbox,frontal,cover_score,locked,updated_at)
		 SELECT ?,?,'user','confirmed',1,bbox,frontal,cover_score,1,?
		   FROM photo_people
		  WHERE photo_id=? AND person_id IN (SELECT id FROM people WHERE id=? OR merged_into=?)
		 ON CONFLICT(photo_id,person_id) DO UPDATE SET
		   state='confirmed',origin='user',locked=1,updated_at=excluded.updated_at`,
		photoID, targetID, timestamp, photoID, sourceID, sourceID); err != nil {
		a.internal(w, err)
		return
	}
	// The face moves out of one average and into another, so both have to be
	// recomputed; only bumping the source would leave the target's average blind
	// to the face it just gained.
	if err := bumpCentroidEpoch(r.Context(), tx, sourceID); err != nil {
		a.internal(w, err)
		return
	}
	if err := bumpCentroidEpoch(r.Context(), tx, targetID); err != nil {
		a.internal(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"updated": true})
}

// bumpCentroidEpoch marks one person's average as stale, inside the caller's
// transaction so the flag cannot be written without the link change that caused
// it.
func bumpCentroidEpoch(ctx context.Context, tx *sql.Tx, personID string) error {
	_, err := tx.ExecContext(ctx,
		`UPDATE people SET centroid_epoch=centroid_epoch+1,updated_at=? WHERE id=?`,
		now(), personID)
	return err
}
