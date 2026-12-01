// Command icon regenerates the 96x96 LNReader plugin icon
// (backend/internal/server/static/lnreader/icon.png).
//
// Deterministic and dependency-free on purpose: a rounded square in the app's
// accent colour with a white "LT" drawn from rectangles, so the committed PNG
// can be reproduced byte-for-byte with `cd lnreader-plugin/icon && go run .`.
package main

import (
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"log"
	"math"
	"os"
	"path/filepath"
)

const (
	size   = 96
	radius = 20
)

var (
	bg = color.NRGBA{R: 0x1a, G: 0x14, B: 0x2e, A: 0xff} // deep violet, matches --bg-elevated tinted
	fg = color.NRGBA{R: 0xa7, G: 0x8b, B: 0xfa, A: 0xff} // --accent
)

func main() {
	out := filepath.Join("..", "..", "backend", "internal", "server", "static", "lnreader", "icon.png")
	if len(os.Args) > 1 {
		out = os.Args[1]
	}

	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	drawRoundedSquare(img)
	// "LT" — L at x=20..44, T at x=52..76, both 22..74 vertically.
	drawL(img, 20, 22, 24, 52, 7)
	drawT(img, 52, 22, 24, 52, 7)

	f, err := os.Create(out)
	if err != nil {
		log.Fatalf("create %s: %v", out, err)
	}
	defer f.Close()

	enc := png.Encoder{CompressionLevel: png.BestCompression}
	if err := enc.Encode(f, img); err != nil {
		log.Fatalf("encode %s: %v", out, err)
	}
	log.Printf("wrote %s", out)
}

// drawRoundedSquare fills the whole canvas with bg, rounding the corners with
// an anti-aliased quarter circle of the given radius.
func drawRoundedSquare(img *image.NRGBA) {
	draw.Draw(img, img.Bounds(), image.NewUniform(color.NRGBA{}), image.Point{}, draw.Src)
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			img.SetNRGBA(x, y, withAlpha(bg, cornerAlpha(x, y)))
		}
	}
}

// cornerAlpha is 255 inside the rounded square, 0 outside, and a linear ramp
// over the one-pixel border of the corner arcs.
func cornerAlpha(x, y int) uint8 {
	cx, cy := float64(x)+0.5, float64(y)+0.5
	ax, ay := float64(radius), float64(radius)
	if cx > size-radius {
		ax = size - radius
	} else if cx >= radius {
		return 255
	}
	if cy > size-radius {
		ay = size - radius
	} else if cy >= radius {
		return 255
	}
	d := math.Hypot(cx-ax, cy-ay)
	switch {
	case d <= float64(radius)-0.5:
		return 255
	case d >= float64(radius)+0.5:
		return 0
	default:
		return uint8(math.Round((float64(radius) + 0.5 - d) * 255))
	}
}

func withAlpha(c color.NRGBA, a uint8) color.NRGBA {
	return color.NRGBA{R: c.R, G: c.G, B: c.B, A: a}
}

func fill(img *image.NRGBA, x, y, w, h int) {
	draw.Draw(img, image.Rect(x, y, x+w, y+h), image.NewUniform(fg), image.Point{}, draw.Src)
}

func drawL(img *image.NRGBA, x, y, w, h, stroke int) {
	fill(img, x, y, stroke, h)
	fill(img, x, y+h-stroke, w, stroke)
}

func drawT(img *image.NRGBA, x, y, w, h, stroke int) {
	fill(img, x, y, w, stroke)
	fill(img, x+(w-stroke)/2, y, stroke, h)
}
