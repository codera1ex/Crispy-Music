/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"sort"
	"unicode"
)

const (
	gridImageSize   = 640
	gridOuterMargin = 24
	gridCellSize    = (gridImageSize - 2*gridOuterMargin) / GridSize // 74px
	gridBoardSpan   = gridCellSize * GridSize                        // 592px
	gridCornerRad   = 14
	capsuleRadius   = 21.0
)

var (
	gridBgColor     = color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	gridLineColor   = color.NRGBA{R: 216, G: 222, B: 233, A: 255} // #D8DEE9
	gridBorderColor = color.NRGBA{R: 203, G: 213, B: 225, A: 255}
	gridLetterColor = color.NRGBA{R: 30, G: 41, B: 59, A: 255} // #1E293B

	// Rotating semi-transparent pastel palette for found word capsules (alpha ~110).
	pastelHighlightPalette = []color.NRGBA{
		{R: 244, G: 114, B: 182, A: 110}, // soft pink
		{R: 96, G: 165, B: 250, A: 110},  // soft blue
		{R: 74, G: 222, B: 128, A: 110},  // soft green
		{R: 251, G: 146, B: 60, A: 110},  // soft orange
		{R: 167, G: 139, B: 250, A: 110}, // soft purple
		{R: 45, G: 212, B: 191, A: 110},  // soft teal
	}
)

