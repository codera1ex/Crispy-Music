/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	GridSize             = 8
	TargetWordCount      = 10
	MinBonusWordCount    = 3
	MaxBonusWordCount    = 5
	MaxPlacementAttempts   = 50
	DefaultRoundTimeout    = 15 * time.Minute
	BoardEditInterval      = 1500 * time.Millisecond
	DefaultNewGameCooldown = 30 * time.Second
)

var ErrGameAlreadyActive = errors.New("word grid round already active")

// CooldownError indicates a new game cannot start until the per-chat cooldown expires.
type CooldownError struct {
	Remaining time.Duration
}

func (e *CooldownError) Error() string {
	return fmt.Sprintf("word grid cooldown active (%s remaining)", e.Remaining.Round(time.Second))
}

// GuessResult classifies a player's word guess against the placement registry.
type GuessResult int

const (
	GuessInvalid GuessResult = iota
	GuessAlreadyFound
	GuessTargetHit
	GuessBonusHit
)

// GuessOutcome describes the result and points awarded for a single guess.
type GuessOutcome struct {
	Result       GuessResult
	Word         string
	FoundBy      string
	Points       int
	TargetsFound int
	TotalTargets int
	BonusFound   int
	TotalBonus   int
	Completed    bool
}

// PlacedWord records an exact placed word in the 8x8 grid registry.
type PlacedWord struct {
	Word       string
	Row        int
	Col        int
	StartRow   int
	StartCol   int
	EndRow     int
	EndCol     int
	DirRow     int
	DirCol     int
	IsBonus    bool
	Found      bool
	FoundOrder int
	FoundBy    string
	FoundByID  int64
	Points     int
}

// PlayerScore tracks a player's points and words found in a single round.
type PlayerScore struct {
	UserID     int64
	Name       string
	Points     int
	WordsFound int
}

// WordGridGame holds the per-chat state for an active Word Grid round.
type WordGridGame struct {
	mu                sync.Mutex
	ChatID            int64
	Category          string
	StartedBy         int64
	BoardMessageID    int64
	LastFeedbackMsgID int64
	Grid              [GridSize][GridSize]rune
	TargetWords       map[string]*PlacedWord
	TargetOrder       []string
	BonusWords        map[string]*PlacedWord
	BonusOrder        []string
	TargetsFoundCount int
	BonusFoundCount   int
	Scores            map[int64]*PlayerScore
	Ready             bool
	BoardIsText       bool
	Ended             bool

	boardEditTimer   *time.Timer
	lastPhotoEdit    time.Time
	lastMediaRefresh time.Time
	editSeq          uint64
	dirtyBoard       bool
	inactivityTimer  *time.Timer
	onTimeout        func(chatID int64, summary *RoundSummary)
}

// RoundSummary is an immutable snapshot used for final scorecards and board rendering.
type RoundSummary struct {
	ChatID            int64
	Category          string
	BoardMessageID    int64
	BoardIsText       bool
	EditSeq           uint64
	LastFeedbackMsgID int64
	Grid              [GridSize][GridSize]rune
	GridText       string
	TargetsFound   int
	TotalTargets   int
	BonusFound     int
	TotalBonus     int
	TargetWords    []*PlacedWord
	FoundTargets   []*PlacedWord
	UnfoundTargets []string
	FoundBonus     []*PlacedWord
	UnfoundBonus   []string
	Leaderboard    []PlayerScore
	TimedOut       bool
}

var directions8 = [8][2]int{
	{0, 1},   // right
	{0, -1},  // left
	{1, 0},   // down
	{-1, 0},  // up
	{1, 1},   // down-right
	{1, -1},  // down-left
	{-1, 1},  // up-right
	{-1, -1}, // up-left
}

