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
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"sort"
	"strings"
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
	gridLeftMargin     = 64
	gridTopMargin      = 64
	gridCellSize       = 104 // (960 - 2*64) / 8 = 104px
	gridBoardSpan      = gridCellSize * GridSize
	gridCornerRad      = 18
	capsuleRadius      = 30.0
	gridFontSizePt     = 42.0
	headerFontSizePt   = 20.0
	footerFontSizePt   = 19.0
	renderAcquireLimit = 5 * time.Second
)

type boardThemePalette struct {
	bg       color.NRGBA
	line     color.NRGBA
	border   color.NRGBA
	letter   color.NRGBA
	coord    color.NRGBA
	pillBg   color.NRGBA
	pillText color.NRGBA
	missed   color.NRGBA
	capsules []color.NRGBA
}

var (
	lightBoardPalette = boardThemePalette{
		bg:       color.NRGBA{R: 255, G: 255, B: 255, A: 255},
		line:     color.NRGBA{R: 216, G: 222, B: 233, A: 255},
		border:   color.NRGBA{R: 203, G: 213, B: 225, A: 255},
		letter:   color.NRGBA{R: 15, G: 23, B: 42, A: 255},
		coord:    color.NRGBA{R: 100, G: 116, B: 139, A: 255},
		pillBg:   color.NRGBA{R: 241, G: 245, B: 249, A: 255},
		pillText: color.NRGBA{R: 51, G: 65, B: 85, A: 255},
		missed:   color.NRGBA{R: 251, G: 113, B: 133, A: 95},
		capsules: []color.NRGBA{
			{R: 45, G: 212, B: 191, A: 115},
			{R: 74, G: 222, B: 128, A: 115},
			{R: 251, G: 146, B: 60, A: 115},
			{R: 96, G: 165, B: 250, A: 115},
			{R: 244, G: 114, B: 182, A: 115},
			{R: 167, G: 139, B: 250, A: 115},
		},
	}

	darkBoardPalette = boardThemePalette{
		bg:       color.NRGBA{R: 0, G: 0, B: 0, A: 255},
		line:     color.NRGBA{R: 38, G: 43, B: 54, A: 255},
		border:   color.NRGBA{R: 55, G: 65, B: 81, A: 255},
		letter:   color.NRGBA{R: 248, G: 250, B: 252, A: 255},
		coord:    color.NRGBA{R: 148, G: 163, B: 184, A: 255},
		pillBg:   color.NRGBA{R: 17, G: 24, B: 39, A: 255},
		pillText: color.NRGBA{R: 226, G: 232, B: 240, A: 255},
		missed:   color.NRGBA{R: 225, G: 29, B: 72, A: 105},
		capsules: []color.NRGBA{
			{R: 129, G: 102, B: 178, A: 135}, // muted purple
			{R: 59, G: 112, B: 179, A: 135},  // slate blue
			{R: 56, G: 142, B: 142, A: 135},  // deep teal
			{R: 72, G: 145, B: 92, A: 135},   // forest green
			{R: 176, G: 118, B: 58, A: 135},  // warm amber
			{R: 179, G: 72, B: 86, A: 135},   // muted crimson
			{R: 172, G: 162, B: 64, A: 135},  // olive gold
		},
	}

	renderSem = make(chan struct{}, 2)

	parsedGridFontMu sync.Mutex
	parsedGridFont   *opentype.Font

	baseGridOnceLight sync.Once
	baseGridImgLight  *image.RGBA
	baseGridOnceDark  sync.Once
	baseGridImgDark   *image.RGBA
)

// ResolveBoardTheme returns "light" (06:00-18:59 IST) or "dark" (19:00-05:59 IST) when pref is "auto".
func ResolveBoardTheme(pref string, now time.Time) string {
	switch strings.ToLower(strings.TrimSpace(pref)) {
	case BoardThemeLight:
		return BoardThemeLight
	case BoardThemeDark:
		return BoardThemeDark
	default:
		if now.IsZero() {
			now = time.Now()
		}
		ist := now.In(time.FixedZone("IST", 5*3600+30*60))
		h := ist.Hour()
		if h >= 6 && h < 19 {
			return BoardThemeLight
		}
		return BoardThemeDark
	}
}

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

func buildBaseGridImage(otf *opentype.Font, pal boardThemePalette) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, gridImageSize, gridImageSize))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: pal.bg}, image.Point{}, draw.Src)
	drawGridLinesAndRoundedBorder(img, pal)
	drawCoordinateHeaders(img, otf, pal)
	return img
}

