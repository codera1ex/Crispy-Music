/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"context"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/codera1ex/crispy-music/internal/admin"
	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/store"
	gopsdisk "github.com/shirou/gopsutil/v3/disk"
)

// ServeAdminHTML serves the dark-matte glassmorphic Admin Mini App page at /admin.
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

func adminOverviewHandler(w http.ResponseWriter, r *http.Request, principal *AdminPrincipal) {
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()

	// 1. Users & Groups from MongoDB
	var usersCount, groupsCount, rawUserDocuments, rawGroupDocuments int64
	var membership store.DirectoryCounts
	dbAvailable := false
	if store.Instance != nil {
		if counts, err := store.Instance.CountDirectory(ctx); err == nil {
			dbAvailable = true
			membership = counts
			usersCount = counts.ValidUsers
			groupsCount = counts.ValidGroups
			rawUserDocuments = counts.RawUsers
			rawGroupDocuments = counts.RawGroups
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
				if doc.State != session.StateActive || doc.VCAttemptPending || doc.IsExpired(time.Now()) {
					continue
				}
				if doc.Engine == session.EngineVCAssistant && doc.VCTransportState == session.VCActive {
					activeVCs++
				} else if doc.Engine == session.EngineWebApp {
					activeWebRooms++
				}
			}
		}
	}
	activeCacheRooms := len(room.ChatCache.GetActiveChats())

	// 3. Metrics snapshot (atomic counters + p50/p95 latencies)
	metrics := admin.DefaultMetrics.Snapshot()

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

	// 5. Assistant pool status (free / locked / banned + RestrictionTTL remaining)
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
		assistantItems = append(assistantItems, map[string]any{
			"id":               acc.ID,
			"name":             acc.Name,
			"username":         acc.Username,
			"userId":           acc.UserID,
			"status":           status,
			"health":           string(acc.Health),
			"activeChatsCount": len(acc.ActiveChats),
			"cooldownSec":      cooldownSec,
			"restrictions":     restList,
		})
	}

	// 6. Disk usage on downloads/data path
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

	// 7. vc-bridge /health check (using VC_BRIDGE_TOKEN if configured)
	bridgeInfo := map[string]any{
		"configured": strings.TrimSpace(config.VCBridgeURL) != "",
		"status":     "not_configured",
	}
	if strings.TrimSpace(config.VCBridgeURL) != "" {
		drv := pool.Driver()
		if bd, ok := drv.(*assistant.BridgeDriver); ok && bd != nil {
			if health, err := bd.FetchHealth(ctx); err == nil && health != nil {
				bridgeInfo = map[string]any{
					"configured": true,
					"status":     "healthy",
					"ok":         health.OK,
					"assistants": health.Assistants,
					"started":    health.Started,
				}
			} else {
				errMsg := "unreachable"
				if err != nil {
					errMsg = err.Error()
				}
				bridgeInfo = map[string]any{
					"configured": true,
					"status":     "unreachable",
					"error":      errMsg,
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
			"rawUserDocuments": rawUserDocuments, "rawGroupDocuments": rawGroupDocuments, "explicitlyEligibleCount": nil,
			"knownActiveUsers": membership.ActiveUsers, "knownInactiveUsers": membership.InactiveUsers, "unknownUsers": membership.UnknownUsers,
			"knownActiveChats": membership.ActiveGroups, "knownInactiveChats": membership.InactiveGroups, "unknownChats": membership.UnknownGroups,
			"activeVCs":        activeVCs,
			"activeWebRooms":   activeWebRooms,
			"activeCacheRooms": activeCacheRooms,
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
		"bridge":  bridgeInfo,
		"cookies": cookieMeta,
	})
}

func adminErrorsHandler(w http.ResponseWriter, r *http.Request, _ *AdminPrincipal) {
	level := strings.ToUpper(strings.TrimSpace(r.URL.Query().Get("level")))
	if level == "" {
		level = "ALL"
	}
	if level != "ALL" && level != "WARN" && level != "ERROR" {
		writeAdminJSONError(w, http.StatusBadRequest, "invalid_level", "level must be ALL, WARN, or ERROR")
		return
	}

	limit := 100
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > admin.DefaultLogBufferCapacity {
		limit = admin.DefaultLogBufferCapacity
	}

	entries := admin.DefaultLogBuffer.Query(level, limit)
	writeAdminJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"level":    level,
		"limit":    limit,
		"capacity": admin.DefaultLogBufferCapacity,
		"count":    len(entries),
		"entries":  entries,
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
				if q == "" || strings.Contains(strconv.FormatInt(doc.ChatID, 10), q) || strings.Contains(strings.ToLower(doc.Track.Title), strings.ToLower(q)) {
					activeList = append(activeList, map[string]any{
						"chatId":      doc.ChatID,
						"engine":      string(doc.Engine),
						"state":       string(doc.State),
						"assistantId": doc.AssistantID,
						"trackTitle":  doc.Track.Title,
						"trackId":     doc.Track.TrackID,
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
		trackTitle := ""
		if activeDoc != nil {
			engine = string(activeDoc.Engine)
			trackTitle = activeDoc.Track.Title
		}
		items = append(items, map[string]any{
			"chatId":      ch.ID,
			"adminPlay":   ch.AdminPlay,
			"adminMode":   ch.AdminMode,
			"chatEnabled": ch.ChatEnabled,
			"active":      isActive,
			"engine":      engine,
			"trackTitle":  trackTitle,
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
