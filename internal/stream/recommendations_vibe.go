package stream

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/codera1ex/crispy-music/internal/utils"
)

var (
	vibeBracketRe = regexp.MustCompile(`[\(\[\{][^\)\]\}]*[\)\]\}]`)
	vibeJunkTerms = []string{
		"jukebox", "nonstop", "non-stop", "full album", "karaoke",
		"ringtone", "whatsapp status", "status video", "shorts",
		"reaction", "podcast", "interview", "behind the scenes", "teaser", "trailer",
	}
	vibeAltVersionTerms = []string{
		"remix", "dj ", " dj", "slowed", "reverb", "lofi", "lo-fi",
		"8d", "mashup", "sped up", "nightcore", "cover", "unplugged", "instrumental",
	}
)

func normalizeTrackBaseTitle(title string) string {
	s := strings.ToLower(title)
	s = vibeBracketRe.ReplaceAllString(s, " ")
	if idx := strings.IndexAny(s, "|•"); idx != -1 {
		s = s[:idx]
	}
	var b strings.Builder
	lastSpace := false
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

func detectVibeModifiers(title string) map[string]bool {
	lower := " " + strings.ToLower(title) + " "
	mods := make(map[string]bool)
	for _, term := range vibeAltVersionTerms {
		if strings.Contains(lower, term) {
			mods[strings.TrimSpace(term)] = true
		}
	}
	return mods
}

func isJunkRecommendation(t utils.GetUrlTrack) bool {
	if t.Duration > 0 && (t.Duration < 90 || t.Duration > 540) {
		return true
	}
	lower := strings.ToLower(t.Title)
	for _, term := range vibeJunkTerms {
		if strings.Contains(lower, term) {
			return true
		}
	}
	return false
}

// filterVibeRecommendations applies Spotify-style vibe lock, same-song dedup,
// and artist diversity to raw recommendation candidates.
func filterVibeRecommendations(candidates []utils.GetUrlTrack, seedID, seedURL, seedTitle string, limit int) []utils.GetUrlTrack {
	if seedTitle == "" && seedID != "" {
		for _, t := range candidates {
			if t.Id == seedID && t.Title != "" {
				seedTitle = t.Title
				break
			}
		}
	}

	seedBase := normalizeTrackBaseTitle(seedTitle)
	seedMods := detectVibeModifiers(seedTitle)
	seedIsOriginal := len(seedMods) == 0

	seenKeys := make(map[string]bool)
	seenTitles := make(map[string]bool)
	if seedBase != "" {
		seenTitles[seedBase] = true
	}
	artistCount := make(map[string]int)

	var vibePreferred []utils.GetUrlTrack
	var primary []utils.GetUrlTrack
	var fallback []utils.GetUrlTrack

	for _, track := range candidates {
		if seedID != "" && (track.Id == seedID || track.Url == seedURL) {
			continue
		}
		key := track.Url
		if key == "" {
			key = track.Id
		}
		if key == "" || seenKeys[key] {
			continue
		}
		seenKeys[key] = true

		if isJunkRecommendation(track) {
			continue
		}

		baseTitle := normalizeTrackBaseTitle(track.Title)
		if baseTitle != "" && seenTitles[baseTitle] {
			continue
		}

		mods := detectVibeModifiers(track.Title)
		if seedIsOriginal && len(mods) > 0 {
			fallback = append(fallback, track)
			continue
		}

		artistKey := strings.ToLower(strings.TrimSpace(track.Channel))
		if artistKey != "" && artistCount[artistKey] >= 2 {
			fallback = append(fallback, track)
			continue
		}

		if baseTitle != "" {
			seenTitles[baseTitle] = true
		}
		if artistKey != "" {
			artistCount[artistKey]++
		}

		sharedVibe := false
		if !seedIsOriginal {
			for m := range seedMods {
				if mods[m] {
					sharedVibe = true
					break
				}
			}
		}
		if sharedVibe {
			vibePreferred = append(vibePreferred, track)
		} else {
			primary = append(primary, track)
		}
		if len(vibePreferred)+len(primary) >= limit*2 {
			break
		}
	}

	result := make([]utils.GetUrlTrack, 0, limit)
	for _, list := range [][]utils.GetUrlTrack{vibePreferred, primary, fallback} {
		for _, track := range list {
			result = append(result, track)
			if len(result) >= limit {
				return result
			}
		}
	}
	return result
}
