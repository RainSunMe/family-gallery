package httpapi

import (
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
