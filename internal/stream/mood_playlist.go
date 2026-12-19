package stream

import (
	"context"
	"strings"
	"unicode"

	"github.com/codera1ex/crispy-music/internal/utils"
)

var explicitPlaylistPhrases = []string{
	"best of", "top 10", "top 20", "top 50", "non stop", "non-stop",
}

var explicitPlaylistWords = map[string]bool{
	"songs": true, "playlist": true, "mix": true, "jukebox": true,
	"nonstop": true, "vibes": true, "collection": true, "hits": true,
	"mashup": true, "radio": true, "tracks": true, "gane": true, "gaane": true,
}

var moodCoreWords = map[string]bool{
	"sad": true, "lofi": true, "lo": true, "fi": true,
	"slow": true, "slowed": true, "reverb": true,
	"party": true, "remix": true, "dj": true,
	"romantic": true, "love": true, "chill": true,
	"gym": true, "workout": true, "study": true,
	"sleep": true, "relax": true, "relaxing": true,
	"drive": true, "driving": true, "roadtrip": true,
	"rain": true, "rainy": true, "breakup": true, "heartbreak": true,
	"alone": true, "mood": true, "sufi": true, "bhakti": true,
	"devotional": true, "phonk": true, "edm": true, "club": true,
	"dance": true, "unplugged": true, "acoustic": true, "instrumental": true,
	"retro": true, "classic": true, "vintage": true, "trending": true,
	"viral": true, "peaceful": true, "calm": true, "focus": true,
	"gaming": true, "motivational": true, "motivation": true,
	"happy": true, "soft": true, "melody": true, "night": true,
}

var moodFillerWords = map[string]bool{
	"song": true, "music": true, "track": true, "gaana": true,
	"hindi": true, "bollywood": true, "punjabi": true, "english": true,
	"indian": true, "desi": true, "tamil": true, "telugu": true,
	"new": true, "old": true, "latest": true, "evergreen": true,
	"best": true, "top": true, "good": true, "nice": true, "feel": true,
	"for": true, "and": true, "with": true, "type": true,
	"80s": true, "90s": true, "2000s": true, "2024": true, "2025": true, "2026": true,
}

func tokenizeMoodQuery(q string) []string {
	var tokens []string
	var cur strings.Builder
	for _, r := range strings.ToLower(q) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			cur.WriteRune(r)
		} else if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

// IsMoodPlaylistQuery returns true when a /play query expresses a mood/vibe/playlist
// request (e.g. "sad song lofi", "party songs", "slowed reverb", "bollywood mix")
// rather than a specific song title.
func IsMoodPlaylistQuery(query string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" || strings.HasPrefix(q, "http://") || strings.HasPrefix(q, "https://") {
		return false
	}
	for _, phrase := range explicitPlaylistPhrases {
		if strings.Contains(q, phrase) {
			return true
		}
	}

	tokens := tokenizeMoodQuery(q)
	if len(tokens) == 0 {
		return false
	}

	moodHits := 0
	for _, tok := range tokens {
		if explicitPlaylistWords[tok] {
			return true
		}
		if moodCoreWords[tok] {
			moodHits++
			continue
		}
		if moodFillerWords[tok] {
			continue
		}
		// Contains a specific non-mood word (likely an actual song/artist title).
		return false
	}
	return moodHits > 0
}

// SearchMoodPlaylist builds a clean 8-10 track queue for mood/vibe queries without
// pulling 30-40 minute jukebox videos, expanding via RDAMVM radio if needed.
func SearchMoodPlaylist(ctx context.Context, query string, limit, maxDuration int) ([]utils.GetUrlTrack, error) {
	if limit <= 0 {
		limit = 9
	}
	if maxDuration <= 0 || maxDuration > 540 {
		maxDuration = 540
	}

	raw, err := searchYouTubeMusic(ctx, query, 15)
	if err != nil {
		return nil, err
	}

	seenIDs := make(map[string]bool)
	seenTitles := make(map[string]bool)
	artistCount := make(map[string]int)
	var out []utils.GetUrlTrack

	addCandidate := func(t utils.GetUrlTrack) {
		if t.Id == "" || t.Title == "" || seenIDs[t.Id] {
			return
		}
		if t.Duration > 0 && (int(t.Duration) < 90 || int(t.Duration) > maxDuration) {
			return
		}
		if isJunkRecommendation(t) {
			return
		}
		base := normalizeTrackBaseTitle(t.Title)
		if base != "" && seenTitles[base] {
			return
		}
		artistKey := strings.ToLower(strings.TrimSpace(t.Channel))
		if artistKey != "" && artistCount[artistKey] >= 2 {
			return
		}
		seenIDs[t.Id] = true
		if base != "" {
			seenTitles[base] = true
		}
		if artistKey != "" {
			artistCount[artistKey]++
		}
		if t.Platform == "" {
			t.Platform = utils.YouTube
		}
		out = append(out, t)
	}

	for _, t := range raw {
		addCandidate(t)
		if len(out) >= limit {
			break
		}
	}

	// If search had mostly long jukeboxes and yielded < 6 tracks, expand via RDAMVM radio.
	if len(out) > 0 && len(out) < 6 {
		if recs, recErr := GetRecommendations(ctx, out[0].Url, limit); recErr == nil {
			for _, t := range recs {
				addCandidate(t)
				if len(out) >= limit {
					break
				}
			}
		}
	}

	return out, nil
}