var curatedWordCategories = []WordCategory{
		Name: "🐾 Animals & Wildlife",
		Words: []string{
			"BEAR", "WOLF", "LION", "TIGER", "ZEBRA", "EAGLE", "HAWK", "OTTER",
			"KOALA", "PANDA", "MOOSE", "BISON", "FOX", "OWL", "DEER", "SWAN",
			"SHARK", "WHALE", "SEAL", "CRAB", "FROG", "DUCK", "CAMEL", "GECKO",
			"HYENA", "LEMUR", "BADGER", "FALCON",
		},
	},
	{
		Name: "🍕 Food & Kitchen",
		Words: []string{
			"PIZZA", "PASTA", "BREAD", "CHEESE", "APPLE", "MANGO", "BERRY", "LEMON",
			"PEACH", "GRAPE", "SALAD", "SOUP", "STEAK", "TACOS", "SUSHI", "CURRY",
			"DONUT", "BAGEL", "TOAST", "HONEY", "SUGAR", "SPICE", "BASIL", "OLIVE",
			"MELON", "ONION", "FLOUR", "CREAM",
		},
	},
	{
		Name: "🚀 Space & Cosmos",
		Words: []string{
			"STAR", "MOON", "MARS", "VENUS", "SATURN", "EARTH", "PLUTO", "COMET",
			"ORBIT", "SOLAR", "LUNAR", "NOVA", "NEBULA", "GALAXY", "ROCKET", "METEOR",
			"COSMOS", "QUASAR", "PULSAR", "ASTRO", "PLANET", "ECLIPSE", "GRAVITY", "CRATER",
			"PHOTON", "ZENITH", "TITAN", "OXYGEN",
		},
	},
	{
		Name: "🌍 Travel & Places",
		Words: []string{
			"BEACH", "ISLAND", "HOTEL", "TRAIN", "FLIGHT", "PORT", "HARBOR", "BRIDGE",
			"CASTLE", "TEMPLE", "MUSEUM", "MARKET", "PLAZA", "DESERT", "VALLEY", "CANYON",
			"ALPINE", "SAFARI", "CRUISE", "PASSPORT", "TICKET", "RESORT", "CABIN", "TOWER",
			"VILLAGE", "COAST", "TRAIL", "VOYAGE",
		},
	},
	{
		Name: "🌿 Nature & Weather",
		Words: []string{
			"HAIL", "SNOW", "WIND", "STORM", "CLOUD", "FROST", "THUNDER", "BREEZE",
			"RIVER", "OCEAN", "FOREST", "JUNGLE", "MEADOW", "LEAF", "BLOOM", "PETAL",
			"ROOT", "CEDAR", "MAPLE", "WILLOW", "FERN", "MOSS", "PEBBLE", "GLACIER",
			"SUNSET", "DAWN", "RAINBOW", "MIST",
		},
	},
	{
		Name: "⚽ Sports & Games",
		Words: []string{
			"SOCCER", "TENNIS", "HOCKEY", "GOLF", "RUGBY", "BOXING", "CHESS", "POKER",
			"SCORE", "MATCH", "MEDAL", "TROPHY", "COACH", "TEAM", "GOAL", "SERVE",
			"SPRINT", "RELAY", "ARCHERY", "FENCING", "SKATE", "SURF", "BOWL", "DART",
			"ARENA", "TRACK", "FINAL", "LEAGUE",
		},
	},
	{
		Name: "💻 Tech & Gadgets",
		Words: []string{
			"CODE", "DATA", "CLOUD", "PIXEL", "SERVER", "ROUTER", "MODEM", "CABLE",
			"SCREEN", "MOUSE", "LAPTOP", "TABLET", "PHONE", "DRONE", "ROBOT", "CHIP",
			"LASER", "SENSOR", "BINARY", "SCRIPT", "KERNEL", "MEMORY", "CACHE", "TOKEN",
			"PORTAL", "SIGNAL", "UPLOAD", "FIBER",
		},
	},
	{
		Name: "🎵 Music & Vibes",
		Words: []string{
			"SONG", "BEAT", "TUNE", "CHORD", "NOTE", "TEMPO", "RHYTHM", "MELODY",
			"LYRIC", "VOCAL", "PIANO", "GUITAR", "DRUM", "VIOLIN", "FLUTE", "CELLO",
			"BANJO", "BASS", "JAZZ", "BLUES", "DISCO", "REMIX", "ALBUM", "VINYL",
			"STEREO", "CHORUS", "OCTAVE", "CONCERT",
		},
	},
}

// WordCategory groups themed uppercase words for a Word Grid round.
type WordCategory struct {
	Name  string
	Words []string
}

// WordCategories holds all themed word lists used to generate rounds.
var WordCategories = curatedWordCategories

// IsQuickWordCandidate returns true in O(1) only if s (trimmed) is 3..8 ASCII alphabetic chars.
func IsQuickWordCandidate(s string) bool {
	s = strings.TrimSpace(s)
	n := len(s)
	if n < 3 || n > GridSize {
		return false
	}
	for i := 0; i < n; i++ {
		c := s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')) {
			return false
		}
	}
	return true
}

