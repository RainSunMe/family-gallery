package analysis

import (
	"crypto/sha1"
	"encoding/hex"
	"sort"
	"time"
)

// Frame is what the worker keeps about one photo between runs. It carries the
// two things grouping needs and the one thing ranking needs, and nothing else:
// the worker's state is a cache that may be deleted at any moment.
type Frame struct {
	ID      string    `json:"id"`
	AlbumID string    `json:"album_id"`
	TakenAt time.Time `json:"taken_at"`
	DHash   uint64    `json:"dhash"`
	Quality float64   `json:"quality"`
	Width   int       `json:"width"`
	Height  int       `json:"height"`
}

// Group is one burst: frames of the same moment, ordered best first.
type Group struct {
	Key     string
	AlbumID string
	Frames  []Frame // best first
}

// GroupOptions controls how eagerly frames are joined. The defaults are tuned
// for phone burst shooting: frames are seconds apart and nearly identical, so a
// wider window risks merging two genuinely different compositions.
type GroupOptions struct {
	// MaxGap joins frames taken at most this far apart.
	MaxGap time.Duration
	// MaxHamming is the dHash distance below which two frames count as "the same
	// view". 12 bits of 64 tolerates a small shift or a different exposure.
	MaxHamming int
	// MinSize drops one-frame groups: a lone photo is not a burst.
	MinSize int
}

// DefaultGroupOptions is the configuration the worker ships with.
func DefaultGroupOptions() GroupOptions {
	return GroupOptions{MaxGap: 2 * time.Second, MaxHamming: 12, MinSize: 2}
}

// BuildGroups clusters frames per album. Frames are sorted by capture time, and
// a frame joins the current group when it is close in time *and* similar in
// appearance; either test alone produces wrong groups (a slow shutter burst
// spans seconds, two photographers shooting the same second do not match).
func BuildGroups(frames []Frame, options GroupOptions) []Group {
	if options.MaxGap <= 0 {
		options.MaxGap = 2 * time.Second
	}
	if options.MaxHamming <= 0 {
		options.MaxHamming = 12
	}
	if options.MinSize < 1 {
		options.MinSize = 1
	}
	byAlbum := map[string][]Frame{}
	for _, frame := range frames {
		byAlbum[frame.AlbumID] = append(byAlbum[frame.AlbumID], frame)
	}
	groups := make([]Group, 0)
	for albumID, albumFrames := range byAlbum {
		sort.Slice(albumFrames, func(i, j int) bool {
			if !albumFrames[i].TakenAt.Equal(albumFrames[j].TakenAt) {
				return albumFrames[i].TakenAt.Before(albumFrames[j].TakenAt)
			}
			return albumFrames[i].ID < albumFrames[j].ID
		})
		current := make([]Frame, 0)
		flush := func() {
			if len(current) < options.MinSize {
				current = nil
				return
			}
			ranked := append([]Frame(nil), current...)
			sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].Quality > ranked[j].Quality })
			groups = append(groups, Group{Key: groupKey(albumID, current), AlbumID: albumID, Frames: ranked})
			current = nil
		}
		for _, frame := range albumFrames {
			if len(current) == 0 {
				current = append(current, frame)
				continue
			}
			last := current[len(current)-1]
			closeInTime := frame.TakenAt.Sub(last.TakenAt) <= options.MaxGap
			similar := Hamming(frame.DHash, last.DHash) <= options.MaxHamming
			if closeInTime && similar {
				current = append(current, frame)
				continue
			}
			flush()
			current = append(current, frame)
		}
		flush()
	}
	// Stable output order keeps a re-run byte-identical for the same input.
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].AlbumID != groups[j].AlbumID {
			return groups[i].AlbumID < groups[j].AlbumID
		}
		if !groups[i].Frames[0].TakenAt.Equal(groups[j].Frames[0].TakenAt) {
			return groups[i].Frames[0].TakenAt.Before(groups[j].Frames[0].TakenAt)
		}
		return groups[i].Key < groups[j].Key
	})
	return groups
}

// groupKey is anchored to the earliest frame of the burst, so adding a late
// frame to the same moment keeps the group id stable instead of creating a new
// group and orphaning the old one every time a photo is uploaded. Frames arrive
// here in capture order, so the first one is the anchor.
func groupKey(albumID string, frames []Frame) string {
	sum := sha1.Sum([]byte(albumID + ":" + frames[0].ID))
	return hex.EncodeToString(sum[:12])
}
