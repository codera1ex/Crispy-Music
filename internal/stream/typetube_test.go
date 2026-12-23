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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

func TestNormalizeResolveTarget(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"_KvMXcl5Ano", "https://www.youtube.com/watch?v=_KvMXcl5Ano"},
		{"  yt:_KvMXcl5Ano  ", "https://www.youtube.com/watch?v=_KvMXcl5Ano"},
		{"YT:dQw4w9WgXcQ", "https://www.youtube.com/watch?v=dQw4w9WgXcQ"},
		{"https://www.youtube.com/watch?v=_KvMXcl5Ano", "https://www.youtube.com/watch?v=_KvMXcl5Ano"},
		{"https://youtu.be/_KvMXcl5Ano", "https://youtu.be/_KvMXcl5Ano"},
		{"youtu.be/_KvMXcl5Ano", "https://www.youtube.com/watch?v=_KvMXcl5Ano"},
		{"not-an-id", "not-an-id"},
		{"   ", ""},
	}
	for _, tc := range cases {
		if got := normalizeResolveTarget(tc.in); got != tc.want {
			t.Fatalf("normalizeResolveTarget(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTypeTubeDownloadAudioNormalizesBareID(t *testing.T) {
	var seenURL atomic.Value
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/resolve":
			seenURL.Store(r.URL.Query().Get("url"))
			_ = json.NewEncoder(w).Encode(TypeTubeTrack{
				ID:        "_KvMXcl5Ano",
				StreamURL: srvURL + "/stream/audio.webm",
				Ext:       "webm",
			})
		case "/stream/audio.webm":
			_, _ = w.Write([]byte("webm-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	prevKey, prevBase := config.TypeTubeAPIKey, config.TypeTubeBaseURL
	config.TypeTubeAPIKey = "tt-secret"
	config.TypeTubeBaseURL = srv.URL
	defer func() {
		config.TypeTubeAPIKey, config.TypeTubeBaseURL = prevKey, prevBase
	}()

	dlPath, err := newHTTPTypeTubeClient().DownloadAudio(context.Background(), "_KvMXcl5Ano", t.TempDir())
	if err != nil {
		t.Fatalf("DownloadAudio failed: %v", err)
	}
	if got, _ := seenURL.Load().(string); got != "https://www.youtube.com/watch?v=_KvMXcl5Ano" {
		t.Fatalf("expected /resolve?url=https://www.youtube.com/watch?v=_KvMXcl5Ano, got %q", got)
	}
	if filepath.Ext(dlPath) != ".webm" {
		t.Fatalf("expected .webm extension, got %q", dlPath)
	}
}

func TestTypeTubeDoJSONSurfacesErrorDetails(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":{"code":"UNSUPPORTED_PLATFORM","message":"url must be a valid watch URL"}}`))
	}))
	defer srv.Close()

	prevKey, prevBase := config.TypeTubeAPIKey, config.TypeTubeBaseURL
	config.TypeTubeAPIKey = "tt-secret"
	config.TypeTubeBaseURL = srv.URL
	defer func() {
		config.TypeTubeAPIKey, config.TypeTubeBaseURL = prevKey, prevBase
	}()

	var out TypeTubeTrack
	err := newHTTPTypeTubeClient().doJSON(context.Background(), "/resolve", nil, &out)
	if err == nil {
		t.Fatal("expected error on HTTP 400")
	}
	if !strings.Contains(err.Error(), "UNSUPPORTED_PLATFORM") || !strings.Contains(err.Error(), "url must be a valid watch URL") {
		t.Fatalf("expected error code and message in error, got: %v", err)
	}
}

func TestAPIRateLimit429Cooldown(t *testing.T) {
	resetAPIRateLimitForTest()
	defer resetAPIRateLimitForTest()

	now := time.Unix(1700000000, 0)
	prevNow := api429Now
	api429Now = func() time.Time { return now }
	defer func() { api429Now = prevNow }()

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_ = json.NewEncoder(w).Encode(utils.TrackInfo{Id: "_KvMXcl5Ano"})
	}))
	defer srv.Close()

	prevURL, prevKey := config.ApiUrl, config.ApiKey
	config.ApiUrl = srv.URL
	config.ApiKey = "api-secret"
	defer func() {
		config.ApiUrl, config.ApiKey = prevURL, prevKey
	}()

	a := newApiData("https://www.youtube.com/watch?v=_KvMXcl5Ano")
	if _, err := a.getTrack(); !errors.Is(err, ErrAPIRateLimited) {
		t.Fatalf("expected ErrAPIRateLimited on 429, got %v", err)
	}

	// Second call during cooldown must NOT hit HTTP server.
	if _, err := a.getTrack(); !errors.Is(err, ErrAPIRateLimited) {
		t.Fatalf("expected ErrAPIRateLimited during cooldown, got %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected HTTP server called once during cooldown, got %d", calls.Load())
	}

	// Advance clock past 60s Retry-After -> retries and succeeds.
	now = now.Add(61 * time.Second)
	tr, err := a.getTrack()
	if err != nil || tr == nil || tr.Id != "_KvMXcl5Ano" || calls.Load() != 2 {
		t.Fatalf("expected recovery after cooldown, got tr=%+v err=%v calls=%d", tr, err, calls.Load())
	}
}

