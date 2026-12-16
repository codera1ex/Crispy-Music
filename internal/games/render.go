/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"sort"
	"sync"
	"time"
	"unicode"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

const (
	gridImageSize      = 960
	gridOuterMargin    = 32
	gridCellSize       = (gridImageSize - 2*gridOuterMargin) / GridSize // 112px
	gridBoardSpan      = gridCellSize * GridSize                        // 896px
	gridCornerRad      = 20
	capsuleRadius      = 32.0
	gridFontSizePt     = 44.0
	renderAcquireLimit = 5 * time.Second
)

var (
	gridBgColor     = color.NRGBA{R: 255, G: 255, B: 255, A: 255}
	gridLineColor   = color.NRGBA{R: 216, G: 222, B: 233, A: 255} // #D8DEE9
	gridBorderColor = color.NRGBA{R: 203, G: 213, B: 225, A: 255}
	gridLetterColor = color.NRGBA{R: 30, G: 41, B: 59, A: 255} // #1E293B

	// Rotating semi-transparent pastel palette for found word capsules (alpha ~115).
	pastelHighlightPalette = []color.NRGBA{
		{R: 244, G: 114, B: 182, A: 115}, // soft pink
		{R: 96, G: 165, B: 250, A: 115},  // soft blue
		{R: 74, G: 222, B: 128, A: 115},  // soft green
		{R: 251, G: 146, B: 60, A: 115},  // soft orange
		{R: 167, G: 139, B: 250, A: 115}, // soft purple
		{R: 45, G: 212, B: 191, A: 115},  // soft teal
	}

	// Bounded semaphore limiting concurrent board PNG renders across all groups.
	renderSem = make(chan struct{}, 2)

	parsedGridFontMu sync.Mutex
	parsedGridFont   *opentype.Font

	baseGridOnce sync.Once
	baseGridImg  *image.RGBA
)

func loadGridFont() (*opentype.Font, error) {
	parsedGridFontMu.Lock()
	defer parsedGridFontMu.Unlock()
	if parsedGridFont != nil {
		return parsedGridFont, nil
	}
	f, err := opentype.Parse(gobold.TTF)
	if err != nil {
		return nil, err
	}
	parsedGridFont = f
	return parsedGridFont, nil
}

func getBaseGridImage() *image.RGBA {
	baseGridOnce.Do(func() {
		img := image.NewRGBA(image.Rect(0, 0, gridImageSize, gridImageSize))
		draw.Draw(img, img.Bounds(), &image.Uniform{C: gridBgColor}, image.Point{}, draw.Src)
		drawGridLinesAndRoundedBorder(img)
		baseGridImg = img
	})
	return baseGridImg
}

// RenderWordGridPNG renders the 8x8 Word Grid board as a crisp 960x960 PNG image
// using a bounded concurrency semaphore and cached base grid/font assets.
func RenderWordGridPNG(summary *RoundSummary) ([]byte, error) {
	return RenderWordGridPNGContext(context.Background(), summary)
}

// RenderWordGridPNGContext renders the 8x8 Word Grid board with context cancellation and
// bounded render-slot acquisition (max 2 concurrent renders, 5s queue timeout).
func RenderWordGridPNGContext(ctx context.Context, summary *RoundSummary) ([]byte, error) {
	if summary == nil {
		return nil, errors.New("nil round summary")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	timer := time.NewTimer(renderAcquireLimit)
	defer timer.Stop()

	select {
	case renderSem <- struct{}{}:
		defer func() { <-renderSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, errors.New("word grid render queue timeout")
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	otf, err := loadGridFont()
	if err != nil {
		return nil, err
	}
	face, err := opentype.NewFace(otf, &opentype.FaceOptions{
		Size:    gridFontSizePt,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return nil, err
	}
	defer face.Close()

	base := getBaseGridImage()
	img := image.NewRGBA(base.Bounds())
	copy(img.Pix, base.Pix)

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

	// Draw anti-aliased uppercase letters on top of grid lines and pastel capsules.
	// Use 'H' cap-height midpoint so letters with descenders (like 'Q') stay aligned on the same baseline.
	var refMidY fixed.Int26_6
	hasRefMidY := false
	if hBounds, _, ok := face.GlyphBounds('H'); ok {
		refMidY = (hBounds.Min.Y + hBounds.Max.Y) / 2
		hasRefMidY = true
	}

	drawer := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(gridLetterColor),
		Face: face,
	}
	for r := 0; r < GridSize; r++ {
		for c := 0; c < GridSize; c++ {
			ch := unicode.ToUpper(summary.Grid[r][c])
			if ch == 0 {
				continue
			}
			cx, cy := cellCenter(r, c)
			bounds, _, ok := face.GlyphBounds(ch)
			if !ok {
				drawer.Dot = fixed.Point26_6{
					X: fixed.I(int(math.Round(cx))) - fixed.I(14),
					Y: fixed.I(int(math.Round(cy))) + fixed.I(16),
				}
			} else {
				midY := (bounds.Min.Y + bounds.Max.Y) / 2
				if hasRefMidY {
					midY = refMidY
				}
				drawer.Dot = fixed.Point26_6{
					X: fixed.I(int(math.Round(cx))) - (bounds.Min.X+bounds.Max.X)/2,
					Y: fixed.I(int(math.Round(cy))) - midY,
				}
			}
			drawer.DrawString(string(ch))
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

	// Internal symmetric 2px vertical & horizontal grid lines clipped to the rounded rectangle.
	for i := 1; i < GridSize; i++ {
		gx := x0 + i*gridCellSize
		for y := y0 + 2; y < y1-1; y++ {
			for dx := -1; dx <= 0; dx++ {
				if insideRoundedRect(gx+dx, y, x0, y0, x1, y1, gridCornerRad) {
					img.Set(gx+dx, y, gridLineColor)
				}
			}
		}
		gy := y0 + i*gridCellSize
		for x := x0 + 2; x < x1-1; x++ {
			for dy := -1; dy <= 0; dy++ {
				if insideRoundedRect(x, gy+dy, x0, y0, x1, y1, gridCornerRad) {
					img.Set(x, gy+dy, gridLineColor)
				}
			}
		}
	}

	// Outer 2.5px anti-aliased rounded border.
	for y := y0 - 3; y <= y1+3; y++ {
		for x := x0 - 3; x <= x1+3; x++ {
			d := roundedRectSignedDist(float64(x), float64(y), float64(x0), float64(y0), float64(x1), float64(y1), float64(gridCornerRad))
			if d >= -1.5 && d <= 1.5 {
				alpha := 1.0 - math.Abs(d)/1.5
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
			if dist <= radius-0.75 {
				blendPixel(img, x, y, c)
			} else if dist < radius+0.75 {
				coverage := (radius + 0.75 - dist) / 1.5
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
