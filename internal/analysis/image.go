// Package analysis holds the pure image and grouping maths the optional worker
// needs (docs/11-ai-analysis.md). Nothing here talks to the network: the worker
// command wires these functions to the integration API, and the tests exercise
// them directly.
package analysis

import (
	"image"
	"math"
)

// DHash returns a 64-bit difference hash. It is used only to decide whether two
// frames belong to the same burst, never to detect duplicates: a dHash collision
// at 10 bits of Hamming distance is a grouping hint, not a deletion decision.
func DHash(img image.Image) uint64 {
	cell := [9][8]float64{}
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width == 0 || height == 0 {
		return 0
	}
	for y := 0; y < 8; y++ {
		for x := 0; x < 9; x++ {
			x0 := bounds.Min.X + x*width/9
			x1 := bounds.Min.X + (x+1)*width/9
			y0 := bounds.Min.Y + y*height/8
			y1 := bounds.Min.Y + (y+1)*height/8
			if x1 <= x0 {
				x1 = x0 + 1
			}
			if y1 <= y0 {
				y1 = y0 + 1
			}
			cell[x][y] = meanLuma(img, image.Rect(x0, y0, x1, y1))
		}
	}
	var hash uint64
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			hash <<= 1
			if cell[x][y] < cell[x+1][y] {
				hash |= 1
			}
		}
	}
	return hash
}

// Hamming reports how many bits two hashes differ by.
func Hamming(a, b uint64) int {
	value := a ^ b
	count := 0
	for value != 0 {
		value &= value - 1
		count++
	}
	return count
}

// Quality is a no-reference score in 0..100. It answers one question: of these
// frames of the same moment, which one is not blurred and not blown out?
type Quality struct {
	Score     float64
	Sharpness float64 // Laplacian variance, unnormalised
	Clipping  float64 // fraction of pixels at either end of the range
}

// Evaluate measures sharpness and exposure. The preview is already 1600px, so
// sampling it down further keeps the cost flat without losing the signal that
// matters: a blurred frame has flatter gradients across the whole frame.
func Evaluate(img image.Image) Quality {
	gray, width, height := grayscale(img, 320)
	if width < 3 || height < 3 {
		return Quality{}
	}
	// Laplacian over the interior; borders are skipped because the kernel would
	// read outside the buffer.
	var sum, sumSq float64
	count := 0
	for y := 1; y < height-1; y++ {
		for x := 1; x < width-1; x++ {
			index := y*width + x
			value := 4*gray[index] -
				gray[index-1] - gray[index+1] -
				gray[index-width] - gray[index+width]
			sum += value
			sumSq += value * value
			count++
		}
	}
	sharpness := 0.0
	if count > 0 {
		mean := sum / float64(count)
		sharpness = sumSq/float64(count) - mean*mean
		if sharpness < 0 {
			sharpness = 0
		}
	}
	clipped := 0
	for _, value := range gray {
		if value < 8 || value > 247 {
			clipped++
		}
	}
	clipping := 0.0
	if len(gray) > 0 {
		clipping = float64(clipped) / float64(len(gray))
	}
	// tanh keeps a very sharp frame from dominating, and the exposure term is
	// linear because blowing out a face is a hard failure, not a taste.
	sharpNorm := math.Tanh(math.Log1p(sharpness) / 6)
	exposureNorm := clamp(1-2*clipping, 0, 1)
	return Quality{
		Score:     100 * (0.7*sharpNorm + 0.3*exposureNorm),
		Sharpness: sharpness,
		Clipping:  clipping,
	}
}

func grayscale(img image.Image, maxWidth int) ([]float64, int, int) {
	bounds := img.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width == 0 || height == 0 {
		return nil, 0, 0
	}
	if maxWidth > 0 && width > maxWidth {
		height = int(math.Max(1, float64(height)*float64(maxWidth)/float64(width)))
		width = maxWidth
	}
	out := make([]float64, width*height)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			x0 := bounds.Min.X + x*bounds.Dx()/width
			x1 := bounds.Min.X + (x+1)*bounds.Dx()/width
			y0 := bounds.Min.Y + y*bounds.Dy()/height
			y1 := bounds.Min.Y + (y+1)*bounds.Dy()/height
			if x1 <= x0 {
				x1 = x0 + 1
			}
			if y1 <= y0 {
				y1 = y0 + 1
			}
			out[y*width+x] = meanLuma(img, image.Rect(x0, y0, x1, y1))
		}
	}
	return out, width, height
}

// meanLuma averages a rectangle in a perceptual weighting. 16-bit channels are
// scaled down so the value always lands in 0..255.
func meanLuma(img image.Image, rect image.Rectangle) float64 {
	rect = rect.Intersect(img.Bounds())
	if rect.Empty() {
		return 0
	}
	var total float64
	var pixels float64
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			total += 0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(b>>8)
			pixels++
		}
	}
	if pixels == 0 {
		return 0
	}
	return total / pixels
}

func clamp(value, low, high float64) float64 {
	if value < low {
		return low
	}
	if value > high {
		return high
	}
	return value
}
