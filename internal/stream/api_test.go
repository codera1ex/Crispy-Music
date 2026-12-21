package stream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
)

func TestAPIGetTrackCachedDeduplicatesEquivalentYouTubeURLs(t *testing.T) {
	prevURL, prevKey := config.ApiUrl, config.ApiKey
	prevCache := lookupCache
	prevNow := api429Now
	defer func() {
		config.ApiUrl, config.ApiKey = prevURL, prevKey
		lookupCache = prevCache
		api429Now = prevNow
		resetAPIRateLimitForTest()
	}()

	resetAPIRateLimitForTest()
	lookupCache = newBoundedTTLCache(time.Minute, 64, nil)

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/track" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"_KvMXcl5Ano","url":"https://www.youtube.com/watch?v=_KvMXcl5Ano","cdnurl":"https://cdn.example/audio.m4a","platform":"youtube"}`))
	}))
	defer srv.Close()

	config.ApiUrl = srv.URL
	config.ApiKey = "test-key"

	t1, err := newApiData("https://www.youtube.com/watch?v=_KvMXcl5Ano").getTrackCached()
	if err != nil || t1 == nil || t1.Id != "_KvMXcl5Ano" {
		t.Fatalf("first getTrackCached failed: track=%+v err=%v", t1, err)
	}
	t2, err := newApiData("https://youtu.be/_KvMXcl5Ano").getTrackCached()
	if err != nil || t2 == nil || t2.Id != "_KvMXcl5Ano" {
		t.Fatalf("second getTrackCached failed: track=%+v err=%v", t2, err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 upstream /api/track hit across equivalent URLs, got %d", got)
	}
}

func TestOneGrabMethodsRejectOversizedJSON(t *testing.T) {
	prevURL, prevKey := config.ApiUrl, config.ApiKey
	defer func() { config.ApiUrl, config.ApiKey = prevURL, prevKey }()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"oversized":"` + strings.Repeat("x", maxOneGrabJSONBytes) + `"}`))
	}))
	defer server.Close()
	config.ApiUrl, config.ApiKey = server.URL, "test-key"
	api := newApiData("https://www.youtube.com/watch?v=_KvMXcl5Ano")
	checks := []struct {
		name string
		run  func() error
	}{
		{"getInfo", func() error {
			info := &apiData{ApiUrl: server.URL, APIKey: "test-key", Query: "https://example.com/any", Patterns: map[string]*regexp.Regexp{"test": regexp.MustCompile(".")}}
			_, err := info.getInfo()
			return err
		}},
		{"search", func() error { api.Query = "some song"; _, err := api.search(); return err }},
		{"getTrack", func() error {
			api.Query = "https://www.youtube.com/watch?v=_KvMXcl5Ano"
			_, err := api.getTrack()
			return err
		}},
		{"recommendations", func() error { _, err := api.getRecommendations(context.Background(), api.Query); return err }},
	}
	for _, check := range checks {
		t.Run(check.name, func(t *testing.T) {
			if err := check.run(); err == nil || !strings.Contains(err.Error(), "exceeds") {
				t.Fatalf("expected bounded response error, got %v", err)
			}
		})
	}
}

func TestGetTrackCachedDoesNotCacheTransientUpstreamFailures(t *testing.T) {
	prevURL, prevKey, prevCache, prevNow := config.ApiUrl, config.ApiKey, lookupCache, api429Now
	defer func() {
		config.ApiUrl, config.ApiKey, lookupCache, api429Now = prevURL, prevKey, prevCache, prevNow
		resetAPIRateLimitForTest()
	}()
	lookupCache = newBoundedTTLCache(time.Minute, 16, nil)
	now := time.Date(2026, 12, 18, 16, 30, 0, 0, time.UTC)
	api429Now = func() time.Time { return now }
	resetAPIRateLimitForTest()
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if n == 3 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"id":"_KvMXcl5Ano","url":"https://www.youtube.com/watch?v=_KvMXcl5Ano","cdnurl":"https://cdn.example/audio.m4a","platform":"youtube"}`))
	}))
	defer server.Close()
	config.ApiUrl, config.ApiKey = server.URL, "test-key"
	query := "https://www.youtube.com/watch?v=_KvMXcl5Ano"
	if _, err := newApiData(query).getTrackCached(); !errors.Is(err, ErrAPIUpstreamUnavailable) {
		t.Fatalf("expected transient 503, got %v", err)
	}
	if tr, err := newApiData(query).getTrackCached(); err != nil || tr == nil {
		t.Fatalf("expected retry to succeed after 503, track=%+v err=%v", tr, err)
	}

	lookupCache = newBoundedTTLCache(time.Minute, 16, nil)
	if _, err := newApiData(query).getTrackCached(); !errors.Is(err, ErrAPIRateLimited) {
		t.Fatalf("expected 429, got %v", err)
	}
	now = now.Add(2 * time.Minute)
	if tr, err := newApiData(query).getTrackCached(); err != nil || tr == nil {
		t.Fatalf("expected retry to succeed after 429 cooldown, track=%+v err=%v", tr, err)
	}
	if got := hits.Load(); got != 4 {
		t.Fatalf("expected 4 upstream requests, got %d", got)
	}
}

