/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/admin"
	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/store"
	gopsdisk "github.com/shirou/gopsutil/v3/disk"
	gopsmem "github.com/shirou/gopsutil/v3/mem"
)

// ServeAdminHTML serves the Admin Mini App page at /admin.
func ServeAdminHTML(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/admin" && r.URL.Path != "/admin/" {
		http.NotFound(w, r)
		return
	}
	content, err := staticFS.ReadFile("static/admin.html")
	if err != nil {
		http.Error(w, "admin app page not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Referrer-Policy", "no-referrer")
	_, _ = w.Write(content)
}

func adminOverviewHandler(bot *td.Client, w http.ResponseWriter, r *http.Request, principal *AdminPrincipal) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()

	var botID int64
	if bot != nil && bot.Me() != nil {
		botID = bot.Me().Id
	}

	// 1. Deduplicated unique Users & Groups from MongoDB + Cache Index Count
	var usersCount, groupsCount int64
	var cacheIndexCount int
	dbAvailable := false
	if store.Instance != nil {
		cacheIndexCount = store.Instance.CacheIndexCount()
		u, g, err := store.Instance.CountUsersAndGroups(ctx, botID)
		if err != nil {
			slog.Warn("[AdminOverview] Failed counting unique users/groups", "error", err)
		} else {
			dbAvailable = true
			usersCount = u
			groupsCount = g
		}
	}

	// 2. Active VCs from live session manager + room cache
	var activeVCs int
	var activeWebRooms int
	if mgr := session.Default(); mgr != nil {
		if activeDocs, err := mgr.ListActive(ctx); err == nil {
			for _, doc := range activeDocs {
				if doc == nil {
					continue
				}
				if doc.Engine == session.EngineVCAssistant || doc.PendingEngine == session.EngineVCAssistant {
					activeVCs++
				} else if doc.Engine == session.EngineWebApp || doc.PendingEngine == session.EngineWebApp {
					activeWebRooms++
				}
			}
		}
	}
	activeCacheRooms := len(room.ChatCache.GetActiveChats())

	// 3. Metrics snapshot (atomic counters + p50/p95 latencies)
	metrics := admin.DefaultMetrics.Snapshot()
	totalCacheOps := metrics.CacheHitsTotal + metrics.CacheMissesTotal
	hitRate := 0.0
	if totalCacheOps > 0 {
		hitRate = math.Round((float64(metrics.CacheHitsTotal)/float64(totalCacheOps))*1000) / 10
	}

	// 4. Upstream configuration & health
	upstream := map[string]any{
		"onegrab": map[string]any{
			"configured": strings.TrimSpace(config.ApiUrl) != "",
			"timeouts":   metrics.OneGrabTimeoutsTotal,
			"fallbacks":  metrics.OneGrabFallbacksTotal,
		},
		"typetube": map[string]any{
			"configured": strings.TrimSpace(config.TypeTubeAPIKey) != "",
			"timeouts":   metrics.TypeTubeTimeoutsTotal,
			"fallbacks":  metrics.TypeTubeFallbacksTotal,
		},
	}

	// 5. Assistant pool status with real names/identities and active chats
	pool := assistant.DefaultPool()
	accounts := pool.Accounts()
	restrictions := pool.ActiveRestrictions()
	now := time.Now()

	restrictedByAssistant := make(map[string][]map[string]any)
	for _, rest := range restrictions {
		ttlSec := int64(0)
		if !rest.ExpiresAt.IsZero() {
			ttlSec = max(0, int64(rest.ExpiresAt.Sub(now).Seconds()))
		}
		restrictedByAssistant[rest.AssistantID] = append(restrictedByAssistant[rest.AssistantID], map[string]any{
			"chatId":          rest.ChatID,
			"code":            rest.Code,
			"ttlRemainingSec": ttlSec,
		})
	}

	var freeCount, lockedCount, bannedCount int
	assistantItems := make([]map[string]any, 0, len(accounts))
	for _, acc := range accounts {
		if acc == nil {
			continue
		}
		restList := restrictedByAssistant[acc.ID]
		status := "free"
		switch {
		case len(restList) > 0:
			status = "banned"
			bannedCount++
		case acc.Health != assistant.HealthHealthy && !acc.CooldownUntil.IsZero() && now.Before(acc.CooldownUntil):
			status = "banned"
			bannedCount++
		case len(acc.ActiveChats) > 0:
			status = "locked"
			lockedCount++
		default:
			freeCount++
		}
		cooldownSec := int64(0)
		if !acc.CooldownUntil.IsZero() && now.Before(acc.CooldownUntil) {
			cooldownSec = int64(acc.CooldownUntil.Sub(now).Seconds())
		}

		displayName := strings.TrimSpace(acc.Name)
		if displayName == "" || strings.EqualFold(displayName, acc.ID) {
			if acc.Username != "" {
				displayName = "@" + acc.Username
			} else if acc.UserID > 0 {
				displayName = fmt.Sprintf("User %d", acc.UserID)
			} else {
				displayName = acc.ID
			}
		}

		activeChatIDs := make([]int64, 0, len(acc.ActiveChats))
		for cid, active := range acc.ActiveChats {
			if active {
				activeChatIDs = append(activeChatIDs, cid)
			}
		}
		slices.Sort(activeChatIDs)

		assistantItems = append(assistantItems, map[string]any{
			"id":               acc.ID,
			"name":             displayName,
			"username":         acc.Username,
			"userId":           acc.UserID,
			"status":           status,
			"health":           string(acc.Health),
			"activeChatsCount": len(activeChatIDs),
			"activeChats":      activeChatIDs,
			"cooldownSec":      cooldownSec,
			"restrictions":     restList,
		})
	}

	// 6. Disk storage & system RAM
	diskPath := strings.TrimSpace(config.DownloadsDir)
	if diskPath == "" {
		diskPath = "."
	}
	if abs, err := filepath.Abs(diskPath); err == nil {
		diskPath = abs
	}
	diskInfo := map[string]any{
		"status": "unavailable",
		"path":   diskPath,
	}
	if du, err := gopsdisk.UsageWithContext(ctx, diskPath); err == nil && du != nil {
		diskInfo = map[string]any{
			"status":      "ok",
			"path":        diskPath,
			"totalBytes":  du.Total,
			"usedBytes":   du.Used,
			"freeBytes":   du.Free,
			"usedPercent": math.Round(du.UsedPercent*10) / 10,
		}
	}

	ramInfo := map[string]any{
		"status": "unavailable",
	}
	if vm, err := gopsmem.VirtualMemoryWithContext(ctx); err == nil && vm != nil {
		ramInfo = map[string]any{
			"status":      "ok",
			"totalBytes":  vm.Total,
			"usedBytes":   vm.Used,
			"freeBytes":   vm.Available,
			"usedPercent": math.Round(vm.UsedPercent*10) / 10,
		}
	}

	// 7. vc-bridge /health & webhook status (using VC_BRIDGE_TOKEN if configured)
	bridgeConfigured := strings.TrimSpace(config.VCBridgeURL) != ""
	webhookTokenConfigured := strings.TrimSpace(config.VCBridgeToken) != ""
	bridgeInfo := map[string]any{
		"configured":      bridgeConfigured,
		"tokenConfigured": webhookTokenConfigured,
		"webhookEndpoint": "/api/vc/events",
		"status":          "not_configured",
	}
	if bridgeConfigured {
		drv := pool.Driver()
		if bd, ok := drv.(*assistant.BridgeDriver); ok && bd != nil {
			if health, err := bd.FetchHealth(ctx); err == nil && health != nil {
				bridgeInfo = map[string]any{
					"configured":      true,
					"tokenConfigured": webhookTokenConfigured,
					"webhookEndpoint": "/api/vc/events",
					"status":          "healthy",
					"ok":              health.OK,
					"assistants":      health.Assistants,
					"started":         health.Started,
				}
			} else {
				if err != nil {
					slog.Warn("[AdminOverview] VC bridge health check failed", "error", err)
				}
				bridgeInfo = map[string]any{
					"configured":      true,
					"tokenConfigured": webhookTokenConfigured,
					"webhookEndpoint": "/api/vc/events",
					"status":          "unreachable",
					"error":           "health check failed",
				}
			}
		}
	}

	// 8. Cookie metadata only (never expose file contents or raw URLs/tokens)
	cookiePaths := config.GetCookiesPaths()
	cookieMeta := map[string]any{
		"status": "missing",
		"count":  0,
	}
	if len(cookiePaths) > 0 {
		var newestMod time.Time
		validFiles := 0
		for _, p := range cookiePaths {
			if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Size() > 0 {
				validFiles++
				if info.ModTime().After(newestMod) {
					newestMod = info.ModTime()
				}
			}
		}
		if validFiles > 0 {
			ageDays := int(math.Floor(now.Sub(newestMod).Hours() / 24))
			if ageDays < 0 {
				ageDays = 0
			}
			cookieMeta = map[string]any{
				"status":    "valid",
				"count":     validFiles,
				"ageDays":   ageDays,
				"updatedAt": newestMod.UTC().Format(time.RFC3339),
			}
		}
	}

	// 9. Evaluate real operational alerts and notify owner/sudo DMs (deduplicated + cooldown)
	alerts := collectOperationalAlerts(bridgeInfo["status"] == "unreachable")
	notifyAdminsOnAlerts(bot, alerts)

	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"generatedAt": now.UTC().Format(time.RFC3339),
		"principal": map[string]any{
			"role":      principal.Role,
			"id":        principal.User.ID,
			"firstName": principal.User.FirstName,
			"username":  principal.User.Username,
		},
		"entities": map[string]any{
			"dbAvailable":      dbAvailable,
			"usersCount":       usersCount,
			"groupsCount":      groupsCount,
			"activeVCs":        activeVCs,
			"activeWebRooms":   activeWebRooms,
			"activeCacheRooms": activeCacheRooms,
		},
		"cache": map[string]any{
			"indexedCount": cacheIndexCount,
			"hits":         metrics.CacheHitsTotal,
			"misses":       metrics.CacheMissesTotal,
			"hitRate":      hitRate,
		},
		"metrics":  metrics,
		"upstream": upstream,
		"assistants": map[string]any{
			"total":  len(accounts),
			"free":   freeCount,
			"locked": lockedCount,
			"banned": bannedCount,
			"items":  assistantItems,
		},
		"disk":    diskInfo,
		"ram":     ramInfo,
		"bridge":  bridgeInfo,
		"cookies": cookieMeta,
	})
}

