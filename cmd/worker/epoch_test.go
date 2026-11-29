package main

import (
	"testing"

	"github.com/RainSunMe/family-gallery/internal/analysis"
)

func newEpochRunner() *runner {
	return &runner{state: &state{
		Frames:    map[string]analysis.Frame{},
		Versions:  map[string]string{},
		Centroids: map[string]analysis.Centroid{},
		Groups:    map[string][]string{},
		Rejected:  map[string]bool{},
		Locked:    map[string]bool{},
		Epochs:    map[string]int{},
	}}
}

// The correction the user makes has to reach the arithmetic. A rejected face
// cannot be subtracted from an average, so the only fix is to make the worker
// measure the person's photographs again.
func TestAChangedEpochDropsTheAverageAndQueuesThePhotos(t *testing.T) {
	r := newEpochRunner()
	r.state.Centroids["pe1"] = analysis.Centroid{PersonID: "pe1", Vector: []float32{1, 0}, Count: 5}
	r.state.Epochs["pe1"] = 3
	r.state.Versions["ph1"] = "v3"
	r.state.Versions["ph2"] = "v3"

	people := []apiPerson{{ID: "pe1", CentroidEpoch: 4}}
	changed := r.refreshCentroids(people, map[string][]string{"pe1": {"ph1", "ph2"}})

	if changed != 1 {
		t.Fatalf("changed = %d, want the one person", changed)
	}
	if _, left := r.state.Centroids["pe1"]; left {
		t.Fatalf("the stale average survived")
	}
	if r.state.Epochs["pe1"] != 4 {
		t.Fatalf("epoch not recorded: %d", r.state.Epochs["pe1"])
	}
	// Dropping the version is what makes pending() treat them as new work.
	for _, id := range []string{"ph1", "ph2"} {
		if _, queued := r.state.Versions[id]; queued {
			t.Fatalf("%s was not queued for re-measurement", id)
		}
	}
}

// A quiet cycle must stay quiet: recomputing on every pass would re-measure the
// whole library forever.
func TestAnUnchangedEpochLeavesTheAverageAlone(t *testing.T) {
	r := newEpochRunner()
	r.state.Centroids["pe1"] = analysis.Centroid{PersonID: "pe1", Vector: []float32{1, 0}, Count: 5}
	r.state.Epochs["pe1"] = 4
	r.state.Versions["ph1"] = "v3"

	if changed := r.refreshCentroids([]apiPerson{{ID: "pe1", CentroidEpoch: 4}}, nil); changed != 0 {
		t.Fatalf("changed = %d, want 0", changed)
	}
	if _, kept := r.state.Centroids["pe1"]; !kept {
		t.Fatalf("the average was dropped for no reason")
	}
	if _, kept := r.state.Versions["ph1"]; !kept {
		t.Fatalf("a photograph was queued for no reason")
	}
}

// First run after an upgrade: the worker has a centroid but has never heard of an
// epoch. Treating the zero it has never seen as a change would discard and
// re-measure every person, which is a full re-analysis disguised as a migration.
func TestAnUnknownEpochIsAdoptedNotInvalidated(t *testing.T) {
	r := newEpochRunner()
	r.state.Centroids["pe1"] = analysis.Centroid{PersonID: "pe1", Vector: []float32{1, 0}, Count: 9}

	if changed := r.refreshCentroids([]apiPerson{{ID: "pe1", CentroidEpoch: 7}}, nil); changed != 0 {
		t.Fatalf("changed = %d, want 0 on first sight", changed)
	}
	if _, kept := r.state.Centroids["pe1"]; !kept {
		t.Fatalf("the existing average was thrown away")
	}
	if r.state.Epochs["pe1"] != 7 {
		t.Fatalf("epoch not adopted: %d", r.state.Epochs["pe1"])
	}
}

// Rejected pairs must never be re-measured on behalf of the person they were
// rejected from — that is the face the average is supposed to forget.
func TestRejectedPairsAreNotQueuedForTheAverage(t *testing.T) {
	links := []apiLink{
		{PhotoID: "keep", PersonID: "pe1", State: "suggested"},
		{PhotoID: "drop", PersonID: "pe1", State: "rejected"},
	}
	grouped := linksByPerson(links)
	if got := grouped["pe1"]; len(got) != 1 || got[0] != "keep" {
		t.Fatalf("grouped = %v, want only the kept photograph", got)
	}
}

// Merged and deleted people carry no average worth refreshing.
func TestRefreshIgnoresAbsorbedAndDeletedPeople(t *testing.T) {
	r := newEpochRunner()
	r.state.Centroids["pe1"] = analysis.Centroid{PersonID: "pe1", Vector: []float32{1, 0}, Count: 2}
	r.state.Epochs["pe1"] = 0
	people := []apiPerson{
		{ID: "pe1", CentroidEpoch: 5, MergedInto: "pe2"},
		{ID: "pe9", CentroidEpoch: 5, DeletedAt: "2026-01-01T00:00:00Z"},
	}
	if changed := r.refreshCentroids(people, nil); changed != 0 {
		t.Fatalf("changed = %d, want 0", changed)
	}
}

// A verdict a person made is not the worker's to recompute. Without this the
// worker's own rule — similarity to named people — overwrote a manual mark on the
// next cycle, so the cluster came back to the roster a minute after being hidden.
func TestStrangersLeaveAManualVerdictAlone(t *testing.T) {
	r := newEpochRunner()
	// Two people: one named, so the comparison has something to compare against.
	r.state.Centroids["named"] = analysis.Centroid{PersonID: "named", Vector: []float32{1, 0}}
	r.state.Centroids["manual"] = analysis.Centroid{PersonID: "manual", Vector: []float32{0, 1}}
	people := []apiPerson{
		{ID: "named", Label: "Grandma"},
		// One photograph, nothing like Grandma: the rule would call this a
		// passer-by, and the person already did — but that decision is theirs.
		{ID: "manual", PhotoCount: 1, Suspect: true, SuspectBy: "user"},
	}
	flags := r.strangers(people)
	if len(flags) != 0 {
		t.Fatalf("the worker reported %d verdicts over a manual decision: %+v", len(flags), flags)
	}
}

// The worker's own flags must stay revisable, or adding a name could never
// correct an earlier guess.
func TestStrangersStillReviseTheirOwnVerdict(t *testing.T) {
	r := newEpochRunner()
	r.state.Centroids["named"] = analysis.Centroid{PersonID: "named", Vector: []float32{1, 0}}
	r.state.Centroids["guess"] = analysis.Centroid{PersonID: "guess", Vector: []float32{0, 1}}
	people := []apiPerson{
		{ID: "named", Label: "Grandma"},
		{ID: "guess", PhotoCount: 1, Suspect: false, SuspectBy: "ai"},
	}
	flags := r.strangers(people)
	if len(flags) != 1 || flags[0].PersonID != "guess" || !flags[0].Suspect {
		t.Fatalf("expected the worker to flag its own cluster, got %+v", flags)
	}
}
