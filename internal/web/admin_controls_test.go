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
	"sync"
	"testing"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/config"
)

func TestAdminControlAndOverviewEndpoints(t *testing.T) {
	prevToken := config.Token
	prevOwner := config.OwnerId
	prevDevs := append([]int64(nil), config.DEVS...)
	t.Cleanup(func() {
		config.Token = prevToken
		config.OwnerId = prevOwner
		config.DEVS = prevDevs
		adminControlHookMu.Lock()
		adminLeaveHook = nil
		adminAlertSenderHook = nil
		adminControlHookMu.Unlock()
		adminClock = time.Now
		defaultAdminAlerts.mu.Lock()
		defaultAdminAlerts.lastSent = make(map[string]time.Time)
		defaultAdminAlerts.mu.Unlock()
	})

	const botToken = "123456:ABC-DEF1234ghIkl-zyx57W2v1u123ew11"
	config.Token = botToken
	config.OwnerId = 1001
	config.DEVS = []int64{1001, 2002}

	var leftChats []int64
	var dmMu sync.Mutex
	dmSent := make(map[int64]int)
	dmDone := make(chan struct{}, 4)

	adminControlHookMu.Lock()
	adminLeaveHook = func(_ context.Context, _ *td.Client, chatID int64) error {
		leftChats = append(leftChats, chatID)
		return nil
	}
	adminAlertSenderHook = func(_ *td.Client, userID int64, _ string) error {
		dmMu.Lock()
		dmSent[userID]++
		dmMu.Unlock()
		select {
		case dmDone <- struct{}{}:
		default:
		}
		return nil
	}
	adminControlHookMu.Unlock()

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
		{http.MethodGet, "/api/admin/overview", requireAdminAuth(func(w http.ResponseWriter, r *http.Request, p *AdminPrincipal) {
			adminOverviewHandler(nil, w, r, p)
		})},
		{http.MethodGet, "/api/admin/control/state", requireAdminAuth(func(w http.ResponseWriter, r *http.Request, p *AdminPrincipal) {
			adminControlStateHandler(nil, w, r, p)
		})},
		{http.MethodPost, "/api/admin/control/maintenance", requireAdminWriteAuth(adminMaintenanceHandler)},
		{http.MethodPost, "/api/admin/control/chats/-100123/leave", adminLeaveChatHandler(nil)},
		{http.MethodGet, "/api/admin/chats", requireAdminAuth(adminChatsHandler)},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		tc.handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s expected 401, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// 2. Sudo user attempting write action must return 403
	sudoReq := httptest.NewRequest(http.MethodPost, "/api/admin/control/maintenance", bytes.NewBufferString(`{"enabled":true,"reason":"test"}`))
	sudoReq.Header.Set(adminInitDataHeader, sudoInit)
	sudoRec := httptest.NewRecorder()
	requireAdminWriteAuth(adminMaintenanceHandler).ServeHTTP(sudoRec, sudoReq)
	if sudoRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for sudo write, got %d", sudoRec.Code)
	}

	// 3. Owner maintenance toggle updates state
	maintReq := httptest.NewRequest(http.MethodPost, "/api/admin/control/maintenance", bytes.NewBufferString(`{"enabled":true,"reason":"deploy window"}`))
	maintReq.Header.Set(adminInitDataHeader, ownerInit)
	maintRec := httptest.NewRecorder()
	requireAdminWriteAuth(adminMaintenanceHandler).ServeHTTP(maintRec, maintReq)
	if maintRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for maintenance toggle, got %d: %s", maintRec.Code, maintRec.Body.String())
	}
	if !GetMaintenanceState().Enabled || GetMaintenanceState().Reason != "deploy window" {
		t.Fatalf("unexpected maintenance state: %+v", GetMaintenanceState())
	}

	// 4. Owner leave chat triggers hook
	leaveReq := httptest.NewRequest(http.MethodPost, "/api/admin/control/chats/-100998877/leave", nil)
	leaveReq.Header.Set(adminInitDataHeader, ownerInit)
	leaveRec := httptest.NewRecorder()
	adminLeaveChatHandler(nil).ServeHTTP(leaveRec, leaveReq)
	if leaveRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for leave chat, got %d: %s", leaveRec.Code, leaveRec.Body.String())
	}
	if !slices.Equal(leftChats, []int64{-100998877}) {
		t.Fatalf("unexpected leftChats: %v", leftChats)
	}

	// 5. Control state returns real runtime/rooms/health/alerts AND triggers owner+sudo alert DMs once
	ctrlReq := httptest.NewRequest(http.MethodGet, "/api/admin/control/state", nil)
	ctrlReq.Header.Set(adminInitDataHeader, ownerInit)
	ctrlRec := httptest.NewRecorder()
	requireAdminAuth(func(w http.ResponseWriter, r *http.Request, p *AdminPrincipal) {
		adminControlStateHandler(nil, w, r, p)
	}).ServeHTTP(ctrlRec, ctrlReq)
	if ctrlRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for control state, got %d", ctrlRec.Code)
	}
	var ctrlResp struct {
		OK      bool `json:"ok"`
		Runtime struct {
			Goroutines int `json:"goroutines"`
		} `json:"runtime"`
		Alerts []string `json:"alerts"`
	}
	if err := json.Unmarshal(ctrlRec.Body.Bytes(), &ctrlResp); err != nil {
		t.Fatalf("failed decoding control state: %v", err)
	}
	if !ctrlResp.OK || ctrlResp.Runtime.Goroutines <= 0 || len(ctrlResp.Alerts) == 0 {
		t.Fatalf("unexpected control state response: %+v", ctrlResp)
	}

	// Wait for the 2 async alert DMs (owner 1001 + sudo 2002)
	for range 2 {
		select {
		case <-dmDone:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for owner/sudo alert DMs")
		}
	}

	// Second call within cooldown should NOT re-send DMs
	ctrlRec2 := httptest.NewRecorder()
	requireAdminAuth(func(w http.ResponseWriter, r *http.Request, p *AdminPrincipal) {
		adminControlStateHandler(nil, w, r, p)
	}).ServeHTTP(ctrlRec2, ctrlReq)
	time.Sleep(50 * time.Millisecond)

	dmMu.Lock()
	defer dmMu.Unlock()
	if dmSent[1001] != 1 || dmSent[2002] != 1 {
		t.Fatalf("expected deduplicated alert DMs (1 each), got %+v", dmSent)
	}
}
