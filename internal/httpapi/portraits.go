package httpapi

// Portraits are cropped on the server, once, from the original photograph and
// cached on disk. Three reasons it is not left to the browser:
//
//   - a face is a few percent of a frame, so cropping one out of the 1600px
//     preview leaves only a couple of hundred real pixels for the whole card
//     and reads as a blur;
//   - the alternative, shipping originals to the roster, means decoding dozens
//     of full-resolution photographs on a phone, which is several gigabytes of
//     pixel buffers and a tab that the system kills;
//   - one crop per cover, cached, so the cost is paid once instead of on every
//     roster load.
//
// The result is a square JPEG, so the interface no longer has to reproduce the
// crop geometry in CSS and cannot get it wrong.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"image"
	"image/jpeg"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	// Decoders registered for image.Decode. HEIC originals are not among them,
	// which is why every portrait falls back to the preview (always WebP).
	_ "golang.org/x/image/webp"
	_ "image/gif"
	_ "image/png"

	"golang.org/x/image/draw"

	"github.com/go-chi/chi/v5"
)

// portraitSize is the square edge in pixels. Cards are at most ~200 CSS px wide,
// so 480 covers a 2x screen with room for the detail page's larger header.
const portraitSize = 480

// portraitRenderVersion is bumped whenever the crop, the scale or the encoder
// changes. The portraits are served `immutable` for a year, so without this a
// browser that already has an image would keep it even after the server starts
// producing a better one — which is exactly how a blank render stayed on screen
// after it had been fixed. It is part of the URL and of the cache name, so a
// bump invalidates everything while a cover change still invalidates one person.
// It is a variable only so the test can prove the invalidation works.
var portraitRenderVersion = "4"

// portraitPadding is how much of the face box's longest side is added around it.
// A face box alone is a tight passport crop; a little shoulders and hair makes
// the card read as a portrait. 1.6 is the smallest factor that still recognises
// the person at card size.
const portraitPadding = 1.6

// portraitConcurrency bounds simultaneous decodes. A single 48-megapixel
// original costs ~190 MB of transient pixel buffers, so an unbounded roster
// render could exhaust memory on the host.
var portraitDecodes = make(chan struct{}, 2)

// portraitURL is the address the roster points an <img> at. The query parameter
// is derived from the cover itself, so changing the cover also changes the URL
// and the year-long browser cache cannot serve the previous portrait.
func portraitURL(personID, photoID, bbox string) string {
	return "/api/v1/people/" + personID + "/portrait?c=" + portraitToken(photoID, bbox)[:12]
}

func portraitToken(photoID, bbox string) string {
	sum := sha256.Sum256([]byte(portraitRenderVersion + "|" + photoID + "|" + bbox))
	return hex.EncodeToString(sum[:])
}

func (a *API) personPortrait(w http.ResponseWriter, r *http.Request) {
	personID := chi.URLParam(r, "personID")
	var coverRef string
	err := a.db.QueryRowContext(r.Context(),
		`SELECT `+personCoverExpr+` FROM people p WHERE p.id=? AND p.deleted_at IS NULL`, personID).Scan(&coverRef)
	if err != nil {
		a.writePortraitMiss(w)
		return
	}
	photoID, bbox, found := strings.Cut(coverRef, "|")
	if !found || photoID == "" {
		a.writePortraitMiss(w)
		return
	}
	cachePath := filepath.Join(a.portraitDir(), portraitCacheName(photoID, bbox))
	if data, err := os.ReadFile(cachePath); err == nil {
		writePortrait(w, r, data, cachePath)
		return
	}
	data, err := a.renderPortrait(r.Context(), photoID, bbox)
	if err != nil {
		a.log.Warn("portrait render failed", "photo", photoID, "error", err)
		a.writePortraitMiss(w)
		return
	}
	// Cached before it is served: a failure to write is not a failure to answer,
	// only a lost shortcut for the next request.
	a.writePortraitCache(cachePath, data)
	writePortrait(w, r, data, cachePath)
}

