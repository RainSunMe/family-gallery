package httpapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
)

func personRouter(api *API) http.Handler {
	router := chi.NewRouter()
	router.Patch("/people/{personID}", api.renamePerson)
	return router
}

// A portrait override must be a photo this person actually appears in, or the
// roster would crop a stranger's face and present it as their portrait.
func TestPersonCoverRejectsAForeignPhoto(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph-mine", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "ph-other", "2026-01-01T00:00:02Z")
	seedPerson(t, api, "pe1")
	seedPerson(t, api, "pe2")
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,updated_at) VALUES
		('ph-mine','pe1','ai','suggested',0.9,'t'),('ph-other','pe2','ai','suggested',0.9,'t')`); err != nil {
		t.Fatalf("seed links: %v", err)
	}
	router := personRouter(api)

	body := `{"label":"Grandma","cover_photo_id":"ph-other"}`
	request := httptest.NewRequest(http.MethodPatch, "/people/pe1", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400 for a photo of someone else", recorder.Code)
	}

	// The rejected call must not have half-applied the rename either.
	var label string
	if err := api.db.QueryRow(`SELECT label FROM people WHERE id='pe1'`).Scan(&label); err != nil {
		t.Fatalf("read label: %v", err)
	}
	if label != "" {
		t.Fatalf("label = %q, want unchanged", label)
	}
}

func TestPersonCoverAcceptsTheirOwnPhoto(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,updated_at) VALUES('ph1','pe1','ai','suggested',0.9,'t')`); err != nil {
		t.Fatalf("seed links: %v", err)
	}
	body := `{"label":"Grandma","cover_photo_id":"ph1"}`
	request := httptest.NewRequest(http.MethodPatch, "/people/pe1", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	personRouter(api).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}
	var label, cover string
	if err := api.db.QueryRow(`SELECT label,cover_photo_id FROM people WHERE id='pe1'`).Scan(&label, &cover); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if label != "Grandma" || cover != "ph1" {
		t.Fatalf("label=%q cover=%q", label, cover)
	}
}

// A rejected match is not a portrait: the person said it is not them.
func TestPersonCoverIgnoresARejectedLink(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,updated_at) VALUES('ph1','pe1','ai','rejected',0.5,'t')`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	body := `{"label":"Grandma","cover_photo_id":"ph1"}`
	request := httptest.NewRequest(http.MethodPatch, "/people/pe1", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	personRouter(api).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", recorder.Code)
	}
}

// The viewer's "use as portrait" sends only cover_photo_id. Treating the absent
// label as "clear it" wiped the name, which in the interface looks like the
// person vanished from the roster and got replaced by an unnamed stranger.
func TestSetPersonCoverKeepsTheName(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`UPDATE people SET label='Grandma' WHERE id='pe1'`); err != nil {
		t.Fatalf("seed label: %v", err)
	}
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,updated_at) VALUES('ph1','pe1','ai','suggested',0.9,'t')`); err != nil {
		t.Fatalf("seed links: %v", err)
	}
	body := `{"cover_photo_id":"ph1"}`
	request := httptest.NewRequest(http.MethodPatch, "/people/pe1", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	personRouter(api).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}
	var label, cover string
	if err := api.db.QueryRow(`SELECT label,cover_photo_id FROM people WHERE id='pe1'`).Scan(&label, &cover); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if label != "Grandma" {
		t.Fatalf("label = %q, want the name preserved", label)
	}
	if cover != "ph1" {
		t.Fatalf("cover = %q, want ph1", cover)
	}
}

// The rename dialog sends only a label; it must not wipe a chosen portrait.
func TestRenameKeepsTheChosenPortrait(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`UPDATE people SET cover_photo_id='ph1' WHERE id='pe1'`); err != nil {
		t.Fatalf("seed cover: %v", err)
	}
	body := `{"label":"Grandma"}`
	request := httptest.NewRequest(http.MethodPatch, "/people/pe1", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	personRouter(api).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}
	var label, cover string
	if err := api.db.QueryRow(`SELECT label,cover_photo_id FROM people WHERE id='pe1'`).Scan(&label, &cover); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if label != "Grandma" || cover != "ph1" {
		t.Fatalf("label=%q cover=%q", label, cover)
	}
}

// An empty PATCH is a client bug, not "delete everything".
func TestPatchPersonWithoutFieldsIsRejected(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPerson(t, api, "pe1")
	request := httptest.NewRequest(http.MethodPatch, "/people/pe1", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	personRouter(api).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", recorder.Code)
	}
}

// Naming someone settles the bystander question: leaving the flag on would keep
// the person just named in the discard pile.
func TestNamingAPersonClearsTheStrangerFlag(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`UPDATE people SET suspect=1 WHERE id='pe1'`); err != nil {
		t.Fatalf("seed flag: %v", err)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPatch, "/people/pe1", strings.NewReader(`{"label":"Grandma"}`))
	request.Header.Set("Content-Type", "application/json")
	personRouter(api).ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}
	var suspect int
	if err := api.db.QueryRow(`SELECT suspect FROM people WHERE id='pe1'`).Scan(&suspect); err != nil {
		t.Fatalf("read flag: %v", err)
	}
	if suspect != 0 {
		t.Fatalf("suspect = %d, want the flag cleared", suspect)
	}
}

