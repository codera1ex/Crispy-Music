/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"context"
	"strings"
	"testing"
)

func TestSanitizeAuditParams(t *testing.T) {
	longReason := strings.Repeat("a", 400)
	sanitized := SanitizeAuditParams(map[string]any{
		"token":          "123:secret",
		"api_key":        "tt-key",
		"initData":       "auth_date=1&hash=abc",
		"session_string": "sess",
		"reason":         longReason,
		"nested": map[string]any{
			"authorization": "Bearer xyz",
			"enabled":       true,
		},
	})

	if sanitized["token"] != "[REDACTED]" || sanitized["api_key"] != "[REDACTED]" ||
		sanitized["initData"] != "[REDACTED]" || sanitized["session_string"] != "[REDACTED]" {
		t.Fatalf("expected sensitive keys redacted, got %+v", sanitized)
	}
	nested, ok := sanitized["nested"].(map[string]any)
	if !ok || nested["authorization"] != "[REDACTED]" || nested["enabled"] != true {
		t.Fatalf("unexpected nested sanitization: %+v", sanitized["nested"])
	}
	gotReason, _ := sanitized["reason"].(string)
	if len(gotReason) != 303 || !strings.HasSuffix(gotReason, "...") {
		t.Fatalf("expected truncated reason length 303, got %d", len(gotReason))
	}
}

func TestClampAuditLimit(t *testing.T) {
	if got := ClampAuditLimit(0); got != 50 {
		t.Fatalf("expected default 50 for 0, got %d", got)
	}
	if got := ClampAuditLimit(-5); got != 50 {
		t.Fatalf("expected default 50 for -5, got %d", got)
	}
	if got := ClampAuditLimit(25); got != 25 {
		t.Fatalf("expected 25, got %d", got)
	}
	if got := ClampAuditLimit(500); got != 100 {
		t.Fatalf("expected clamped 100 for 500, got %d", got)
	}
}

func TestRecordAuditErrorHandling(t *testing.T) {
	prev := Instance
	Instance = nil
	t.Cleanup(func() { Instance = prev })

	if err := RecordAudit(context.Background(), AdminAuditLog{Action: "test"}); err == nil {
		t.Fatal("expected error when store.Instance is nil")
	}

	var nilDB *Database
	if err := nilDB.RecordAudit(context.Background(), AdminAuditLog{Action: "test"}); err == nil {
		t.Fatal("expected error when Database receiver is nil")
	}

	emptyDB := &Database{}
	if err := emptyDB.RecordAudit(context.Background(), AdminAuditLog{Action: "test"}); err == nil {
		t.Fatal("expected error when auditDB collection is nil")
	}

	entries, next, err := emptyDB.ListAuditLogs(context.Background(), AuditLogFilter{Limit: 10})
	if err != nil || len(entries) != 0 || next != "" {
		t.Fatalf("expected graceful empty list when auditDB is nil, got len=%d next=%q err=%v", len(entries), next, err)
	}
}
