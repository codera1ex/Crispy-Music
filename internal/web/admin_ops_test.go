/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"
)

func TestAdminOpsSnapshotAuthAndShape(t *testing.T) {
	prevToken := config.Token
	prevOwner := config.OwnerId
	prevDevs := append([]int64(nil), config.DEVS...)
	t.Cleanup(func() {
		config.Token = prevToken
		config.OwnerId = prevOwner
		config.DEVS = prevDevs
		adminClock = time.Now
	})

	const botToken = "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"
	config.Token = botToken
	config.OwnerId = 1001
	config.DEVS = []int64{1001, 2002}

	now := time.Now().UTC()
	adminClock = func() time.Time { return now }
	sudoInit := buildSignedInitData(t, botToken, 2002, now)

	// Unauthenticated -> 401
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/admin/ops/snapshot", nil)
	unauthRec := httptest.NewRecorder()
	requireAdminAuth(adminOpsSnapshotHandler).ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated ops snapshot, got %d", unauthRec.Code)
	}

	// Authorized sudo -> 200 with expected shape
	req := httptest.NewRequest(http.MethodGet, "/api/admin/ops/snapshot", nil)
	req.Header.Set(adminInitDataHeader, sudoInit)
	rec := httptest.NewRecorder()
	requireAdminAuth(adminOpsSnapshotHandler).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for authorized ops snapshot, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		OK      bool `json:"ok"`
		Runtime struct {
			Goroutines int `json:"goroutines"`
			Memory     struct {
				HeapInuseBytes uint64 `json:"heapInuseBytes"`
			} `json:"memory"`
		} `json:"runtime"`
		Rooms struct {
			ActiveRoomCount int `json:"activeRoomCount"`
		} `json:"rooms"`
		Alerts struct {
			Items []string `json:"items"`
		} `json:"alerts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed decoding snapshot JSON: %v", err)
	}
	if !resp.OK || resp.Runtime.Goroutines <= 0 || resp.Runtime.Memory.HeapInuseBytes == 0 {
		t.Fatalf("unexpected ops snapshot payload: %+v", resp)
	}
}

func TestAdminChatSkipAuthAndAudit(t *testing.T) {
	prevToken := config.Token
	prevOwner := config.OwnerId
	prevDevs := append([]int64(nil), config.DEVS...)
	t.Cleanup(func() {
		config.Token = prevToken
		config.OwnerId = prevOwner
		config.DEVS = prevDevs
		adminAuditHookMu.Lock()
		adminAuditHook = nil
		adminSkipHook = nil
		adminAuditHookMu.Unlock()
		adminClock = time.Now
	})

	const botToken = "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"
	config.Token = botToken
	config.OwnerId = 1001
	config.DEVS = []int64{1001, 2002}

	mockStore := &mockAuditStore{}
	var skipped []int64
	adminAuditHookMu.Lock()
	adminAuditHook = mockStore
	adminSkipHook = func(_ context.Context, _ *td.Client, chatID int64) error {
		skipped = append(skipped, chatID)
		return nil
	}
	adminAuditHookMu.Unlock()

	now := time.Now().UTC()
	adminClock = func() time.Time { return now }
	ownerInit := buildSignedInitData(t, botToken, 1001, now)
	sudoInit := buildSignedInitData(t, botToken, 2002, now)

	router := adminChatActionRouter(nil)

	// 1. Unauthenticated -> 401
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/admin/controls/chats/-100555/skip", nil)
	unauthRec := httptest.NewRecorder()
	router.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated skip, got %d", unauthRec.Code)
	}

	// 2. Non-owner sudo -> 403
	sudoReq := httptest.NewRequest(http.MethodPost, "/api/admin/controls/chats/-100555/skip", nil)
	sudoReq.Header.Set(adminInitDataHeader, sudoInit)
	sudoRec := httptest.NewRecorder()
	router.ServeHTTP(sudoRec, sudoReq)
	if sudoRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for sudo skip, got %d", sudoRec.Code)
	}

	// 3. Owner -> 200 + chat_skip audit entry
	ownerReq := httptest.NewRequest(http.MethodPost, "/api/admin/controls/chats/-100555/skip", nil)
	ownerReq.Header.Set(adminInitDataHeader, ownerInit)
	ownerReq.Header.Set("X-Request-Id", "req_skip_test")
	ownerRec := httptest.NewRecorder()
	router.ServeHTTP(ownerRec, ownerReq)
	if ownerRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for owner skip, got %d: %s", ownerRec.Code, ownerRec.Body.String())
	}
	if !slices.Equal(skipped, []int64{-100555}) {
		t.Fatalf("unexpected skipped chats: %v", skipped)
	}

	// 4. Room idle without skip hook -> 409 + failed chat_skip audit entry
	adminAuditHookMu.Lock()
	adminSkipHook = nil
	adminAuditHookMu.Unlock()
	idleReq := httptest.NewRequest(http.MethodPost, "/api/admin/controls/chats/-100999/skip", nil)
	idleReq.Header.Set(adminInitDataHeader, ownerInit)
	idleRec := httptest.NewRecorder()
	router.ServeHTTP(idleRec, idleReq)
	if idleRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 for idle room skip, got %d", idleRec.Code)
	}

	// 5. Audit query filtering by actor_id and q
	auditReq := httptest.NewRequest(http.MethodGet, "/api/admin/audit?actor_id=1001&q=req_skip_test", nil)
	auditReq.Header.Set(adminInitDataHeader, ownerInit)
	auditRec := httptest.NewRecorder()
	requireAdminAuth(adminAuditHandler).ServeHTTP(auditRec, auditReq)
	if auditRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for filtered audit query, got %d", auditRec.Code)
	}
	var auditResp struct {
		OK      bool                  `json:"ok"`
		Count   int                   `json:"count"`
		Entries []store.AdminAuditLog `json:"entries"`
	}
	if err := json.Unmarshal(auditRec.Body.Bytes(), &auditResp); err != nil {
		t.Fatalf("failed decoding audit response: %v", err)
	}
	if !auditResp.OK || auditResp.Count != 1 || auditResp.Entries[0].Action != "chat_skip" || auditResp.Entries[0].RequestID != "req_skip_test" {
		t.Fatalf("unexpected filtered audit result: %+v", auditResp)
	}
}