func TestTypeTubeStream403Cooldown(t *testing.T) {
	resetTypeTubeCooldownForTest()
	defer resetTypeTubeCooldownForTest()

	now := time.Unix(1700000000, 0)
	prevNow := typeTubeNow
	typeTubeNow = func() time.Time { return now }
	defer func() { typeTubeNow = prevNow }()

	var streamCalls atomic.Int32
	var return403 atomic.Bool
	return403.Store(true)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/resolve":
			_ = json.NewEncoder(w).Encode(TypeTubeTrack{
				ID:        "_KvMXcl5Ano",
				StreamURL: srvURL + "/stream/audio.webm",
				Ext:       "webm",
			})
		case "/stream/audio.webm":
			streamCalls.Add(1)
			if return403.Load() {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			_, _ = w.Write([]byte("recovered-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	prevKey, prevBase, prevDir := config.TypeTubeAPIKey, config.TypeTubeBaseURL, config.DownloadsDir
	config.TypeTubeAPIKey = "tt-secret"
	config.TypeTubeBaseURL = srv.URL
	config.DownloadsDir = t.TempDir()
	defer func() {
		config.TypeTubeAPIKey, config.TypeTubeBaseURL, config.DownloadsDir = prevKey, prevBase, prevDir
	}()

	// 2 consecutive 403s trigger 5-minute cooldown.
	if _, ok := tryTypeTubeDownload("_KvMXcl5Ano"); ok {
		t.Fatal("expected 1st 403 to fail")
	}
	if _, ok := tryTypeTubeDownload("_KvMXcl5Ano"); ok {
		t.Fatal("expected 2nd 403 to fail and trigger cooldown")
	}
	if streamCalls.Load() != 2 {
		t.Fatalf("expected 2 stream attempts, got %d", streamCalls.Load())
	}

	// 3rd call during cooldown skips HTTP completely.
	if _, ok := tryTypeTubeDownload("_KvMXcl5Ano"); ok {
		t.Fatal("expected 3rd call skipped during cooldown")
	}
	if streamCalls.Load() != 2 {
		t.Fatalf("expected 0 extra stream calls during cooldown, got %d", streamCalls.Load())
	}

	// Advance clock past 5 minutes -> recovers and downloads.
	return403.Store(false)
	now = now.Add(typeTube403Cooldown + time.Second)
	path, ok := tryTypeTubeDownload("_KvMXcl5Ano")
	if !ok || path == "" || streamCalls.Load() != 3 {
		t.Fatalf("expected recovery after cooldown, ok=%v path=%q calls=%d", ok, path, streamCalls.Load())
	}
}

func TestBuildYtdlpParamsOptimized(t *testing.T) {
	yt := &youTubeData{}
	params, _ := yt.buildYtdlpParams("_KvMXcl5Ano", false)
	if !slices.Contains(params, "--no-playlist") {
		t.Fatalf("expected --no-playlist in yt-dlp params: %v", params)
	}
	if slices.Contains(params, "--throttled-rate") {
		t.Fatalf("expected --throttled-rate removed from yt-dlp params: %v", params)
	}
	if !slices.Contains(params, "bestaudio[ext=webm]/bestaudio[ext=m4a]/bestaudio") {
		t.Fatalf("expected webm-first audio format selector in yt-dlp params: %v", params)
	}
}

func TestTypeTubeRelevanceGuardAndSearchCandidateRanking(t *testing.T) {
	// TypeTube returning an unrelated or remix track must be rejected with exact reason.
	if reason, ok := validateTypeTubeSearchResult("tum hi ho", utils.GetUrlTrack{Id: "1", Title: "Tum Hi Ho (Remix)", Channel: "DJ"}); ok || reason != "incompatible_version_modifier" {
		t.Fatalf("expected incompatible_version_modifier rejection, got ok=%v reason=%q", ok, reason)
	}
	if reason, ok := validateTypeTubeSearchResult("tum hi ho", utils.GetUrlTrack{Id: "2", Title: "Omkar Singh Mashup", Channel: "Someone"}); ok || reason == "" {
		t.Fatalf("expected unrelated TypeTube track rejected, got ok=%v reason=%q", ok, reason)
	}

	// Hard-reject incompatible version modifiers & rank exact/title-first candidate #1.
	cands := []utils.GetUrlTrack{
		{Id: "remix", Title: "Tum Hi Ho (Remix)", Channel: "Arijit Singh"},
		{Id: "slowed", Title: "Tum Hi Ho Slowed + Reverb", Channel: "LoFi"},
		{Id: "artistOnly", Title: "Kesariya", Channel: "Arijit Singh"},
		{Id: "exact", Title: "Tum Hi Ho", Channel: "Arijit Singh"},
	}
	ranked := filterAndRankSearchCandidates("tum hi ho", cands)
	if len(ranked) != 2 {
		t.Fatalf("expected remix & slowed hard-rejected leaving 2 candidates, got %d (%+v)", len(ranked), ranked)
	}
	if ranked[0].Id != "exact" {
		t.Fatalf("expected exact title match ranked #1, got %+v", ranked[0])
	}
}

func TestTypeTubeTimeoutCooldown_EpochFencing(t *testing.T) {
	origNow := typeTubeNow
	defer func() {
		typeTubeNow = origNow
		resetTypeTubeTimeoutCooldownForTest()
	}()

	base := time.Date(2026, 12, 23, 20, 0, 0, 0, time.UTC)
	now := base
	typeTubeNow = func() time.Time { return now }
	resetTypeTubeTimeoutCooldownForTest()

	// Parent cancellation must not trip or increment streak.
	gen0, ok := admitTypeTubeTimeout()
	if !ok {
		t.Fatal("expected initial admission")
	}
	parentCanceled, cancel := context.WithCancel(context.Background())
	cancel()
	var rec0 bool
	recordTypeTubeTimeoutResult(parentCanceled, gen0, &rec0, context.Canceled)
	if _, ok := admitTypeTubeTimeout(); !ok {
		t.Fatal("parent cancel should not activate cooldown")
	}

	// Two timeouts leave breaker closed; third trips and rotates generation.
	for i := 0; i < typeTubeTimeoutThreshold-1; i++ {
		g, ok := admitTypeTubeTimeout()
		if !ok {
			t.Fatalf("expected admission before threshold at i=%d", i)
		}
		var rec bool
		recordTypeTubeTimeoutResult(context.Background(), g, &rec, context.DeadlineExceeded)
	}
	genBeforeTrip, ok := admitTypeTubeTimeout()
	if !ok {
		t.Fatal("expected third admission before trip")
	}
	var recTrip bool
	recordTypeTubeTimeoutResult(context.Background(), genBeforeTrip, &recTrip, context.DeadlineExceeded)
	if _, ok := admitTypeTubeTimeout(); ok {
		t.Fatal("expected cooldown active after 3rd timeout")
	}

	// Stale epoch success must not clear cooldown; stale timeout must not extend it.
	var staleRec bool
	recordTypeTubeTimeoutResult(context.Background(), genBeforeTrip, &staleRec, nil)
	if _, ok := admitTypeTubeTimeout(); ok {
		t.Fatal("stale success must not clear active cooldown")
	}
	var staleTimeoutRec bool
	recordTypeTubeTimeoutResult(context.Background(), genBeforeTrip, &staleTimeoutRec, context.DeadlineExceeded)

	// Expiry rotates epoch and permits fresh admission.
	now = base.Add(typeTubeTimeoutCooldown + time.Second)
	genAfterExpiry, ok := admitTypeTubeTimeout()
	if !ok {
		t.Fatal("expected admission after cooldown expiry")
	}
	if genAfterExpiry == genBeforeTrip {
		t.Fatal("expected generation rotation on expiry")
	}

	// Explicit reset invalidates outstanding generation tokens.
	for i := 0; i < 2; i++ {
		g, ok := admitTypeTubeTimeout()
		if !ok {
			t.Fatalf("expected admission at i=%d", i)
		}
		var rec bool
		recordTypeTubeTimeoutResult(context.Background(), g, &rec, context.DeadlineExceeded)
	}
	resetTypeTubeTimeoutCooldownForTest()
	var postResetRec bool
	recordTypeTubeTimeoutResult(context.Background(), genAfterExpiry, &postResetRec, nil)
	for i := 0; i < typeTubeTimeoutThreshold-1; i++ {
		g, ok := admitTypeTubeTimeout()
		if !ok {
			t.Fatalf("expected admission after reset at i=%d", i)
		}
		var rec bool
		recordTypeTubeTimeoutResult(context.Background(), g, &rec, context.DeadlineExceeded)
	}
	if _, ok := admitTypeTubeTimeout(); !ok {
		t.Fatal("expected breaker closed after reset + 2 timeouts")
	}
}

func TestTypeTubeTimeoutCooldown_ConcurrentAdmissionRace(t *testing.T) {
	origNow := typeTubeNow
	defer func() {
		typeTubeNow = origNow
		resetTypeTubeTimeoutCooldownForTest()
	}()

	base := time.Date(2026, 12, 23, 20, 0, 0, 0, time.UTC)
	typeTubeNow = func() time.Time { return base }
	resetTypeTubeTimeoutCooldownForTest()

	for i := 0; i < typeTubeTimeoutThreshold; i++ {
		g, ok := admitTypeTubeTimeout()
		if !ok {
			t.Fatalf("expected admission %d", i)
		}
		var rec bool
		recordTypeTubeTimeoutResult(context.Background(), g, &rec, context.DeadlineExceeded)
	}

	var admitted int32
	var wg sync.WaitGroup
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, ok := admitTypeTubeTimeout(); ok {
				atomic.AddInt32(&admitted, 1)
			}
		}()
	}
	wg.Wait()
	if admitted != 0 {
		t.Fatalf("expected 0 admissions during cooldown, got %d", admitted)
	}
}
