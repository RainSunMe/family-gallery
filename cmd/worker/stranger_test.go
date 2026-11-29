package main

import (
	"testing"

	"github.com/RainSunMe/family-gallery/internal/analysis"
)

// unit builds a normalised vector whose similarity to the base vector is set by
// one orthogonal component, so the tests can say "this looks like that person by
// 0.30" instead of hand-writing 512 floats.
func unit(base []float32, similarity float64) []float32 {
	out := make([]float32, len(base))
	for i := range base {
		out[i] = float32(float64(base[i]) * similarity)
	}
	// A single orthogonal component supplies the rest of the length.
	out[1] = float32(1 - similarity*similarity)
	if rest := 1 - similarity*similarity; rest > 0 {
		out[1] = float32(sqrt(rest))
	}
	return analysis.Normalize(out)
}

func sqrt(value float64) float64 {
	if value <= 0 {
		return 0
	}
	// Newton's method is enough for a test helper.
	guess := value
	for i := 0; i < 40; i++ {
		guess = (guess + value/guess) / 2
	}
	return guess
}

func base() []float32 {
	vec := make([]float32, 8)
	vec[0] = 1
	return vec
}

func newStrangerRunner(centroids map[string]analysis.Centroid) *runner {
	return &runner{state: &state{Centroids: centroids}}
}

func sortFlags(flags []strangerFlag) []strangerFlag {
	return flags
}

// A cluster with one photograph that resembles nobody named is a bystander.
func TestStrangersFlagsALoneUnfamiliarCluster(t *testing.T) {
	named := analysis.Centroid{PersonID: "pe-named", Vector: base(), Count: 40}
	loner := unit(base(), 0.10)
	r := newStrangerRunner(map[string]analysis.Centroid{
		"pe-named": named,
		"pe-loner": {PersonID: "pe-loner", Vector: loner, Count: 1},
	})
	people := []apiPerson{
		{ID: "pe-named", Label: "Grandma", PhotoCount: 40},
		{ID: "pe-loner", PhotoCount: 1},
	}
	flags := r.strangers(people)
	if len(flags) != 1 || flags[0].PersonID != "pe-loner" || !flags[0].Suspect {
		t.Fatalf("flags = %+v", flags)
	}
}

// Two photographs is the strongest sign that someone is not a passer-by, so the
// cluster is left alone even though the similarity is just as low.
func TestStrangersLeavesClustersWithTwoPhotographs(t *testing.T) {
	r := newStrangerRunner(map[string]analysis.Centroid{
		"pe-named": {PersonID: "pe-named", Vector: base(), Count: 40},
		"pe-two":   {PersonID: "pe-two", Vector: unit(base(), 0.05), Count: 2},
	})
	people := []apiPerson{
		{ID: "pe-named", Label: "Grandma", PhotoCount: 40},
		{ID: "pe-two", PhotoCount: 2},
	}
	if flags := r.strangers(people); len(flags) != 0 {
		t.Fatalf("a two-photograph cluster was flagged: %+v", flags)
	}
}

// One photograph that clearly resembles a named person is a fragment of theirs,
// not a stranger.
func TestStrangersKeepsALikelyFragment(t *testing.T) {
	r := newStrangerRunner(map[string]analysis.Centroid{
		"pe-named": {PersonID: "pe-named", Vector: base(), Count: 40},
		"pe-frag":  {PersonID: "pe-frag", Vector: unit(base(), 0.55), Count: 1},
	})
	people := []apiPerson{
		{ID: "pe-named", Label: "Grandma", PhotoCount: 40},
		{ID: "pe-frag", PhotoCount: 1},
	}
	if flags := r.strangers(people); len(flags) != 0 {
		t.Fatalf("a likely fragment of a named person was flagged: %+v", flags)
	}
}

