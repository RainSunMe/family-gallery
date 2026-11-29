package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func personPhotoRouter(api *API) http.Handler {
	router := chi.NewRouter()
	router.Get("/people/{personID}/links", api.personLinks)
	router.Put("/people/{personID}/photos/{photoID}", api.setPersonLinkState)
	router.Post("/people/{personID}/photos/{photoID}/move", api.movePersonPhoto)
	return router
}

func seedLink(t *testing.T, api *API, photoID, personID string, score float64) {
	t.Helper()
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,bbox,frontal,cover_score,updated_at)
		VALUES(?,?,'ai','suggested',?,'0.1,0.1,0.2,0.2',0,0,'t')`, photoID, personID, score); err != nil {
		t.Fatalf("seed link: %v", err)
	}
}

func epochOf(t *testing.T, api *API, personID string) int {
	t.Helper()
	var epoch int
	if err := api.db.QueryRow(`SELECT centroid_epoch FROM people WHERE id=?`, personID).Scan(&epoch); err != nil {
		t.Fatalf("read epoch: %v", err)
	}
	return epoch
}

// The complaint this feature exists for: one person's cluster holding faces that
// belong to somebody else, with no way to say so.
func TestRejectingOnePhotoFromAPerson(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "ph2", "2026-01-01T00:00:02Z")
	seedPerson(t, api, "pe1")
	seedLink(t, api, "ph1", "pe1", 0.85)
	seedLink(t, api, "ph2", "pe1", 0.33)

	recorder := httptest.NewRecorder()
	personPhotoRouter(api).ServeHTTP(recorder, httptest.NewRequest(
		http.MethodPut, "/people/pe1/photos/ph2", strings.NewReader(`{"state":"rejected"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}

	var state, origin string
	var locked int
	if err := api.db.QueryRow(`SELECT state,origin,locked FROM photo_people WHERE photo_id='ph2' AND person_id='pe1'`).
		Scan(&state, &origin, &locked); err != nil {
		t.Fatalf("read row: %v", err)
	}
	// Locked matters as much as the state: an unlocked row is overwritten by the
	// next automated pass, which would undo the correction within the minute.
	if state != "rejected" || origin != "user" || locked != 1 {
		t.Fatalf("state=%q origin=%q locked=%d", state, origin, locked)
	}
	// The other photograph is untouched.
	var kept string
	if err := api.db.QueryRow(`SELECT state FROM photo_people WHERE photo_id='ph1' AND person_id='pe1'`).Scan(&kept); err != nil {
		t.Fatalf("read kept: %v", err)
	}
	if kept != "suggested" {
		t.Fatalf("the other link changed to %q", kept)
	}
}

