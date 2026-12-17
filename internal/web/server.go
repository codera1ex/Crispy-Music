/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"github.com/codera1ex/crispy-music/internal/admin"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/disk"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/stream"
	"github.com/codera1ex/crispy-music/internal/utils"
	"html/template"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	td "github.com/AshokShau/gotdbot"
	"golang.org/x/net/websocket"
)

//go:embed static/*
var staticFS embed.FS

var publicPages = template.Must(template.ParseFS(staticFS, "static/home.html", "static/privacy.html"))

func servePublicPage(w http.ResponseWriter, r *http.Request, path, name string) {
	if r.URL.Path != path {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if err := publicPages.ExecuteTemplate(w, name, struct{ SupportURL string }{config.SupportGroup}); err != nil {
		log.Error("[WebApp] Failed to render public page", "page", name, "error", err)
	}
}

func ServeHomeHTML(w http.ResponseWriter, r *http.Request) {
	servePublicPage(w, r, "/", "home.html")
}

func ServePrivacyHTML(w http.ResponseWriter, r *http.Request) {
	servePublicPage(w, r, "/privacy", "privacy.html")
}

func ServeWebAppHTML(w http.ResponseWriter, r *http.Request) {
	content, err := staticFS.ReadFile("static/room.html")
	if err != nil {
		http.Error(w, "web app page not found", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Permissions-Policy", "microphone=*")
	_, _ = w.Write(content)
}

func streamHandler(w http.ResponseWriter, r *http.Request) {
	trackID := strings.TrimSpace(r.URL.Query().Get("track_id"))
	chatID, err := strconv.ParseInt(r.URL.Query().Get("chat_id"), 10, 64)
	if err != nil || chatID == 0 || trackID == "" || len(trackID) > 256 {
		http.Error(w, "invalid track or chat ID", http.StatusBadRequest)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !HubInstance.hasStreamSession(chatID, r.URL.Query().Get("session")) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if blocked, _ := IsMiniAppMusicBlocked(chatID); blocked {
		http.Error(w, "voice chat assistant is active", http.StatusConflict)
		return
	}

	ctx := r.Context()
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	timeout := time.After(6 * time.Second)

	var track *utils.PlayerCache
	for {
		track = room.ChatCache.GetTrackIfExists(chatID, trackID)
		if track == nil {
			playing := room.ChatCache.GetPlayingTrack(chatID)
			if playing != nil && playing.TrackID == trackID {
				track = playing
			}
		}

		if track != nil && track.FilePath != "" {
			break
		}

		select {
		case <-ctx.Done():
			return
		case <-timeout:
			if track == nil {
				http.Error(w, "track not found", http.StatusNotFound)
			} else {
				http.Error(w, "track file download timeout", http.StatusGatewayTimeout)
			}
			return
		case <-ticker.C:
		}
	}

	filePath := track.FilePath
	if strings.HasPrefix(filePath, "http://") || strings.HasPrefix(filePath, "https://") {
		http.Redirect(w, r, filePath, http.StatusFound)
		return
	}
	downloadsDir, err := filepath.Abs(config.DownloadsDir)
	if err != nil {
		http.Error(w, "invalid file path", http.StatusForbidden)
		return
	}
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		http.Error(w, "invalid file path", http.StatusForbidden)
		return
	}
	rel, err := filepath.Rel(downloadsDir, absPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		http.Error(w, "invalid file path", http.StatusForbidden)
		return
	}
	root, err := os.OpenRoot(downloadsDir)
	if err != nil {
		http.Error(w, "track file not found on server", http.StatusNotFound)
		return
	}
	defer root.Close()
	release := disk.Hold(filePath)
	defer release()

	file, err := root.Open(rel)
	if err != nil {
		http.Error(w, "track file not found on server", http.StatusNotFound)
		return
	}
	defer file.Close()

	info, err := file.Stat()
	if err != nil {
		http.Error(w, "track info error", http.StatusInternalServerError)
		return
	}
	if !info.Mode().IsRegular() {
		http.Error(w, "invalid track file", http.StatusForbidden)
		return
	}

	w.Header().Set("X-Stream-Version", streamVersion(filePath, info))
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Accept-Ranges", "bytes")
	contentType := mime.TypeByExtension(filepath.Ext(filePath))
	switch strings.ToLower(filepath.Ext(filePath)) {
	case ".m4a", ".mp4":
		contentType = "audio/mp4"
	case ".mp3":
		contentType = "audio/mpeg"
	}
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}

	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	http.ServeContent(w, r, info.Name(), info.ModTime(), file)
}

var (
	httpServerMu sync.Mutex
	httpServer   *http.Server
)

// Shutdown gracefully shuts down the WebApp HTTP server if running.
func Shutdown(ctx context.Context) error {
	httpServerMu.Lock()
	srv := httpServer
	httpServer = nil
	httpServerMu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

func allowedOriginsMap() map[string]struct{} {
	allowed := make(map[string]struct{})
	addOrigin := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return
		}
		origin := strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
		allowed[origin] = struct{}{}
	}
	for _, o := range config.AdminAllowedOrigins {
		addOrigin(o)
	}
	addOrigin(config.AdminWebAppURL)
	addOrigin(config.WebAppURL)
	return allowed
}

func corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin != "" {
			allowed := allowedOriginsMap()
			normalized := strings.TrimRight(strings.ToLower(origin), "/")
			_, isAllowed := allowed[normalized]
			if isAllowed {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Telegram-Init-Data, Authorization")
				w.Header().Set("Access-Control-Max-Age", "3600")
			}
			if r.Method == http.MethodOptions {
				if !isAllowed {
					http.Error(w, "origin not allowed", http.StatusForbidden)
					return
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
		} else if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func RegisterRoutes(bot *td.Client, cancelCleanup func(int64)) {
	mux := http.NewServeMux()
	mux.HandleFunc("/static/bot-avatar.jpg", botAvatar.servePhoto)
	mux.HandleFunc("/thumbnail/telegram/", func(w http.ResponseWriter, r *http.Request) {
		telegramThumbnailHandler(bot, w, r)
	})
	staticSub, err := fs.Sub(staticFS, "static")
	if err == nil {
		files := http.StripPrefix("/static/", http.FileServer(http.FS(staticSub)))
		mux.Handle("/static/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ".js") {
				w.Header().Set("Cache-Control", "no-store")
			}
			files.ServeHTTP(w, r)
		}))
	}

	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.SetReadDeadline(time.Time{})
		_ = rc.SetWriteDeadline(time.Time{})
		websocket.Handler(func(ws *websocket.Conn) {
			handleWebSocket(bot, ws, cancelCleanup)
		}).ServeHTTP(w, r)
	})
	mux.HandleFunc("/", ServeHomeHTML)
	mux.HandleFunc("/privacy", ServePrivacyHTML)
	mux.HandleFunc("/stream", streamHandler)
	mux.HandleFunc("/room", ServeWebAppHTML)
	mux.HandleFunc("/api/search", func(w http.ResponseWriter, r *http.Request) { searchHandler(bot, w, r) })
	mux.HandleFunc("/api/music-discovery", musicDiscoveryHandler)
	mux.HandleFunc("/api/music-collection", musicCollectionHandler)
	mux.HandleFunc("/api/music-artist", musicArtistHandler)
	mux.HandleFunc("/api/lyrics", lyricsHandler)
	mux.HandleFunc("/api/share", func(w http.ResponseWriter, r *http.Request) { prepareShareHandler(bot, w, r) })
	mux.HandleFunc("/api/vc/events", func(w http.ResponseWriter, r *http.Request) { vcEventsHandler(bot, w, r) })
	mux.HandleFunc("/admin", ServeAdminHTML)
	mux.HandleFunc("/admin/", ServeAdminHTML)
	mux.HandleFunc("/api/admin/overview", requireAdminAuth(adminOverviewHandler))
	mux.HandleFunc("/api/admin/errors", requireAdminAuth(adminErrorsHandler))
	mux.HandleFunc("/api/admin/chats", requireAdminAuth(adminChatsHandler))
	mux.HandleFunc("/api/admin/audit", requireAdminAuth(adminAuditHandler))
	mux.HandleFunc("/api/admin/ops/snapshot", requireAdminAuth(adminOpsSnapshotHandler))
	mux.HandleFunc("/api/admin/controls/state", requireAdminAuth(adminControlsStateHandler))
	mux.HandleFunc("/api/admin/controls/maintenance", requireAdminWriteAuth(adminMaintenanceHandler))
	mux.HandleFunc("/api/admin/controls/cache/flush", requireAdminWriteAuth(adminCacheFlushHandler))
	mux.HandleFunc("/api/admin/controls/chats/", adminChatActionRouter(bot))

	srv := &http.Server{
		Addr:              "0.0.0.0:" + config.Port,
		Handler:           corsMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	httpServerMu.Lock()
	httpServer = srv
	httpServerMu.Unlock()

	log.Info("[WebApp] Web App routes registered successfully", "addr", srv.Addr)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error("[WebApp] Recovered panic in HTTP server", "panic", r)
			}
		}()
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("[WebApp] HTTP server stopped with error", "addr", srv.Addr, "error", err)
		}
	}()
}