// writePortraitMiss answers with a 404 rather than an error, so the interface
// falls back to the thumbnail it already has. A missing portrait is not a
// broken roster.
func (a *API) writePortraitMiss(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	writeError(w, http.StatusNotFound, "NOT_FOUND", "no portrait")
}

func writePortrait(w http.ResponseWriter, r *http.Request, data []byte, cachePath string) {
	// The bytes for a given name never change (the name is a hash of the cover),
	// so the browser may keep it indefinitely.
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	w.Header().Set("ETag", `"`+strings.TrimSuffix(filepath.Base(cachePath), ".jpg")+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Header.Get("If-None-Match") == w.Header().Get("ETag") {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(data)
}

func portraitCacheName(photoID, bbox string) string {
	return portraitToken(photoID, bbox)[:16] + ".jpg"
}

// portraitDir keeps the cache beside the database, which is the one directory
// this process is already guaranteed to own and which a deployment already
// persists.
func (a *API) portraitDir() string {
	return filepath.Join(filepath.Dir(a.cfg.DatabasePath), "portraits")
}

func (a *API) writePortraitCache(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		a.log.Warn("portrait cache dir", "error", err)
		return err
	}
	// Written under a temporary name and renamed, so a concurrent reader never
	// sees a half-written JPEG.
	temp, err := os.CreateTemp(filepath.Dir(path), "portrait-*.jpg")
	if err != nil {
		a.log.Warn("portrait temp file", "error", err)
		return err
	}
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		os.Remove(temp.Name())
		return err
	}
	if err := temp.Close(); err != nil {
		os.Remove(temp.Name())
		return err
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		os.Remove(temp.Name())
		a.log.Warn("portrait cache rename", "error", err)
		return err
	}
	return nil
}

func (a *API) renderPortrait(ctx context.Context, photoID, bbox string) ([]byte, error) {
	var originalKey, previewKey string
	if err := a.db.QueryRowContext(ctx,
		`SELECT original_key,preview_key FROM photos WHERE id=? AND deleted_at IS NULL`, photoID).
		Scan(&originalKey, &previewKey); err != nil {
		return nil, err
	}
	portraitDecodes <- struct{}{}
	defer func() { <-portraitDecodes }()

	// The original, for the pixels a face actually needs. Go cannot decode HEIC,
	// so when that (or anything else unusual) fails the preview is used: it is
	// lower resolution but is always a format this process understands.
	img, err := a.decodeObject(ctx, originalKey)
	if err != nil {
		img, err = a.decodeObject(ctx, previewKey)
		if err != nil {
			return nil, err
		}
	}
	return encodePortrait(img, parseFaceBox(bbox))
}

// encodePortrait crops and re-encodes a square portrait. It is separate from the
// fetching so the geometry can be tested without a bucket.
func encodePortrait(img image.Image, box faceBox) ([]byte, error) {
	// The source image and the crop rectangle are passed separately. Passing the
	// rectangle as the image would compile: since Go 1.23 image.Rectangle also
	// implements image.Image, as a rectangle of opaque white. That mistake renders
	// a blank portrait instead of failing.
	source := portraitCrop(img, box)
	out := image.NewRGBA(image.Rect(0, 0, portraitSize, portraitSize))
	// CatmullRom rather than a nearest-neighbour scale: this is the one place in
	// the application where the result is looked at closely. draw.Src because the
	// destination is a fresh opaque canvas and the JPEG behind it has no alpha.
	draw.CatmullRom.Scale(out, out.Bounds(), img, source, draw.Src, nil)

	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, out, &jpeg.Options{Quality: 86}); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func (a *API) decodeObject(ctx context.Context, key string) (image.Image, error) {
	body, err := a.store.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	// Go's image.Decode returns the pixels exactly as stored and ignores the EXIF
	// orientation tag, which is how phone cameras almost always write a file: the
	// sensor data lies sideways or upside down and a tag says how to turn it. The
	// preview the worker measured was written by the browser, which does apply the
	// tag, so the face box is in upright coordinates. Decoding the original without
	// applying the same rotation therefore crops the wrong region and, even when it
	// happens to land on a face, shows it upside down.
	//
	// Only the head of the object is buffered: the metadata segment sits in the
	// first few kilobytes, and a photograph can be hundreds of megabytes.
	head := make([]byte, exifHeadLimit)
	read, _ := io.ReadFull(body, head)
	head = head[:read]
	img, _, err := image.Decode(io.MultiReader(bytes.NewReader(head), body))
	if err != nil {
		return nil, err
	}
	orientation := exifOrientation(head)
	if orientation != 1 {
		a.log.Info("portrait: rotating the stored image to match its EXIF tag", "key", key, "orientation", orientation)
	}
	return orientImage(img, orientation), nil
}

