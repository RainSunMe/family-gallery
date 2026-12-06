package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// moveCall drives the handler the way the router does: a family principal in the
// context, the album id in the URL params.
func moveCall(t *testing.T, api *API, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/photos/move", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(context.WithValue(request.Context(), principalKey, Principal{Role: "family"}))
	recorder := httptest.NewRecorder()
	api.movePhotos(recorder, request)
	return recorder
}

func seedAlbum(t *testing.T, api *API, id string) {
	t.Helper()
	if _, err := api.db.Exec(`INSERT INTO albums(id,name,created_at,updated_at) VALUES(?,?,?,?)`, id, id, "t", "t"); err != nil {
		t.Fatalf("seed album %s: %v", id, err)
	}
}

// The everyday case: photos uploaded into the wrong album end up in the right
// one, and the source album stops counting them.
func TestMovePhotosRelocatesBetweenAlbums(t *testing.T) {
	api := newIntegrationAPI(t)
	seedAlbum(t, api, "b")
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "ph2", "2026-01-01T00:00:02Z")

	recorder := moveCall(t, api, `{"ids":["ph1","ph2"],"album_id":"b"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Moved   int `json:"moved"`
		Skipped int `json:"skipped"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Moved != 2 || body.Skipped != 0 {
		t.Fatalf("moved/skipped = %d/%d, want 2/0", body.Moved, body.Skipped)
	}
	var place string
	if err := api.db.QueryRow(`SELECT album_id FROM photos WHERE id='ph1'`).Scan(&place); err != nil {
		t.Fatalf("read photo: %v", err)
	}
	if place != "b" {
		t.Fatalf("album_id = %q, want b", place)
	}
}