func searchHandler(bot *td.Client, w http.ResponseWriter, r *http.Request) {
	initDataRaw := r.URL.Query().Get("init_data")
	if initDataRaw == "" {
		initDataRaw = r.Header.Get("X-Telegram-Init-Data")
	}

	initData, valid := verifyTelegramInitData(initDataRaw, config.Token)
	if !valid || initData == nil || initData.User == nil || initData.User.ID <= 0 {
		http.Error(w, "unauthorized: valid Telegram authentication required", http.StatusUnauthorized)
		return
	}

	if allowed, channelTitle, joinURL := checkForceSub(bot, initData.User.ID); !allowed {
		writeForceSubHTTPError(w, channelTitle, joinURL)
		return
	}

	query := strings.TrimSpace(r.URL.Query().Get("q"))
	if query == "" {
		http.Error(w, "query parameter 'q' required", http.StatusBadRequest)
		return
	}
	if len([]rune(query)) > maxSearchLength {
		http.Error(w, "Searches can contain up to 200 characters.", http.StatusBadRequest)
		return
	}

	tSearch := time.Now()
	wrapper := stream.NewDlWrapper(query)
	results, err := wrapper.Search()
	admin.DefaultMetrics.RecordSearchLatency(time.Since(tSearch).Milliseconds())
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":   err.Error(),
			"results": []any{},
		})
		return
	}

	var tracks []*TrackData
	if results != nil && len(results.Results) > 0 {
		for _, t := range results.Results {
			if !allowedTrackDuration(t.Duration) {
				continue
			}
			tracks = append(tracks, &TrackData{
				ID:        t.Id,
				Title:     t.Title,
				Artist:    t.Channel,
				Duration:  t.Duration,
				Thumbnail: t.Thumbnail,
				Platform:  t.Platform,
				URL:       t.Url,
			})
		}
	}

	w.Header().Set("Content-Type", "application/json")
	response := map[string]any{"results": tracks, "maxDuration": config.SongDurationLimit}
	_ = json.NewEncoder(w).Encode(response)
}
