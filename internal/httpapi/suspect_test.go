package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func suspectRouter(api *API) http.Handler {
	router := chi.NewRouter()
	router.Post("/people/{personID}/mark", api.markPerson)
	router.Post("/people/{personID}/keep", api.keepPerson)
	return router
}

func suspectState(t *testing.T, api *API, personID string) (int, string) {
	t.Helper()
	var suspect int
	var by string
	if err := api.db.QueryRow(`SELECT suspect,suspect_by FROM people WHERE id=?`, personID).Scan(&suspect, &by); err != nil {
		t.Fatalf("read suspect: %v", err)
	}
	return suspect, by
}

// The bug this fixes: a person marked a cluster as a passer-by, and a minute
// later it was back on the roster because the worker recomputed the flag from
// similarity alone. A human looked at the photograph; the rule looked at a number.
func TestManualMarkIsRecordedAsTheUserAndSurvivesTheWorker(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,updated_at)
		VALUES('ph1','pe1','ai','suggested',0.9,'t')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	recorder := httptest.NewRecorder()
	suspectRouter(api).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/people/pe1/mark", strings.NewReader("{}")))
	if recorder.Code != http.StatusOK {
		t.Fatalf("mark status %d", recorder.Code)
	}
	if suspect, by := suspectState(t, api, "pe1"); suspect != 1 || by != "user" {
		t.Fatalf("suspect=%d by=%q, want 1 and user", suspect, by)
	}

	// The worker now reports the opposite verdict, which is exactly what used to
	// undo the mark.
	if code := callResults(t, api, `{"version":"v3","strangers":[{"person_id":"pe1","suspect":false}]}`); code != http.StatusOK {
		t.Fatalf("results status %d", code)
	}
	if suspect, by := suspectState(t, api, "pe1"); suspect != 1 || by != "user" {
		t.Fatalf("a worker verdict undid the mark: suspect=%d by=%q", suspect, by)
	}
}

// The other direction matters just as much: "not a passer-by" must not be
// re-flagged a cycle later either.
func TestManualRescueSurvivesTheWorker(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`UPDATE people SET suspect=1,suspect_by='ai' WHERE id='pe1'`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	recorder := httptest.NewRecorder()
	suspectRouter(api).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/people/pe1/keep", strings.NewReader("{}")))
	if recorder.Code != http.StatusOK {
		t.Fatalf("keep status %d", recorder.Code)
	}
	if suspect, by := suspectState(t, api, "pe1"); suspect != 0 || by != "user" {
		t.Fatalf("suspect=%d by=%q", suspect, by)
	}
	if code := callResults(t, api, `{"version":"v3","strangers":[{"person_id":"pe1","suspect":true}]}`); code != http.StatusOK {
		t.Fatalf("results status %d", code)
	}
	if suspect, _ := suspectState(t, api, "pe1"); suspect != 0 {
		t.Fatalf("a worker verdict re-flagged a rescued person")
	}
}

// A worker-set flag stays the worker's to change, or the rule could never correct
// itself as names are added.
func TestWorkerCanStillReviseItsOwnVerdict(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPerson(t, api, "pe1")
	if code := callResults(t, api, `{"version":"v3","strangers":[{"person_id":"pe1","suspect":true}]}`); code != http.StatusOK {
		t.Fatalf("first status %d", code)
	}
	if suspect, by := suspectState(t, api, "pe1"); suspect != 1 || by != "ai" {
		t.Fatalf("suspect=%d by=%q", suspect, by)
	}
	if code := callResults(t, api, `{"version":"v3","strangers":[{"person_id":"pe1","suspect":false}]}`); code != http.StatusOK {
		t.Fatalf("second status %d", code)
	}
	if suspect, _ := suspectState(t, api, "pe1"); suspect != 0 {
		t.Fatalf("the worker could not take back its own flag")
	}
}

// Naming a person is also a human answer about the cluster, so the worker must
// not flag them afterwards either.
func TestNamingClearsAndLocksTheBystanderFlag(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`UPDATE people SET suspect=1,suspect_by='ai' WHERE id='pe1'`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	recorder := httptest.NewRecorder()
	router := chi.NewRouter()
	router.Patch("/people/{personID}", api.renamePerson)
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPatch, "/people/pe1", strings.NewReader(`{"label":"Grandma"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("rename status %d", recorder.Code)
	}
	if suspect, by := suspectState(t, api, "pe1"); suspect != 0 || by != "user" {
		t.Fatalf("suspect=%d by=%q", suspect, by)
	}
}
