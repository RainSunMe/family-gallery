package httpapi

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"strconv"
	"strings"
	"testing"
)

// A box of "x,y,w,h" must be read as fractions of the frame, and anything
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

// A detector returns boxes that run past the edge whenever a face is at the edge
// of the photograph. Treating those as "no coordinates" fell back to a centred
// crop of the whole picture, which is why a third of a real roster showed a
// full-length snapshot instead of a face.
func TestFaceBoxAcceptsAPartlyOutsideBox(t *testing.T) {
	cases := []string{
		"-0.0176,0.381,0.0802,0.0831",  // clipped on the left
		"0.0205,-0.0466,0.0926,0.2394", // clipped on the top
		"0.9531,0.3913,0.047,0.0851",   // clipped on the right
		"0.1,0.95,0.2,0.2",             // clipped at the bottom
	}
	for _, raw := range cases {
		if box := parseFaceBox(raw); !box.valid() {
			t.Fatalf("%q should still be usable", raw)
		}
	}
	// The centre must be the middle of the part that exists.
	box := parseFaceBox("-0.1,0.4,0.2,0.2")
	if x, y := box.centre(); math.Abs(x-0.05) > 1e-9 || math.Abs(y-0.5) > 1e-9 {
		t.Fatalf("centre of a clipped box is (%v,%v), want (0.05,0.5)", x, y)
	}
	// A detection almost entirely off the frame is not a face.
	if parseFaceBox("-0.9,0.4,0.2,0.2").valid() {
		t.Fatalf("a box that is 50%% outside is not usable")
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

// jpegWithOrientation builds the smallest JPEG head that carries an EXIF
// orientation tag, so the parser can be tested without a real photograph.
func jpegWithOrientation(orientation int, littleEndian bool) []byte {
	tiff := make([]byte, 0, 26)
	var order binary.AppendByteOrder = binary.BigEndian
	header := []byte{'M', 'M'}
	if littleEndian {
		order = binary.LittleEndian
		header = []byte{'I', 'I'}
	}
	tiff = append(tiff, header...)
	tiff = order.AppendUint16(tiff, 0x002A)
	tiff = order.AppendUint32(tiff, 8)      // IFD0 immediately follows the header
	tiff = order.AppendUint16(tiff, 1)      // one entry
	tiff = order.AppendUint16(tiff, 0x0112) // Orientation
	tiff = order.AppendUint16(tiff, 3)      // SHORT
	tiff = order.AppendUint32(tiff, 1)      // one value
	tiff = order.AppendUint16(tiff, uint16(orientation))
	tiff = append(tiff, 0, 0)          // padding of the 4-byte value field
	tiff = order.AppendUint32(tiff, 0) // no next directory

	payload := append([]byte("Exif\x00\x00"), tiff...)
	segmentLength := len(payload) + 2
	out := []byte{0xFF, 0xD8, 0xFF, 0xE1, byte(segmentLength >> 8), byte(segmentLength)}
	out = append(out, payload...)
	// A start-of-scan marker, so the parser has to stop looking rather than run
	// into entropy-coded data.
	return append(out, 0xFF, 0xDA, 0x00, 0x02)
}

func TestExifOrientation(t *testing.T) {
	for _, littleEndian := range []bool{true, false} {
		for want := 1; want <= 8; want++ {
			if got := exifOrientation(jpegWithOrientation(want, littleEndian)); got != want {
				t.Fatalf("orientation %d (littleEndian=%v) read as %d", want, littleEndian, got)
			}
		}
	}
	// No metadata, a truncated block, or a bogus value all mean "already upright".
	for name, data := range map[string][]byte{
		"png":          {0x89, 'P', 'N', 'G'},
		"jpeg-no-exif": {0xFF, 0xD8, 0xFF, 0xDA, 0x00, 0x02},
		"truncated":    jpegWithOrientation(6, true)[:16],
		"out-of-range": jpegWithOrientation(9, true),
		"empty":        {},
	} {
		if got := exifOrientation(data); got != 1 {
			t.Fatalf("%s should read as upright, got %d", name, got)
		}
	}
}

// The reference transforms below are deliberately written differently from the
// ones in orientImage: a test that reuses the implementation's formula only
// proves the code agrees with itself.
func rotate180(src image.Image) image.Image {
	b := src.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			out.Set(x, y, src.At(b.Max.X-1-x, b.Max.Y-1-y))
		}
	}
	return out
}

func flip(src image.Image, horizontal bool) image.Image {
	b := src.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			sx, sy := b.Min.X+x, b.Min.Y+y
			if horizontal {
				sx = b.Max.X - 1 - x
			} else {
				sy = b.Max.Y - 1 - y
			}
			out.Set(x, y, src.At(sx, sy))
		}
	}
	return out
}

// rotateQuarter turns the picture by a quarter and writes the axes in the order
// the result needs, which is what a camera stores for orientations 6 and 8.
func rotateQuarter(src image.Image, clockwise bool) image.Image {
	b := src.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dy(), b.Dx()))
	for y := 0; y < b.Dx(); y++ {
		for x := 0; x < b.Dy(); x++ {
			if clockwise {
				out.Set(x, y, src.At(b.Min.X+y, b.Max.Y-1-x))
			} else {
				out.Set(x, y, src.At(b.Max.X-1-y, b.Min.Y+x))
			}
		}
	}
	return out
}

