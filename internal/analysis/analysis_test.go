package analysis

import (
	"image"
	"image/color"
	"testing"
	"time"
)

// flat builds a solid image; sharp builds a checkerboard. They give the two ends
// of the sharpness scale without depending on a fixture file.
func flat(width, height int, value uint8) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetGray(x, y, color.Gray{Y: value})
		}
	}
	return img
}

func checker(width, height int, size int) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			value := uint8(0)
			if ((x/size)+(y/size))%2 == 1 {
				value = 255
			}
			img.SetGray(x, y, color.Gray{Y: value})
		}
	}
	return img
}

func TestDHashIsStableAndSensitive(t *testing.T) {
	base := checker(90, 80, 10)
	if DHash(base) != DHash(base) {
		t.Fatalf("dhash is not deterministic")
	}
	if Hamming(DHash(base), DHash(flat(90, 80, 128))) < 8 {
		t.Fatalf("a flat image should be far from a checkerboard")
	}
	// A one-pixel shift must stay inside the burst tolerance.
	shifted := image.NewGray(image.Rect(0, 0, 90, 80))
	for y := 0; y < 80; y++ {
		for x := 0; x < 90; x++ {
			shifted.SetGray(x, y, base.GrayAt(minInt(x+1, 89), y))
		}
	}
	if distance := Hamming(DHash(base), DHash(shifted)); distance > 20 {
		t.Fatalf("one-pixel shift moved the hash by %d bits", distance)
	}
}

func TestEvaluateRanksSharpAboveBlurred(t *testing.T) {
	sharp := Evaluate(checker(320, 240, 4))
	blurred := Evaluate(flat(320, 240, 128))
	if sharp.Score <= blurred.Score {
		t.Fatalf("sharp score %.2f should beat blurred score %.2f", sharp.Score, blurred.Score)
	}
	if sharp.Sharpness <= blurred.Sharpness {
		t.Fatalf("sharpness %.2f should beat %.2f", sharp.Sharpness, blurred.Sharpness)
	}
}

func TestEvaluatePenalisesClipping(t *testing.T) {
	blown := Evaluate(flat(320, 240, 255))
	normal := Evaluate(flat(320, 240, 128))
	if blown.Clipping < 0.99 {
		t.Fatalf("clipping = %.2f, want ~1", blown.Clipping)
	}
	if normal.Clipping != 0 {
		t.Fatalf("a mid-grey frame should not clip, got %.2f", normal.Clipping)
	}
}

func TestBuildGroupsJoinsBurstsAndDropsSingletons(t *testing.T) {
	base := time.Date(2026, 8, 3, 10, 0, 0, 0, time.UTC)
	frames := []Frame{
		{ID: "a", AlbumID: "al", TakenAt: base, DHash: 0x0F0F0F0F0F0F0F0F, Quality: 40},
		{ID: "b", AlbumID: "al", TakenAt: base.Add(400 * time.Millisecond), DHash: 0x0F0F0F0F0F0F0F0F, Quality: 88},
		{ID: "c", AlbumID: "al", TakenAt: base.Add(800 * time.Millisecond), DHash: 0x0F0F0F0F0F0F0F0F, Quality: 61},
		// A different composition two seconds later is its own photo, not a burst.
		{ID: "d", AlbumID: "al", TakenAt: base.Add(2 * time.Second), DHash: 0xF0F0F0F0F0F0F0F0, Quality: 70},
		{ID: "e", AlbumID: "other", TakenAt: base, DHash: 0x0F0F0F0F0F0F0F0F, Quality: 50},
		{ID: "f", AlbumID: "other", TakenAt: base.Add(time.Second), DHash: 0x0F0F0F0F0F0F0F0F, Quality: 55},
	}
	groups := BuildGroups(frames, DefaultGroupOptions())
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want 2", len(groups))
	}
	if groups[0].AlbumID != "al" && groups[1].AlbumID != "al" {
		t.Fatalf("expected one group per album, got %+v", groups)
	}
	for _, group := range groups {
		if group.AlbumID != "al" {
			continue
		}
		if len(group.Frames) != 3 {
			t.Fatalf("burst has %d frames, want 3", len(group.Frames))
		}
		if group.Frames[0].ID != "b" {
			t.Fatalf("best frame = %s, want b (highest quality)", group.Frames[0].ID)
		}
	}
}

