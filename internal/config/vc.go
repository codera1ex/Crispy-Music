/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// AssistantSessionConfig defines one configured VC assistant session entry.
type AssistantSessionConfig struct {
	ID            string
	Name          string
	UserID        int64
	Username      string
	SessionString string
}

var (
	VCBridgeURL           = getEnv("VC_BRIDGE_URL", "")
	VCBridgeToken         = getEnv("VC_BRIDGE_TOKEN", "")
	VCGracePeriod         = time.Duration(getEnvInt32("VC_GRACE_SECONDS", 35)) * time.Second
	VCRestrictionTTL      = time.Duration(getEnvInt32("VC_RESTRICTION_TTL_MINUTES", 120)) * time.Minute
	VCLockLeaseTTL        = time.Duration(getEnvInt32("VC_LEASE_SECONDS", 90)) * time.Second
	VCStartingLockTTL     = time.Duration(getEnvInt32("VC_STARTING_SECONDS", 25)) * time.Second
	VCNoticeCooldown      = time.Duration(getEnvInt32("VC_NOTICE_COOLDOWN_SECONDS", 60)) * time.Second
	VCAllowWebAppFallback = getEnvBool("VC_ALLOW_WEBAPP_FALLBACK", false)
	CacheChannelID        = getEnvInt64("CACHE_CHANNEL_ID", 0)
	CacheIndexPath        = getEnv("CACHE_INDEX_PATH", "./data/cache_index.json")
	AdminWebAppURL        = getEnv("ADMIN_WEBAPP_URL", "")
	WebAppURL             = getEnv("WEB_APP_URL", "")
	AdminAllowedOrigins   = processCommaList(os.Getenv("ADMIN_ALLOWED_ORIGINS"))
	AssistantSessions     []AssistantSessionConfig
)

func processCommaList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, strings.TrimRight(part, "/"))
		}
	}
	return out
}

func getEnvBool(key string, defaultValue bool) bool {
	value := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	switch value {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return defaultValue
	}
}

// ParseAssistantSessions parses configured assistant session strings from env variables:
// ASSISTANT_SESSIONS (comma or newline separated) and STRING_SESSION, STRING_SESSION2..10.
func loadAssistantSessions() {
	AssistantSessions = ParseAssistantSessionsFromEnv(os.Getenv)
}

// ParseAssistantSessionsFromEnv extracts unique assistant session entries using the supplied env getter.
func ParseAssistantSessionsFromEnv(getenv func(string) string) []AssistantSessionConfig {
	var out []AssistantSessionConfig
	seenSessions := make(map[string]struct{})
	seenIDs := make(map[string]struct{})

	addEntry := func(defaultID, raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		cfg := parseAssistantEntry(defaultID, raw)
		if cfg.SessionString == "" {
			return
		}
		if _, dup := seenSessions[cfg.SessionString]; dup {
			return
		}
		seenSessions[cfg.SessionString] = struct{}{}
		for idx := 2; ; idx++ {
			if _, used := seenIDs[cfg.ID]; !used {
				break
			}
			cfg.ID = fmt.Sprintf("%s-%d", defaultID, idx)
		}
		seenIDs[cfg.ID] = struct{}{}
		if cfg.Name == "" {
			cfg.Name = cfg.ID
		}
		out = append(out, cfg)
	}

	if s := strings.TrimSpace(getenv("STRING_SESSION")); s != "" {
		addEntry("assistant-1", s)
	}
	for i := 2; i <= 10; i++ {
		key := fmt.Sprintf("STRING_SESSION%d", i)
		if s := strings.TrimSpace(getenv(key)); s != "" {
			addEntry(fmt.Sprintf("assistant-%d", i), s)
		}
	}

	multi := strings.NewReplacer(",", "\n", ";", "\n").Replace(getenv("ASSISTANT_SESSIONS"))
	idx := len(out) + 1
	for line := range strings.SplitSeq(multi, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		addEntry(fmt.Sprintf("assistant-%d", idx), line)
		idx++
	}

	return out
}

func parseAssistantEntry(defaultID, raw string) AssistantSessionConfig {
	cfg := AssistantSessionConfig{
		ID:   defaultID,
		Name: defaultID,
	}
	if !strings.Contains(raw, "|") {
		cfg.SessionString = raw
		return cfg
	}

	// Optional structured format: id|user_id|username|session_string
	parts := strings.SplitN(raw, "|", 4)
	switch len(parts) {
	case 2:
		if id := strings.TrimSpace(parts[0]); id != "" {
			cfg.ID = id
			cfg.Name = id
		}
		cfg.SessionString = strings.TrimSpace(parts[1])
	case 3:
		if id := strings.TrimSpace(parts[0]); id != "" {
			cfg.ID = id
			cfg.Name = id
		}
		if uid, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64); err == nil {
			cfg.UserID = uid
		}
		cfg.SessionString = strings.TrimSpace(parts[2])
	case 4:
		if id := strings.TrimSpace(parts[0]); id != "" {
			cfg.ID = id
			cfg.Name = id
		}
		if uid, err := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64); err == nil {
			cfg.UserID = uid
		}
		cfg.Username = strings.TrimPrefix(strings.TrimSpace(parts[2]), "@")
		cfg.SessionString = strings.TrimSpace(parts[3])
	}
	return cfg
}
