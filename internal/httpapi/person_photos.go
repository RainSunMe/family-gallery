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
//   - hide: "this is them, but it is a bad photograph of them". The link stays a
//     link — the face keeps counting towards the person's average, so the
//     matcher does not forget a correct match — and only the page stops showing
//     it. Conflating hide with reject would make an unflattering frame vanish
//     from the cluster and come back later as a brand new stranger.
//
// None of these removes the photograph from the library, and none touches the row
// for the person it belongs to.

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
)

// hiddenLinkState is a photograph a person chose not to look at again. It is a
// presentation decision, not a membership one, which is why nothing about the
// person's centroid changes when it is written.
const hiddenLinkState = "hidden"

// validLinkState is the set of verdicts a human may write on one photograph.
// `suggested` is on the list so a mistake can be undone: restoring means "put
// this back in the machine's hands", not "confirm it".
func validLinkState(state string) bool {
	switch state {
	case "rejected", "confirmed", "suggested", hiddenLinkState:
		return true
	}
	return false
}

// lockedFor decides whether a verdict is final for the automated pass. Only a
// restored pair is left open, because that is the whole point of restoring it.
func lockedFor(state string) int {
	if state == "suggested" {
		return 0
	}
	return 1
}

// membershipChanged reports whether a verdict changes what the person's average
// is computed from. Hiding does not, and neither does restoring: the face was
// always this person's, the page just stopped showing it.
func membershipChanged(state string) bool {
	return state == "rejected" || state == "confirmed"
}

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
	if !validLinkState(state) {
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
	// Only a membership change invalidates the average. Hiding a photograph leaves
	// the arithmetic exactly as it was, and bumping the epoch for it would queue a
	// pointless full re-analysis of the person.
	if membershipChanged(state) {
		if err := bumpCentroidEpoch(r.Context(), tx, personID); err != nil {
			a.internal(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"updated": true})
}

// setPersonPhotosState applies one verdict to a whole selection.
//
// A bulk call, not a loop on the client: selecting twelve photographs and having
// one request per photograph means a half-applied verdict when the connection
// drops, and the page has no way to say which half. One transaction answers with
// one count.
func (a *API) setPersonPhotosState(w http.ResponseWriter, r *http.Request) {
	personID := chi.URLParam(r, "personID")
	var input struct {
		PhotoIDs []string `json:"photo_ids"`
		State    string   `json:"state"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	state := strings.TrimSpace(input.State)
	if !validLinkState(state) {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	ids := cleanIDs(input.PhotoIDs)
	if len(ids) == 0 {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", T(r)("invalid_request"))
		return
	}
	tx, err := a.db.BeginTx(r.Context(), nil)
	if err != nil {
		a.internal(w, err)
		return
	}
	defer tx.Rollback()
	timestamp := now()
	updated := 0
	for _, photoID := range ids {
		result, err := tx.ExecContext(r.Context(),
			`UPDATE photo_people SET state=?,origin='user',locked=?,updated_at=?
			  WHERE photo_id=?
			    AND person_id IN (SELECT id FROM people WHERE id=? OR merged_into=?)`,
			state, lockedFor(state), timestamp, photoID, personID, personID)
		if err != nil {
			a.internal(w, err)
			return
		}
		// One stale id in a selection is not a reason to fail the whole verdict; a
		// photograph trashed in another tab should not block the other eleven.
		updated += rowsAffected(result)
	}
	if updated == 0 {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}
	if membershipChanged(state) {
		if err := bumpCentroidEpoch(r.Context(), tx, personID); err != nil {
			a.internal(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		a.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updated": true, "count": updated})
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
	moved, err := moveLink(r.Context(), tx, sourceID, targetID, photoID, timestamp)
	if err != nil {
		a.internal(w, err)
		return
	}
	if moved == 0 {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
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

// movePersonPhotos re-files a whole selection under a different person. Same
// reasoning as the bulk verdict above: one transaction, one count, instead of N
// requests that can stop halfway.
func (a *API) movePersonPhotos(w http.ResponseWriter, r *http.Request) {
	sourceID := chi.URLParam(r, "personID")
	var input struct {
		PhotoIDs []string `json:"photo_ids"`
		PersonID string   `json:"person_id"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	targetID := strings.TrimSpace(input.PersonID)
	ids := cleanIDs(input.PhotoIDs)
	if targetID == "" || targetID == sourceID || len(ids) == 0 {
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
	moved := 0
	for _, photoID := range ids {
		count, err := moveLink(r.Context(), tx, sourceID, targetID, photoID, timestamp)
		if err != nil {
			a.internal(w, err)
			return
		}
		moved += count
	}
	if moved == 0 {
		writeError(w, http.StatusNotFound, "NOT_FOUND", T(r)("not_found"))
		return
	}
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
	writeJSON(w, http.StatusOK, map[string]any{"updated": true, "count": moved})
}

// moveLink is the two writes that make a move, with no transaction of their own
// so a caller can put many of them in one. It reports how many source rows it
// actually found: zero means the pair was never linked, which the handler turns
// into a 404 rather than a silent no-op.
func moveLink(ctx context.Context, tx *sql.Tx, sourceID, targetID, photoID, timestamp string) (int, error) {
	result, err := tx.ExecContext(ctx,
		`UPDATE photo_people SET state='rejected',origin='user',locked=1,updated_at=?
		  WHERE photo_id=?
		    AND person_id IN (SELECT id FROM people WHERE id=? OR merged_into=?)`,
		timestamp, photoID, sourceID, sourceID)
	if err != nil {
		return 0, err
	}
	if rowsAffected(result) == 0 {
		return 0, nil
	}
	// The box, frontalness and cover score travel with the face: they describe
	// this detection, not this cluster, so the target inherits a portrait it can
	// actually crop instead of a naked id it would have to re-measure.
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO photo_people(photo_id,person_id,origin,state,score,bbox,frontal,cover_score,locked,updated_at)
		 SELECT ?,?,'user','confirmed',1,bbox,frontal,cover_score,1,?
		   FROM photo_people
		  WHERE photo_id=? AND person_id IN (SELECT id FROM people WHERE id=? OR merged_into=?)
		 ON CONFLICT(photo_id,person_id) DO UPDATE SET
		   state='confirmed',origin='user',locked=1,updated_at=excluded.updated_at`,
		photoID, targetID, timestamp, photoID, sourceID, sourceID); err != nil {
		return 0, err
	}
	return 1, nil
}

// cleanIDs trims, drops empties and removes duplicates while keeping the
// caller's order, so a client that sends the same id twice does not make the
// handler write the same row twice.
func cleanIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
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
