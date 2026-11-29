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
	"encoding/hex"
	"image"
	"image/jpeg"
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
var portraitRenderVersion = "2"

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
	img, _, err := image.Decode(body)
	return img, err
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
		centreX = (box.x + box.w/2) * float64(width)
		centreY = (box.y + box.h/2) * float64(height)
		side = portraitPadding * float64(max(box.w*float64(width), box.h*float64(height)))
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

func (b faceBox) valid() bool {
	return b.w > 0 && b.h > 0 && b.x >= 0 && b.y >= 0 && b.x+b.w <= 1.45 && b.y+b.h <= 1.45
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