// The average cannot have a face subtracted from it, so a correction has to make
// the worker recompute it. Without the epoch bump the same friends keep being
// pulled back in, and the person has to reject them again on every pass.
func TestCorrectingALinkMarksTheCentroidStale(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	seedLink(t, api, "ph1", "pe1", 0.33)

	before := epochOf(t, api, "pe1")
	recorder := httptest.NewRecorder()
	personPhotoRouter(api).ServeHTTP(recorder, httptest.NewRequest(
		http.MethodPut, "/people/pe1/photos/ph1", strings.NewReader(`{"state":"rejected"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d", recorder.Code)
	}
	if after := epochOf(t, api, "pe1"); after <= before {
		t.Fatalf("epoch stayed at %d, the worker would keep the stale average", after)
	}
}

// Saying "this photo is that friend instead" has to move it in one step. A
// half-applied move leaves the face belonging to both people, or to neither.
func TestMovingAPhotoToAnotherPerson(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	seedPerson(t, api, "pe2")
	seedLink(t, api, "ph1", "pe1", 0.33)

	recorder := httptest.NewRecorder()
	personPhotoRouter(api).ServeHTTP(recorder, httptest.NewRequest(
		http.MethodPost, "/people/pe1/photos/ph1/move", strings.NewReader(`{"person_id":"pe2"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}

	// Gone from the source, present and confirmed on the target.
	var sourceState string
	if err := api.db.QueryRow(`SELECT state FROM photo_people WHERE photo_id='ph1' AND person_id='pe1'`).Scan(&sourceState); err != nil {
		t.Fatalf("read source: %v", err)
	}
	if sourceState != "rejected" {
		t.Fatalf("source state = %q", sourceState)
	}
	var targetState string
	var targetLocked int
	if err := api.db.QueryRow(`SELECT state,locked FROM photo_people WHERE photo_id='ph1' AND person_id='pe2'`).
		Scan(&targetState, &targetLocked); err != nil {
		t.Fatalf("read target: %v", err)
	}
	if targetState != "confirmed" || targetLocked != 1 {
		t.Fatalf("target state=%q locked=%d", targetState, targetLocked)
	}
	// Both averages are now wrong in opposite directions.
	for _, id := range []string{"pe1", "pe2"} {
		if epochOf(t, api, id) == 0 {
			t.Fatalf("%s epoch was not bumped", id)
		}
	}
}

// The links listing is what lets the interface flag the uncertain photographs, so
// it has to report the band the matcher used rather than a re-derived guess.
func TestPersonLinksReportConfidence(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "good", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "weak", "2026-01-01T00:00:02Z")
	seedPerson(t, api, "pe1")
	seedLink(t, api, "good", "pe1", 0.85)
	seedLink(t, api, "weak", "pe1", 0.33)

	recorder := httptest.NewRecorder()
	personPhotoRouter(api).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/people/pe1/links", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d", recorder.Code)
	}
	var body struct {
		Items []linkState `json:"items"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	byID := map[string]linkState{}
	for _, item := range body.Items {
		byID[item.PhotoID] = item
	}
	if !byID["good"].Confident {
		t.Fatalf("a 0.85 match was reported as uncertain")
	}
	if byID["weak"].Confident {
		t.Fatalf("a 0.33 match was reported as confident")
	}
}

// The HTTP layer keeps its own copy of the confident threshold so it does not
// depend on the worker's packages. Two copies drift; this keeps them honest.
func TestHighSimilarityMatchesTheWorkerThreshold(t *testing.T) {
	source, err := os.ReadFile(filepath.Join("..", "analysis", "face.go"))
	if err != nil {
		t.Skipf("cannot read the analysis package: %v", err)
	}
	if !strings.Contains(string(source), "HighSimilarity = 0.45") {
		t.Fatalf("analysis.HighSimilarity changed; update httpapi.highSimilarity to match")
	}
	if highSimilarity != 0.45 {
		t.Fatalf("httpapi.highSimilarity = %v", highSimilarity)
	}
}

// A bad state value must not silently become a rejection.
func TestRejectingRejectsAnUnknownState(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	seedLink(t, api, "ph1", "pe1", 0.5)

	for _, body := range []string{`{"state":"deleted"}`, `{"state":""}`, `{}`} {
		recorder := httptest.NewRecorder()
		personPhotoRouter(api).ServeHTTP(recorder, httptest.NewRequest(
			http.MethodPut, "/people/pe1/photos/ph1", strings.NewReader(body)))
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("%s gave %d, want 400", body, recorder.Code)
		}
	}
	var state string
	if err := api.db.QueryRow(`SELECT state FROM photo_people WHERE photo_id='ph1' AND person_id='pe1'`).Scan(&state); err != nil {
		t.Fatalf("read: %v", err)
	}
	if state != "suggested" {
		t.Fatalf("state changed to %q", state)
	}
}

// The roster shows a merged person's photographs under the person they were
// merged into, so a correction made on that page has to resolve to the row that
// actually exists — the absorbed one. Matching only the visible id returned 404
// for every photograph that arrived through a merge.
func TestCorrectingAPhotoThatArrivedThroughAMerge(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "keep")
	seedPerson(t, api, "absorbed")
	if _, err := api.db.Exec(`UPDATE people SET merged_into='keep' WHERE id='absorbed'`); err != nil {
		t.Fatalf("tombstone: %v", err)
	}
	// The link still points at the absorbed row; merging never moves rows.
	seedLink(t, api, "ph1", "absorbed", 0.33)

	recorder := httptest.NewRecorder()
	personPhotoRouter(api).ServeHTTP(recorder, httptest.NewRequest(
		http.MethodPut, "/people/keep/photos/ph1", strings.NewReader(`{"state":"rejected"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}
	var state string
	if err := api.db.QueryRow(`SELECT state FROM photo_people WHERE photo_id='ph1' AND person_id='absorbed'`).Scan(&state); err != nil {
		t.Fatalf("read: %v", err)
	}
	if state != "rejected" {
		t.Fatalf("state = %q", state)
	}
	// The epoch belongs to the person whose average actually contains the face.
	if epochOf(t, api, "keep") == 0 {
		t.Fatalf("the visible person's average was not marked stale")
	}
}

// Moving a photograph that arrived through a merge has to copy from the row that
// exists, or the target link is created with empty geometry and no cover score.
func TestMovingAPhotoThatArrivedThroughAMerge(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "keep")
	seedPerson(t, api, "absorbed")
	seedPerson(t, api, "target")
	if _, err := api.db.Exec(`UPDATE people SET merged_into='keep' WHERE id='absorbed'`); err != nil {
		t.Fatalf("tombstone: %v", err)
	}
	seedLink(t, api, "ph1", "absorbed", 0.33)

	recorder := httptest.NewRecorder()
	personPhotoRouter(api).ServeHTTP(recorder, httptest.NewRequest(
		http.MethodPost, "/people/keep/photos/ph1/move", strings.NewReader(`{"person_id":"target"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}
	var bbox, state string
	if err := api.db.QueryRow(`SELECT bbox,state FROM photo_people WHERE photo_id='ph1' AND person_id='target'`).
		Scan(&bbox, &state); err != nil {
		t.Fatalf("read target: %v", err)
	}
	if bbox == "" || state != "confirmed" {
		t.Fatalf("target bbox=%q state=%q, want the source geometry carried over", bbox, state)
	}
}

// The integration listing is what the worker reads every cycle, and a column
// added to the query without its Scan destination took the whole endpoint down
// with a 500 that no test noticed. This pins the shape of the row.
func TestIntegrationPeopleReportsTheEpoch(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`UPDATE people SET label='Grandma', centroid_epoch=6 WHERE id='pe1'`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	recorder := httptest.NewRecorder()
	api.integrationPeople(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/integrations/people", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Items []struct {
			ID            string `json:"id"`
			Label         string `json:"label"`
			Suspect       bool   `json:"suspect"`
			CentroidEpoch int    `json:"centroid_epoch"`
			SuspectBy     string `json:"suspect_by"`
		} `json:"items"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Items) != 1 {
		t.Fatalf("got %d people", len(body.Items))
	}
	if body.Items[0].Label != "Grandma" || body.Items[0].CentroidEpoch != 6 {
		t.Fatalf("row = %+v", body.Items[0])
	}
	// The worker needs this to know a decision is not its to revisit. It was
	// selected but not scanned once already, which took the endpoint down.
	if _, err := api.db.Exec(`UPDATE people SET suspect_by='user' WHERE id='pe1'`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	recorder = httptest.NewRecorder()
	api.integrationPeople(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/integrations/people", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("second status %d", recorder.Code)
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Items[0].SuspectBy != "user" {
		t.Fatalf("suspect_by = %q, want it carried through", body.Items[0].SuspectBy)
	}
}