// RenderWordGridPNG renders the 8x8 Word Grid board as a crisp 640x640 PNG image.
// Found words (both target and found bonus words) are highlighted with semi-transparent
// pastel rounded capsules underneath dark uppercase letters.
func RenderWordGridPNG(summary *RoundSummary) ([]byte, error) {
	if summary == nil {
		return nil, errors.New("nil round summary")
	}

	img := image.NewRGBA(image.Rect(0, 0, gridImageSize, gridImageSize))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: gridBgColor}, image.Point{}, draw.Src)

	drawGridLinesAndRoundedBorder(img)

	// Collect all found words (targets + found bonus words) and draw capsules in deterministic order.
	found := make([]*PlacedWord, 0, len(summary.FoundTargets)+len(summary.FoundBonus))
	for _, pw := range summary.FoundTargets {
		if pw != nil && pw.Found {
			found = append(found, pw)
		}
	}
	for _, pw := range summary.FoundBonus {
		if pw != nil && pw.Found {
			found = append(found, pw)
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].FoundOrder != found[j].FoundOrder {
			return found[i].FoundOrder < found[j].FoundOrder
		}
		return found[i].Word < found[j].Word
	})

	for idx, pw := range found {
		colorIdx := idx
		if pw.FoundOrder > 0 {
			colorIdx = pw.FoundOrder - 1
		}
		col := pastelHighlightPalette[colorIdx%len(pastelHighlightPalette)]
		x1, y1 := cellCenter(pw.StartRow, pw.StartCol)
		x2, y2 := cellCenter(pw.EndRow, pw.EndCol)
		drawCapsule(img, x1, y1, x2, y2, capsuleRadius, col)
	}

	// Draw uppercase letters on top of grid lines and pastel capsules.
	for r := 0; r < GridSize; r++ {
		for c := 0; c < GridSize; c++ {
			ch := summary.Grid[r][c]
			if ch == 0 {
				continue
			}
			cx, cy := cellCenter(r, c)
			drawLetterCentered(img, ch, int(math.Round(cx)), int(math.Round(cy)), 4, gridLetterColor)
		}
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func cellCenter(row, col int) (float64, float64) {
	cx := float64(gridOuterMargin+col*gridCellSize) + float64(gridCellSize)/2.0
	cy := float64(gridOuterMargin+row*gridCellSize) + float64(gridCellSize)/2.0
	return cx, cy
}

func drawGridLinesAndRoundedBorder(img *image.RGBA) {
	x0 := gridOuterMargin
	y0 := gridOuterMargin
	x1 := gridOuterMargin + gridBoardSpan
	y1 := gridOuterMargin + gridBoardSpan

	// Internal 1px vertical & horizontal grid lines clipped to the rounded rectangle.
	for i := 1; i < GridSize; i++ {
		gx := x0 + i*gridCellSize
		for y := y0 + 1; y < y1; y++ {
			if insideRoundedRect(gx, y, x0, y0, x1, y1, gridCornerRad) {
				img.Set(gx, y, gridLineColor)
			}
		}
		gy := y0 + i*gridCellSize
		for x := x0 + 1; x < x1; x++ {
			if insideRoundedRect(x, gy, x0, y0, x1, y1, gridCornerRad) {
				img.Set(x, gy, gridLineColor)
			}
		}
	}

	// Outer 2px rounded border.
	for y := y0 - 2; y <= y1+2; y++ {
		for x := x0 - 2; x <= x1+2; x++ {
			d := roundedRectSignedDist(float64(x), float64(y), float64(x0), float64(y0), float64(x1), float64(y1), float64(gridCornerRad))
			if d >= -1.2 && d <= 1.2 {
				alpha := 1.0 - math.Abs(d)/1.2
				if alpha > 0 {
					c := gridBorderColor
					c.A = uint8(float64(c.A) * alpha)
					blendPixel(img, x, y, c)
				}
			}
		}
	}
}

func insideRoundedRect(x, y, x0, y0, x1, y1, r int) bool {
	return roundedRectSignedDist(float64(x), float64(y), float64(x0), float64(y0), float64(x1), float64(y1), float64(r)) <= 0
}

func roundedRectSignedDist(px, py, x0, y0, x1, y1, r float64) float64 {
	cx := (x0 + x1) * 0.5
	cy := (y0 + y1) * 0.5
	hx := (x1 - x0)*0.5 - r
	hy := (y1 - y0)*0.5 - r
	dx := math.Abs(px-cx) - hx
	dy := math.Abs(py-cy) - hy
	ox := math.Max(dx, 0)
	oy := math.Max(dy, 0)
	return math.Hypot(ox, oy) + math.Min(math.Max(dx, dy), 0) - r
}

func drawCapsule(img *image.RGBA, x1, y1, x2, y2, radius float64, c color.NRGBA) {
	minX := int(math.Floor(math.Min(x1, x2) - radius - 2))
	maxX := int(math.Ceil(math.Max(x1, x2) + radius + 2))
	minY := int(math.Floor(math.Min(y1, y2) - radius - 2))
	maxY := int(math.Ceil(math.Max(y1, y2) + radius + 2))

	if minX < 0 {
		minX = 0
	}
	if minY < 0 {
		minY = 0
	}
	if maxX >= gridImageSize {
		maxX = gridImageSize - 1
	}
	if maxY >= gridImageSize {
		maxY = gridImageSize - 1
	}

	dx := x2 - x1
	dy := y2 - y1
	segLenSq := dx*dx + dy*dy

	for y := minY; y <= maxY; y++ {
		py := float64(y)
		for x := minX; x <= maxX; x++ {
			px := float64(x)
			var t float64
			if segLenSq > 0 {
				t = ((px-x1)*dx + (py-y1)*dy) / segLenSq
				if t < 0 {
					t = 0
				} else if t > 1 {
					t = 1
				}
			}
			projX := x1 + t*dx
			projY := y1 + t*dy
			dist := math.Hypot(px-projX, py-projY)
			if dist <= radius-0.5 {
				blendPixel(img, x, y, c)
			} else if dist < radius+0.5 {
				coverage := radius + 0.5 - dist
				edge := c
				edge.A = uint8(float64(c.A) * coverage)
				blendPixel(img, x, y, edge)
			}
		}
	}
}

func blendPixel(img *image.RGBA, x, y int, src color.NRGBA) {
	if src.A == 0 || x < 0 || y < 0 || x >= gridImageSize || y >= gridImageSize {
		return
	}
	dst := img.RGBAAt(x, y)
	sa := uint32(src.A)
	inv := 255 - sa
	r := (uint32(src.R)*sa + uint32(dst.R)*inv) / 255
	g := (uint32(src.G)*sa + uint32(dst.G)*inv) / 255
	b := (uint32(src.B)*sa + uint32(dst.B)*inv) / 255
	img.SetRGBA(x, y, color.RGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 255})
}

