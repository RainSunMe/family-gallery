package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A first run reports every photo it measured in one call. Tying the results cap
// to ANALYSIS_BATCH rejected that with a generic INVALID_REQUEST, and the worker
// — unable to tell which limit it broke — retried the same payload every cycle.
// It was stuck for 35 minutes in production while the settings page said no node
// was connected.
func TestLargeResultsBatchIsAccepted(t *testing.T) {
	api := newIntegrationAPI(t)
	api.cfg.AnalysisBatch = 200

	const total = 2400
	photos := make([]map[string]any, 0, total)
	for index := 0; index < total; index++ {
		id := fmt.Sprintf("ph%05d", index)
		seedPhoto(t, api, id, "2026-01-01T00:00:01Z")
		photos = append(photos, map[string]any{"photo_id": id, "face_count": 1, "quality": 80.5})
	}
	body, err := json.Marshal(map[string]any{"version": "v1", "analysis": photos})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/integrations/results", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	api.integrationResults(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d body %.200s", recorder.Code, recorder.Body.String())
	}
	var stored int
	if err := api.db.QueryRow(`SELECT COUNT(*) FROM photo_analysis`).Scan(&stored); err != nil {
		t.Fatalf("count: %v", err)
	}
	if stored != total {
		t.Fatalf("stored %d rows, want %d", stored, total)
	}
}

// Beyond the cap the answer must be unambiguous. A 400 that also covers malformed
// JSON leaves the caller no way to tell "too much" from "wrong shape".
func TestOversizedResultsBatchSaysWhy(t *testing.T) {
	api := newIntegrationAPI(t)
	items := make([]map[string]any, 0, maxResultsItems+1)
	for index := 0; index <= maxResultsItems; index++ {
		items = append(items, map[string]any{"photo_id": fmt.Sprintf("p%d", index)})
	}
	body, _ := json.Marshal(map[string]any{"version": "v1", "analysis": items})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/integrations/results", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	api.integrationResults(recorder, request)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "PAYLOAD_TOO_LARGE") {
		t.Fatalf("error code missing: %.200s", recorder.Body.String())
	}
}

// A worker claims a person id before it knows whether the batch will land. When
// the batch is rejected the id is left holding nothing; it must not accumulate
// forever, but it also must not be swept while it is about to be filled.
func TestEmptyPeopleArePrunedButFreshOnesSurvive(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	old := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	fresh := time.Now().UTC().Format(time.RFC3339)
	for id, created := range map[string]string{"shell-old": old, "shell-fresh": fresh, "named": old} {
		label := ""
		if id == "named" {
			label = "外婆"
		}
		if _, err := api.db.Exec(`INSERT INTO people(id,label,created_at,updated_at) VALUES(?,?,?,?)`,
			id, label, created, created); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}
	// A photo-linked person is real even though it has no name yet.
	seedPerson(t, api, "linked")
	if _, err := api.db.Exec(`UPDATE people SET created_at=? WHERE id='linked'`, old); err != nil {
		t.Fatalf("age linked: %v", err)
	}
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,updated_at) VALUES('ph1','linked','ai','suggested',0.9,'t')`); err != nil {
		t.Fatalf("link: %v", err)
	}

	if code := callResults(t, api, `{"version":"v1","analysis":[{"photo_id":"ph1","face_count":1,"quality":80}]}`); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}

	remaining := map[string]bool{}
	rows, err := api.db.Query(`SELECT id FROM people`)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		remaining[id] = true
	}
	if remaining["shell-old"] {
		t.Fatalf("an old empty shell should have been pruned")
	}
	if !remaining["shell-fresh"] {
		t.Fatalf("a fresh claim must survive: the worker is about to fill it")
	}
	if !remaining["named"] || !remaining["linked"] {
		t.Fatalf("named and linked people must never be pruned")
	}
}
