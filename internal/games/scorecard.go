/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strings"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// ScorecardRenderData contains player metrics rendered onto the custom Crispy Word Grid card PNG.
type ScorecardRenderData struct {
	UserID      int64
	PlayerName  string
	TotalScore  int
	GlobalRank  int
	GamesPlayed int
	WordsFound  int
	BadgeCount  int
}

func resolvePlayerTier(totalScore int) string {
	switch {
	case totalScore >= 25000:
		return "GRANDMASTER"
	case totalScore >= 10000:
		return "MASTER"
	case totalScore >= 3500:
		return "EXPERT"
	case totalScore >= 1000:
		return "SKILLED"
	default:
		return "NOVICE"
	}
}

// RenderScorecardPNG renders a sleek obsidian-and-electric-blue Crispy Word Grid player scorecard PNG.
func RenderScorecardPNG(data ScorecardRenderData) ([]byte, error) {
	const (
		w = 680
		h = 860
	)
	otf, err := loadGridFont()
	if err != nil {
		return nil, err
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	bgOuter := color.NRGBA{R: 7, G: 10, B: 18, A: 255}
	cardBg := color.NRGBA{R: 11, G: 15, B: 25, A: 255}
	borderBlue := color.NRGBA{R: 37, G: 99, B: 235, A: 255}
	badgeBlue := color.NRGBA{R: 29, G: 78, B: 216, A: 255}
	mutedLabel := color.NRGBA{R: 148, G: 163, B: 184, A: 255}
	whiteText := color.NRGBA{R: 248, G: 250, B: 252, A: 255}
	dividerCol := color.NRGBA{R: 30, G: 41, B: 59, A: 255}

	draw.Draw(img, img.Bounds(), &image.Uniform{C: bgOuter}, image.Point{}, draw.Src)

	// Card rounded container + electric-blue border
	drawCardRoundedRect(img, 18, 18, w-18, h-18, 30, cardBg)
	drawCardRoundedBorder(img, 18, 18, w-18, h-18, 30, 3.0, borderBlue)

	// Top-left Crispy Word Grid emblem badge
	drawCardRoundedRect(img, 54, 54, 134, 134, 18, badgeBlue)
	drawCardRoundedBorder(img, 54, 54, 134, 134, 18, 2.0, color.NRGBA{R: 96, G: 165, B: 250, A: 255})

	makeFace := func(pt float64) (font.Face, error) {
		return opentype.NewFace(otf, &opentype.FaceOptions{Size: pt, DPI: 72, Hinting: font.HintingFull})
	}
	fSmall, _ := makeFace(16)
	fMed, _ := makeFace(24)
	fName, _ := makeFace(36)
	fNum, _ := makeFace(44)
	fLogo, _ := makeFace(26)
	defer func() {
		if fSmall != nil {
			fSmall.Close()
		}
		if fMed != nil {
			fMed.Close()
		}
		if fName != nil {
			fName.Close()
		}
		if fNum != nil {
			fNum.Close()
		}
		if fLogo != nil {
			fLogo.Close()
		}
	}()

	drawText := func(face font.Face, col color.NRGBA, x, y int, s string) {
		if face == nil {
			return
		}
		d := &font.Drawer{Dst: img, Src: image.NewUniform(col), Face: face, Dot: fixed.P(x, y)}
		d.DrawString(s)
	}
	drawTextRight := func(face font.Face, col color.NRGBA, rightX, y int, s string) {
		if face == nil {
			return
		}
		d := &font.Drawer{Dst: img, Src: image.NewUniform(col), Face: face}
		mw := d.MeasureString(s).Round()
		d.Dot = fixed.P(rightX-mw, y)
		d.DrawString(s)
	}

	drawText(fLogo, whiteText, 71, 103, "CW")
	drawTextRight(fMed, color.NRGBA{R: 203, G: 213, B: 225, A: 255}, w-56, 102, resolvePlayerTier(data.TotalScore))

	// CARD HOLDER
	drawText(fSmall, mutedLabel, 56, 195, "CARD HOLDER")
	name := strings.TrimSpace(data.PlayerName)
	if name == "" {
		name = fmt.Sprintf("Player %d", data.UserID)
	}
	if len([]rune(name)) > 18 {
		name = string([]rune(name)[:18]) + "..."
	}
	drawText(fName, whiteText, 56, 245, name)

	// ACHIEVEMENTS medallions row
	drawText(fSmall, mutedLabel, 56, 305, "ACHIEVEMENTS")
	medals := []struct {
		code string
		col  color.NRGBA
	}{
		{"FB", color.NRGBA{R: 244, G: 114, B: 182, A: 255}},
		{"ST", color.NRGBA{R: 251, G: 191, B: 36, A: 255}},
		{"BN", color.NRGBA{R: 52, G: 211, B: 153, A: 255}},
		{"DL", color.NRGBA{R: 96, G: 165, B: 250, A: 255}},
		{"MVP", color.NRGBA{R: 167, G: 139, B: 250, A: 255}},
	}
	activeBadges := data.BadgeCount
	if activeBadges <= 0 && data.TotalScore > 0 {
		activeBadges = 2
	}
	for i, m := range medals {
		cx := 88 + i*78
		cy := 358
		fill := color.NRGBA{R: 22, G: 30, B: 46, A: 255}
		ring := color.NRGBA{R: 51, G: 65, B: 85, A: 255}
		txt := mutedLabel
		if i < activeBadges {
			ring = m.col
			txt = m.col
		}
		drawCircleFill(img, cx, cy, 28, fill)
		drawCircleRing(img, cx, cy, 28, 2.0, ring)
		drawText(fSmall, txt, cx-12, cy+6, m.code)
	}

	// 2x2 Metrics Grid
	rankStr := "#--"
	if data.GlobalRank > 0 {
		rankStr = fmt.Sprintf("#%d", data.GlobalRank)
	}
	drawText(fSmall, mutedLabel, 56, 465, "TOTAL SCORE")
	drawText(fNum, whiteText, 56, 522, fmt.Sprintf("%d", data.TotalScore))

	drawText(fSmall, mutedLabel, 360, 465, "GLOBAL RANK")
	drawText(fNum, whiteText, 360, 522, rankStr)

	drawText(fSmall, mutedLabel, 56, 600, "GAMES PLAYED")
	drawText(fNum, whiteText, 56, 657, fmt.Sprintf("%d", data.GamesPlayed))

	drawText(fSmall, mutedLabel, 360, 600, "WORDS FOUND")
	drawText(fNum, whiteText, 360, 657, fmt.Sprintf("%d", data.WordsFound))

	// Footer divider & Crispy Word Grid branding
	for x := 54; x <= w-54; x++ {
		img.SetRGBA(x, 735, color.RGBA{R: dividerCol.R, G: dividerCol.G, B: dividerCol.B, A: 255})
		img.SetRGBA(x, 736, color.RGBA{R: dividerCol.R, G: dividerCol.G, B: dividerCol.B, A: 255})
	}
	drawText(fSmall, mutedLabel, 56, 788, fmt.Sprintf("CW26-%d", data.UserID))
	drawTextRight(fMed, whiteText, w-56, 790, "Crispy Word Grid")

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func drawCardRoundedRect(img *image.RGBA, x0, y0, x1, y1, r int, c color.NRGBA) {
	for y := y0; y <= y1; y++ {
		for x := x0; x <= x1; x++ {
			if roundedRectSignedDist(float64(x), float64(y), float64(x0), float64(y0), float64(x1), float64(y1), float64(r)) <= 0 {
				img.SetRGBA(x, y, color.RGBA{R: c.R, G: c.G, B: c.B, A: 255})
			}
		}
	}
}

func drawCardRoundedBorder(img *image.RGBA, x0, y0, x1, y1, r int, width float64, c color.NRGBA) {
	half := width * 0.5
	for y := y0 - 4; y <= y1+4; y++ {
		for x := x0 - 4; x <= x1+4; x++ {
			d := roundedRectSignedDist(float64(x), float64(y), float64(x0), float64(y0), float64(x1), float64(y1), float64(r))
			if math.Abs(d) <= half {
				if x >= 0 && y >= 0 && x < img.Bounds().Dx() && y < img.Bounds().Dy() {
					img.SetRGBA(x, y, color.RGBA{R: c.R, G: c.G, B: c.B, A: 255})
				}
			}
		}
	}
}

func drawCircleFill(img *image.RGBA, cx, cy, r int, c color.NRGBA) {
	r2 := r * r
	for y := cy - r; y <= cy+r; y++ {
		for x := cx - r; x <= cx+r; x++ {
			dx, dy := x-cx, y-cy
			if dx*dx+dy*dy <= r2 && x >= 0 && y >= 0 && x < img.Bounds().Dx() && y < img.Bounds().Dy() {
				img.SetRGBA(x, y, color.RGBA{R: c.R, G: c.G, B: c.B, A: 255})
			}
		}
	}
}

func drawCircleRing(img *image.RGBA, cx, cy, r int, width float64, c color.NRGBA) {
	for y := cy - r - 3; y <= cy+r+3; y++ {
		for x := cx - r - 3; x <= cx+r+3; x++ {
			d := math.Abs(math.Hypot(float64(x-cx), float64(y-cy)) - float64(r))
			if d <= width*0.5 && x >= 0 && y >= 0 && x < img.Bounds().Dx() && y < img.Bounds().Dy() {
				img.SetRGBA(x, y, color.RGBA{R: c.R, G: c.G, B: c.B, A: 255})
			}
		}
	}
}