func adminChatsHandler(w http.ResponseWriter, r *http.Request, _ *AdminPrincipal) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()

	page := int64(1)
	if raw := strings.TrimSpace(r.URL.Query().Get("page")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			page = parsed
		}
	}
	limit := int64(20)
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > 100 {
		limit = 100
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))

	activeByChat := make(map[int64]*session.SessionDoc)
	var activeList []map[string]any
	if mgr := session.Default(); mgr != nil {
		if docs, err := mgr.ListActive(ctx); err == nil {
			for _, doc := range docs {
				if doc == nil {
					continue
				}
				activeByChat[doc.ChatID] = doc
				if q == "" || strings.Contains(strconv.FormatInt(doc.ChatID, 10), q) {
					activeList = append(activeList, map[string]any{
						"chatId":      doc.ChatID,
						"engine":      string(doc.Engine),
						"state":       string(doc.State),
						"assistantId": doc.AssistantID,
						"updatedAt":   doc.UpdatedAt.UTC().Format(time.RFC3339),
					})
				}
			}
		}
	}

	var dbChats []store.Chats
	var total int64
	if store.Instance != nil {
		var err error
		dbChats, total, err = store.Instance.ListChatsPaginated(ctx, page, limit, q)
		if err != nil {
			writeAdminJSONError(w, http.StatusInternalServerError, "db_error", "failed to query chats")
			return
		}
	}

	items := make([]map[string]any, 0, len(dbChats))
	for _, ch := range dbChats {
		activeDoc := activeByChat[ch.ID]
		isActive := activeDoc != nil
		engine := ""
		if activeDoc != nil {
			engine = string(activeDoc.Engine)
		}
		items = append(items, map[string]any{
			"chatId":      ch.ID,
			"adminPlay":   ch.AdminPlay,
			"adminMode":   ch.AdminMode,
			"chatEnabled": ch.ChatEnabled,
			"active":      isActive,
			"engine":      engine,
		})
	}

	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":        true,
		"page":      page,
		"limit":     limit,
		"total":     total,
		"activeVCs": activeList,
		"chats":     items,
	})
}
