/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"fmt"
	"strings"
)

const (
	BadgeFirstBlood   = "first_blood"
	BadgeStreak5      = "streak_5"
	BadgeSpeedDemon   = "speed_demon"
	BadgeDaily7       = "daily_7"
	BadgeDuelist10    = "duelist_10"
	BadgeWordsmith250 = "wordsmith_250"
)

// BadgeDefinition describes an unlockable Word Grid achievement badge.
type BadgeDefinition struct {
	ID          string
	Title       string
	Emoji       string
	Description string
	Target      int
}

// AllBadges lists every deterministic achievement badge in display order.
var AllBadges = []BadgeDefinition{
	{
		ID:          BadgeFirstBlood,
		Title:       "First Blood",
		Emoji:       "🩸",
		Description: "Complete or win your first Word Grid round",
		Target:      1,
	},
	{
		ID:          BadgeStreak5,
		Title:       "Hot Streak",
		Emoji:       "🔥",
		Description: "Reach a 5x word streak in a single round",
		Target:      5,
	},
	{
		ID:          BadgeSpeedDemon,
		Title:       "Speed Demon",
		Emoji:       "⚡",
		Description: "Solve all 10 target words in under 45 seconds",
		Target:      45,
	},
	{
		ID:          BadgeDaily7,
		Title:       "Daily Devotee",
		Emoji:       "📅",
		Description: "Maintain a 7-day /daily solve streak",
		Target:      7,
	},
	{
		ID:          BadgeDuelist10,
		Title:       "Arena Champion",
		Emoji:       "⚔️",
		Description: "Win 10 1v1 Blitz Duels",
		Target:      10,
	},
	{
		ID:          BadgeWordsmith250,
		Title:       "Wordsmith",
		Emoji:       "📚",
		Description: "Find 250 total target words",
		Target:      250,
	},
}

// BadgeByID looks up a BadgeDefinition by its ID.
func BadgeByID(id string) (BadgeDefinition, bool) {
	for _, b := range AllBadges {
		if b.ID == id {
			return b, true
		}
	}
	return BadgeDefinition{}, false
}

// BadgeEvalContext carries per-event metrics checked alongside lifetime PlayerStats.
type BadgeEvalContext struct {
	RoundCompleted    bool
	RoundBestStreak   int
	RoundSolveSeconds int
	AllTargetsSolved  bool
}

// EvaluateNewBadges checks all deterministic badge conditions against st and ctx,
// returning only badges not yet present in st.UnlockedBadges.
func EvaluateNewBadges(st *PlayerStats, ctx BadgeEvalContext) []BadgeDefinition {
	if st == nil {
		return nil
	}
	owned := make(map[string]bool, len(st.UnlockedBadges))
	for _, id := range st.UnlockedBadges {
		owned[id] = true
	}

	var unlocked []BadgeDefinition
	for _, b := range AllBadges {
		if owned[b.ID] {
			continue
		}
		earned := false
		switch b.ID {
		case BadgeFirstBlood:
			earned = st.RoundsPlayed >= 1 || st.RoundsWon >= 1 || ctx.RoundCompleted
		case BadgeStreak5:
			earned = st.BestStreak >= 5 || ctx.RoundBestStreak >= 5
		case BadgeSpeedDemon:
			earned = ctx.AllTargetsSolved && ctx.RoundSolveSeconds > 0 && ctx.RoundSolveSeconds < 45
		case BadgeDaily7:
			earned = st.DailyStreak >= 7
		case BadgeDuelist10:
			earned = st.DuelWins >= 10
		case BadgeWordsmith250:
			earned = st.TargetsFound >= 250
		}
		if earned {
			unlocked = append(unlocked, b)
		}
	}
	return unlocked
}

// BadgeProgress returns current progress and target for a badge given st.
func BadgeProgress(st *PlayerStats, badgeID string) (int, int) {
	b, ok := BadgeByID(badgeID)
	if !ok {
		return 0, 0
	}
	if st == nil {
		return 0, b.Target
	}
	switch badgeID {
	case BadgeFirstBlood:
		if st.RoundsPlayed > 0 || st.RoundsWon > 0 {
			return 1, 1
		}
		return 0, 1
	case BadgeStreak5:
		return min(st.BestStreak, b.Target), b.Target
	case BadgeSpeedDemon:
		for _, id := range st.UnlockedBadges {
			if id == BadgeSpeedDemon {
				return 1, 1
			}
		}
		return 0, 1
	case BadgeDaily7:
		return min(st.DailyStreak, b.Target), b.Target
	case BadgeDuelist10:
		return min(st.DuelWins, b.Target), b.Target
	case BadgeWordsmith250:
		return min(st.TargetsFound, b.Target), b.Target
	default:
		return 0, b.Target
	}
}

// FormatUnlockedBadgesInline formats newly unlocked badges for inline round/duel/daily announcements.
func FormatUnlockedBadgesInline(badges []BadgeDefinition) string {
	if len(badges) == 0 {
		return ""
	}
	parts := make([]string, 0, len(badges))
	for _, b := range badges {
		parts = append(parts, fmt.Sprintf("%s <b>%s</b>", b.Emoji, b.Title))
	}
	return strings.Join(parts, ", ")
}
