/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package admin

import (
	"context"
	"log/slog"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	metricsFlushInterval = 45 * time.Second
	latencyWindowSize    = 256
	metricsCollection    = "admin_metrics"
	metricsDocID         = "global"
)

type latencyWindow struct {
	mu      sync.Mutex
	samples []int64
	pos     int
	full    bool
}

func newLatencyWindow() *latencyWindow {
	return &latencyWindow{
		samples: make([]int64, latencyWindowSize),
	}
}

func (w *latencyWindow) Add(ms int64) {
	if ms < 0 {
		return
	}
	w.mu.Lock()
	w.samples[w.pos] = ms
	w.pos = (w.pos + 1) % len(w.samples)
	if w.pos == 0 {
		w.full = true
	}
	w.mu.Unlock()
}

// Percentiles returns p50, p95, and sample count.
func (w *latencyWindow) Percentiles() (p50 int64, p95 int64, count int) {
	w.mu.Lock()
	n := w.pos
	if w.full {
		n = len(w.samples)
	}
	if n == 0 {
		w.mu.Unlock()
		return 0, 0, 0
	}
	buf := make([]int64, n)
	copy(buf, w.samples[:n])
	w.mu.Unlock()

	sort.Slice(buf, func(i, j int) bool { return buf[i] < buf[j] })
	p50Idx := int(math.Ceil(0.50*float64(n))) - 1
	p95Idx := int(math.Ceil(0.95*float64(n))) - 1
	if p50Idx < 0 {
		p50Idx = 0
	}
	if p95Idx < 0 {
		p95Idx = 0
	}
	if p95Idx >= n {
		p95Idx = n - 1
	}
	return buf[p50Idx], buf[p95Idx], n
}

// LatencyStats summarizes p50/p95 latency in milliseconds for one stage.
type LatencyStats struct {
	P50Ms   int64 `json:"p50Ms"`
	P95Ms   int64 `json:"p95Ms"`
	Samples int   `json:"samples"`
}

// MetricsSnapshot is a read-only point-in-time view of runtime & persisted counters.
type MetricsSnapshot struct {
	SongsPlayedTotal       uint64       `json:"songsPlayedTotal"`
	SongsPlayed24h         uint64       `json:"songsPlayed24h"`
	CacheHitsTotal         uint64       `json:"cacheHitsTotal"`
	CacheMissesTotal       uint64       `json:"cacheMissesTotal"`
	OneGrabTimeoutsTotal   uint64       `json:"onegrabTimeoutsTotal"`
	OneGrabFallbacksTotal  uint64       `json:"onegrabFallbacksTotal"`
	TypeTubeTimeoutsTotal  uint64       `json:"typetubeTimeoutsTotal"`
	TypeTubeFallbacksTotal uint64       `json:"typetubeFallbacksTotal"`
	SearchLatency          LatencyStats `json:"searchLatency"`
	DownloadLatency        LatencyStats `json:"downloadLatency"`
	VCJoinLatency          LatencyStats `json:"vcJoinLatency"`
}

// MetricsRegistry holds lock-free atomic counters and bounded latency windows.
type MetricsRegistry struct {
	songsPlayedTotal       atomic.Uint64
	songsPlayed24h         atomic.Uint64
	dayBucket24h           atomic.Int64
	cacheHitsTotal         atomic.Uint64
	cacheMissesTotal       atomic.Uint64
	onegrabTimeoutsTotal   atomic.Uint64
	onegrabFallbacksTotal  atomic.Uint64
	typetubeTimeoutsTotal  atomic.Uint64
	typetubeFallbacksTotal atomic.Uint64

	searchLatency   *latencyWindow
	downloadLatency *latencyWindow
	vcJoinLatency   *latencyWindow
}

// DefaultMetrics is the global lock-free metrics registry.
var DefaultMetrics = NewMetricsRegistry()

// NewMetricsRegistry creates a fresh MetricsRegistry.
func NewMetricsRegistry() *MetricsRegistry {
	return &MetricsRegistry{
		searchLatency:   newLatencyWindow(),
		downloadLatency: newLatencyWindow(),
		vcJoinLatency:   newLatencyWindow(),
	}
}

