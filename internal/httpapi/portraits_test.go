package httpapi

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"strconv"
	"strings"
	"testing"
)

// A face box of "x,y,w,h" must be read as fractions of the frame, and anything
// unreadable must fall back to the whole frame rather than to a wrong crop.
func TestParseFaceBox(t *testing.T) {
	box := parseFaceBox("0.1,0.2,0.3,0.4")
	if !box.valid() {
		t.Fatalf("expected a valid box, got %+v", box)
	}
	if box.x != 0.1 || box.y != 0.2 || box.w != 0.3 || box.h != 0.4 {
		t.Fatalf("parsed %+v", box)
	}
	for _, raw := range []string{"", "0.1,0.2", "a,b,c,d", "0.1,0.2,0,0.4", "0.1,0.2,-0.3,0.4"} {
		if parseFaceBox(raw).valid() {
			t.Fatalf("%q should not be usable", raw)
		}
	}
}

// The crop must contain the face and stay inside the frame, which is the whole
// contract: a crop that leaves the image is a black band, and one that misses the
// face makes the roster useless.
func TestPortraitCropContainsTheFace(t *testing.T) {
	frame := image.NewRGBA(image.Rect(0, 0, 4000, 3000))
	box := parseFaceBox("0.44,0.30,0.12,0.16")
	centreX := (box.x + box.w/2) * 4000
	centreY := (box.y + box.h/2) * 3000
	crop := portraitCrop(frame, box)
	if crop.Dx() != crop.Dy() {
		t.Fatalf("crop is not square: %v", crop)
	}
	if !crop.In(frame.Bounds()) {
		t.Fatalf("crop %v leaves the frame %v", crop, frame.Bounds())
	}
	if faceX := float64(crop.Min.X) + float64(crop.Dx())/2; faceX != centreX {
		t.Fatalf("centre x = %v, want %v", faceX, centreX)
	}
	if faceY := float64(crop.Min.Y) + float64(crop.Dy())/2; faceY != centreY {
		t.Fatalf("centre y = %v, want %v", faceY, centreY)
	}
	// A tight box alone is a passport crop; the portrait adds surroundings.
	if crop.Dx() <= int(0.12*4000) {
		t.Fatalf("crop %d px is not larger than the face box", crop.Dx())
	}
}

// A face in the corner has to be slid inside the frame, not cut in half.
func TestPortraitCropSlidesInsideTheFrame(t *testing.T) {
	frame := image.NewRGBA(image.Rect(0, 0, 1200, 900))
	crop := portraitCrop(frame, parseFaceBox("0.90,0.86,0.09,0.12"))
	if !crop.In(frame.Bounds()) {
		t.Fatalf("crop %v leaves the frame", crop)
	}
	if crop.Dx() != crop.Dy() {
		t.Fatalf("crop is not square: %v", crop)
	}
	if crop.Max.X != 1200 || crop.Max.Y != 900 {
		t.Fatalf("crop %v should sit against the far corner", crop)
	}
}

// No box means the whole photograph is the subject: a human picked this cover,
// maybe from a photo where no face was detected.
func TestPortraitCropWithoutABoxIsCentred(t *testing.T) {
	frame := image.NewRGBA(image.Rect(0, 0, 1600, 1200))
	crop := portraitCrop(frame, faceBox{})
	if crop.Dx() != crop.Dy() || crop.Dx() != 1200 {
		t.Fatalf("crop %v should be the largest centred square", crop)
	}
	if crop.Min.X != 200 || crop.Min.Y != 0 {
		t.Fatalf("crop %v is not centred", crop)
	}
}

// The URL has to change when the cover does, or the year-long immutable cache
// would keep serving the previous portrait.
func TestPortraitURLTracksTheCover(t *testing.T) {
	first := portraitURL("pe1", "ph1", "0.1,0.1,0.2,0.2")
	if again := portraitURL("pe1", "ph1", "0.1,0.1,0.2,0.2"); again != first {
		t.Fatalf("unstable url: %q then %q", first, again)
	}
	if other := portraitURL("pe1", "ph2", "0.1,0.1,0.2,0.2"); other == first {
		t.Fatalf("a different cover must produce a different url")
	}
}

// Serving portraits as immutable for a year means a change in how they are
// rendered is invisible to any browser that already has one. That is not
// theoretical: a blank render stayed on screen after the bug was fixed. The
// render version must therefore be part of both the URL and the cache name.
func TestPortraitCacheNameTracksTheRenderVersion(t *testing.T) {
	name := portraitCacheName("ph1", "0.1,0.1,0.2,0.2")
	if !strings.HasSuffix(name, ".jpg") {
		t.Fatalf("cache name %q should be a jpg", name)
	}
	token := portraitToken("ph1", "0.1,0.1,0.2,0.2")
	if !strings.HasPrefix(name, token[:16]) {
		t.Fatalf("cache name %q must derive from the token, got %q", name, token)
	}
	// The version is what makes a bump invalidate everything, so it must not be
	// possible to reach the same token with a different version.
	before := portraitToken("ph1", "0.1,0.1,0.2,0.2")
	original := portraitRenderVersion
	defer func() { portraitRenderVersion = original }()
	portraitRenderVersion = "999"
	if after := portraitToken("ph1", "0.1,0.1,0.2,0.2"); after == before {
		t.Fatalf("bumping the render version left the token unchanged")
	}
	if _, err := strconv.Atoi(original); err != nil {
		t.Fatalf("the render version should be an integer, got %q", original)
	}
}

// The encoded portrait must be the photograph. Regression: passing the crop
// rectangle as the source image compiles (image.Rectangle is an image.Image of
// opaque white since Go 1.23) and produces a blank portrait, which is invisible
// to every geometric assertion above.
func TestEncodePortraitKeepsThePhotograph(t *testing.T) {
	source := image.NewRGBA(image.Rect(0, 0, 800, 600))
	for y := 0; y < 600; y++ {
		for x := 0; x < 800; x++ {
			source.Set(x, y, color.RGBA{R: uint8(x % 251), G: uint8(y % 241), B: 60, A: 255})
		}
	}
	data, err := encodePortrait(source, parseFaceBox("0.3,0.2,0.2,0.25"))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	portrait, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if portrait.Bounds().Dx() != portraitSize || portrait.Bounds().Dy() != portraitSize {
		t.Fatalf("portrait is %v, want %dx%d", portrait.Bounds(), portraitSize, portraitSize)
	}
	// A photograph is not one flat colour. A blank crop is, and its variance is
	// zero in every channel.
	var sum, sumSquares float64
	samples := 0
	for y := 0; y < portraitSize; y += 7 {
		for x := 0; x < portraitSize; x += 7 {
			red, _, _, _ := portrait.At(x, y).RGBA()
			value := float64(red >> 8)
			sum += value
			sumSquares += value * value
			samples++
		}
	}
	mean := sum / float64(samples)
	if variance := sumSquares/float64(samples) - mean*mean; variance < 100 {
		t.Fatalf("portrait looks flat: mean %v variance %v", mean, variance)
	}
	if mean > 250 {
		t.Fatalf("portrait is white: mean %v", mean)
	}
}
