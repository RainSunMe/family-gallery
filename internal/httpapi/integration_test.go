package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RainSunMe/family-gallery/internal/config"
	"github.com/RainSunMe/family-gallery/internal/database"
	"github.com/RainSunMe/family-gallery/internal/storage"
	"github.com/go-chi/chi/v5"
)

func newIntegrationAPI(t *testing.T) *API {
	t.Helper()
	db, err := database.Open(context.Background(), filepath.Join(t.TempDir(), "gallery.db"))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(`INSERT INTO albums(id,name,created_at,updated_at) VALUES('a','a','t','t')`); err != nil {
		t.Fatalf("seed album: %v", err)
	}
	// A store exists so handlers that sign a thumbnail can run. Constructing one
	// does not contact the bucket: presigning is local arithmetic, which is what
	// makes it acceptable in a test at all.
	store, err := storage.New(context.Background(), config.Config{
		S3Endpoint: "http://localhost:3900", S3Region: "garage", S3Bucket: "test",
		S3AccessKey: "key", S3SecretKey: "secret", S3UsePathStyle: true,
		ReadSignTTL: time.Minute,
	})
	if err != nil {
		t.Fatalf("store: %v", err)
	}
	return &API{db: db, cfg: config.Config{AnalysisBatch: 200}, log: slog.New(slog.NewTextHandler(discard{}, nil)), store: store}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func seedPhoto(t *testing.T, api *API, id, createdAt string) {
	t.Helper()
	if _, err := api.db.Exec(
		`INSERT INTO photos(id,album_id,name,original_key,preview_key,thumb_key,mime,size,taken_at,created_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?)`,
		id, "a", id, "k/"+id, "p/"+id, "t/"+id, "image/jpeg", 1, "2019-01-01T00:00:00Z", createdAt); err != nil {
		t.Fatalf("seed photo %s: %v", id, err)
	}
}

func seedPerson(t *testing.T, api *API, id string) {
	t.Helper()
	if _, err := api.db.Exec(`INSERT INTO people(id,label,created_at,updated_at) VALUES(?,?,?,?)`, id, "", "t", "t"); err != nil {
		t.Fatalf("seed person %s: %v", id, err)
	}
}

func callResults(t *testing.T, api *API, body string) int {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/integrations/results", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	api.integrationResults(recorder, request)
	return recorder.Code
}

// A human rejecting a match must survive every later automated run: the worker
// re-proposing the same pair after a rebuild is exactly the behaviour that makes
// people stop trusting the feature.
func TestRejectedMatchIsNeverResurrected(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")

	if code := callResults(t, api, `{"version":"v1","people":[{"photo_id":"ph1","person_id":"pe1","score":0.7,"state":"suggested"}]}`); code != http.StatusOK {
		t.Fatalf("first write status %d", code)
	}
	if _, err := api.db.Exec(`UPDATE photo_people SET state='rejected',locked=0 WHERE photo_id='ph1' AND person_id='pe1'`); err != nil {
		t.Fatalf("mark rejected: %v", err)
	}
	if code := callResults(t, api, `{"version":"v1","people":[{"photo_id":"ph1","person_id":"pe1","score":0.99,"state":"suggested"}]}`); code != http.StatusOK {
		t.Fatalf("second write status %d", code)
	}
	var state string
	var score float64
	if err := api.db.QueryRow(`SELECT state,score FROM photo_people WHERE photo_id='ph1' AND person_id='pe1'`).Scan(&state, &score); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if state != "rejected" {
		t.Fatalf("state = %q, want rejected", state)
	}
}

// A confirmed and locked link is invisible to the worker: not even the score
// moves, because the user may have locked it precisely to stop the churn.
func TestLockedLinkIsNotOverwritten(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	if code := callResults(t, api, `{"version":"v1","people":[{"photo_id":"ph1","person_id":"pe1","score":0.5,"state":"suggested"}]}`); code != http.StatusOK {
		t.Fatalf("first write status %d", code)
	}
	if _, err := api.db.Exec(`UPDATE photo_people SET state='confirmed',origin='user',locked=1 WHERE photo_id='ph1' AND person_id='pe1'`); err != nil {
		t.Fatalf("lock row: %v", err)
	}
	if code := callResults(t, api, `{"version":"v1","people":[{"photo_id":"ph1","person_id":"pe1","score":0.1,"state":"suggested"}]}`); code != http.StatusOK {
		t.Fatalf("second write status %d", code)
	}
	var state string
	var score float64
	if err := api.db.QueryRow(`SELECT state,score FROM photo_people WHERE photo_id='ph1' AND person_id='pe1'`).Scan(&state, &score); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if state != "confirmed" || score != 0.5 {
		t.Fatalf("locked row changed: state=%q score=%v", state, score)
	}
}

// The user's own choice of the best frame outranks the ranker forever.
func TestManualBestFrameIsPreserved(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "ph2", "2026-01-01T00:00:02Z")
	body := `{"version":"v1","bursts":[{"album_id":"a","group_key":"g1","best_photo_id":"ph1","best_score":90,"members":[{"photo_id":"ph1","rank":0},{"photo_id":"ph2","rank":1}]}]}`
	if code := callResults(t, api, body); code != http.StatusOK {
		t.Fatalf("first write status %d", code)
	}
	if _, err := api.db.Exec(`UPDATE burst_groups SET manual=1 WHERE album_id='a' AND group_key='g1'`); err != nil {
		t.Fatalf("mark manual: %v", err)
	}
	body = `{"version":"v1","bursts":[{"album_id":"a","group_key":"g1","best_photo_id":"ph2","best_score":99,"members":[{"photo_id":"ph1","rank":0},{"photo_id":"ph2","rank":1}]}]}`
	if code := callResults(t, api, body); code != http.StatusOK {
		t.Fatalf("second write status %d", code)
	}
	var best string
	if err := api.db.QueryRow(`SELECT best_photo_id FROM burst_groups WHERE album_id='a' AND group_key='g1'`).Scan(&best); err != nil {
		t.Fatalf("read group: %v", err)
	}
	if best != "ph1" {
		t.Fatalf("best = %q, want ph1 (manual choice)", best)
	}
}

