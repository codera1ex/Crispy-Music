package stream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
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