// The worker may not flag a named person, however low the similarity: a name is a
// human saying "this is real".
func TestWorkerCannotFlagANamedPerson(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`UPDATE people SET label='Grandma' WHERE id='pe1'`); err != nil {
		t.Fatalf("seed label: %v", err)
	}
	if code := callResults(t, api, `{"version":"v4","strangers":[{"person_id":"pe1","suspect":true}]}`); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	var suspect int
	if err := api.db.QueryRow(`SELECT suspect FROM people WHERE id='pe1'`).Scan(&suspect); err != nil {
		t.Fatalf("read flag: %v", err)
	}
	if suspect != 0 {
		t.Fatalf("a named person was flagged")
	}
}

// The flag can be set and cleared, and clearing it is what "not a passer-by" does.
func TestStrangerFlagRoundTrip(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,bbox,updated_at) VALUES('ph1','pe1','ai','suggested',0.5,'0.1,0.1,0.2,0.2','t')`); err != nil {
		t.Fatalf("seed link: %v", err)
	}
	if code := callResults(t, api, `{"version":"v4","strangers":[{"person_id":"pe1","suspect":true}]}`); code != http.StatusOK {
		t.Fatalf("set status %d", code)
	}
	var suspect int
	if err := api.db.QueryRow(`SELECT suspect FROM people WHERE id='pe1'`).Scan(&suspect); err != nil {
		t.Fatalf("read: %v", err)
	}
	if suspect != 1 {
		t.Fatalf("suspect = %d, want 1", suspect)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/people/pe1/keep", nil)
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("personID", "pe1")
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
	api.keepPerson(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("keep status %d body %s", recorder.Code, recorder.Body.String())
	}
	if err := api.db.QueryRow(`SELECT suspect FROM people WHERE id='pe1'`).Scan(&suspect); err != nil {
		t.Fatalf("re-read: %v", err)
	}
	if suspect != 0 {
		t.Fatalf("suspect = %d after keeping, want 0", suspect)
	}
}

// The roster hides bystanders; the separate listing shows only them.
func TestStrangerListingIsSeparateFromTheRoster(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "ph2", "2026-01-01T00:00:02Z")
	seedPerson(t, api, "family")
	seedPerson(t, api, "passer")
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,bbox,updated_at) VALUES
		('ph1','family','ai','suggested',0.9,'0.1,0.1,0.2,0.2','t'),
		('ph2','passer','ai','suggested',0.5,'0.2,0.2,0.1,0.1','t')`); err != nil {
		t.Fatalf("seed links: %v", err)
	}
	if _, err := api.db.Exec(`UPDATE people SET label='Grandma' WHERE id='family'`); err != nil {
		t.Fatalf("name: %v", err)
	}
	if code := callResults(t, api, `{"version":"v4","strangers":[{"person_id":"passer","suspect":true}]}`); code != http.StatusOK {
		t.Fatalf("flag status %d", code)
	}

	roster := httptest.NewRecorder()
	api.listPeople(roster, httptest.NewRequest(http.MethodGet, "/api/v1/people", nil))
	if roster.Code != http.StatusOK {
		t.Fatalf("roster status %d", roster.Code)
	}
	var body struct {
		Items []Person `json:"items"`
	}
	if err := json.Unmarshal(roster.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(body.Items) != 1 || body.Items[0].ID != "family" {
		t.Fatalf("roster = %+v, want only the named person", body.Items)
	}

	listing := httptest.NewRecorder()
	api.listPeople(listing, httptest.NewRequest(http.MethodGet, "/api/v1/people?include=suspect", nil))
	if err := json.Unmarshal(listing.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode listing: %v", err)
	}
	if len(body.Items) != 1 || body.Items[0].ID != "passer" {
		t.Fatalf("suspect listing = %+v, want only the passer-by", body.Items)
	}
}

// "Delete" on a person page is really "move to possibly passers-by": the row, the
// links and therefore the centroid stay, so the same face is recognised again
// instead of minting a fresh stranger on its next appearance. The opposite (a real
// DELETE) is still reachable from the API for an admin, and is tested by the
// requirement that this one is not it.
func TestMarkPersonKeepsTheLinks(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,bbox,updated_at) VALUES('ph1','pe1','ai','suggested',0.9,'0.1,0.1,0.2,0.2','t')`); err != nil {
		t.Fatalf("seed links: %v", err)
	}
	router := chi.NewRouter()
	router.Post("/people/{personID}/mark", api.markPerson)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/people/pe1/mark", strings.NewReader("{}")))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}

	var suspect int
	if err := api.db.QueryRow(`SELECT suspect FROM people WHERE id='pe1'`).Scan(&suspect); err != nil {
		t.Fatalf("read person: %v", err)
	}
	if suspect != 1 {
		t.Fatalf("suspect = %d, want 1", suspect)
	}
	// The part that makes this reversible and keeps the face recognisable.
	var links int
	if err := api.db.QueryRow(`SELECT COUNT(*) FROM photo_people WHERE person_id='pe1'`).Scan(&links); err != nil {
		t.Fatalf("count links: %v", err)
	}
	if links != 1 {
		t.Fatalf("links = %d, want the row kept", links)
	}
	var deleted sql.NullString
	if err := api.db.QueryRow(`SELECT deleted_at FROM people WHERE id='pe1'`).Scan(&deleted); err != nil {
		t.Fatalf("read deleted_at: %v", err)
	}
	if deleted.Valid && deleted.String != "" {
		t.Fatalf("deleted_at = %q, want the row not deleted", deleted.String)
	}
}
