/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"
)

type mockAuditStore struct {
	mu      sync.Mutex
	entries []store.AdminAuditLog
}

func (m *mockAuditStore) RecordAudit(_ context.Context, entry store.AdminAuditLog) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry.ID == "" {
		entry.ID = "aud_test"
	}
	if entry.TS.IsZero() {
		entry.TS = time.Now().UTC()
	}
	m.entries = append([]store.AdminAuditLog{entry}, m.entries...)
	return nil
}

func (m *mockAuditStore) ListAuditLogs(_ context.Context, f store.AuditLogFilter) ([]store.AdminAuditLog, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	limit := store.ClampAuditLimit(f.Limit)
	var out []store.AdminAuditLog
	for _, e := range m.entries {
		if f.Action != "" && e.Action != f.Action {
			continue
		}
		if f.Status != "" && e.Status != f.Status {
			continue
		}
		if f.ActorID > 0 && e.ActorID != f.ActorID {
			continue
		}
		if q := strings.ToLower(strings.TrimSpace(f.Query)); q != "" {
			if !strings.Contains(strings.ToLower(e.Action), q) &&
				!strings.Contains(strings.ToLower(e.Target), q) &&
				!strings.Contains(strings.ToLower(e.RequestID), q) {
				continue
			}
		}
		if f.Before != nil && !e.TS.Before(*f.Before) {
			continue
		}
		out = append(out, e)
		if len(out) >= limit {
			break
		}
	}
	next := ""
	if len(out) == limit {
		next = out[len(out)-1].TS.UTC().Format(time.RFC3339Nano)
	}
	return out, next, nil
}

