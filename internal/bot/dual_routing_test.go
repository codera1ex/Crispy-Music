/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/config"
)

func TestAssistantSessionEnvParsing(t *testing.T) {
	env := map[string]string{
		"STRING_SESSION":     "sess-main",
		"STRING_SESSION2":    "vc2|123456|@helper2|sess-two",
		"ASSISTANT_SESSIONS": "sess-three, vc4|789|helper4|sess-four",
	}
	sessions := config.ParseAssistantSessionsFromEnv(func(k string) string {
		return env[k]
	})
	if len(sessions) != 4 {
		t.Fatalf("expected 4 parsed assistant sessions, got %d: %+v", len(sessions), sessions)
	}
	if sessions[1].ID != "vc2" || sessions[1].UserID != 123456 || sessions[1].Username != "helper2" || sessions[1].SessionString != "sess-two" {
		t.Fatalf("unexpected structured assistant parse: %+v", sessions[1])
	}
}

func TestFormatVCStartErrorNoItalics(t *testing.T) {
	errs := []error{
		assistant.ErrAllAssistantsRestricted,
		assistant.ErrNoAssistantsConfigured,
		context.DeadlineExceeded,
		errors.New("unexpected failure"),
	}
	for _, err := range errs {
		msg := formatVCStartError(err)
		if msg == "" {
			t.Fatalf("expected formatted error message for %v", err)
		}
		if strings.Contains(msg, "<i>") || strings.Contains(msg, "<em>") {
			t.Fatalf("unexpected italic HTML tag in VC error message: %s", msg)
		}
	}
}

func TestManualReloadClearsGroupRestriction(t *testing.T) {
	pool := assistant.NewPool(assistant.PoolOptions{
		Sessions: []config.AssistantSessionConfig{
			{ID: "a1", SessionString: "s1"},
		},
		RestrictionTTL: 2 * time.Hour,
	})
	chatID := int64(-100555666)
	pool.RecordError("a1", chatID, errors.New("403 USER_BANNED_IN_CHAT"))
	if _, restricted := pool.IsRestrictedForChat("a1", chatID); !restricted {
		t.Fatalf("expected assistant restricted before /reload")
	}
	rep := pool.RecheckGroup(context.Background(), chatID)
	if rep.Cleared != 1 {
		t.Fatalf("expected 1 cleared restriction on manual reload, got %+v", rep)
	}
}