func swapAxes(src image.Image) image.Image {
	b := src.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dy(), b.Dx()))
	for y := 0; y < b.Dx(); y++ {
		for x := 0; x < b.Dy(); x++ {
			out.Set(x, y, src.At(b.Min.X+y, b.Min.Y+x))
		}
	}
	return out
}

func antiSwapAxes(src image.Image) image.Image {
	b := src.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dy(), b.Dx()))
	for y := 0; y < b.Dx(); y++ {
		for x := 0; x < b.Dy(); x++ {
			out.Set(x, y, src.At(b.Max.X-1-y, b.Max.Y-1-x))
		}
	}
	return out
}

func TestOrientImageMatchesItsTag(t *testing.T) {
	upright := image.NewRGBA(image.Rect(0, 0, 4, 3))
	for y := 0; y < 3; y++ {
		for x := 0; x < 4; x++ {
			upright.Set(x, y, color.RGBA{R: uint8(10 + x*40), G: uint8(20 + y*60), B: 100, A: 255})
		}
	}
	// What a camera actually stores: the pixels are already turned, and the tag
	// names the turn needed to get back to upright.
	stored := map[int]image.Image{
		1: upright,
		2: flip(upright, true),
		3: rotate180(upright),
		4: flip(upright, false),
		5: swapAxes(upright),
		6: rotateQuarter(upright, false),
		7: antiSwapAxes(upright),
		8: rotateQuarter(upright, true),
	}
	for orientation := 1; orientation <= 8; orientation++ {
		got := orientImage(stored[orientation], orientation)
		if got.Bounds().Dx() != upright.Bounds().Dx() || got.Bounds().Dy() != upright.Bounds().Dy() {
			t.Fatalf("orientation %d produced %v, want %v", orientation, got.Bounds(), upright.Bounds())
		}
		for y := 0; y < 3; y++ {
			for x := 0; x < 4; x++ {
				want := upright.At(x, y)
				if got.At(x, y) != want {
					t.Fatalf("orientation %d: pixel (%d,%d) is %v, want %v", orientation, x, y, got.At(x, y), want)
				}
			}
		}
	}
	if got := orientImage(upright, 1); got != image.Image(upright) {
		t.Fatalf("orientation 1 should not copy the image")
	}
}

// The production symptom: the face box is in the upright coordinate system but
// the original is stored turned, so the portrait cropped someone else's shoulder
// and then showed it upside down.
func TestPortraitFindsTheFaceOnARotatedOriginal(t *testing.T) {
	const box = "0.60,0.55,0.20,0.20"
	upright := image.NewRGBA(image.Rect(0, 0, 800, 600))
	// A grey field with one unmistakable red patch where the face is.
	for y := 0; y < 600; y++ {
		for x := 0; x < 800; x++ {
			upright.Set(x, y, color.RGBA{R: 120, G: 130, B: 140, A: 255})
		}
	}
	for y := int(0.55 * 600); y < int(0.75*600); y++ {
		for x := int(0.60 * 800); x < int(0.80*800); x++ {
			upright.Set(x, y, color.RGBA{R: 240, G: 20, B: 20, A: 255})
		}
	}

	// Fraction of the middle of the portrait that is the red patch.
	redness := func(img image.Image) float64 {
		inner := image.Rect(120, 120, portraitSize-120, portraitSize-120)
		hits, total := 0, 0
		for y := inner.Min.Y; y < inner.Max.Y; y += 4 {
			for x := inner.Min.X; x < inner.Max.X; x += 4 {
				r, g, b, _ := img.At(x, y).RGBA()
				total++
				if r>>8 > 180 && g>>8 < 90 && b>>8 < 90 {
					hits++
				}
			}
		}
		return float64(hits) / float64(total)
	}

	stored := map[int]image.Image{
		3: rotate180(upright),
		6: rotateQuarter(upright, false),
		8: rotateQuarter(upright, true),
	}
	for orientation, turned := range stored {
		data, err := encodePortrait(orientImage(turned, orientation), parseFaceBox(box))
		if err != nil {
			t.Fatalf("orientation %d: %v", orientation, err)
		}
		portrait, err := jpeg.Decode(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("orientation %d decode: %v", orientation, err)
		}
		if got := redness(portrait); got < 0.9 {
			t.Fatalf("orientation %d: only %.0f%% of the portrait is the face", orientation, got*100)
		}

		// And the assertion above has to be able to fail: cropping the turned
		// pixels with the same box, which is what the bug did, misses the patch.
		broken, err := encodePortrait(turned, parseFaceBox(box))
		if err != nil {
			t.Fatalf("orientation %d control: %v", orientation, err)
		}
		brokenPortrait, err := jpeg.Decode(bytes.NewReader(broken))
		if err != nil {
			t.Fatalf("orientation %d control decode: %v", orientation, err)
		}
		if got := redness(brokenPortrait); got > 0.1 {
			t.Fatalf("orientation %d: the control crop should miss the face, got %.0f%%", orientation, got*100)
		}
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
