/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	gopsmem "github.com/shirou/gopsutil/v3/mem"
)

var adminProcessStartedAt = time.Now().UTC()

// MaintenanceState holds runtime maintenance mode status protected by a mutex.
type MaintenanceState struct {
	Enabled   bool      `json:"enabled"`
	Reason    string    `json:"reason"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
	UpdatedBy int64     `json:"updatedBy,omitempty"`
}

type maintenanceManager struct {
	mu    sync.RWMutex
	state MaintenanceState
}

var defaultMaintenance = &maintenanceManager{}

func (m *maintenanceManager) Get() MaintenanceState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.state
}

func (m *maintenanceManager) Set(enabled bool, reason string, actorID int64) MaintenanceState {
	reason = strings.TrimSpace(reason)
	if len(reason) > 240 {
		reason = reason[:240]
	}
	m.mu.Lock()
	m.state = MaintenanceState{
		Enabled:   enabled,
		Reason:    reason,
		UpdatedAt: time.Now().UTC(),
		UpdatedBy: actorID,
	}
	st := m.state
	m.mu.Unlock()
	return st
}

// GetMaintenanceState returns a snapshot of the current maintenance mode state.
func GetMaintenanceState() MaintenanceState {
	return defaultMaintenance.Get()
}

var (
	adminControlHookMu sync.RWMutex
	adminLeaveHook     func(ctx context.Context, bot *td.Client, chatID int64) error
	adminClock         = time.Now
)

func newAdminRequestID(r *http.Request) string {
	if r != nil {
		if reqID := strings.TrimSpace(r.Header.Get("X-Request-Id")); reqID != "" && len(reqID) <= 64 {
			return reqID
		}
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("req_%d", adminClock().UTC().UnixNano())
	}
	return "req_" + hex.EncodeToString(b[:])
}

func adminControlStateHandler(bot *td.Client, w http.ResponseWriter, r *http.Request, principal *AdminPrincipal) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	activeCallsCount := 0
	if mgr := session.Default(); mgr != nil {
		if docs, err := mgr.ListActive(ctx); err == nil {
			activeCallsCount = len(docs)
		}
	}

	activeChats := room.ChatCache.GetActiveChats()
	totalQueued := 0
	for _, cid := range activeChats {
		totalQueued += len(room.ChatCache.GetQueue(cid))
	}

	ramInfo := map[string]any{"status": "unavailable"}
	if vm, err := gopsmem.VirtualMemoryWithContext(ctx); err == nil && vm != nil {
		ramInfo = map[string]any{
			"status":      "ok",
			"totalBytes":  vm.Total,
			"usedBytes":   vm.Used,
			"freeBytes":   vm.Available,
			"usedPercent": math.Round(vm.UsedPercent*10) / 10,
		}
	}

	bridgeHealth := "not_configured"
	if strings.TrimSpace(config.VCBridgeURL) != "" {
		drv := assistant.DefaultPool().Driver()
		if bd, ok := drv.(*assistant.BridgeDriver); ok && bd != nil {
			if health, err := bd.FetchHealth(ctx); err == nil && health != nil && health.OK {
				bridgeHealth = "healthy"
			} else {
				bridgeHealth = "unreachable"
			}
		}
	}

	alerts := collectOperationalAlerts(bridgeHealth == "unreachable")
	notifyAdminsOnAlerts(bot, alerts)

	alertMessages := make([]string, 0, len(alerts))
	for _, a := range alerts {
		alertMessages = append(alertMessages, a.Message)
	}

	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"role":        principal.Role,
		"maintenance": GetMaintenanceState(),
		"runtime": map[string]any{
			"uptimeSec":  int64(adminClock().UTC().Sub(adminProcessStartedAt).Seconds()),
			"goroutines": runtime.NumGoroutine(),
			"goVersion":  runtime.Version(),
			"memory": map[string]any{
				"heapInuseBytes": mem.HeapInuse,
				"sysBytes":       mem.Sys,
				"numGC":          mem.NumGC,
			},
			"ram": ramInfo,
		},
		"rooms": map[string]any{
			"activeRoomsCount":  len(activeChats),
			"totalQueuedTracks": totalQueued,
			"activeCallsCount":  activeCallsCount,
		},
		"health": map[string]any{
			"bridge":                 bridgeHealth,
			"vcBridgeConfigured":     strings.TrimSpace(config.VCBridgeURL) != "",
			"typeTubeConfigured":     strings.TrimSpace(config.TypeTubeAPIKey) != "",
			"cacheChannelConfigured": config.CacheChannelID != 0,
			"allowWebAppFallback":    config.VCAllowWebAppFallback,
			"cookiesCount":           len(config.GetCookiesPaths()),
		},
		"alerts": alertMessages,
	})
}

func adminMaintenanceHandler(w http.ResponseWriter, r *http.Request, principal *AdminPrincipal) {
	reqID := newAdminRequestID(r)
	var body struct {
		Enabled bool   `json:"enabled"`
		Reason  string `json:"reason"`
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	if err := dec.Decode(&body); err != nil {
		writeAdminJSONError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}

	st := defaultMaintenance.Set(body.Enabled, body.Reason, principal.User.ID)
	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"requestId":   reqID,
		"maintenance": st,
	})
}

func adminLeaveChatHandler(bot *td.Client) http.HandlerFunc {
	return requireAdminWriteAuth(func(w http.ResponseWriter, r *http.Request, _ *AdminPrincipal) {
		reqID := newAdminRequestID(r)

		trimmed := strings.TrimPrefix(r.URL.Path, "/api/admin/control/chats/")
		if !strings.HasSuffix(trimmed, "/leave") {
			http.NotFound(w, r)
			return
		}
		chatIDStr := strings.TrimSuffix(trimmed, "/leave")
		chatIDStr = strings.Trim(chatIDStr, "/")
		chatID, err := strconv.ParseInt(chatIDStr, 10, 64)
		if err != nil || chatID == 0 {
			writeAdminJSONError(w, http.StatusBadRequest, "invalid_chat_id", "chat_id must be a non-zero integer")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()

		adminControlHookMu.RLock()
		leaveFn := adminLeaveHook
		adminControlHookMu.RUnlock()

		var leaveErr error
		if leaveFn != nil {
			leaveErr = leaveFn(ctx, bot, chatID)
		} else if bot == nil {
			leaveErr = errors.New("telegram bot client is not initialized")
		} else {
			errCh := make(chan error, 1)
			go func() {
				errCh <- bot.LeaveChat(chatID)
			}()
			select {
			case <-ctx.Done():
				leaveErr = ctx.Err()
			case leaveErr = <-errCh:
			}
		}

		if leaveErr != nil {
			writeAdminJSONError(w, http.StatusBadGateway, "leave_failed", leaveErr.Error())
			return
		}

		writeAdminJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"requestId": reqID,
			"chatId":    chatID,
		})
	})
}