func TestAdminControlsAuthAndAudit(t *testing.T) {
	prevToken := config.Token
	prevOwner := config.OwnerId
	prevDevs := append([]int64(nil), config.DEVS...)
	t.Cleanup(func() {
		config.Token = prevToken
		config.OwnerId = prevOwner
		config.DEVS = prevDevs
		adminAuditHookMu.Lock()
		adminAuditHook = nil
		adminFlushHook = nil
		adminLeaveHook = nil
		adminAuditHookMu.Unlock()
		adminClock = time.Now
		cacheFlushMu.Lock()
		lastCacheFlush = time.Time{}
		cacheFlushMu.Unlock()
	})

	const botToken = "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"
	config.Token = botToken
	config.OwnerId = 1001
	config.DEVS = []int64{1001, 2002}

	mockStore := &mockAuditStore{}
	adminAuditHookMu.Lock()
	adminAuditHook = mockStore
	adminFlushHook = func() int { return 7 }
	var leftChats []int64
	adminLeaveHook = func(_ context.Context, _ *td.Client, chatID int64) error {
		leftChats = append(leftChats, chatID)
		return nil
	}
	adminAuditHookMu.Unlock()

	now := time.Now().UTC()
	adminClock = func() time.Time { return now }
	ownerInit := buildSignedInitData(t, botToken, 1001, now)
	sudoInit := buildSignedInitData(t, botToken, 2002, now)

	// 1. Unauthenticated requests must return 401
	for _, tc := range []struct {
		method  string
		path    string
		handler http.HandlerFunc
	}{
		{http.MethodGet, "/api/admin/audit", requireAdminAuth(adminAuditHandler)},
		{http.MethodGet, "/api/admin/controls/state", requireAdminAuth(adminControlsStateHandler)},
		{http.MethodPost, "/api/admin/controls/maintenance", requireAdminWriteAuth(adminMaintenanceHandler)},
		{http.MethodPost, "/api/admin/controls/cache/flush", requireAdminWriteAuth(adminCacheFlushHandler)},
		{http.MethodPost, "/api/admin/controls/chats/-100123/leave", adminLeaveChatHandler(nil)},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		tc.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s expected 401, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// 2. Sudo user attempting write action must return 403
	sudoReq := httptest.NewRequest(http.MethodPost, "/api/admin/controls/maintenance", bytes.NewBufferString(`{"enabled":true,"reason":"test"}`))
	sudoReq.Header.Set(adminInitDataHeader, sudoInit)
	sudoRec := httptest.NewRecorder()
	requireAdminWriteAuth(adminMaintenanceHandler).ServeHTTP(sudoRec, sudoReq)
	if sudoRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for sudo write, got %d", sudoRec.Code)
	}

	// 3. Owner maintenance toggle writes audit entry
	maintReq := httptest.NewRequest(http.MethodPost, "/api/admin/controls/maintenance", bytes.NewBufferString(`{"enabled":true,"reason":"deploy window"}`))
	maintReq.Header.Set(adminInitDataHeader, ownerInit)
	maintRec := httptest.NewRecorder()
	requireAdminWriteAuth(adminMaintenanceHandler).ServeHTTP(maintRec, maintReq)
	if maintRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for maintenance toggle, got %d: %s", maintRec.Code, maintRec.Body.String())
	}
	if !GetMaintenanceState().Enabled || GetMaintenanceState().Reason != "deploy window" {
		t.Fatalf("unexpected maintenance state: %+v", GetMaintenanceState())
	}

	// 4. Owner cache flush succeeds, second call within 15s returns 429
	flushReq1 := httptest.NewRequest(http.MethodPost, "/api/admin/controls/cache/flush", nil)
	flushReq1.Header.Set(adminInitDataHeader, ownerInit)
	flushRec1 := httptest.NewRecorder()
	requireAdminWriteAuth(adminCacheFlushHandler).ServeHTTP(flushRec1, flushReq1)
	if flushRec1.Code != http.StatusOK {
		t.Fatalf("expected 200 for first cache flush, got %d", flushRec1.Code)
	}

	flushReq2 := httptest.NewRequest(http.MethodPost, "/api/admin/controls/cache/flush", nil)
	flushReq2.Header.Set(adminInitDataHeader, ownerInit)
	flushRec2 := httptest.NewRecorder()
	requireAdminWriteAuth(adminCacheFlushHandler).ServeHTTP(flushRec2, flushReq2)
	if flushRec2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for second cache flush within 15s, got %d", flushRec2.Code)
	}

	// 5. Owner leave chat triggers hook and writes audit entry
	leaveReq := httptest.NewRequest(http.MethodPost, "/api/admin/controls/chats/-100998877/leave", nil)
	leaveReq.Header.Set(adminInitDataHeader, ownerInit)
	leaveRec := httptest.NewRecorder()
	adminLeaveChatHandler(nil).ServeHTTP(leaveRec, leaveReq)
	if leaveRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for leave chat, got %d: %s", leaveRec.Code, leaveRec.Body.String())
	}
	if !slices.Equal(leftChats, []int64{-100998877}) {
		t.Fatalf("unexpected leftChats: %v", leftChats)
	}

	// 6. Audit endpoint returns recorded entries
	auditReq := httptest.NewRequest(http.MethodGet, "/api/admin/audit?limit=10", nil)
	auditReq.Header.Set(adminInitDataHeader, ownerInit)
	auditRec := httptest.NewRecorder()
	requireAdminAuth(adminAuditHandler).ServeHTTP(auditRec, auditReq)
	if auditRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for audit list, got %d", auditRec.Code)
	}
	var auditResp struct {
		OK      bool                  `json:"ok"`
		Count   int                   `json:"count"`
		Entries []store.AdminAuditLog `json:"entries"`
	}
	if err := json.Unmarshal(auditRec.Body.Bytes(), &auditResp); err != nil {
		t.Fatalf("failed decoding audit response: %v", err)
	}
	if !auditResp.OK || auditResp.Count != 4 {
		t.Fatalf("expected 4 audit entries (maintenance, flush ok, flush denied, leave), got %+v", auditResp)
	}
}
