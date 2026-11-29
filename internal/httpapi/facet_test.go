package httpapi

import (
	"net/url"
	"sort"
	"testing"
)

// The facet predicates are the only place where the analysis tables reach the
// photo query. Running them for real catches a silently broken filter, which
// would look like "my photos disappeared" rather than an error.
func TestFacetClausesFilterCorrectly(t *testing.T) {
	api := newIntegrationAPI(t)
	ids := []string{"ph1", "ph2", "ph3", "ph4"}
	for index, id := range ids {
		seedPhoto(t, api, id, "2026-01-01T00:00:0"+string(rune('1'+index))+"Z")
	}
	seedPerson(t, api, "pe1")
	if _, err := api.db.Exec(`INSERT INTO photo_people(photo_id,person_id,origin,state,score,updated_at) VALUES
		('ph1','pe1','ai','suggested',0.9,'t'),
		('ph2','pe1','user','rejected',0.9,'t'),
		('ph4','pe1','user','confirmed',0.9,'t')`); err != nil {
		t.Fatalf("seed people: %v", err)
	}
	if _, err := api.db.Exec(`INSERT INTO photo_tags(photo_id,tag,origin,confidence,created_at) VALUES('ph2','beach','ai',0.8,'t')`); err != nil {
		t.Fatalf("seed tag: %v", err)
	}
	if _, err := api.db.Exec(`INSERT INTO burst_groups(id,album_id,group_key,size,best_photo_id,created_at,updated_at) VALUES('bg1','a','g1',2,'ph3','t','t')`); err != nil {
		t.Fatalf("seed burst: %v", err)
	}
	if _, err := api.db.Exec(`INSERT INTO photo_burst(photo_id,group_id,rank) VALUES('ph3','bg1',0),('ph4','bg1',1)`); err != nil {
		t.Fatalf("seed burst members: %v", err)
	}

	cases := []struct {
		name   string
		query  url.Values
		expect []string
	}{
		{"people excludes rejected", url.Values{"facet": {"people"}, "value": {"pe1"}}, []string{"ph1", "ph4"}},
		{"tag", url.Values{"facet": {"tag"}, "value": {"beach"}}, []string{"ph2"}},
		{"burst", url.Values{"facet": {"burst"}, "value": {"bg1"}}, []string{"ph3", "ph4"}},
		{"best keeps ungrouped and the chosen frame", url.Values{"facet": {"best"}}, []string{"ph1", "ph2", "ph3"}},
		{"dropped is the losing frames only", url.Values{"facet": {"dropped"}}, []string{"ph4"}},
		{"no facet returns everything", url.Values{}, []string{"ph1", "ph2", "ph3", "ph4"}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			clause, args, ok := photoFacetClause(test.query)
			if !ok {
				t.Fatalf("clause rejected")
			}
			rows, err := api.db.Query(`SELECT p.id FROM photos p WHERE p.deleted_at IS NULL`+clause+` ORDER BY p.id`, args...)
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			defer rows.Close()
			got := make([]string, 0)
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatalf("scan: %v", err)
				}
				got = append(got, id)
			}
			sort.Strings(got)
			want := append([]string(nil), test.expect...)
			sort.Strings(want)
			if len(got) != len(want) {
				t.Fatalf("got %v, want %v", got, want)
			}
			for index := range got {
				if got[index] != want[index] {
					t.Fatalf("got %v, want %v", got, want)
				}
			}
		})
	}
}

// A facet that needs a value and gets none must be rejected rather than
// ignored, otherwise the user sees an unfiltered grid and believes the filter
// is broken.
func TestFacetWithoutValueIsRejected(t *testing.T) {
	if _, _, ok := photoFacetClause(url.Values{"facet": {"people"}}); ok {
		t.Fatalf("people facet without value was accepted")
	}
}

// A tag a family member typed outranks the worker's label forever.
func TestUserTagIsNotOverwritten(t *testing.T) {
	api := newIntegrationAPI(t)
	seedPhoto(t, api, "ph1", "2026-01-01T00:00:01Z")
	if _, err := api.db.Exec(`INSERT INTO photo_tags(photo_id,tag,origin,confidence,created_at) VALUES('ph1','beach','user',1,'t')`); err != nil {
		t.Fatalf("seed user tag: %v", err)
	}
	if code := callResults(t, api, `{"version":"v1","tags":[{"photo_id":"ph1","tag":"beach","confidence":0.2}]}`); code != 200 {
		t.Fatalf("status %d", code)
	}
	var origin string
	var confidence float64
	if err := api.db.QueryRow(`SELECT origin,confidence FROM photo_tags WHERE photo_id='ph1' AND tag='beach'`).Scan(&origin, &confidence); err != nil {
		t.Fatalf("read tag: %v", err)
	}
	if origin != "user" || confidence != 1 {
		t.Fatalf("user tag changed: origin=%q confidence=%v", origin, confidence)
	}
}
