package web

import (
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/codera1ex/crispy-music/internal/utils"
)

const (
	sessionMoodWindow = 15 * time.Minute
	maxManualSeeds    = 3
	maxRecentHistory  = 20
)

type sessionSeed struct {
	TrackID  string
	URL      string
	Title    string
	Channel  string
	PlayedAt time.Time
}

var (
	sessionBracketRe = regexp.MustCompile(`[\(\[\{][^\)\]\}]*[\)\]\}]`)
	sessionMoodWords = []string{
		"lofi", "lo-fi", "slowed", "reverb", "remix", "dj", "unplugged",
		"acoustic", "sad", "party", "romantic", "chill", "sufi", "punjabi",
		"phonk", "instrumental", "90s", "retro", "mashup",
	}
)

func normalizeSessionTitle(title string) string {
	s := strings.ToLower(title)
	s = sessionBracketRe.ReplaceAllString(s, " ")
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

func (r *RoomState) pruneManualSeedsLocked(now time.Time) {
	if len(r.recentManualSeeds) == 0 {
		return
	}
	cutoff := now.Add(-sessionMoodWindow)
	kept := r.recentManualSeeds[:0]
	for _, s := range r.recentManualSeeds {
		if s.PlayedAt.After(cutoff) {
			kept = append(kept, s)
		}
	}
	r.recentManualSeeds = kept
}

func appendRingUnique(ring []string, val string, maxLen int) []string {
	if val == "" {
		return ring
	}
	for i, existing := range ring {
		if existing == val {
			ring = append(ring[:i], ring[i+1:]...)
			break
		}
	}
	ring = append(ring, val)
	if len(ring) > maxLen {
		ring = ring[len(ring)-maxLen:]
	}
	return ring
}

func (r *RoomState) recordPlayedLocked(track *utils.PlayerCache) {
	if track == nil || track.TrackID == "" {
		return
	}
	now := time.Now()
	r.pruneManualSeedsLocked(now)

	r.recentPlayedIDs = appendRingUnique(r.recentPlayedIDs, track.TrackID, maxRecentHistory)
	if norm := normalizeSessionTitle(track.Name); norm != "" {
		r.recentPlayedTitles = appendRingUnique(r.recentPlayedTitles, norm, maxRecentHistory)
	}

	if track.User != utils.AutoPlay {
		seedURL := recommendationSeed(track)
		if seedURL != "" {
			for i, existing := range r.recentManualSeeds {
				if existing.TrackID == track.TrackID {
					r.recentManualSeeds = append(r.recentManualSeeds[:i], r.recentManualSeeds[i+1:]...)
					break
				}
			}
			r.recentManualSeeds = append(r.recentManualSeeds, sessionSeed{
				TrackID:  track.TrackID,
				URL:      seedURL,
				Title:    track.Name,
				Channel:  track.Channel,
				PlayedAt: now,
			})
			if len(r.recentManualSeeds) > maxManualSeeds {
				r.recentManualSeeds = r.recentManualSeeds[len(r.recentManualSeeds)-maxManualSeeds:]
			}
		}
	}
}

func (r *RoomState) snapshotSessionContextLocked(currentID string) (string, map[string]bool, map[string]bool, map[string]bool) {
	r.pruneManualSeedsLocked(time.Now())

	recentIDs := make(map[string]bool, len(r.recentPlayedIDs))
	for _, id := range r.recentPlayedIDs {
		recentIDs[id] = true
	}
	recentTitles := make(map[string]bool, len(r.recentPlayedTitles))
	for _, t := range r.recentPlayedTitles {
		recentTitles[t] = true
	}

	var secondarySeed string
	moodTokens := make(map[string]bool)
	for i := len(r.recentManualSeeds) - 1; i >= 0; i-- {
		s := r.recentManualSeeds[i]
		if secondarySeed == "" && s.TrackID != currentID && s.URL != "" {
			secondarySeed = s.URL
		}
		lower := strings.ToLower(s.Title + " " + s.Channel)
		for _, w := range sessionMoodWords {
			if strings.Contains(lower, w) {
				moodTokens[w] = true
			}
		}
	}
	return secondarySeed, recentIDs, recentTitles, moodTokens
}

func mergeSessionRecommendations(primary, secondary []utils.GetUrlTrack, recentIDs, recentTitles, moodTokens map[string]bool, limit int) []utils.GetUrlTrack {
	if limit <= 0 {
		limit = 10
	}
	secondaryIDs := make(map[string]bool, len(secondary))
	for _, t := range secondary {
		if t.Id != "" {
			secondaryIDs[t.Id] = true
		}
	}

	type scored struct {
		track utils.GetUrlTrack
		score int
	}

	seenIDs := make(map[string]bool)
	seenTitles := make(map[string]bool)
	var list []scored

	addAll := func(tracks []utils.GetUrlTrack, baseBonus int) {
		for idx, t := range tracks {
			if t.Id == "" || t.Title == "" || seenIDs[t.Id] || recentIDs[t.Id] {
				continue
			}
			norm := normalizeSessionTitle(t.Title)
			if norm != "" && (seenTitles[norm] || recentTitles[norm]) {
				continue
			}
			seenIDs[t.Id] = true
			if norm != "" {
				seenTitles[norm] = true
			}

			sc := baseBonus - idx
			if baseBonus > 0 && secondaryIDs[t.Id] {
				sc += 100 // Appears in both recent seeds' radio -> strongest mood match
			}
			if len(moodTokens) > 0 {
				lower := strings.ToLower(t.Title + " " + t.Channel)
				for w := range moodTokens {
					if strings.Contains(lower, w) {
						sc += 40
						break
					}
				}
			}
			list = append(list, scored{track: t, score: sc})
		}
	}

	addAll(primary, 30)
	addAll(secondary, 10)

	sort.SliceStable(list, func(i, j int) bool {
		return list[i].score > list[j].score
	})

	if len(list) > limit {
		list = list[:limit]
	}
	out := make([]utils.GetUrlTrack, len(list))
	for i, item := range list {
		out[i] = item.track
	}
	return out
}