// NewWordGridGame generates a fresh 8x8 Word Grid round from a random category
// with 10 target words and 3..5 bonus words.
func NewWordGridGame(chatID int64, rng *rand.Rand) (*WordGridGame, error) {
	if rng == nil {
		rng = rand.New(rand.NewPCG(uint64(time.Now().UnixNano()), uint64(chatID)))
	}

	cat := WordCategories[rng.IntN(len(WordCategories))]
	words := make([]string, 0, len(cat.Words))
	seen := make(map[string]struct{}, len(cat.Words))
	for _, w := range cat.Words {
		w = strings.ToUpper(strings.TrimSpace(w))
		if len(w) >= 3 && len(w) <= GridSize {
			if _, ok := seen[w]; !ok {
				seen[w] = struct{}{}
				words = append(words, w)
			}
		}
	}

	bonusGoal := MinBonusWordCount + rng.IntN(MaxBonusWordCount-MinBonusWordCount+1)

	for attempt := 0; attempt < MaxPlacementAttempts; attempt++ {
		var grid [GridSize][GridSize]rune
		targets := make(map[string]*PlacedWord, TargetWordCount)
		targetOrder := make([]string, 0, TargetWordCount)
		bonuses := make(map[string]*PlacedWord, bonusGoal)
		bonusOrder := make([]string, 0, bonusGoal)

		shuffled := make([]string, len(words))
		copy(shuffled, words)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })

		idx := 0
		for idx < len(shuffled) && len(targets) < TargetWordCount {
			cand := shuffled[idx]
			idx++
			if hasSubstringConflict(cand, targets, bonuses) {
				continue
			}
			if pw, ok := tryPlaceWord(&grid, cand, false, rng); ok {
				targets[cand] = pw
				targetOrder = append(targetOrder, cand)
			}
		}
		if len(targets) < TargetWordCount {
			continue
		}

		for idx < len(shuffled) && len(bonuses) < bonusGoal {
			cand := shuffled[idx]
			idx++
			if hasSubstringConflict(cand, targets, bonuses) {
				continue
			}
			if pw, ok := tryPlaceWord(&grid, cand, true, rng); ok {
				bonuses[cand] = pw
				bonusOrder = append(bonusOrder, cand)
			}
		}
		if len(bonuses) < MinBonusWordCount {
			continue
		}

		for r := 0; r < GridSize; r++ {
			for c := 0; c < GridSize; c++ {
				if grid[r][c] == 0 {
					grid[r][c] = rune('A' + rng.IntN(26))
				}
			}
		}

		return &WordGridGame{
			ChatID:      chatID,
			Category:    cat.Name,
			Grid:        grid,
			TargetWords: targets,
			TargetOrder: targetOrder,
			BonusWords:  bonuses,
			BonusOrder:  bonusOrder,
			Scores:      make(map[int64]*PlayerScore),
		}, nil
	}

	return nil, fmt.Errorf("failed to generate 8x8 word grid after %d attempts", MaxPlacementAttempts)
}

func reverseWord(s string) string {
	r := []rune(s)
	for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
		r[i], r[j] = r[j], r[i]
	}
	return string(r)
}

func hasSubstringConflict(word string, maps ...map[string]*PlacedWord) bool {
	rev := reverseWord(word)
	for _, m := range maps {
		for existing := range m {
			if existing == word || existing == rev ||
				strings.Contains(existing, word) || strings.Contains(word, existing) ||
				strings.Contains(existing, rev) || strings.Contains(rev, existing) {
				return true
			}
		}
	}
	return false
}

func tryPlaceWord(grid *[GridSize][GridSize]rune, word string, isBonus bool, rng *rand.Rand) (*PlacedWord, bool) {
	runes := []rune(word)
	length := len(runes)
	if length < 3 || length > GridSize {
		return nil, false
	}

	dirs := directions8
	rng.Shuffle(len(dirs), func(i, j int) { dirs[i], dirs[j] = dirs[j], dirs[i] })

	positions := make([][2]int, 0, GridSize*GridSize)
	for r := 0; r < GridSize; r++ {
		for c := 0; c < GridSize; c++ {
			positions = append(positions, [2]int{r, c})
		}
	}
	rng.Shuffle(len(positions), func(i, j int) { positions[i], positions[j] = positions[j], positions[i] })

	for _, pos := range positions {
		r0, c0 := pos[0], pos[1]
		for _, d := range dirs {
			dr, dc := d[0], d[1]
			endR := r0 + (length-1)*dr
			endC := c0 + (length-1)*dc
			if endR < 0 || endR >= GridSize || endC < 0 || endC >= GridSize {
				continue
			}
			fits := true
			for k := 0; k < length; k++ {
				cell := grid[r0+k*dr][c0+k*dc]
				if cell != 0 && cell != runes[k] {
					fits = false
					break
				}
			}
			if !fits {
				continue
			}
			for k := 0; k < length; k++ {
				grid[r0+k*dr][c0+k*dc] = runes[k]
			}
			return &PlacedWord{
				Word:     word,
				Row:      r0,
				Col:      c0,
				StartRow: r0,
				StartCol: c0,
				EndRow:   endR,
				EndCol:   endC,
				DirRow:   dr,
				DirCol:   dc,
				IsBonus:  isBonus,
			}, true
		}
	}
	return nil, false
}