func getBaseGridImage(otf *opentype.Font, theme string) (*image.RGBA, boardThemePalette) {
	if theme == BoardThemeLight {
		baseGridOnceLight.Do(func() {
			baseGridImgLight = buildBaseGridImage(otf, lightBoardPalette)
		})
		return baseGridImgLight, lightBoardPalette
	}
	baseGridOnceDark.Do(func() {
		baseGridImgDark = buildBaseGridImage(otf, darkBoardPalette)
	})
	return baseGridImgDark, darkBoardPalette
}

func RenderWordGridPNG(summary *RoundSummary) ([]byte, error) {
	return RenderWordGridPNGContext(context.Background(), summary)
}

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

	dim := summary.EffectiveGridSize()
	theme := ResolveBoardTheme(summary.BoardTheme, time.Now())
	base, pal := getBaseGridImageDim(otf, theme, dim)
	img := image.NewRGBA(base.Bounds())
	copy(img.Pix, base.Pix)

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
		col := pal.capsules[colorIdx%len(pal.capsules)]
		x1, y1 := cellCenter(pw.StartRow, pw.StartCol)
		x2, y2 := cellCenter(pw.EndRow, pw.EndCol)
		drawCapsule(img, x1, y1, x2, y2, capsuleRadius, col)
	}

	if summary.RevealAll {
		for _, pw := range summary.TargetWords {
			if pw == nil || pw.Found {
				continue
			}
			x1, y1 := cellCenter(pw.StartRow, pw.StartCol)
			x2, y2 := cellCenter(pw.EndRow, pw.EndCol)
			drawCapsule(img, x1, y1, x2, y2, capsuleRadius, pal.missed)
		}
	}

	var refMidY fixed.Int26_6
	hasRefMidY := false
	if hBounds, _, ok := face.GlyphBounds('H'); ok {
		refMidY = (hBounds.Min.Y + hBounds.Max.Y) / 2
		hasRefMidY = true
	}

	drawer := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(pal.letter),
		Face: face,
	}
	for r := 0; r < dim; r++ {
		for c := 0; c < dim; c++ {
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

	drawModeFooterStripDim(img, otf, summary, pal, dim)

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func drawCoordinateHeaders(img *image.RGBA, otf *opentype.Font, pal boardThemePalette) {
	if otf == nil {
		return
	}
	face, err := opentype.NewFace(otf, &opentype.FaceOptions{
		Size:    headerFontSizePt,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return
	}
	defer face.Close()

	drawer := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(pal.coord),
		Face: face,
	}
	for i := 0; i < GridSize; i++ {
		colLabel := string(rune('A' + i))
		cx := gridLeftMargin + i*gridCellSize + gridCellSize/2
		w := drawer.MeasureString(colLabel)
		drawer.Dot = fixed.Point26_6{
			X: fixed.I(cx) - w/2,
			Y: fixed.I(gridTopMargin - 20),
		}
		drawer.DrawString(colLabel)

		rowLabel := fmt.Sprintf("%d", i+1)
		cy := gridTopMargin + i*gridCellSize + gridCellSize/2 + 7
		rw := drawer.MeasureString(rowLabel)
		drawer.Dot = fixed.Point26_6{
			X: fixed.I(gridLeftMargin-22) - rw/2,
			Y: fixed.I(cy),
		}
		drawer.DrawString(rowLabel)
	}
}

func resolveModeBadgeText(summary *RoundSummary) string {
	if summary == nil {
		return "MEDIUM"
	}
	if m := strings.TrimSpace(summary.ModeLabel); m != "" {
		return strings.ToUpper(m)
	}
	switch strings.ToLower(strings.TrimSpace(summary.Difficulty)) {
	case DifficultyHard:
		return "HARD"
	case DifficultyEasy:
		return "EASY"
	default:
		return "MEDIUM"
	}
}

func drawModeFooterStrip(img *image.RGBA, otf *opentype.Font, summary *RoundSummary, pal boardThemePalette) {
	if otf == nil || summary == nil {
		return
	}
	face, err := opentype.NewFace(otf, &opentype.FaceOptions{
		Size:    footerFontSizePt,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return
	}
	defer face.Close()

	total := summary.TotalTargets
	if total <= 0 {
		total = TargetWordCount
	}
	modeLabel := resolveModeBadgeText(summary)
	progressLabel := fmt.Sprintf("%d/%d FOUND", summary.TargetsFound, total)

	pillY := gridTopMargin + gridBoardSpan + 14
	pillH := 36
	pillX := gridLeftMargin
	pillW := gridBoardSpan

	drawRoundedRectFill(img, pillX, pillY, pillX+pillW, pillY+pillH, 12, pal.pillBg)

	drawer := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(pal.pillText),
		Face: face,
	}
	textY := fixed.I(pillY + 25)

	drawer.Dot = fixed.Point26_6{
		X: fixed.I(pillX + 16),
		Y: textY,
	}
	drawer.DrawString(modeLabel)

	progWidth := drawer.MeasureString(progressLabel)
	drawer.Dot = fixed.Point26_6{
		X: fixed.I(pillX+pillW-16) - progWidth,
		Y: textY,
	}
	drawer.DrawString(progressLabel)
}

func drawRoundedRectFill(img *image.RGBA, x0, y0, x1, y1, r int, c color.NRGBA) {
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			if insideRoundedRect(x, y, x0, y0, x1, y1, r) {
				blendPixel(img, x, y, c)
			}
		}
	}
}

