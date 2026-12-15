/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBoundedTTLCacheExpiryAndCapacity(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cache := newBoundedTTLCache(3*time.Minute, 2, func() time.Time { return now })

	cache.set("k1", "v1")
	cache.set("k2", "v2")
	if v, ok := cache.get("k1"); !ok || v != "v1" {
		t.Fatalf("expected cache hit for k1, got %v %v", v, ok)
	}

	// Capacity is 2; k1 was just touched so k2 should be evicted when k3 is inserted.
	cache.set("k3", "v3")
	if cache.len() != 2 {
		t.Fatalf("expected bounded len 2, got %d", cache.len())
	}
	if _, ok := cache.get("k2"); ok {
		t.Fatalf("expected LRU entry k2 to be evicted")
	}

	// Advance past 3m TTL -> k1 and k3 expire.
	now = now.Add(3*time.Minute + time.Second)
	if _, ok := cache.get("k1"); ok {
		t.Fatalf("expected k1 to expire after TTL")
	}
	if _, ok := cache.get("k3"); ok {
		t.Fatalf("expected k3 to expire after TTL")
	}
}

func TestSingleFlightLookupCoalescing(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	cache := newBoundedTTLCache(4*time.Minute, 32, func() time.Time { return now })

	var calls atomic.Int32
	gate := make(chan struct{})
	const workers = 12
	var wg sync.WaitGroup
	wg.Add(workers)

	results := make([]string, workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			v, err := cache.do("search:midnight city", func() (any, error) {
				calls.Add(1)
				<-gate
				return "resolved-track", nil
			})
			if err != nil {
				t.Errorf("unexpected error: %v", err)
				return
			}
			results[idx] = fmt.Sprint(v)
		}(i)
	}

	time.Sleep(25 * time.Millisecond)
	close(gate)
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("expected 1 coalesced lookup call, got %d", calls.Load())
	}
	for i, r := range results {
		if r != "resolved-track" {
			t.Fatalf("worker %d got unexpected result %q", i, r)
		}
	}

	// Subsequent call within TTL hits cache without invoking fn.
	v, err := cache.do("search:midnight city", func() (any, error) {
		calls.Add(1)
		return "should-not-run", nil
	})
	if err != nil || v != "resolved-track" || calls.Load() != 1 {
		t.Fatalf("expected cached hit without extra lookup, calls=%d val=%v err=%v", calls.Load(), v, err)
	}
}