// ValidatePlacedWord validates a normalized guess strictly against the game's placement registry.
// Caller must hold game.mu (or invoke in single-threaded tests).
func ValidatePlacedWord(game *WordGridGame, word, playerName string, playerID int64) GuessOutcome {
	if game == nil || game.Ended {
		return GuessOutcome{Result: GuessInvalid}
	}
	norm := strings.ToUpper(strings.TrimSpace(word))
	if !IsQuickWordCandidate(norm) {
		return GuessOutcome{Result: GuessInvalid}
	}

	if pw, ok := game.TargetWords[norm]; ok {
		if pw.Found {
			return GuessOutcome{Result: GuessAlreadyFound, Word: norm, FoundBy: pw.FoundBy}
		}
		pw.Found = true
		pw.FoundBy = playerName
		pw.FoundByID = playerID
		game.TargetsFoundCount++
		pw.FoundOrder = game.TargetsFoundCount + game.BonusFoundCount

		pts := 2
		switch game.TargetsFoundCount {
		case 1:
			pts = 3
		case len(game.TargetWords):
			pts = 5
		}
		pw.Points = pts
		recordPlayerScore(game, playerID, playerName, pts)

		return GuessOutcome{
			Result:       GuessTargetHit,
			Word:         norm,
			Points:       pts,
			TargetsFound: game.TargetsFoundCount,
			TotalTargets: len(game.TargetWords),
			BonusFound:   game.BonusFoundCount,
			TotalBonus:   len(game.BonusWords),
			Completed:    game.TargetsFoundCount >= len(game.TargetWords),
		}
	}

	if pw, ok := game.BonusWords[norm]; ok {
		if pw.Found {
			return GuessOutcome{Result: GuessAlreadyFound, Word: norm, FoundBy: pw.FoundBy}
		}
		pw.Found = true
		pw.FoundBy = playerName
		pw.FoundByID = playerID
		pw.Points = 2
		game.BonusFoundCount++
		pw.FoundOrder = game.TargetsFoundCount + game.BonusFoundCount
		recordPlayerScore(game, playerID, playerName, 2)

		return GuessOutcome{
			Result:       GuessBonusHit,
			Word:         norm,
			Points:       2,
			TargetsFound: game.TargetsFoundCount,
			TotalTargets: len(game.TargetWords),
			BonusFound:   game.BonusFoundCount,
			TotalBonus:   len(game.BonusWords),
			Completed:    false,
		}
	}

	return GuessOutcome{Result: GuessInvalid}
}

func recordPlayerScore(game *WordGridGame, userID int64, name string, points int) {
	if userID <= 0 {
		return
	}
	if strings.TrimSpace(name) == "" {
		name = fmt.Sprintf("User %d", userID)
	}
	entry := game.Scores[userID]
	if entry == nil {
		entry = &PlayerScore{UserID: userID, Name: name}
		game.Scores[userID] = entry
	} else if name != "" {
		entry.Name = name
	}
	entry.Points += points
	entry.WordsFound++
}

// FormatGrid returns a clean monospace 8x8 representation of the board.
func (g *WordGridGame) FormatGrid() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.formatGridLocked()
}

func (g *WordGridGame) formatGridLocked() string {
	var b strings.Builder
	for r := 0; r < GridSize; r++ {
		if r > 0 {
			b.WriteByte('\n')
		}
		for c := 0; c < GridSize; c++ {
			if c > 0 {
				b.WriteByte(' ')
			}
			b.WriteRune(g.Grid[r][c])
		}
	}
	return b.String()
}

// Summary returns a thread-safe RoundSummary snapshot of the current game state.
func (g *WordGridGame) Summary() *RoundSummary {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.SummaryLocked(false)
}

