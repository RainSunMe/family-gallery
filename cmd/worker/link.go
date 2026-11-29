package main

import (
	"strconv"
	"strings"

	"github.com/RainSunMe/family-gallery/internal/analysis"
)

// storedBox is a face box read back from a link the server already holds. It is
// used for one decision: on a photo with several people, which detected face
// belongs to which of them.
type storedBox struct {
	x, y, w, h float64
}

func parseStoredBox(text string) (storedBox, bool) {
	parts := strings.Split(strings.TrimSpace(text), ",")
	if len(parts) != 4 {
		return storedBox{}, false
	}
	var box storedBox
	for index, target := range []*float64{&box.x, &box.y, &box.w, &box.h} {
		value, err := strconv.ParseFloat(strings.TrimSpace(parts[index]), 64)
		if err != nil {
			return storedBox{}, false
		}
		*target = value
	}
	if box.w <= 0 || box.h <= 0 {
		return storedBox{}, false
	}
	return box, true
}

// intersection is the overlap as a fraction of the smaller of the two boxes, so
// two boxes covering the same face at different sizes still match. A plain
// intersection-over-union would score that pair low and send a face to the wrong
// person.
func (b storedBox) intersection(other analysis.Box) float64 {
	left := max(b.x, other.X)
	top := max(b.y, other.Y)
	right := min(b.x+b.w, other.X+other.W)
	bottom := min(b.y+b.h, other.Y+other.H)
	if right <= left || bottom <= top {
		return 0
	}
	smaller := min(b.w*b.h, other.W*other.H)
	if smaller <= 0 {
		return 0
	}
	overlap := (right - left) * (bottom - top) / smaller
	// Boxes that merely touch differ by a rounding error, not by a real overlap.
	// Without this a pair of adjacent faces would both score, and the tie would be
	// broken by map iteration order.
	if overlap < 1e-9 {
		return 0
	}
	return overlap
}