func TestAPIShared429CooldownAcrossEndpoints(t *testing.T) {
	prevURL, prevKey := config.ApiUrl, config.ApiKey
	prevCache := lookupCache
	prevNow := api429Now
	defer func() {
		config.ApiUrl, config.ApiKey = prevURL, prevKey
		lookupCache = prevCache
		api429Now = prevNow
		resetAPIRateLimitForTest()
	}()

	now := time.Date(2026, 12, 18, 16, 30, 0, 0, time.UTC)
	api429Now = func() time.Time { return now }
	resetAPIRateLimitForTest()
	lookupCache = newBoundedTTLCache(time.Minute, 64, nil)

	var hits atomic.Int32
	var return429 atomic.Bool
	return429.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if return429.Load() {
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":"RATE_LIMITED","message":"too many requests"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"_KvMXcl5Ano","url":"https://www.youtube.com/watch?v=_KvMXcl5Ano","platform":"youtube"}`))
	}))
	defer srv.Close()

	config.ApiUrl = srv.URL
	config.ApiKey = "test-key"

	// 1) Trigger 429 on /api/search
	if _, err := newApiData("test song").search(); !errors.Is(err, ErrAPIRateLimited) {
		t.Fatalf("expected ErrAPIRateLimited on search, got %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 hit, got %d", got)
	}

	// 2) Subsequent /api/track and /api/recommendations skip without hitting server
	if _, err := newApiData("https://www.youtube.com/watch?v=_KvMXcl5Ano").getTrackCached(); !errors.Is(err, ErrAPIRateLimited) {
		t.Fatalf("expected ErrAPIRateLimited on getTrackCached during cooldown, got %v", err)
	}
	if _, err := newApiData("https://www.youtube.com/watch?v=_KvMXcl5Ano").getRecommendations(context.Background(), ""); !errors.Is(err, ErrAPIRateLimited) {
		t.Fatalf("expected ErrAPIRateLimited on getRecommendations during cooldown, got %v", err)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected cooldown to skip network calls (hits=1), got %d", got)
	}

	// 3) Advance clock past cooldown; error must not be cached in lookupCache
	now = now.Add(61 * time.Second)
	return429.Store(false)

	tr, err := newApiData("https://www.youtube.com/watch?v=_KvMXcl5Ano").getTrackCached()
	if err != nil || tr == nil || tr.Id != "_KvMXcl5Ano" {
		t.Fatalf("expected recovery after cooldown, got track=%+v err=%v", tr, err)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("expected 2 total hits after recovery, got %d", got)
	}
}