// A burst's key must not change when a frame is added to the same moment, or the
// server would keep creating new groups and never clean up the old ones.
func TestGroupKeyIsAnchoredToTheEarliestFrame(t *testing.T) {
	base := time.Date(2026, 8, 3, 10, 0, 0, 0, time.UTC)
	first := BuildGroups([]Frame{
		{ID: "a", AlbumID: "al", TakenAt: base, DHash: 1, Quality: 10},
		{ID: "b", AlbumID: "al", TakenAt: base.Add(time.Second), DHash: 1, Quality: 20},
	}, DefaultGroupOptions())
	second := BuildGroups([]Frame{
		{ID: "a", AlbumID: "al", TakenAt: base, DHash: 1, Quality: 10},
		{ID: "b", AlbumID: "al", TakenAt: base.Add(time.Second), DHash: 1, Quality: 20},
		{ID: "c", AlbumID: "al", TakenAt: base.Add(1500 * time.Millisecond), DHash: 1, Quality: 30},
	}, DefaultGroupOptions())
	if len(first) != 1 || len(second) != 1 {
		t.Fatalf("expected one group each, got %d and %d", len(first), len(second))
	}
	if first[0].Key != second[0].Key {
		t.Fatalf("group key changed from %s to %s after adding a frame", first[0].Key, second[0].Key)
	}
}

func TestClassifyThresholdsAndAmbiguity(t *testing.T) {
	person := Centroid{PersonID: "p1", Vector: []float32{1, 0}, Count: 3}
	other := Centroid{PersonID: "p2", Vector: Normalize([]float32{0.8, 0.6}), Count: 3}

	clear, ok := Classify([]float32{1, 0}, []Centroid{person})
	if !ok || clear.PersonID != "p1" || clear.Similarity < 0.99 || clear.Ambiguous {
		t.Fatalf("clear match wrong: %+v", clear)
	}

	// Sits between the two centroids: best score is high, but the runner-up is
	// within 0.05, so the question belongs to a person, not to the model.
	between, ok := Classify(Normalize([]float32{0.95, 0.35}), []Centroid{person, other})
	if !ok || !between.Ambiguous {
		t.Fatalf("a face close to two people should be ambiguous: %+v", between)
	}

	if _, ok := Classify([]float32{1, 0}, nil); ok {
		t.Fatalf("an empty roster cannot produce a match")
	}
	// Dimension mismatch must not silently score as a perfect match.
	if _, ok := Classify([]float32{1, 0, 0}, []Centroid{person}); ok {
		t.Fatalf("mismatched dimensions should be skipped, leaving no candidate")
	}
}

func TestMergeKeepsVectorUnitLength(t *testing.T) {
	centroid := Centroid{PersonID: "p1", Vector: Normalize([]float32{1, 0}), Count: 1}
	merged := Merge(centroid, Normalize([]float32{0, 1}), 100)
	if length := Dot(merged.Vector, merged.Vector); length < 0.999 || length > 1.001 {
		t.Fatalf("merged vector is not unit length: %.4f", length)
	}
	if merged.Count != 2 {
		t.Fatalf("count = %d, want 2", merged.Count)
	}
}

// The middle band must not be treated as a match. Merging it drags the centroid
// toward every marginal face, the centroid widens, and the next marginal face
// matches more easily — which is how one "person" ended up holding 377 photos in
// production.
func TestMarginalSimilarityIsNotConfident(t *testing.T) {
	person := Centroid{PersonID: "p1", Vector: []float32{1, 0}, Count: 5}
	// Unit vector whose dot product with [1,0] is ~0.35: above the floor, well
	// below the confident threshold.
	match, ok := Classify(Normalize([]float32{0.35, 0.94}), []Centroid{person})
	if !ok {
		t.Fatalf("expected a candidate")
	}
	if match.Similarity < LowSimilarity || match.Similarity >= HighSimilarity {
		t.Fatalf("similarity %.3f should land in the middle band", match.Similarity)
	}
	confident := match.Similarity >= HighSimilarity && !match.Ambiguous
	if confident {
		t.Fatalf("a middle-band match must not be allowed to move the centroid")
	}
}

func TestConfidentMatchCanMoveTheCentroid(t *testing.T) {
	person := Centroid{PersonID: "p1", Vector: []float32{1, 0}, Count: 5}
	match, ok := Classify(Normalize([]float32{0.8, 0.6}), []Centroid{person})
	if !ok {
		t.Fatalf("expected a candidate")
	}
	if match.Similarity < HighSimilarity || match.Ambiguous {
		t.Fatalf("similarity %.3f should be a confident match", match.Similarity)
	}
}

func TestBoxString(t *testing.T) {
	if got := (Box{X: 0.125, Y: 0.5, W: 0.25, H: 1}).String(); got != "0.125,0.5,0.25,1" {
		t.Fatalf("box string = %q", got)
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
