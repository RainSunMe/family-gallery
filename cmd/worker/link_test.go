package main

import (
	"testing"

	"github.com/RainSunMe/family-gallery/internal/analysis"
)

func TestParseStoredBox(t *testing.T) {
	box, ok := parseStoredBox("0.1,0.2,0.3,0.4")
	if !ok || box.x != 0.1 || box.y != 0.2 || box.w != 0.3 || box.h != 0.4 {
		t.Fatalf("parsed %+v ok=%v", box, ok)
	}
	for _, text := range []string{"", "0.1,0.2", "a,b,c,d", "0.1,0.2,0,0.4", "0.1,0.2,0.3,-0.4"} {
		if _, ok := parseStoredBox(text); ok {
			t.Fatalf("%q should not parse", text)
		}
	}
}

// On a group photo the server knows three people are in it and the detector
// returns three faces; the stored box is what says which is which. Overlap is
// measured against the smaller box so the same face matches even if one of the
// sizes is off.
func TestStoredBoxIntersection(t *testing.T) {
	stored := storedBox{x: 0.1, y: 0.1, w: 0.2, h: 0.2}
	same := analysis.Box{X: 0.11, Y: 0.11, W: 0.2, H: 0.2}
	if got := stored.intersection(same); got < 0.8 {
		t.Fatalf("the same face scored %v", got)
	}
	// A box twice the size covering the same region is still the same face.
	bigger := analysis.Box{X: 0.05, Y: 0.05, W: 0.4, H: 0.4}
	if got := stored.intersection(bigger); got < 0.99 {
		t.Fatalf("a larger box over the same face scored %v", got)
	}
	elsewhere := analysis.Box{X: 0.6, Y: 0.6, W: 0.2, H: 0.2}
	if got := stored.intersection(elsewhere); got != 0 {
		t.Fatalf("a different face scored %v", got)
	}
	touching := analysis.Box{X: 0.3, Y: 0.1, W: 0.2, H: 0.2}
	if got := stored.intersection(touching); got != 0 {
		t.Fatalf("a box that only touches the edge scored %v", got)
	}
}

func TestDedupeFacesKeepsTheBestCover(t *testing.T) {
	entries := []peopleEntry{
		{PhotoID: "ph1", PersonID: "pe1", Score: 0.98, CoverScore: 0.20},
		{PhotoID: "ph1", PersonID: "pe1", Score: 0.55, CoverScore: 0.90},
		{PhotoID: "ph2", PersonID: "pe1", Score: 0.30, CoverScore: 0.10},
	}
	out := dedupeFaces(entries)
	if len(out) != 2 {
		t.Fatalf("got %d entries, want one per (photo, person)", len(out))
	}
	// The confident match on a bad photograph must not win: the surviving row is
	// also a candidate for the person's portrait.
	if out[0].CoverScore != 0.90 {
		t.Fatalf("kept cover_score %v, want the better photograph", out[0].CoverScore)
	}
	if order := []string{out[0].PhotoID, out[1].PhotoID}; order[0] != "ph1" || order[1] != "ph2" {
		t.Fatalf("output order changed: %v", order)
	}
}

// An upgrade must not resume from a cursor the previous analyzer drew: the
// photographs behind it have never been measured by the new one. This produced a
// silent no-op — the version was bumped, nothing was re-measured, and the new
// columns stayed empty with no error anywhere.
func TestCatalogStartRefusesAForeignCursor(t *testing.T) {
	if got := catalogStart("c1", "v2", "v3", 2342); got != "" {
		t.Fatalf("started at %q, want a full re-read", got)
	}
	if got := catalogStart("c1", "v3", "v3", 2342); got != "c1" {
		t.Fatalf("started at %q, want the stored cursor", got)
	}
	// A wiped state re-reads everything even for the same analyzer.
	if got := catalogStart("c1", "v3", "v3", 0); got != "" {
		t.Fatalf("started at %q with no frames, want a full re-read", got)
	}
	// State written before cursor_version existed.
	if got := catalogStart("c1", "", "v3", 10); got != "" {
		t.Fatalf("started at %q with an unversioned cursor", got)
	}
}