// exifHeadLimit is how much of an object is read to find the orientation tag.
// A thumbnail inside the metadata block can be tens of kilobytes, so this is
// generous while still being far below the size of a photograph.
const exifHeadLimit = 128 << 10

// exifOrientation returns the EXIF orientation of a JPEG (1..8), or 1 when the
// file carries no usable tag. Container formats other than JPEG have no EXIF
// block here and are already upright in practice.
func exifOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	for offset := 2; offset+4 <= len(data); {
		if data[offset] != 0xFF {
			return 1
		}
		marker := data[offset+1]
		// Fill bytes and standalone markers carry no length field.
		if marker == 0xFF {
			offset++
			continue
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD8) {
			offset += 2
			continue
		}
		// Nothing after the start of the scan is metadata.
		if marker == 0xDA || marker == 0xD9 {
			return 1
		}
		length := int(data[offset+2])<<8 | int(data[offset+3])
		if length < 2 {
			return 1
		}
		end := offset + 2 + length
		if end > len(data) {
			return 1
		}
		payload := data[offset+4 : end]
		// Several APP1 segments are allowed (XMP is one too), so the signature is
		// checked rather than assuming the first one is EXIF.
		if marker == 0xE1 && len(payload) >= 6 && string(payload[:4]) == "Exif" && payload[4] == 0 {
			return orientationFromTIFF(payload[6:])
		}
		offset = end
	}
	return 1
}

func orientationFromTIFF(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 1
	}
	if order.Uint16(tiff[2:4]) != 0x002A {
		return 1
	}
	directory := int(order.Uint32(tiff[4:8]))
	if directory < 8 || directory+2 > len(tiff) {
		return 1
	}
	entries := int(order.Uint16(tiff[directory : directory+2]))
	for index := 0; index < entries; index++ {
		entry := directory + 2 + index*12
		if entry+12 > len(tiff) {
			return 1
		}
		if order.Uint16(tiff[entry:entry+2]) != 0x0112 {
			continue
		}
		// A single SHORT value is stored in the first two bytes of the value field.
		value := int(order.Uint16(tiff[entry+8 : entry+10]))
		if value < 1 || value > 8 {
			return 1
		}
		return value
	}
	return 1
}

// orientImage applies an EXIF orientation so that the pixels are upright. All
// eight values are axis-preserving, so each is a permutation of the two axes plus
// optional mirroring. The copy is skipped for the common value 1.
func orientImage(img image.Image, orientation int) image.Image {
	if orientation < 2 || orientation > 8 {
		return img
	}
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width == 0 || height == 0 {
		return img
	}
	// Values 5..8 exchange the axes, so the result is taller than it is wide.
	target := image.Rect(0, 0, width, height)
	if orientation >= 5 {
		target = image.Rect(0, 0, height, width)
	}
	out := image.NewRGBA(target)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			var toX, toY int
			switch orientation {
			case 2:
				toX, toY = width-1-x, y
			case 3:
				toX, toY = width-1-x, height-1-y
			case 4:
				toX, toY = x, height-1-y
			case 5:
				toX, toY = y, x
			case 6:
				toX, toY = height-1-y, x
			case 7:
				toX, toY = height-1-y, width-1-x
			case 8:
				toX, toY = y, width-1-x
			}
			out.Set(toX, toY, img.At(bounds.Min.X+x, bounds.Min.Y+y))
		}
	}
	return out
}