func (m *MetricsRegistry) maybeRoll24h(now time.Time) {
	bucket := now.UTC().Truncate(24 * time.Hour).Unix()
	prev := m.dayBucket24h.Load()
	if prev == bucket {
		return
	}
	if m.dayBucket24h.CompareAndSwap(prev, bucket) && prev != 0 {
		m.songsPlayed24h.Store(0)
	}
}

// RecordSongPlayed increments total and 24h song playback counters without blocking.
func (m *MetricsRegistry) RecordSongPlayed() {
	if m == nil {
		return
	}
	m.maybeRoll24h(time.Now())
	m.songsPlayedTotal.Add(1)
	m.songsPlayed24h.Add(1)
}

func (m *MetricsRegistry) RecordCacheHit() {
	if m != nil {
		m.cacheHitsTotal.Add(1)
	}
}

func (m *MetricsRegistry) RecordCacheMiss() {
	if m != nil {
		m.cacheMissesTotal.Add(1)
	}
}

func (m *MetricsRegistry) RecordSearchLatency(ms int64) {
	if m != nil && m.searchLatency != nil {
		m.searchLatency.Add(ms)
	}
}

func (m *MetricsRegistry) RecordDownloadLatency(ms int64) {
	if m != nil && m.downloadLatency != nil {
		m.downloadLatency.Add(ms)
	}
}

func (m *MetricsRegistry) RecordVCJoinLatency(ms int64) {
	if m != nil && m.vcJoinLatency != nil {
		m.vcJoinLatency.Add(ms)
	}
}

func (m *MetricsRegistry) RecordOneGrabTimeout() {
	if m != nil {
		m.onegrabTimeoutsTotal.Add(1)
	}
}

func (m *MetricsRegistry) RecordOneGrabFallback() {
	if m != nil {
		m.onegrabFallbacksTotal.Add(1)
	}
}

func (m *MetricsRegistry) RecordTypeTubeTimeout() {
	if m != nil {
		m.typetubeTimeoutsTotal.Add(1)
	}
}

func (m *MetricsRegistry) RecordTypeTubeFallback() {
	if m != nil {
		m.typetubeFallbacksTotal.Add(1)
	}
}

// Snapshot returns an atomic snapshot of all counters and latency percentiles.
func (m *MetricsRegistry) Snapshot() MetricsSnapshot {
	if m == nil {
		return MetricsSnapshot{}
	}
	m.maybeRoll24h(time.Now())
	sp50, sp95, sc := m.searchLatency.Percentiles()
	dp50, dp95, dc := m.downloadLatency.Percentiles()
	vp50, vp95, vc := m.vcJoinLatency.Percentiles()

	return MetricsSnapshot{
		SongsPlayedTotal:       m.songsPlayedTotal.Load(),
		SongsPlayed24h:         m.songsPlayed24h.Load(),
		CacheHitsTotal:         m.cacheHitsTotal.Load(),
		CacheMissesTotal:       m.cacheMissesTotal.Load(),
		OneGrabTimeoutsTotal:   m.onegrabTimeoutsTotal.Load(),
		OneGrabFallbacksTotal:  m.onegrabFallbacksTotal.Load(),
		TypeTubeTimeoutsTotal:  m.typetubeTimeoutsTotal.Load(),
		TypeTubeFallbacksTotal: m.typetubeFallbacksTotal.Load(),
		SearchLatency:          LatencyStats{P50Ms: sp50, P95Ms: sp95, Samples: sc},
		DownloadLatency:        LatencyStats{P50Ms: dp50, P95Ms: dp95, Samples: dc},
		VCJoinLatency:          LatencyStats{P50Ms: vp50, P95Ms: vp95, Samples: vc},
	}
}

type persistedMetricsDoc struct {
	ID                     string    `bson:"_id"`
	SongsPlayedTotal       uint64    `bson:"songs_played_total"`
	SongsPlayed24h         uint64    `bson:"songs_played_24h"`
	DayBucket24h           int64     `bson:"day_bucket_24h"`
	CacheHitsTotal         uint64    `bson:"cache_hits_total"`
	CacheMissesTotal       uint64    `bson:"cache_misses_total"`
	OneGrabTimeoutsTotal   uint64    `bson:"onegrab_timeouts_total"`
	OneGrabFallbacksTotal  uint64    `bson:"onegrab_fallbacks_total"`
	TypeTubeTimeoutsTotal  uint64    `bson:"typetube_timeouts_total"`
	TypeTubeFallbacksTotal uint64    `bson:"typetube_fallbacks_total"`
	UpdatedAt              time.Time `bson:"updated_at"`
}

