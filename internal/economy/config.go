/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package economy

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds environment-driven Word Grid economy settings.
type Config struct {
	CoinsEnabled        bool
	PointsPerCoin       int64
	RoundCoinCap        int64
	DailyCoinCap        int64
	ChatDailyCoinCap    int64
	GroupCoinCooldown   time.Duration
	MinRewardPlayers    int
	MinPlayerBasePoints int
	MinGroupMembers     int
	HintCost            int64
}

// DefaultConfig returns the safe baseline economy configuration (Observation Mode by default).
func DefaultConfig() Config {
	return Config{
		CoinsEnabled:        false,
		PointsPerCoin:       5,
		RoundCoinCap:        10,
		DailyCoinCap:        60,
		ChatDailyCoinCap:    300,
		GroupCoinCooldown:   5 * time.Minute,
		MinRewardPlayers:    2,
		MinPlayerBasePoints: 5,
		MinGroupMembers:     5,
		HintCost:            5,
	}
}

// LoadConfigFromEnv loads economy settings from environment variables with safe defaults.
func LoadConfigFromEnv() Config {
	cfg := DefaultConfig()

	if v := strings.TrimSpace(os.Getenv("WORDGRID_COINS_ENABLED")); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			cfg.CoinsEnabled = b
		}
	}
	if v := parsePositiveInt64("WORDGRID_POINTS_PER_COIN"); v > 0 {
		cfg.PointsPerCoin = v
	}
	if v := parsePositiveInt64("WORDGRID_ROUND_COIN_CAP"); v > 0 {
		cfg.RoundCoinCap = v
	}
	if v := parsePositiveInt64("WORDGRID_DAILY_COIN_CAP"); v > 0 {
		cfg.DailyCoinCap = v
	}
	if v := parsePositiveInt64("WORDGRID_CHAT_DAILY_COIN_CAP"); v > 0 {
		cfg.ChatDailyCoinCap = v
	}
	if raw := strings.TrimSpace(os.Getenv("WORDGRID_GROUP_COIN_COOLDOWN")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d >= 0 {
			cfg.GroupCoinCooldown = d
		}
	}
	if v := parsePositiveInt("WORDGRID_MIN_REWARD_PLAYERS"); v > 0 {
		cfg.MinRewardPlayers = v
	}
	if v := parsePositiveInt("WORDGRID_MIN_PLAYER_BASE_POINTS"); v > 0 {
		cfg.MinPlayerBasePoints = v
	}
	if v := parsePositiveInt("WORDGRID_MIN_GROUP_MEMBERS"); v > 0 {
		cfg.MinGroupMembers = v
	}
	if v := parsePositiveInt64("WORDGRID_HINT_COST"); v > 0 {
		cfg.HintCost = v
	}

	return cfg
}

func parsePositiveInt64(key string) int64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v
}

func parsePositiveInt(key string) int {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return 0
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return 0
	}
	return v
}