// The measured overlap is real and this test pins the cost of it: a fragment
// scoring 0.30 — inside the band where same-person and different-person pairs are
// indistinguishable (0.283 .. 0.343) — is flagged as a bystander. The cluster is
// not deleted, so it can be rescued; what the test protects is that the number in
// the constant is not quietly changed without someone re-reading this.
func TestStrangersFlagsTheAmbiguousBand(t *testing.T) {
	r := newStrangerRunner(map[string]analysis.Centroid{
		"pe-named": {PersonID: "pe-named", Vector: base(), Count: 40},
		"pe-band":  {PersonID: "pe-band", Vector: unit(base(), 0.30), Count: 1},
	})
	people := []apiPerson{
		{ID: "pe-named", Label: "Grandma", PhotoCount: 40},
		{ID: "pe-band", PhotoCount: 1},
	}
	flags := r.strangers(people)
	if len(flags) != 1 || !flags[0].Suspect {
		t.Fatalf("flags = %+v, want the ambiguous cluster flagged", flags)
	}
}

// A name is a human saying "this is real". It outranks every score, so a named
// cluster is never flagged and never cleared by the worker.
func TestStrangersNeverTouchesANamedPerson(t *testing.T) {
	r := newStrangerRunner(map[string]analysis.Centroid{
		"pe-named":  {PersonID: "pe-named", Vector: base(), Count: 40},
		"pe-named2": {PersonID: "pe-named2", Vector: unit(base(), 0.02), Count: 1},
	})
	people := []apiPerson{
		{ID: "pe-named", Label: "Grandma", PhotoCount: 40},
		{ID: "pe-named2", Label: "Uncle", PhotoCount: 1, Suspect: true},
	}
	if flags := r.strangers(people); len(flags) != 0 {
		t.Fatalf("a named person was flagged or cleared: %+v", flags)
	}
}

// With nothing named, "resembles nobody" is vacuously true for every cluster and
// flagging them all would empty the roster. The worker must stay silent.
func TestStrangersStaysSilentWithoutNames(t *testing.T) {
	r := newStrangerRunner(map[string]analysis.Centroid{
		"pe-a": {PersonID: "pe-a", Vector: base(), Count: 1},
	})
	people := []apiPerson{{ID: "pe-a", PhotoCount: 1}}
	if flags := r.strangers(people); len(flags) != 0 {
		t.Fatalf("flagged clusters without a single name: %+v", flags)
	}
}

// A cluster that grew past one photograph must have its old flag removed, or it
// would stay hidden after the evidence arrived.
func TestStrangersClearsAFlagThatIsNoLongerJustified(t *testing.T) {
	r := newStrangerRunner(map[string]analysis.Centroid{
		"pe-named": {PersonID: "pe-named", Vector: base(), Count: 40},
		"pe-grew":  {PersonID: "pe-grew", Vector: unit(base(), 0.05), Count: 3},
	})
	people := []apiPerson{
		{ID: "pe-named", Label: "Grandma", PhotoCount: 40},
		{ID: "pe-grew", PhotoCount: 3, Suspect: true},
	}
	flags := r.strangers(people)
	if len(flags) != 1 || flags[0].PersonID != "pe-grew" || flags[0].Suspect {
		t.Fatalf("flags = %+v, want pe-grew cleared", flags)
	}
}

// Only a change is reported, so a quiet cycle stays quiet.
func TestStrangersReportsOnlyChanges(t *testing.T) {
	r := newStrangerRunner(map[string]analysis.Centroid{
		"pe-named": {PersonID: "pe-named", Vector: base(), Count: 40},
		"pe-loner": {PersonID: "pe-loner", Vector: unit(base(), 0.05), Count: 1},
	})
	people := []apiPerson{
		{ID: "pe-named", Label: "Grandma", PhotoCount: 40},
		{ID: "pe-loner", PhotoCount: 1, Suspect: true},
	}
	if flags := r.strangers(people); len(flags) != 0 {
		t.Fatalf("re-reported an unchanged flag: %+v", flags)
	}
}
