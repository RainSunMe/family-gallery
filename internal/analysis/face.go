package analysis

import (
	"math"
	"strconv"
	"strings"
)

// Face is one detection reported by the face provider. Only the embedding is
// kept; the bounding box travels back to the server so the interface can crop a
// portrait without the main database ever storing a face image.
type Face struct {
	Box   Box     `json:"box"`
	Score float64 `json:"score"`
	// Frontal is how much the face looks at the camera, 0..1. Zero means the
	// provider did not report it, which the cover ranking treats as unknown
	// rather than as a profile (see CoverScore).
	Frontal   float64   `json:"frontal"`
	Embedding []float32 `json:"embedding"`
}

// Box is a normalised rectangle: all four values are fractions of the image, so
// the same data works on a 480px thumbnail and a 1600px preview.
type Box struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// String renders the box in the "x,y,w,h" form the server stores.
func (b Box) String() string {
	rt := func(value float64) string {
		// Four decimals is roughly a tenth of a pixel on a 1600px preview.
		text := strconv.FormatFloat(value, 'f', 4, 64)
		text = strings.TrimRight(text, "0")
		return strings.TrimSuffix(text, ".")
	}
	return rt(b.X) + "," + rt(b.Y) + "," + rt(b.W) + "," + rt(b.H)
}

// Centroid is the running average of one person's embeddings. A person's id is
// minted by the main server; this type never invents one.
type Centroid struct {
	PersonID string    `json:"person_id"`
	Vector   []float32 `json:"vector"`
	Count    int       `json:"count"`
}

// Match thresholds. The gap between them is deliberate: the middle band is a
// question for a human, not a guess. Guessing there is how a feature loses
// people's trust after the first wrong answer.
const (
	HighSimilarity = 0.45
	LowSimilarity  = 0.30
)

// Normalize returns the vector scaled to unit length, so the dot product of two
// normalised vectors is their cosine similarity.
func Normalize(vector []float32) []float32 {
	var sum float64
	for _, value := range vector {
		sum += float64(value) * float64(value)
	}
	if sum == 0 {
		return nil
	}
	scale := 1 / math.Sqrt(sum)
	out := make([]float32, len(vector))
	for index, value := range vector {
		out[index] = float32(float64(value) * scale)
	}
	return out
}

// Dot is the cosine similarity of two unit-length vectors.
func Dot(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var sum float64
	for index := range a {
		sum += float64(a[index]) * float64(b[index])
	}
	// Guard against tiny drift from float32 storage.
	if sum > 1 {
		sum = 1
	}
	if sum < -1 {
		sum = -1
	}
	return sum
}

// Match is the outcome of comparing one embedding against every known person.
type Match struct {
	PersonID   string
	Similarity float64
	// Ambiguous is set when the best and second-best candidates are close. Those
	// go to the human even if the best score clears HighSimilarity, because two
	// candidates that close usually means the embedding sits between them.
	Ambiguous bool
	RunnerUp  float64
}

// Classify compares an embedding against the roster. An empty roster means this
// is a new person; the caller mints an id through the server rather than here.
func Classify(vector []float32, centroids []Centroid) (Match, bool) {
	scored := make([]Match, 0, len(centroids))
	for _, centroid := range centroids {
		if len(centroid.Vector) != len(vector) {
			continue
		}
		scored = append(scored, Match{PersonID: centroid.PersonID, Similarity: Dot(vector, centroid.Vector)})
	}
	if len(scored) == 0 {
		return Match{}, false
	}
	bestIndex := 0
	for index := 1; index < len(scored); index++ {
		if scored[index].Similarity > scored[bestIndex].Similarity {
			bestIndex = index
		}
	}
	best := scored[bestIndex]
	for index, candidate := range scored {
		if index != bestIndex && candidate.Similarity > best.RunnerUp {
			best.RunnerUp = candidate.Similarity
		}
	}
	// Two candidates this close usually means the embedding sits between them,
	// even when the best score clears HighSimilarity. Ask instead of guessing.
	best.Ambiguous = best.RunnerUp >= LowSimilarity && best.Similarity-best.RunnerUp < 0.05
	return best, true
}

// Merge folds a new embedding into a centroid. The weight is capped so one very
// confident photo cannot permanently drag a person's average off after a few
// hundred samples.
func Merge(centroid Centroid, vector []float32, cap int) Centroid {
	if cap <= 0 {
		cap = 200
	}
	if len(centroid.Vector) != len(vector) || centroid.Count == 0 {
		return Centroid{PersonID: centroid.PersonID, Vector: append([]float32(nil), vector...), Count: 1}
	}
	count := centroid.Count
	if count >= cap {
		count = cap
	}
	out := make([]float32, len(vector))
	for index := range vector {
		out[index] = float32((float64(centroid.Vector[index])*float64(count) + float64(vector[index])) / float64(count+1))
	}
	return Centroid{PersonID: centroid.PersonID, Vector: Normalize(out), Count: centroid.Count + 1}
}
