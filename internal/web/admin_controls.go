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
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/stream"
)

const adminCacheFlushCooldown = 15 * time.Second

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

type adminAuditBackend interface {
	RecordAudit(ctx context.Context, entry store.AdminAuditLog) error
	ListAuditLogs(ctx context.Context, filter store.AuditLogFilter) ([]store.AdminAuditLog, string, error)
}

var (
	adminAuditHookMu sync.RWMutex
	adminAuditHook   adminAuditBackend
	adminFlushHook   func() int
	adminLeaveHook   func(ctx context.Context, bot *td.Client, chatID int64) error
	adminClock       = time.Now
)

var (
	cacheFlushMu   sync.Mutex
	lastCacheFlush time.Time
)

func getAdminAuditBackend() adminAuditBackend {
	adminAuditHookMu.RLock()
	hook := adminAuditHook
	adminAuditHookMu.RUnlock()
	if hook != nil {
		return hook
	}
	if store.Instance == nil {
		return nil
	}
	return store.Instance
}

func recordAdminAudit(ctx context.Context, entry store.AdminAuditLog) {
	backend := getAdminAuditBackend()
	if backend == nil {
		return
	}
	_ = backend.RecordAudit(ctx, entry)
}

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

func adminAuditHandler(w http.ResponseWriter, r *http.Request, _ *AdminPrincipal) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()

	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed <= 0 {
			writeAdminJSONError(w, http.StatusBadRequest, "invalid_limit", "limit must be a positive integer")
			return
		}
		limit = parsed
	}
	limit = store.ClampAuditLimit(limit)

	action := strings.TrimSpace(r.URL.Query().Get("action"))
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	if status != "" && status != store.AuditStatusOK && status != store.AuditStatusFailed && status != store.AuditStatusDenied {
		writeAdminJSONError(w, http.StatusBadRequest, "invalid_status", "status must be ok, failed, or denied")
		return
	}

	var actorID int64
	if rawActor := strings.TrimSpace(r.URL.Query().Get("actor_id")); rawActor != "" {
		parsedActor, err := strconv.ParseInt(rawActor, 10, 64)
		if err != nil || parsedActor <= 0 {
			writeAdminJSONError(w, http.StatusBadRequest, "invalid_actor_id", "actor_id must be a positive integer")
			return
		}
		actorID = parsedActor
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len(q) > 120 {
		q = q[:120]
	}

	var before *time.Time
	if rawBefore := strings.TrimSpace(r.URL.Query().Get("before")); rawBefore != "" {
		t, err := time.Parse(time.RFC3339Nano, rawBefore)
		if err != nil {
			t, err = time.Parse(time.RFC3339, rawBefore)
		}
		if err != nil {
			writeAdminJSONError(w, http.StatusBadRequest, "invalid_before", "before must be an RFC3339 timestamp")
			return
		}
		before = &t
	}

	backend := getAdminAuditBackend()
	if backend == nil {
		writeAdminJSON(w, http.StatusOK, map[string]any{
			"ok":         true,
			"limit":      limit,
			"count":      0,
			"nextBefore": "",
			"entries":    []store.AdminAuditLog{},
		})
		return
	}

	entries, nextBefore, err := backend.ListAuditLogs(ctx, store.AuditLogFilter{
		Limit:   limit,
		Action:  action,
		Status:  status,
		ActorID: actorID,
		Query:   q,
		Before:  before,
	})
	if err != nil {
		writeAdminJSONError(w, http.StatusInternalServerError, "audit_query_failed", "failed to query audit logs")
		return
	}

	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"limit":      limit,
		"count":      len(entries),
		"nextBefore": nextBefore,
		"entries":    entries,
	})
}

func adminControlsStateHandler(w http.ResponseWriter, r *http.Request, principal *AdminPrincipal) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	activeCallsCount := 0
	if mgr := session.Default(); mgr != nil {
		if docs, err := mgr.ListActive(ctx); err == nil {
			activeCallsCount = len(docs)
		}
	}

	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"role":             principal.Role,
		"maintenance":      GetMaintenanceState(),
		"uptimeSec":        int64(adminClock().UTC().Sub(adminProcessStartedAt).Seconds()),
		"activeCallsCount": activeCallsCount,
		"runtimeFlags": map[string]any{
			"vcBridgeConfigured":     strings.TrimSpace(config.VCBridgeURL) != "",
			"typeTubeConfigured":     strings.TrimSpace(config.TypeTubeAPIKey) != "",
			"cacheChannelConfigured": config.CacheChannelID != 0,
			"allowWebAppFallback":    config.VCAllowWebAppFallback,
			"port":                   config.Port,
		},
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
		recordAdminAudit(r.Context(), store.AdminAuditLog{
			ActorID:       principal.User.ID,
			ActorUsername: principal.User.Username,
			Action:        "maintenance.toggle",
			Target:        "global",
			Status:        store.AuditStatusFailed,
			Error:         "invalid JSON payload",
			RequestID:     reqID,
		})
		writeAdminJSONError(w, http.StatusBadRequest, "invalid_json", "invalid request body")
		return
	}

	st := defaultMaintenance.Set(body.Enabled, body.Reason, principal.User.ID)
	recordAdminAudit(r.Context(), store.AdminAuditLog{
		ActorID:       principal.User.ID,
		ActorUsername: principal.User.Username,
		Action:        "maintenance.toggle",
		Target:        "global",
		Params: map[string]any{
			"enabled": st.Enabled,
			"reason":  st.Reason,
		},
		Status:    store.AuditStatusOK,
		RequestID: reqID,
	})

	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"requestId":   reqID,
		"maintenance": st,
	})
}