// portraitCrop returns a square around the face. The box is given as fractions
// of the frame; a missing box means the whole photograph is the subject, which
// is what a hand-picked cover without a detected face wants.
func portraitCrop(img image.Image, box faceBox) image.Rectangle {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width == 0 || height == 0 {
		return bounds
	}
	var centreX, centreY, side float64
	if box.valid() {
		// The visible part of the box, not its nominal centre: a face at the edge is
		// framed by the half of it that is actually in the picture.
		relativeX, relativeY := box.centre()
		centreX = relativeX * float64(width)
		centreY = relativeY * float64(height)
		side = portraitPadding * math.Max(box.w*float64(width), box.h*float64(height))
	} else {
		centreX, centreY = float64(width)/2, float64(height)/2
		side = float64(min(width, height))
	}
	// Never smaller than this even for a tiny detected face: below it the crop is
	// a handful of source pixels and no resampling can help.
	side = max(side, 0.16*float64(min(width, height)))
	side = min(side, float64(min(width, height)))

	left := centreX - side/2
	top := centreY - side/2
	// Slide the square inside the frame instead of shrinking it, so a face at the
	// edge stays fully in the crop.
	left = min(max(left, 0), float64(width)-side)
	top = min(max(top, 0), float64(height)-side)
	rect := image.Rect(
		int(left), int(top),
		int(left+side), int(top+side),
	).Add(bounds.Min)
	return rect.Intersect(bounds)
}

// faceBox is the stored "x,y,w,h" fraction string, parsed. An empty or
// malformed value yields an invalid box rather than an error: the roster has to
// keep working for photos analysed before boxes were recorded.
type faceBox struct{ x, y, w, h float64 }

// valid reports whether the box can be used as a crop target. A detector
// routinely returns a box that runs slightly past the edge of the frame, because
// a face at the border is genuinely half outside the photograph. Rejecting those
// and falling back to a centred crop of the whole picture turned a face into a
// full-length snapshot on a third of the roster, so a partly-outside box counts.
// Only a box with no size, or one that lies entirely outside the frame, is
// unusable.
func (b faceBox) valid() bool {
	if b.w <= 0 || b.h <= 0 {
		return false
	}
	// Clamped overlap with the unit square, as a fraction of the box itself.
	left := math.Max(b.x, 0)
	top := math.Max(b.y, 0)
	right := math.Min(b.x+b.w, 1)
	bottom := math.Min(b.y+b.h, 1)
	if right <= left || bottom <= top {
		return false
	}
	visible := (right - left) * (bottom - top) / (b.w * b.h)
	// A box that is almost entirely off-screen is a detection artefact, not a face
	// whose surroundings are worth cropping.
	return visible >= 0.25
}

// centre returns the middle of the visible part of the box, so a face cut by the
// edge is framed by the half of it that exists rather than by the half that does
// not.
func (b faceBox) centre() (float64, float64) {
	left := math.Max(b.x, 0)
	top := math.Max(b.y, 0)
	right := math.Min(b.x+b.w, 1)
	bottom := math.Min(b.y+b.h, 1)
	return (left + right) / 2, (top + bottom) / 2
}

func parseFaceBox(text string) faceBox {
	var box faceBox
	parts := strings.Split(strings.TrimSpace(text), ",")
	if len(parts) != 4 {
		return faceBox{}
	}
	for index, target := range []*float64{&box.x, &box.y, &box.w, &box.h} {
		value, err := strconv.ParseFloat(strings.TrimSpace(parts[index]), 64)
		if err != nil {
			return faceBox{}
		}
		*target = value
	}
	return box
}
