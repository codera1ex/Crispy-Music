/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"context"
	"net/http"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/store"
)

var adminSkipHook func(ctx context.Context, bot *td.Client, chatID int64) error

func adminOpsSnapshotHandler(w http.ResponseWriter, r *http.Request, principal *AdminPrincipal) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	activeSessionByChat := make(map[int64]*session.SessionDoc)
	activeSessionsCount := 0
	if mgr := session.Default(); mgr != nil {
		if docs, err := mgr.ListActive(ctx); err == nil {
			activeSessionsCount = len(docs)
			for _, doc := range docs {
				if doc != nil {
					activeSessionByChat[doc.ChatID] = doc
				}
			}
		}
	}

	activeChats := room.ChatCache.GetActiveChats()
	sort.Slice(activeChats, func(i, j int) bool { return activeChats[i] < activeChats[j] })

	totalQueued := 0
	roomItems := make([]map[string]any, 0, min(len(activeChats), 50))
	for _, cid := range activeChats {
		queue := room.ChatCache.GetQueue(cid)
		totalQueued += len(queue)
		if len(roomItems) >= 50 {
			continue
		}
		playing := room.ChatCache.GetPlayingTrack(cid)
		playingTitle := ""
		playingTrackID := ""
		artist := ""
		if playing != nil {
			playingTitle = playing.Name
			playingTrackID = playing.TrackID
			artist = playing.Channel
		}
		engine := ""
		if doc := activeSessionByChat[cid]; doc != nil {
			engine = string(doc.Engine)
		}
		roomItems = append(roomItems, map[string]any{
			"chatId":         cid,
			"playingTitle":   playingTitle,
			"playingTrackId": playingTrackID,
			"artist":         artist,
			"queueLength":    len(queue),
			"autoplay":       room.ChatCache.GetAutoplay(cid),
			"engine":         engine,
		})
	}

	maint := GetMaintenanceState()
	cookieCount := len(config.GetCookiesPaths())
	vcBridgeConfigured := strings.TrimSpace(config.VCBridgeURL) != ""
	typeTubeConfigured := strings.TrimSpace(config.TypeTubeAPIKey) != ""
	cacheChannelConfigured := config.CacheChannelID != 0

	var alerts []string
	if maint.Enabled {
		if maint.Reason != "" {
			alerts = append(alerts, "Maintenance mode active: "+maint.Reason)
		} else {
			alerts = append(alerts, "Maintenance mode is active")
		}
	}
	if store.Instance == nil {
		alerts = append(alerts, "Database store is not initialized")
	}
	if !vcBridgeConfigured {
		alerts = append(alerts, "VC bridge URL is not configured")
	}
	if cookieCount == 0 {
		alerts = append(alerts, "No YouTube cookie files loaded")
	}

	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"role":        principal.Role,
		"generatedAt": adminClock().UTC().Format(time.RFC3339),
		"runtime": map[string]any{
			"uptimeSec":  int64(adminClock().UTC().Sub(adminProcessStartedAt).Seconds()),
			"goroutines": runtime.NumGoroutine(),
			"goVersion":  runtime.Version(),
			"memory": map[string]any{
				"allocBytes":      mem.Alloc,
				"totalAllocBytes": mem.TotalAlloc,
				"sysBytes":        mem.Sys,
				"heapInuseBytes":  mem.HeapInuse,
				"numGC":           mem.NumGC,
			},
		},
		"rooms": map[string]any{
			"activeRoomCount":     len(activeChats),
			"totalQueuedTracks":   totalQueued,
			"activeSessionsCount": activeSessionsCount,
			"items":               roomItems,
		},
		"alerts": map[string]any{
			"items":                  alerts,
			"maintenanceEnabled":     maint.Enabled,
			"maintenanceReason":      maint.Reason,
			"vcBridgeConfigured":     vcBridgeConfigured,
			"typeTubeConfigured":     typeTubeConfigured,
			"cacheChannelConfigured": cacheChannelConfigured,
			"cookiesCount":           cookieCount,
		},
	})
}

func adminChatActionRouter(bot *td.Client) http.HandlerFunc {
	leaveHandler := adminLeaveChatHandler(bot)
	skipHandler := adminSkipChatHandler(bot)
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/leave"):
			leaveHandler.ServeHTTP(w, r)
		case strings.HasSuffix(r.URL.Path, "/skip"):
			skipHandler.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}
}

func adminSkipChatHandler(bot *td.Client) http.HandlerFunc {
	return requireAdminWriteAuth(func(w http.ResponseWriter, r *http.Request, principal *AdminPrincipal) {
		reqID := newAdminRequestID(r)

		trimmed := strings.TrimPrefix(r.URL.Path, "/api/admin/controls/chats/")
		if !strings.HasSuffix(trimmed, "/skip") {
			http.NotFound(w, r)
			return
		}
		chatIDStr := strings.Trim(strings.TrimSuffix(trimmed, "/skip"), "/")
		chatID, err := strconv.ParseInt(chatIDStr, 10, 64)
		if err != nil || chatID == 0 {
			recordAdminAudit(r.Context(), store.AdminAuditLog{
				ActorID:       principal.User.ID,
				ActorUsername: principal.User.Username,
				Action:        "chat_skip",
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
		skipFn := adminSkipHook
		adminAuditHookMu.RUnlock()

		var skipErr error
		if skipFn != nil {
			skipErr = skipFn(ctx, bot, chatID)
		} else {
			if !room.ChatCache.IsActive(chatID) {
				recordAdminAudit(r.Context(), store.AdminAuditLog{
					ActorID:       principal.User.ID,
					ActorUsername: principal.User.Username,
					Action:        "chat_skip",
					Target:        strconv.FormatInt(chatID, 10),
					Params:        map[string]any{"chatId": chatID},
					Status:        store.AuditStatusFailed,
					Error:         "room is idle",
					RequestID:     reqID,
				})
				writeAdminJSONError(w, http.StatusConflict, "room_idle", "no active playback in chat")
				return
			}

			errCh := make(chan error, 1)
			go func() {
				errCh <- PlayNext(bot, chatID)
			}()
			select {
			case <-ctx.Done():
				skipErr = ctx.Err()
			case skipErr = <-errCh:
			}
		}

		if skipErr != nil {
			recordAdminAudit(r.Context(), store.AdminAuditLog{
				ActorID:       principal.User.ID,
				ActorUsername: principal.User.Username,
				Action:        "chat_skip",
				Target:        strconv.FormatInt(chatID, 10),
				Params:        map[string]any{"chatId": chatID},
				Status:        store.AuditStatusFailed,
				Error:         skipErr.Error(),
				RequestID:     reqID,
			})
			writeAdminJSONError(w, http.StatusBadGateway, "skip_failed", skipErr.Error())
			return
		}

		recordAdminAudit(r.Context(), store.AdminAuditLog{
			ActorID:       principal.User.ID,
			ActorUsername: principal.User.Username,
			Action:        "chat_skip",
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