func drawLetterCentered(img *image.RGBA, ch rune, cx, cy, scale int, col color.NRGBA) {
	upper := unicode.ToUpper(ch)
	glyph, ok := bitmapFont5x7[upper]
	if !ok {
		glyph = bitmapFont5x7['?']
	}
	w := 5 * scale
	h := 7 * scale
	startX := cx - w/2
	startY := cy - h/2

	for row := 0; row < 7; row++ {
		bits := glyph[row]
		for c := 0; c < 5; c++ {
			if (bits & (1 << (4 - c))) == 0 {
				continue
			}
			px0 := startX + c*scale
			py0 := startY + row*scale
			for dy := 0; dy < scale; dy++ {
				for dx := 0; dx < scale; dx++ {
					blendPixel(img, px0+dx, py0+dy, col)
				}
			}
		}
	}
}

// 5x7 crisp bold uppercase bitmap font for A-Z.
var bitmapFont5x7 = map[rune][7]uint8{
	'A': {0b01110, 0b10001, 0b10001, 0b11111, 0b10001, 0b10001, 0b10001},
	'B': {0b11110, 0b10001, 0b10001, 0b11110, 0b10001, 0b10001, 0b11110},
	'C': {0b01110, 0b10001, 0b10000, 0b10000, 0b10000, 0b10001, 0b01110},
	'D': {0b11110, 0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b11110},
	'E': {0b11111, 0b10000, 0b10000, 0b11110, 0b10000, 0b10000, 0b11111},
	'F': {0b11111, 0b10000, 0b10000, 0b11110, 0b10000, 0b10000, 0b10000},
	'G': {0b01110, 0b10001, 0b10000, 0b10111, 0b10001, 0b10001, 0b01111},
	'H': {0b10001, 0b10001, 0b10001, 0b11111, 0b10001, 0b10001, 0b10001},
	'I': {0b01110, 0b00100, 0b00100, 0b00100, 0b00100, 0b00100, 0b01110},
	'J': {0b00111, 0b00010, 0b00010, 0b00010, 0b10010, 0b10010, 0b01100},
	'K': {0b10001, 0b10010, 0b10100, 0b11000, 0b10100, 0b10010, 0b10001},
	'L': {0b10000, 0b10000, 0b10000, 0b10000, 0b10000, 0b10000, 0b11111},
	'M': {0b10001, 0b11011, 0b10101, 0b10101, 0b10001, 0b10001, 0b10001},
	'N': {0b10001, 0b11001, 0b10101, 0b10011, 0b10001, 0b10001, 0b10001},
	'O': {0b01110, 0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b01110},
	'P': {0b11110, 0b10001, 0b10001, 0b11110, 0b10000, 0b10000, 0b10000},
	'Q': {0b01110, 0b10001, 0b10001, 0b10001, 0b10101, 0b10010, 0b01101},
	'R': {0b11110, 0b10001, 0b10001, 0b11110, 0b10100, 0b10010, 0b10001},
	'S': {0b01111, 0b10000, 0b10000, 0b01110, 0b00001, 0b00001, 0b11110},
	'T': {0b11111, 0b00100, 0b00100, 0b00100, 0b00100, 0b00100, 0b00100},
	'U': {0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b01110},
	'V': {0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b01010, 0b00100},
	'W': {0b10001, 0b10001, 0b10001, 0b10101, 0b10101, 0b11011, 0b10001},
	'X': {0b10001, 0b10001, 0b01010, 0b00100, 0b01010, 0b10001, 0b10001},
	'Y': {0b10001, 0b10001, 0b01010, 0b00100, 0b00100, 0b00100, 0b00100},
	'Z': {0b11111, 0b00001, 0b00010, 0b00100, 0b01000, 0b10000, 0b11111},
	'?': {0b01110, 0b10001, 0b00010, 0b00100, 0b00100, 0b00000, 0b00100},
}