func cellCenter(row, col int) (float64, float64) {
	cx := float64(gridLeftMargin+col*gridCellSize) + float64(gridCellSize)/2.0
	cy := float64(gridTopMargin+row*gridCellSize) + float64(gridCellSize)/2.0
	return cx, cy
}

func drawGridLinesAndRoundedBorder(img *image.RGBA, pal boardThemePalette) {
	x0 := gridLeftMargin
	y0 := gridTopMargin
	x1 := gridLeftMargin + gridBoardSpan
	y1 := gridTopMargin + gridBoardSpan

	for i := 1; i < GridSize; i++ {
		gx := x0 + i*gridCellSize
		for y := y0 + 2; y < y1-1; y++ {
			for dx := -1; dx <= 0; dx++ {
				if insideRoundedRect(gx+dx, y, x0, y0, x1, y1, gridCornerRad) {
					img.Set(gx+dx, y, pal.line)
				}
			}
		}
		gy := y0 + i*gridCellSize
		for x := x0 + 2; x < x1-1; x++ {
			for dy := -1; dy <= 0; dy++ {
				if insideRoundedRect(x, gy+dy, x0, y0, x1, y1, gridCornerRad) {
					img.Set(x, gy+dy, pal.line)
				}
			}
		}
	}

	for y := y0 - 3; y <= y1+3; y++ {
		for x := x0 - 3; x <= x1+3; x++ {
			d := roundedRectSignedDist(float64(x), float64(y), float64(x0), float64(y0), float64(x1), float64(y1), float64(gridCornerRad))
			if d >= -1.5 && d <= 1.5 {
				alpha := 1.0 - math.Abs(d)/1.5
				if alpha > 0 {
					c := pal.border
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
	hx := (x1-x0)*0.5 - r
	hy := (y1-y0)*0.5 - r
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
	b := img.Bounds()
	if maxX >= b.Max.X {
		maxX = b.Max.X - 1
	}
	if maxY >= b.Max.Y {
		maxY = b.Max.Y - 1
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
	bounds := img.Bounds()
	if src.A == 0 || x < bounds.Min.X || y < bounds.Min.Y || x >= bounds.Max.X || y >= bounds.Max.Y {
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

var (
	baseGridDimMu    sync.Mutex
	baseGridDimCache = make(map[string]*image.RGBA)
)

func getBaseGridImageDim(otf *opentype.Font, theme string, dim int) (*image.RGBA, boardThemePalette) {
	if dim != HardGridSize {
		return getBaseGridImage(otf, theme)
	}
	_, pal := getBaseGridImage(otf, theme)
	key := fmt.Sprintf("%s:%d", theme, dim)
	baseGridDimMu.Lock()
	defer baseGridDimMu.Unlock()
	if cached, ok := baseGridDimCache[key]; ok && cached != nil {
		return cached, pal
	}
	boardSpan := gridCellSize * dim
	imgSize := gridLeftMargin*2 + boardSpan
	img := image.NewRGBA(image.Rect(0, 0, imgSize, imgSize))
	draw.Draw(img, img.Bounds(), image.NewUniform(pal.bg), image.Point{}, draw.Src)
	drawGridLinesAndRoundedBorderDim(img, pal, dim)
	drawCoordinateHeadersDim(img, otf, pal, dim)
	baseGridDimCache[key] = img
	return img, pal
}

func drawCoordinateHeadersDim(img *image.RGBA, otf *opentype.Font, pal boardThemePalette, dim int) {
	if otf == nil {
		return
	}
	face, err := opentype.NewFace(otf, &opentype.FaceOptions{
		Size:    headerFontSizePt,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return
	}
	defer face.Close()

	drawer := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(pal.coord),
		Face: face,
	}
	for i := 0; i < dim; i++ {
		colLabel := string(rune('A' + i))
		cx := gridLeftMargin + i*gridCellSize + gridCellSize/2
		w := drawer.MeasureString(colLabel)
		drawer.Dot = fixed.Point26_6{
			X: fixed.I(cx) - w/2,
			Y: fixed.I(gridTopMargin - 20),
		}
		drawer.DrawString(colLabel)

		rowLabel := fmt.Sprintf("%d", i+1)
		cy := gridTopMargin + i*gridCellSize + gridCellSize/2 + 7
		rw := drawer.MeasureString(rowLabel)
		drawer.Dot = fixed.Point26_6{
			X: fixed.I(gridLeftMargin-22) - rw/2,
			Y: fixed.I(cy),
		}
		drawer.DrawString(rowLabel)
	}
}

func drawModeFooterStripDim(img *image.RGBA, otf *opentype.Font, summary *RoundSummary, pal boardThemePalette, dim int) {
	if otf == nil || summary == nil {
		return
	}
	face, err := opentype.NewFace(otf, &opentype.FaceOptions{
		Size:    footerFontSizePt,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return
	}
	defer face.Close()

	total := summary.TotalTargets
	if total <= 0 {
		total = TargetWordCount
	}
	modeLabel := resolveModeBadgeText(summary)
	progressLabel := fmt.Sprintf("%d/%d FOUND", summary.TargetsFound, total)

	boardSpan := gridCellSize * dim
	pillY := gridTopMargin + boardSpan + 14
	pillH := 36
	pillX := gridLeftMargin
	pillW := boardSpan

	drawRoundedRectFill(img, pillX, pillY, pillX+pillW, pillY+pillH, 12, pal.pillBg)

	drawer := &font.Drawer{
		Dst:  img,
		Src:  image.NewUniform(pal.pillText),
		Face: face,
	}
	textY := fixed.I(pillY + 25)

	drawer.Dot = fixed.Point26_6{
		X: fixed.I(pillX + 16),
		Y: textY,
	}
	drawer.DrawString(modeLabel)

	progWidth := drawer.MeasureString(progressLabel)
	drawer.Dot = fixed.Point26_6{
		X: fixed.I(pillX+pillW-16) - progWidth,
		Y: textY,
	}
	drawer.DrawString(progressLabel)
}

func drawGridLinesAndRoundedBorderDim(img *image.RGBA, pal boardThemePalette, dim int) {
	boardSpan := gridCellSize * dim
	x0 := gridLeftMargin
	y0 := gridTopMargin
	x1 := gridLeftMargin + boardSpan
	y1 := gridTopMargin + boardSpan

	for i := 1; i < dim; i++ {
		gx := x0 + i*gridCellSize
		for y := y0 + 2; y < y1-1; y++ {
			for dx := -1; dx <= 0; dx++ {
				if insideRoundedRect(gx+dx, y, x0, y0, x1, y1, gridCornerRad) {
					img.Set(gx+dx, y, pal.line)
				}
			}
		}
		gy := y0 + i*gridCellSize
		for x := x0 + 2; x < x1-1; x++ {
			for dy := -1; dy <= 0; dy++ {
				if insideRoundedRect(x, gy+dy, x0, y0, x1, y1, gridCornerRad) {
					img.Set(x, gy+dy, pal.line)
				}
			}
		}
	}
	for y := y0 - 2; y <= y1+2; y++ {
		for x := x0 - 2; x <= x1+2; x++ {
			inOuter := insideRoundedRect(x, y, x0-1, y0-1, x1+1, y1+1, gridCornerRad+1)
			inInner := insideRoundedRect(x, y, x0+2, y0+2, x1-2, y1-2, gridCornerRad-2)
			if inOuter && !inInner {
				img.Set(x, y, pal.border)
			}
		}
	}
}