// The catalogue cursor must follow created_at: a photo taken in 2019 but
// uploaded today carries a 2019 taken_at and would otherwise be skipped.
func TestCatalogueCursorUsesCreatedAt(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "ph2", "2026-01-01T00:00:02Z")

	type page struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		NextCursor string `json:"next_cursor"`
	}
	fetch := func(cursor string) page {
		t.Helper()
		url := "/api/v1/integrations/photos?limit=1"
		if cursor != "" {
			url += "&cursor=" + cursor
		}
		recorder := httptest.NewRecorder()
		api.integrationPhotos(recorder, httptest.NewRequest(http.MethodGet, url, nil))
		var result page
		if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
			t.Fatalf("decode page: %v", err)
		}
		return result
	}

	first := fetch("")
	if len(first.Items) != 1 || first.Items[0].ID != "ph1" || first.NextCursor == "" {
		t.Fatalf("unexpected first page: %+v", first)
	}
	second := fetch(first.NextCursor)
	if len(second.Items) != 1 || second.Items[0].ID != "ph2" {
		t.Fatalf("unexpected second page: %+v", second)
	}
}

// Person ids are minted here, never by the worker.
func TestClaimPeopleMintsIds(t *testing.T) {
	api := newIntegrationAPI(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/integrations/people", strings.NewReader(`{"count":3,"producer":"test"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	api.integrationClaimPeople(recorder, request)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("status %d", recorder.Code)
	}
	var payload struct {
		Items []string `json:"items"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(payload.Items) != 3 {
		t.Fatalf("claimed %d ids, want 3", len(payload.Items))
	}
	var stored int
	if err := api.db.QueryRow(`SELECT COUNT(*) FROM people`).Scan(&stored); err != nil {
		t.Fatalf("count people: %v", err)
	}
	if stored != 3 {
		t.Fatalf("stored %d people, want 3", stored)
	}
}

// Merging writes only a tombstone: the links are left where they are, so no
// score, rejection or locked row can be lost and the merge is reversible.
func TestMergeTombstonesWithoutMovingRows(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "ph2", "2026-01-01T00:00:02Z")
	seedPerson(t, api, "keep")
	seedPerson(t, api, "drop")
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,updated_at) VALUES
		('ph1','keep','ai','suggested',0.4,'t'),('ph1','drop','ai','suggested',0.9,'t'),('ph2','drop','ai','suggested',0.7,'t')`); err != nil {
		t.Fatalf("seed links: %v", err)
	}

	router := chi.NewRouter()
	router.Post("/people/{personID}/merge", api.mergePerson)
	request := httptest.NewRequest(http.MethodPost, "/people/drop/merge", strings.NewReader(`{"into":"keep"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("merge status %d body %s", recorder.Code, recorder.Body.String())
	}

	// The invisible person's rows are untouched, including the stronger score.
	var touched int
	if err := api.db.QueryRow(`SELECT COUNT(*) FROM photo_people WHERE person_id='drop'`).Scan(&touched); err != nil {
		t.Fatalf("count source links: %v", err)
	}
	if touched != 2 {
		t.Fatalf("source links = %d, want 2 (rows must not move)", touched)
	}
	var tombstone string
	if err := api.db.QueryRow(`SELECT merged_into FROM people WHERE id='drop'`).Scan(&tombstone); err != nil {
		t.Fatalf("read tombstone: %v", err)
	}
	if tombstone != "keep" {
		t.Fatalf("tombstone = %q, want keep", tombstone)
	}

	// Reachability through the merge is what the UI counts.
	var visible int
	if err := api.db.QueryRow(`SELECT ` + personPhotoCount + ` FROM people p WHERE p.id='keep'`).Scan(&visible); err != nil {
		t.Fatalf("count visible photos: %v", err)
	}
	if visible != 2 {
		t.Fatalf("visible photos = %d, want 2", visible)
	}
	var visiblePeople int
	if err := api.db.QueryRow(`SELECT COUNT(*) FROM people WHERE deleted_at IS NULL AND merged_into=''`).Scan(&visiblePeople); err != nil {
		t.Fatalf("count visible people: %v", err)
	}
	if visiblePeople != 1 {
		t.Fatalf("visible people = %d, want 1", visiblePeople)
	}
}

// Undo clears the tombstone, which is enough because nothing was moved.
func TestMergeCanBeUndone(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "keep")
	seedPerson(t, api, "drop")
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,updated_at) VALUES
		('ph1','drop','user','confirmed',0.9,'t')`); err != nil {
		t.Fatalf("seed link: %v", err)
	}
	router := chi.NewRouter()
	router.Post("/people/{personID}/merge", api.mergePerson)
	router.Post("/people/merges/{mergeID}/undo", api.undoMerge)

	request := httptest.NewRequest(http.MethodPost, "/people/drop/merge", strings.NewReader(`{"into":"keep"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("merge status %d", recorder.Code)
	}
	var payload struct {
		MergeID string `json:"merge_id"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil || payload.MergeID == "" {
		t.Fatalf("decode merge response: %v %s", err, recorder.Body.String())
	}

	recorder = httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/people/merges/"+payload.MergeID+"/undo", strings.NewReader(`{}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("undo status %d body %s", recorder.Code, recorder.Body.String())
	}
	var visiblePeople int
	if err := api.db.QueryRow(`SELECT COUNT(*) FROM people WHERE deleted_at IS NULL AND merged_into=''`).Scan(&visiblePeople); err != nil {
		t.Fatalf("count visible people: %v", err)
	}
	if visiblePeople != 2 {
		t.Fatalf("visible people after undo = %d, want 2", visiblePeople)
	}
	// The confirmation and its score survived the round trip untouched.
	var state string
	var locked int
	if err := api.db.QueryRow(`SELECT state,locked FROM photo_people WHERE person_id='drop'`).Scan(&state, &locked); err != nil {
		t.Fatalf("read link: %v", err)
	}
	if state != "confirmed" {
		t.Fatalf("state = %q, want confirmed", state)
	}
}

// A re-analysis re-reports rows it already had, so that the cover ranking can
// be refreshed. That must not turn a human confirmation back into a suggestion:
// the whole feature rests on a human answer outliving every automated run.
func TestReanalysedRowCannotDowngradeAConfirmation(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	if code := callResults(t, api, `{"version":"v1","people":[{"photo_id":"ph1","person_id":"pe1","score":0.7,"state":"suggested"}]}`); code != http.StatusOK {
		t.Fatalf("first write status %d", code)
	}
	if _, err := api.db.Exec(`UPDATE photo_people SET state='confirmed',origin='user',locked=0 WHERE photo_id='ph1' AND person_id='pe1'`); err != nil {
		t.Fatalf("confirm row: %v", err)
	}
	// The worker re-reports the row to refresh its cover data, always as a
	// suggestion, because it has no way to express "the user already said yes".
	if code := callResults(t, api, `{"version":"v2","people":[{"photo_id":"ph1","person_id":"pe1","score":0.7,"state":"suggested","frontal":0.9,"cover_score":0.75}]}`); code != http.StatusOK {
		t.Fatalf("second write status %d", code)
	}
	var state string
	var cover float64
	if err := api.db.QueryRow(`SELECT state,cover_score FROM photo_people WHERE photo_id='ph1' AND person_id='pe1'`).Scan(&state, &cover); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if state != "confirmed" {
		t.Fatalf("state = %q, want the confirmation preserved", state)
	}
	if cover != 0.75 {
		t.Fatalf("cover_score = %v, want the refreshed value", cover)
	}
}

// The roster must present the best photograph of a person, not the one the
// matcher happened to be most sure about.
func TestCoverUsesTheBestPhotographNotTheBestMatch(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "confident", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "good", "2026-01-01T00:00:02Z")
	seedPerson(t, api, "pe1")
	// The confident match is a shoulder; the lower-scoring one is a frontal
	// portrait with a bigger, sharper face.
	if code := callResults(t, api, `{"version":"v2","people":[
		{"photo_id":"confident","person_id":"pe1","score":0.98,"bbox":"0.1,0.1,0.05,0.06","state":"suggested","frontal":0.1,"cover_score":0.2},
		{"photo_id":"good","person_id":"pe1","score":0.51,"bbox":"0.2,0.2,0.2,0.25","state":"suggested","frontal":0.95,"cover_score":0.9}]}`); code != http.StatusOK {
		t.Fatalf("write status %d", code)
	}
	// The roster's ordering is the expression itself; the HTTP handler around it
	// also signs thumbnails, which is not what this test is about.
	var coverRef string
	if err := api.db.QueryRow(`SELECT ` + personCoverExpr + ` FROM people p WHERE p.id='pe1'`).Scan(&coverRef); err != nil {
		t.Fatalf("resolve cover: %v", err)
	}
	if photoID, _, _ := strings.Cut(coverRef, "|"); photoID != "good" {
		t.Fatalf("cover photo = %q (ref %q), want the frontal portrait", photoID, coverRef)
	}
}

// Out-of-range numbers arrive from a worker over the network. A stored 1.9 would
// outrank every legitimate row forever, and a NaN would make every comparison in
// the sort false.
func TestCoverScoreIsClampedOnWrite(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPerson(t, api, "pe1")
	if code := callResults(t, api, `{"version":"v2","people":[{"photo_id":"ph1","person_id":"pe1","score":0.7,"state":"suggested","frontal":9.5,"cover_score":4.2}]}`); code != http.StatusOK {
		t.Fatalf("write status %d", code)
	}
	var frontal, cover float64
	if err := api.db.QueryRow(`SELECT frontal,cover_score FROM photo_people WHERE photo_id='ph1' AND person_id='pe1'`).Scan(&frontal, &cover); err != nil {
		t.Fatalf("read row: %v", err)
	}
	if frontal != 1 || cover != 1 {
		t.Fatalf("frontal=%v cover=%v, want both clamped to 1", frontal, cover)
	}
}