// SummaryLocked builds an immutable RoundSummary snapshot. Caller must hold g.mu.
func (g *WordGridGame) SummaryLocked(timedOut bool) *RoundSummary {
	targetWords := make([]*PlacedWord, 0, len(g.TargetOrder))
	foundTargets := make([]*PlacedWord, 0, g.TargetsFoundCount)
	unfoundTargets := make([]string, 0, len(g.TargetWords))
	for _, w := range g.TargetOrder {
		pw := g.TargetWords[w]
		if pw != nil {
			cp := *pw
			targetWords = append(targetWords, &cp)
			if pw.Found {
				foundTargets = append(foundTargets, &cp)
			} else {
				unfoundTargets = append(unfoundTargets, w)
			}
		} else {
			unfoundTargets = append(unfoundTargets, w)
		}
	}
	sort.Slice(targetWords, func(i, j int) bool {
		if len(targetWords[i].Word) != len(targetWords[j].Word) {
			return len(targetWords[i].Word) < len(targetWords[j].Word)
		}
		return targetWords[i].Word < targetWords[j].Word
	})

	foundBonus := make([]*PlacedWord, 0, g.BonusFoundCount)
	unfoundBonus := make([]string, 0, len(g.BonusWords))
	for _, w := range g.BonusOrder {
		pw := g.BonusWords[w]
		if pw != nil && pw.Found {
			cp := *pw
			foundBonus = append(foundBonus, &cp)
		} else {
			unfoundBonus = append(unfoundBonus, w)
		}
	}

	board := make([]PlayerScore, 0, len(g.Scores))
	for _, ps := range g.Scores {
		if ps != nil {
			board = append(board, *ps)
		}
	}
	sort.Slice(board, func(i, j int) bool {
		if board[i].Points != board[j].Points {
			return board[i].Points > board[j].Points
		}
		if board[i].WordsFound != board[j].WordsFound {
			return board[i].WordsFound > board[j].WordsFound
		}
		return board[i].UserID < board[j].UserID
	})

	return &RoundSummary{
		ChatID:            g.ChatID,
		Category:          g.Category,
		BoardMessageID:    g.BoardMessageID,
		BoardIsText:       g.BoardIsText,
		EditSeq:           g.editSeq,
		LastFeedbackMsgID: g.LastFeedbackMsgID,
		Grid:              g.Grid,
		GridText:          g.formatGridLocked(),
		TargetsFound:   g.TargetsFoundCount,
		TotalTargets:   len(g.TargetWords),
		BonusFound:     g.BonusFoundCount,
		TotalBonus:     len(g.BonusWords),
		TargetWords:    targetWords,
		FoundTargets:   foundTargets,
		UnfoundTargets: unfoundTargets,
		FoundBonus:     foundBonus,
		UnfoundBonus:   unfoundBonus,
		Leaderboard:    board,
		TimedOut:       timedOut,
	}
}

// FormatMaskedHints formats target words sorted by length ascending:
// unfound words appear as `<FirstLetter><hyphens> (<len>)` (e.g. `K-- (3)`),
// and found words appear as `✅ WORD`. Bonus words stay hidden during the round.
func (s *RoundSummary) FormatMaskedHints() string {
	if s == nil || len(s.TargetWords) == 0 {
		return ""
	}
	words := make([]*PlacedWord, len(s.TargetWords))
	copy(words, s.TargetWords)
	sort.Slice(words, func(i, j int) bool {
		if len(words[i].Word) != len(words[j].Word) {
			return len(words[i].Word) < len(words[j].Word)
		}
		return words[i].Word < words[j].Word
	})

	lines := make([]string, 0, len(words))
	for _, pw := range words {
		if pw == nil || pw.Word == "" {
			continue
		}
		if pw.Found {
			lines = append(lines, "✅ "+pw.Word)
			continue
		}
		runes := []rune(pw.Word)
		hyphens := ""
		if len(runes) > 1 {
			hyphens = strings.Repeat("-", len(runes)-1)
		}
		lines = append(lines, fmt.Sprintf("%c%s (%d)", runes[0], hyphens, len(runes)))
	}
	return strings.Join(lines, "\n")
}

// FormatMaskedHints returns the masked hint lines for an active WordGridGame.
func (g *WordGridGame) FormatMaskedHints() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	summary := g.SummaryLocked(false)
	g.mu.Unlock()
	return summary.FormatMaskedHints()
}
