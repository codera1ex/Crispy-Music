package relevance

import (
	"strings"
	"unicode"
)

var searchFiller = map[string]bool{
	"song": true, "music": true, "audio": true, "video": true,
	"full": true, "lyrics": true, "official": true, "mp3": true,
}

func searchTokens(s string) []string {
	words := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r)
	})
	out := make([]string, 0, len(words))
	for _, word := range words {
		if !searchFiller[word] {
			out = append(out, word)
		}
	}
	return out
}

// Allow one typo in short words and up to two edits in longer transliterations.
// Adjacent transpositions count as one edit.
func searchTokenMatch(a, b string) bool {
	if a == b {
		return true
	}
	x, y := []rune(a), []rune(b)
	if len(x) < 3 || len(y) < 3 || len(x) > 64 || len(y) > 64 {
		return false
	}
	limit := 1
	if len(x) >= 7 && len(y) >= 7 {
		limit = 2
	}
	if len(x)-len(y) > limit || len(y)-len(x) > limit {
		return false
	}
	prev := make([]int, len(y)+1)
	older := make([]int, len(y)+1)
	row := make([]int, len(y)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(x); i++ {
		row[0] = i
		for j := 1; j <= len(y); j++ {
			cost := 0
			if x[i-1] != y[j-1] {
				cost = 1
			}
			row[j] = min(prev[j]+1, row[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && x[i-1] == y[j-2] && x[i-2] == y[j-1] {
				row[j] = min(row[j], older[j-2]+1)
			}
		}
		older, prev, row = prev, row, older
	}
	return prev[len(y)] <= limit
}

// QueryMatchesTitle checks title relevance while preserving version modifiers.
func QueryMatchesTitle(query, title, artist string) bool {
	if !VersionModifiersCompatible(query, title) {
		return false
	}
	q, t, a := searchTokens(query), searchTokens(title), searchTokens(artist)
	if len(q) == 0 || len(t) == 0 {
		return false
	}
	used := make([]bool, len(t))
	matched, overall, strong := 0, 0, false
	var unmatched []string
	for _, word := range q {
		found := -1
		for i, candidate := range t {
			if !used[i] && word == candidate {
				found = i
				break
			}
		}
		if found < 0 {
			for i, candidate := range t {
				if !used[i] && searchTokenMatch(word, candidate) {
					found = i
					break
				}
			}
		}
		if found >= 0 {
			used[found] = true
			matched++
			overall++
			strong = strong || len([]rune(word)) >= 4
			continue
		}
		inArtist := false
		for _, candidate := range a {
			if searchTokenMatch(word, candidate) {
				inArtist = true
				break
			}
		}
		if inArtist {
			overall++
		} else {
			unmatched = append(unmatched, word)
		}
	}
	if matched == 0 {
		return false
	}
	// Short particles in transliterated queries are often omitted or replaced.
	if strong && len(q) == 2 && matched == 1 && len(unmatched) == 1 && len([]rune(unmatched[0])) <= 2 {
		return true
	}
	if len(q) <= 2 {
		return matched == len(q)
	}
	return (strong || matched >= 2) && overall >= 2 && overall*4 >= len(q)*3 && (matched >= 2 || matched*2 >= len(t))
}

func TokenizeAlnum(s string) []string {
	lower := strings.ToLower(strings.TrimSpace(s))
	if lower == "" {
		return nil
	}
	lower = strings.ReplaceAll(lower, "lo-fi", "lofi")
	var tokens []string
	var cur strings.Builder
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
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

var versionModifierTokens = map[string]struct{}{
	"remix":        {},
	"slowed":       {},
	"reverb":       {},
	"sped":         {},
	"lofi":         {},
	"8d":           {},
	"karaoke":      {},
	"instrumental": {},
	"cover":        {},
	"live":         {},
	"unplugged":    {},
	"mashup":       {},
	"dj":           {},
}

func extractVersionModifiers(s string) map[string]struct{} {
	mods := make(map[string]struct{})
	for _, tok := range TokenizeAlnum(s) {
		if _, ok := versionModifierTokens[tok]; ok {
			mods[tok] = struct{}{}
		}
	}
	return mods
}

// VersionModifiersCompatible returns true iff requested and candidate carry the exact same version modifiers.
func VersionModifiersCompatible(requested, candidate string) bool {
	reqMods := extractVersionModifiers(requested)
	candMods := extractVersionModifiers(candidate)
	if len(reqMods) != len(candMods) {
		return false
	}
	for k := range reqMods {
		if _, ok := candMods[k]; !ok {
			return false
		}
	}
	return true
}