// A selection from the all-photos page contains rows that are already in the
// target. They must be counted apart, not "moved" onto themselves.
func TestMovePhotosCountsRowsAlreadyInTarget(t *testing.T) {
	api := newIntegrationAPI(t)
	seedAlbum(t, api, "b")
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	if _, err := api.db.Exec(`UPDATE photos SET album_id='b' WHERE id='ph1'`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	seedPhoto(t, api, "ph2", "2026-01-01T00:00:02Z")

	recorder := moveCall(t, api, `{"ids":["ph1","ph2","missing"],"album_id":"b"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	var body struct{ Moved, Skipped int }
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	// `skipped` counts only rows that were already in the target: an id that no
	// longer exists is not something the person can act on, and reporting it as
	// "already there" would be a false statement.
	if body.Moved != 1 || body.Skipped != 1 {
		t.Fatalf("moved/skipped = %d/%d, want 1/1", body.Moved, body.Skipped)
	}
}

// Same bytes already in the target: the moved row drops its dedup key instead of
// colliding with the unique index, so both photos survive.
func TestMovePhotosReleasesDedupKeyOnClash(t *testing.T) {
	api := newIntegrationAPI(t)
	seedAlbum(t, api, "b")
	hash := strings.Repeat("ab", 32)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "ph2", "2026-01-01T00:00:02Z")
	for _, statement := range []string{
		`UPDATE photos SET content_hash='` + hash + `',dedup_key='` + hash + `' WHERE id='ph1'`,
		`UPDATE photos SET album_id='b',content_hash='` + hash + `',dedup_key='` + hash + `' WHERE id='ph2'`,
	} {
		if _, err := api.db.Exec(statement); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	if recorder := moveCall(t, api, `{"ids":["ph1"],"album_id":"b"}`); recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	var key *string
	if err := api.db.QueryRow(`SELECT dedup_key FROM photos WHERE id='ph1'`).Scan(&key); err != nil {
		t.Fatalf("read dedup key: %v", err)
	}
	if key != nil {
		t.Fatalf("dedup_key = %q, want NULL after the clash", *key)
	}
	// The copy already in the target keeps its key: it was there first.
	var other *string
	if err := api.db.QueryRow(`SELECT dedup_key FROM photos WHERE id='ph2'`).Scan(&other); err != nil || other == nil {
		t.Fatalf("the original row must keep its dedup key (err %v)", err)
	}
}

// The cover falls back rather than pointing at a photo the album no longer has.
func TestMovePhotosClearsSourceCover(t *testing.T) {
	api := newIntegrationAPI(t)
	seedAlbum(t, api, "b")
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	if _, err := api.db.Exec(`UPDATE albums SET cover_key='t/ph1',cover_photo_id='ph1' WHERE id='a'`); err != nil {
		t.Fatalf("seed cover: %v", err)
	}
	if recorder := moveCall(t, api, `{"ids":["ph1"],"album_id":"b"}`); recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	var coverKey, coverPhoto string
	if err := api.db.QueryRow(`SELECT cover_key,cover_photo_id FROM albums WHERE id='a'`).Scan(&coverKey, &coverPhoto); err != nil {
		t.Fatalf("read album: %v", err)
	}
	if coverKey != "" || coverPhoto != "" {
		t.Fatalf("cover = %q/%q, want it cleared", coverKey, coverPhoto)
	}
}

// A moved frame leaves its burst group; a group that lost its pick chooses again,
// and an empty group disappears so the burst views do not show corpses.
func TestMovePhotosDetachesFromBursts(t *testing.T) {
	api := newIntegrationAPI(t)
	seedAlbum(t, api, "b")
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	seedPhoto(t, api, "ph2", "2026-01-01T00:00:02Z")
	seedPhoto(t, api, "ph3", "2026-01-01T00:00:03Z")
	for _, statement := range []string{
		`INSERT INTO burst_groups(id,album_id,group_key,size,best_photo_id,manual,created_at,updated_at) VALUES('bg1','a','g1',2,'ph1',1,'t','t')`,
		`INSERT INTO burst_groups(id,album_id,group_key,size,best_photo_id,manual,created_at,updated_at) VALUES('bg2','a','g2',1,'ph3',0,'t','t')`,
		`INSERT INTO photo_burst(photo_id,group_id,rank) VALUES('ph1','bg1',0)`,
		`INSERT INTO photo_burst(photo_id,group_id,rank) VALUES('ph2','bg1',1)`,
		`INSERT INTO photo_burst(photo_id,group_id,rank) VALUES('ph3','bg2',0)`,
	} {
		if _, err := api.db.Exec(statement); err != nil {
			t.Fatalf("seed burst: %v", err)
		}
	}
	if recorder := moveCall(t, api, `{"ids":["ph1","ph3"],"album_id":"b"}`); recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	// bg1 survives and re-picks the only member left; its manual flag drops
	// because the hand-picked frame is gone.
	var best string
	var manual int
	if err := api.db.QueryRow(`SELECT best_photo_id,manual FROM burst_groups WHERE id='bg1'`).Scan(&best, &manual); err != nil {
		t.Fatalf("read bg1: %v", err)
	}
	if best != "ph2" || manual != 0 {
		t.Fatalf("bg1 = %q/manual %d, want ph2/0", best, manual)
	}
	// bg2 lost its only member.
	var groups int
	if err := api.db.QueryRow(`SELECT COUNT(*) FROM burst_groups WHERE id='bg2'`).Scan(&groups); err != nil {
		t.Fatalf("read bg2: %v", err)
	}
	if groups != 0 {
		t.Fatal("an empty burst group must be removed")
	}
}

func TestMovePhotosRejectsBadInput(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	for _, test := range []struct{ name, body string }{
		{"no album", `{"ids":["ph1"]}`},
		{"no ids", `{"ids":[],"album_id":"a"}`},
		{"deleted album", `{"ids":["ph1"],"album_id":"nope"}`},
	} {
		recorder := moveCall(t, api, test.body)
		if recorder.Code != http.StatusBadRequest && recorder.Code != http.StatusNotFound {
			t.Fatalf("%s: status = %d, want 400/404", test.name, recorder.Code)
		}
	}
	// A bad request must not have moved anything.
	var place string
	if err := api.db.QueryRow(`SELECT album_id FROM photos WHERE id='ph1'`).Scan(&place); err != nil || place != "a" {
		t.Fatalf("photo moved by a rejected request: %q (err %v)", place, err)
	}
}