func adminCacheFlushHandler(w http.ResponseWriter, r *http.Request, principal *AdminPrincipal) {
	reqID := newAdminRequestID(r)
	now := adminClock().UTC()

	cacheFlushMu.Lock()
	if !lastCacheFlush.IsZero() && now.Sub(lastCacheFlush) < adminCacheFlushCooldown {
		retryAfter := int((adminCacheFlushCooldown - now.Sub(lastCacheFlush)).Seconds()) + 1
		cacheFlushMu.Unlock()
		recordAdminAudit(r.Context(), store.AdminAuditLog{
			ActorID:       principal.User.ID,
			ActorUsername: principal.User.Username,
			Action:        "cache.flush",
			Target:        "lookup_cache",
			Status:        store.AuditStatusDenied,
			Error:         fmt.Sprintf("cooldown active (%ds remaining)", retryAfter),
			RequestID:     reqID,
		})
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeAdminJSONError(w, http.StatusTooManyRequests, "cooldown_active", fmt.Sprintf("cache flush limited to 1 per 15s (retry in %ds)", retryAfter))
		return
	}
	lastCacheFlush = now
	cacheFlushMu.Unlock()

	adminAuditHookMu.RLock()
	flushFn := adminFlushHook
	adminAuditHookMu.RUnlock()
	cleared := 0
	if flushFn != nil {
		cleared = flushFn()
	} else {
		cleared = stream.FlushLookupCache()
	}

	recordAdminAudit(r.Context(), store.AdminAuditLog{
		ActorID:       principal.User.ID,
		ActorUsername: principal.User.Username,
		Action:        "cache.flush",
		Target:        "lookup_cache",
		Params: map[string]any{
			"cleared": cleared,
		},
		Status:    store.AuditStatusOK,
		RequestID: reqID,
	})

	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"requestId": reqID,
		"cleared":   cleared,
	})
}

func adminLeaveChatHandler(bot *td.Client) http.HandlerFunc {
	return requireAdminWriteAuth(func(w http.ResponseWriter, r *http.Request, principal *AdminPrincipal) {
		reqID := newAdminRequestID(r)

		trimmed := strings.TrimPrefix(r.URL.Path, "/api/admin/controls/chats/")
		if !strings.HasSuffix(trimmed, "/leave") {
			http.NotFound(w, r)
			return
		}
		chatIDStr := strings.TrimSuffix(trimmed, "/leave")
		chatIDStr = strings.Trim(chatIDStr, "/")
		chatID, err := strconv.ParseInt(chatIDStr, 10, 64)
		if err != nil || chatID == 0 {
			recordAdminAudit(r.Context(), store.AdminAuditLog{
				ActorID:       principal.User.ID,
				ActorUsername: principal.User.Username,
				Action:        "chat.leave",
				Target:        chatIDStr,
				Status:        store.AuditStatusFailed,
				Error:         "invalid chat_id",
				RequestID:     reqID,
			})
			writeAdminJSONError(w, http.StatusBadRequest, "invalid_chat_id", "chat_id must be a non-zero integer")
			return
		}

		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()

		adminAuditHookMu.RLock()
		leaveFn := adminLeaveHook
		adminAuditHookMu.RUnlock()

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
			recordAdminAudit(r.Context(), store.AdminAuditLog{
				ActorID:       principal.User.ID,
				ActorUsername: principal.User.Username,
				Action:        "chat.leave",
				Target:        strconv.FormatInt(chatID, 10),
				Params:        map[string]any{"chatId": chatID},
				Status:        store.AuditStatusFailed,
				Error:         leaveErr.Error(),
				RequestID:     reqID,
			})
			writeAdminJSONError(w, http.StatusBadGateway, "leave_failed", leaveErr.Error())
			return
		}

		recordAdminAudit(r.Context(), store.AdminAuditLog{
			ActorID:       principal.User.ID,
			ActorUsername: principal.User.Username,
			Action:        "chat.leave",
			Target:        strconv.FormatInt(chatID, 10),
			Params:        map[string]any{"chatId": chatID},
			Status:        store.AuditStatusOK,
			RequestID:     reqID,
		})

		writeAdminJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"requestId": reqID,
			"chatId":    chatID,
		})
	})
}
