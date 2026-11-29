package analysis

import (
	"math"
	"testing"
)

// The ranking exists to stop a confident match from winning with a bad
// photograph, so the properties that matter are about order, not exact values.
func TestCoverScorePrefersTheFrontalFace(t *testing.T) {
	// A sharp, large profile against a soft, small frontal.
	profile := CoverScore(0.15, 95, 1.0/16)
	frontal := CoverScore(0.95, 55, 1.0/36)
	if frontal <= profile {
		t.Fatalf("frontal (%.3f) should beat a sharp profile (%.3f)", frontal, profile)
	}
}

func TestCoverScorePrefersASharpFace(t *testing.T) {
	sharp := CoverScore(0.8, 90, 0.02)
	blurred := CoverScore(0.8, 25, 0.02)
	if sharp <= blurred {
		t.Fatalf("sharp (%.3f) should beat blurred (%.3f)", sharp, blurred)
	}
}

func TestCoverScorePrefersABiggerFace(t *testing.T) {
	close := CoverScore(0.8, 70, 0.09)
	group := CoverScore(0.8, 70, 0.002)
	if close <= group {
		t.Fatalf("close-up (%.3f) should beat a face in a group shot (%.3f)", close, group)
	}
}

// A face the detector cannot score frontally must not be pushed to the bottom:
// an unknown frontal means "the provider did not say", which is different from
// "this is a profile". It loses to a known frontal and still beats a known
// profile, so a rolled-out provider does not reorder an entire roster.
func TestCoverScoreTreatsUnknownFrontalAsNeutralNotWorst(t *testing.T) {
	unknown := CoverScore(0, 70, 0.03)
	known := CoverScore(0.9, 70, 0.03)
	profile := CoverScore(0.1, 70, 0.03)
	if !(profile < unknown && unknown < known) {
		t.Fatalf("expected profile(%.3f) < unknown(%.3f) < frontal(%.3f)", profile, unknown, known)
	}
}

// Out-of-range inputs come from a provider, which is not to be trusted for
// arithmetic. Nothing may escape 0..1, and NaN must not poison a sort.
func TestCoverScoreIsBoundedAndFinite(t *testing.T) {
	cases := [][3]float64{
		{0, 0, 0},
		{1, 100, 1},
		{-5, -20, -1},
		{2, 400, 4},
		{math.NaN(), 50, 0.02},
	}
	for _, input := range cases {
		got := CoverScore(input[0], input[1], input[2])
		if math.IsNaN(got) {
			t.Fatalf("%v produced NaN", input)
		}
		if got < 0 || got > 1.0000001 {
			t.Fatalf("%v produced %v, outside 0..1", input, got)
		}
	}
}
