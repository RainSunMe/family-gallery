package analysis

// Choosing which of a person's photographs represents them on the roster.
//
// The first version ranked by the match score, which answers a different
// question: how sure the matcher was, not how good the photograph is as an
// avatar. That is how a roster ends up full of the back of someone's head, a
// shoulder, or a profile — all of which match confidently.
//
// Three properties make a good avatar, and they are worth different amounts:
//
//   frontalness — a face looking at the camera. Heaviest weight by far, because
//                 a sharp profile is still not a portrait of a person's face;
//   sharpness   — the frame's no-reference quality, already measured for the
//                 burst feature and already stored per photo;
//   size        — the face's share of the frame. A tiny face is a group photo,
//                 and cropping it up is exactly the blur this feature avoided.
//
// The combination is a weighted sum rather than a product, so a slightly soft
// frontal still beats a perfectly sharp profile. A product would let any single
// zero veto the choice, which is not how people judge a photo.

import "math"

const (
	coverFrontalWeight   = 0.55
	coverSharpnessWeight = 0.30
	coverSizeWeight      = 0.15
)

// coverFrontalFull is where a face stops gaining from being bigger. It is the
// geometric mean of the box sides: a face whose sides average 22% of the frame is
// already a close-up, and a bigger one is usually a cropped portrait rather than
// a better avatar.
const coverFrontalFull = 0.22

// coverFrontalUnknown is what an unreported frontalness contributes. Zero is used
// as the sentinel for "the provider did not say" because a face the detector
// fired on is never a true profile — real values sit around 0.2 or higher. A
// neutral prior keeps an upgrading provider from reordering the whole roster,
// and keeps "unknown" from being punished as if it were "the worst possible".
const coverFrontalUnknown = 0.5

// CoverScore ranks one face as a candidate avatar. All inputs are bounded, so
// the result is in 0..1 and comparable across photos.
//
//	frontal   how much the face looks at the camera, 0..1 (0 = unknown)
//	sharpness the frame's no-reference quality, 0..100
//	area      the face box as a fraction of the frame (w*h)
func CoverScore(frontal, sharpness, area float64) float64 {
	front := frontalTerm(frontal)
	sharp := unit(sharpness / 100)
	size := unit(math.Sqrt(math.Max(area, 0)) / coverFrontalFull)
	return coverFrontalWeight*front + coverSharpnessWeight*sharp + coverSizeWeight*size
}

func frontalTerm(frontal float64) float64 {
	if math.IsNaN(frontal) || frontal <= 0 {
		return coverFrontalUnknown
	}
	return unit(frontal)
}

// unit bounds a value to 0..1 and maps NaN to 0. The inputs come from a
// provider over the network, and a NaN would not merely be wrong: it makes every
// comparison in a sort false, so the order becomes arbitrary.
func unit(value float64) float64 {
	if math.IsNaN(value) || value <= 0 {
		return 0
	}
	if value >= 1 {
		return 1
	}
	return value
}