func (m *MetricsRegistry) loadFromMongo(ctx context.Context, coll *mongo.Collection) {
	if coll == nil {
		return
	}
	var doc persistedMetricsDoc
	err := coll.FindOne(ctx, bson.M{"_id": metricsDocID}).Decode(&doc)
	if err != nil {
		return
	}
	m.songsPlayedTotal.Store(doc.SongsPlayedTotal)
	m.cacheHitsTotal.Store(doc.CacheHitsTotal)
	m.cacheMissesTotal.Store(doc.CacheMissesTotal)
	m.onegrabTimeoutsTotal.Store(doc.OneGrabTimeoutsTotal)
	m.onegrabFallbacksTotal.Store(doc.OneGrabFallbacksTotal)
	m.typetubeTimeoutsTotal.Store(doc.TypeTubeTimeoutsTotal)
	m.typetubeFallbacksTotal.Store(doc.TypeTubeFallbacksTotal)

	today := time.Now().UTC().Truncate(24 * time.Hour).Unix()
	m.dayBucket24h.Store(today)
	if doc.DayBucket24h == today {
		m.songsPlayed24h.Store(doc.SongsPlayed24h)
	}
}

func (m *MetricsRegistry) flushToMongo(ctx context.Context, coll *mongo.Collection) error {
	if coll == nil {
		return nil
	}
	snap := m.Snapshot()
	bucket := m.dayBucket24h.Load()
	if bucket == 0 {
		bucket = time.Now().UTC().Truncate(24 * time.Hour).Unix()
	}
	_, err := coll.UpdateOne(
		ctx,
		bson.M{"_id": metricsDocID},
		bson.M{
			"$set": bson.M{
				"songs_played_total":       snap.SongsPlayedTotal,
				"songs_played_24h":         snap.SongsPlayed24h,
				"day_bucket_24h":           bucket,
				"cache_hits_total":         snap.CacheHitsTotal,
				"cache_misses_total":       snap.CacheMissesTotal,
				"onegrab_timeouts_total":   snap.OneGrabTimeoutsTotal,
				"onegrab_fallbacks_total":  snap.OneGrabFallbacksTotal,
				"typetube_timeouts_total":  snap.TypeTubeTimeoutsTotal,
				"typetube_fallbacks_total": snap.TypeTubeFallbacksTotal,
				"updated_at":               time.Now().UTC(),
			},
		},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

var (
	flusherMu     sync.Mutex
	flusherCancel context.CancelFunc
	flusherDone   chan struct{}
)

// StartMetricsFlusher starts a background goroutine that persists metrics rollups every 45s.
func StartMetricsFlusher(parent context.Context, db *mongo.Database) {
	if db == nil {
		return
	}
	flusherMu.Lock()
	if flusherCancel != nil {
		flusherCancel()
		<-flusherDone
	}
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	flusherCancel, flusherDone = cancel, done
	flusherMu.Unlock()

	coll := db.Collection(metricsCollection)

	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				slog.Error("[AdminMetrics] Recovered panic in metrics flusher", "panic", r)
			}
		}()
		loadCtx, loadCancel := context.WithTimeout(ctx, 5*time.Second)
		DefaultMetrics.loadFromMongo(loadCtx, coll)
		loadCancel()

		ticker := time.NewTicker(metricsFlushInterval)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				flushCtx, flushCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
				if err := DefaultMetrics.flushToMongo(flushCtx, coll); err != nil {
					slog.Warn("[AdminMetrics] final flush failed", "error", err)
				}
				flushCancel()
				return
			case <-ticker.C:
				flushCtx, flushCancel := context.WithTimeout(ctx, 5*time.Second)
				if err := DefaultMetrics.flushToMongo(flushCtx, coll); err != nil {
					slog.Warn("[AdminMetrics] Failed flushing metrics rollup", "error", err)
				}
				flushCancel()
			}
		}
	}()
}

// StopMetricsFlusher stops the background metrics flusher.
func StopMetricsFlusher() {
	flusherMu.Lock()
	defer flusherMu.Unlock()
	if flusherCancel != nil {
		flusherCancel()
		<-flusherDone // final Mongo operation has its own bounded context
		flusherDone, flusherCancel = nil, nil
	}
}
