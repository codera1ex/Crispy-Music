/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"

	td "github.com/AshokShau/gotdbot"
)

func TestTypeTubeDisabledByDefault(t *testing.T) {
	prevKey := config.TypeTubeAPIKey
	config.TypeTubeAPIKey = ""
	defer func() { config.TypeTubeAPIKey = prevKey }()

	if typeTubeEnabled() {
		t.Fatal("expected TypeTube to be disabled when TYPETUBE_API_KEY is empty")
	}
	if _, ok := tryTypeTubeSearch("believer", 5); ok {
		t.Fatal("expected tryTypeTubeSearch to return false when disabled")
	}
	if _, ok := tryTypeTubeResolve("dQw4w9WgXcQ"); ok {
		t.Fatal("expected tryTypeTubeResolve to return false when disabled")
	}
	if _, ok := tryTypeTubeDownload("dQw4w9WgXcQ"); ok {
		t.Fatal("expected tryTypeTubeDownload to return false when disabled")
	}
}

func TestTypeTubeHTTPEndpointsAndRegional403Fallback(t *testing.T) {
	var return403 atomic.Bool
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream/tt123.m4a" {
			if return403.Load() {
				http.Error(w, "Stream download forbidden (HTTP 403): track restricted to the cluster's region", http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte("typetube-m4a-audio-bytes"))
			return
		}
		if r.Header.Get("X-API-Key") != "tt-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-TypeTube-Cluster") != "nl" {
			http.Error(w, "missing cluster", http.StatusBadRequest)
			return
		}
		if return403.Load() {
			http.Error(w, "Stream download forbidden (HTTP 403): track restricted to the cluster's region", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/music":
			if r.URL.Query().Get("q") == "" {
				http.Error(w, "missing q", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(TypeTubeTrack{
				ID:       "tt123",
				Title:    "TypeTube Song",
				Channel:  "Playeon",
				Duration: 195,
				URL:      "https://music.youtube.com/watch?v=tt123",
				BestAudio: &typeTubeAudioStream{
					URL:      srvURL + "/stream/tt123.m4a",
					MimeType: `audio/mp4; codecs="mp4a.40.2"`,
				},
			})
		case "/resolve":
			if r.URL.Query().Get("url") == "" {
				http.Error(w, "missing url", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(TypeTubeTrack{
				ID:        "tt123",
				Title:     "TypeTube Song",
				Channel:   "Playeon",
				Duration:  195,
				StreamURL: srvURL + "/stream/tt123.m4a",
				Ext:       "m4a",
			})
		case "/stream/tt123.m4a":
			_, _ = w.Write([]byte("typetube-m4a-audio-bytes"))
		case "/lyrics":
			_ = json.NewEncoder(w).Encode(Lyrics{Text: "Hello from TypeTube", LRC: "[00:01.00] Hello"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	prevKey, prevBase, prevCluster := config.TypeTubeAPIKey, config.TypeTubeBaseURL, config.TypeTubeCluster
	prevAPIURL, prevAPIKey := config.ApiUrl, config.ApiKey
	config.TypeTubeAPIKey = "tt-secret"
	config.TypeTubeBaseURL = srv.URL
	config.TypeTubeCluster = "nl"
	config.ApiUrl = ""
	config.ApiKey = ""
	defer func() {
		config.TypeTubeAPIKey, config.TypeTubeBaseURL, config.TypeTubeCluster = prevKey, prevBase, prevCluster
		config.ApiUrl, config.ApiKey = prevAPIURL, prevAPIKey
	}()

	// 1) Search works.
	tracks, ok := tryTypeTubeSearch("TypeTube Song", 5)
	if !ok || len(tracks) != 1 || tracks[0].Id != "tt123" || tracks[0].Channel != "Playeon" {
		t.Fatalf("unexpected TypeTube search result: ok=%v tracks=%+v", ok, tracks)
	}

	// 2) Resolve works.
	resolved, ok := tryTypeTubeResolve("https://www.youtube.com/watch?v=tt123")
	if !ok || resolved == nil || resolved.Id != "tt123" {
		t.Fatalf("unexpected TypeTube resolve result: ok=%v resolved=%+v", ok, resolved)
	}

	// 3) DownloadAudio writes file cleanly.
	destDir := t.TempDir()
	dlPath, err := currentTypeTube().DownloadAudio(context.Background(), "tt123", destDir)
	if err != nil {
		t.Fatalf("DownloadAudio failed: %v", err)
	}
	if data, readErr := os.ReadFile(dlPath); readErr != nil || string(data) != "typetube-m4a-audio-bytes" {
		t.Fatalf("unexpected downloaded file content: err=%v data=%q", readErr, string(data))
	}

	// 4) Lyrics fallback uses TypeTube when primary API is unconfigured.
	lyrics, err := FetchLyrics(context.Background(), "https://www.youtube.com/watch?v=tt123")
	if err != nil || lyrics == nil || lyrics.Text != "Hello from TypeTube" {
		t.Fatalf("expected TypeTube lyrics fallback, got lyrics=%+v err=%v", lyrics, err)
	}

	// 5) Regional 403 returns ErrTypeTubeRegionalBlocked and safe fallback false.
	return403.Store(true)
	if _, err := currentTypeTube().DownloadAudio(context.Background(), "tt123", destDir); !errors.Is(err, ErrTypeTubeRegionalBlocked) {
		t.Fatalf("expected ErrTypeTubeRegionalBlocked on HTTP 403, got %v", err)
	}
	if _, ok := tryTypeTubeSearch("TypeTube Song", 5); ok {
		t.Fatal("expected tryTypeTubeSearch to return false on HTTP 403 for fallback")
	}
	if _, ok := tryTypeTubeDownload("tt123"); ok {
		t.Fatal("expected tryTypeTubeDownload to return false on HTTP 403 for fallback")
	}
}

func TestTypeTubePreservesCacheFirstAndDedup(t *testing.T) {
	indexPath := filepath.Join(t.TempDir(), "cache_index.json")
	prevDB := store.Instance
	defer func() { store.Instance = prevDB }()
	if _, err := store.InitFileCacheIndex(indexPath); err != nil {
		t.Fatalf("InitFileCacheIndex failed: %v", err)
	}

	prevChan := config.CacheChannelID
	prevKey := config.TypeTubeAPIKey
	config.CacheChannelID = -1005686199439
	config.TypeTubeAPIKey = "tt-secret"
	defer func() {
		config.CacheChannelID = prevChan
		config.TypeTubeAPIKey = prevKey
	}()

	_ = store.Instance.UpsertCachedTrack(context.Background(), &store.CachedTrack{
		TrackKey:  "id:cached-tt-1",
		Title:     "Cached Track",
		Artist:    "Playeon",
		ChannelID: config.CacheChannelID,
		MessageID: 88,
		FileID:    "file-88",
	})

	cachedFile := filepath.Join(t.TempDir(), "cached.m4a")
	if err := os.WriteFile(cachedFile, []byte("cached"), 0o644); err != nil {
		t.Fatal(err)
	}
	restoreTransfer := SetChannelTransferForTest(&fakeChannelTransfer{dlPath: cachedFile})
	defer restoreTransfer()

	var upstreamCalls atomic.Int32
	restoreUpstream := SetUpstreamDownloaderForTest(func(_ *utils.PlayerCache, _ *td.Client) (string, error) {
		upstreamCalls.Add(1)
		return "", errors.New("should not call upstream or typetube on cache hit")
	})
	defer restoreUpstream()

	got, err := DlCachedTrackForVC(&utils.PlayerCache{
		TrackID:  "cached-tt-1",
		Name:     "Cached Track",
		Channel:  "Playeon",
		Platform: utils.YouTube,
		URL:      "https://www.youtube.com/watch?v=cached-tt-1",
	}, &td.Client{}, nil)
	if err != nil || got != cachedFile || upstreamCalls.Load() != 0 {
		t.Fatalf("expected cache-first hit without upstream/typetube, got path=%q err=%v calls=%d", got, err, upstreamCalls.Load())
	}
}

func TestTypeTubeQuotaExhaustedAndFailureCircuitFallback(t *testing.T) {
	ResetTypeTubeCircuitForTest()
	defer ResetTypeTubeCircuitForTest()

	var calls atomic.Int32
	var statusCode atomic.Int32
	statusCode.Store(http.StatusPaymentRequired)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(int(statusCode.Load()))
		_, _ = w.Write([]byte(`{"error":"API quota exceeded"}`))
	}))
	defer srv.Close()

	prevKey, prevBase := config.TypeTubeAPIKey, config.TypeTubeBaseURL
	config.TypeTubeAPIKey = "tt-quota-test"
	config.TypeTubeBaseURL = srv.URL
	defer func() {
		config.TypeTubeAPIKey, config.TypeTubeBaseURL = prevKey, prevBase
	}()

	// 1) Quota exhaustion (HTTP 402) returns ErrTypeTubeQuotaExhausted, triggers fallback, and opens circuit
	if _, err := currentTypeTube().Search(context.Background(), "TypeTube Song", 5); !errors.Is(err, ErrTypeTubeQuotaExhausted) {
		t.Fatalf("expected ErrTypeTubeQuotaExhausted on HTTP 402, got %v", err)
	}
	if _, ok := tryTypeTubeSearch("TypeTube Song", 5); ok {
		t.Fatal("expected tryTypeTubeSearch to return false on quota exhaustion for fallback")
	}
	if !typeTubeCircuitOpen() {
		t.Fatal("expected TypeTube circuit breaker to open on quota exhaustion")
	}
	callsAfterOpen := calls.Load()
	if _, ok := tryTypeTubeSearch("TypeTube Song", 5); ok {
		t.Fatal("expected open circuit to skip TypeTube and fall back")
	}
	if calls.Load() != callsAfterOpen {
		t.Fatalf("expected circuit breaker to avoid hitting exhausted TypeTube server, calls went from %d to %d", callsAfterOpen, calls.Load())
	}

	// 2) 5 consecutive HTTP 500 errors also open the circuit breaker
	ResetTypeTubeCircuitForTest()
	statusCode.Store(http.StatusInternalServerError)
	for i := 0; i < 5; i++ {
		if _, ok := tryTypeTubeSearch("TypeTube Song", 5); ok {
			t.Fatal("expected HTTP 500 to fail and trigger fallback")
		}
	}
	if !typeTubeCircuitOpen() {
		t.Fatal("expected TypeTube circuit breaker to open after 5 consecutive failures")
	}
}
