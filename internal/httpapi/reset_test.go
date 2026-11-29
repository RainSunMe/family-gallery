package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// After a model change or a clustering bug the derived results have to go, but
// the photos must not. Doing this against a live database with psql-style SQL is
// exactly what an operator should not have to do, so it is an endpoint.
func TestResetAnalysisKeepsPhotosAndDropsResults(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "ph2", "2026-01-01T00:00:02Z")
	seedPerson(t, api, "pe1")
	for _, statement := range []string{
		`INSERT INTO photo_people(photo_id,person_id,origin,state,score,updated_at) VALUES('ph1','pe1','user','confirmed',0.9,'t')`,
		`INSERT INTO photo_analysis(photo_id,analyzer_version,face_count,quality,analyzed_at) VALUES('ph1','v1',2,80,'t')`,
		`INSERT INTO photo_tags(photo_id,tag,origin,confidence,created_at) VALUES('ph1','beach','user',1,'t')`,
		`INSERT INTO burst_groups(id,album_id,group_key,size,best_photo_id,created_at,updated_at) VALUES('bg1','a','g1',2,'ph1','t','t')`,
		`INSERT INTO photo_burst(photo_id,group_id,rank) VALUES('ph1','bg1',0)`,
		`INSERT INTO worker_lease(id,owner,expires_at,updated_at) VALUES('worker','w','2099-01-01T00:00:00Z','t')`,
	} {
		if _, err := api.db.Exec(statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}

	recorder := httptest.NewRecorder()
	api.resetAnalysis(recorder, httptest.NewRequest(http.MethodDelete, "/api/v1/analysis/results", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %s", recorder.Code, recorder.Body.String())
	}

	for table, want := range map[string]int{
		"photo_people": 0, "people": 0, "burst_groups": 0,
		"photo_burst": 0, "photo_analysis": 0, "photo_tags": 0, "worker_lease": 0,
	} {
		var count int
		if err := api.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != want {
			t.Fatalf("%s = %d, want %d", table, count, want)
		}
	}
	// The photos are the one thing a reset must never touch.
	var photos int
	if err := api.db.QueryRow(`SELECT COUNT(*) FROM photos`).Scan(&photos); err != nil {
		t.Fatalf("count photos: %v", err)
	}
	if photos != 2 {
		t.Fatalf("photos = %d, want 2", photos)
	}
}
