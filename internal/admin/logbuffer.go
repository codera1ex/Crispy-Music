/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package admin

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
)

const DefaultLogBufferCapacity = 500

// LogEntry represents a single sanitized warn/error log record in the ring buffer.
type LogEntry struct {
	Time  time.Time      `json:"time"`
	Level string         `json:"level"`
	Msg   string         `json:"msg"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

// LogRingBuffer is a thread-safe bounded circular buffer of LogEntry items.
type LogRingBuffer struct {
	mu      sync.RWMutex
	entries []LogEntry
	cap     int
	head    int
	count   int
}

// NewLogRingBuffer creates a ring buffer with the given capacity (defaults to 500).
func NewLogRingBuffer(capacity int) *LogRingBuffer {
	if capacity <= 0 {
		capacity = DefaultLogBufferCapacity
	}
	return &LogRingBuffer{
		entries: make([]LogEntry, capacity),
		cap:     capacity,
	}
}

// Append writes a log entry into the ring buffer, overwriting the oldest entry when full.
func (b *LogRingBuffer) Append(entry LogEntry) {
	if b == nil || b.cap <= 0 {
		return
	}
	b.mu.Lock()
	b.entries[b.head] = entry
	b.head = (b.head + 1) % b.cap
	if b.count < b.cap {
		b.count++
	}
	b.mu.Unlock()
}

// Query returns entries newest-first, optionally filtered by level ("ALL", "WARN", "ERROR").
func (b *LogRingBuffer) Query(level string, limit int) []LogEntry {
	if b == nil || b.cap <= 0 {
		return nil
	}
	level = strings.ToUpper(strings.TrimSpace(level))
	if level == "" {
		level = "ALL"
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > b.cap {
		limit = b.cap
	}

	b.mu.RLock()
	defer b.mu.RUnlock()

	if b.count == 0 {
		return []LogEntry{}
	}

	out := make([]LogEntry, 0, min(limit, b.count))
	for i := 0; i < b.count && len(out) < limit; i++ {
		idx := (b.head - 1 - i + b.cap) % b.cap
		item := b.entries[idx]
		if level != "ALL" && !strings.EqualFold(item.Level, level) {
			continue
		}
		out = append(out, item)
	}
	return out
}

// DefaultLogBuffer is the global 500-entry warn/error log ring buffer.
var DefaultLogBuffer = NewLogRingBuffer(DefaultLogBufferCapacity)

var sensitiveKeyFragments = []string{
	"token",
	"secret",
	"password",
	"passwd",
	"api_key",
	"apikey",
	"mongo_uri",
	"mongouri",
	"session_string",
	"sessionstring",
	"cookie",
	"authorization",
	"init_data",
	"initdata",
	"bearer",
	"private_key",
}

func isSensitiveAttrKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "" {
		return false
	}
	for _, frag := range sensitiveKeyFragments {
		if strings.Contains(lower, frag) {
			return true
		}
	}
	return false
}

func sanitizeAttr(a slog.Attr) (string, any) {
	key := strings.TrimSpace(a.Key)
	if isSensitiveAttrKey(key) {
		return key, "[REDACTED]"
	}
	val := a.Value.Resolve()
	switch val.Kind() {
	case slog.KindString:
		s := val.String()
		if len(s) > 400 {
			s = s[:400] + "..."
		}
		return key, s
	case slog.KindInt64:
		return key, val.Int64()
	case slog.KindUint64:
		return key, val.Uint64()
	case slog.KindFloat64:
		return key, val.Float64()
	case slog.KindBool:
		return key, val.Bool()
	case slog.KindDuration:
		return key, val.Duration().String()
	case slog.KindTime:
		return key, val.Time().UTC().Format(time.RFC3339)
	case slog.KindGroup:
		group := make(map[string]any)
		for _, ga := range val.Group() {
			gk, gv := sanitizeAttr(ga)
			if gk != "" {
				group[gk] = gv
			}
		}
		return key, group
	default:
		s := fmt.Sprint(val.Any())
		if len(s) > 400 {
			s = s[:400] + "..."
		}
		return key, s
	}
}

// LogBufferHandler wraps an existing slog.Handler to record Warn/Error logs into a ring buffer
// and observe structured playback/cache/upstream telemetry non-blockingly.
type LogBufferHandler struct {
	inner  slog.Handler
	buffer *LogRingBuffer
	attrs  []slog.Attr
}

// NewLogBufferHandler creates a wrapping slog.Handler.
func NewLogBufferHandler(inner slog.Handler, buffer *LogRingBuffer) *LogBufferHandler {
	if buffer == nil {
		buffer = DefaultLogBuffer
	}
	return &LogBufferHandler{
		inner:  inner,
		buffer: buffer,
	}
}

func (h *LogBufferHandler) Enabled(ctx context.Context, level slog.Level) bool {
	if h.inner != nil {
		return h.inner.Enabled(ctx, level)
	}
	return level >= slog.LevelInfo
}

func (h *LogBufferHandler) Handle(ctx context.Context, r slog.Record) error {
	h.observeTelemetry(r)

	if r.Level >= slog.LevelWarn && h.buffer != nil {
		attrs := make(map[string]any)
		for _, a := range h.attrs {
			k, v := sanitizeAttr(a)
			if k != "" {
				attrs[k] = v
			}
		}
		r.Attrs(func(a slog.Attr) bool {
			k, v := sanitizeAttr(a)
			if k != "" {
				attrs[k] = v
			}
			return true
		})

		levelStr := "WARN"
		if r.Level >= slog.LevelError {
			levelStr = "ERROR"
		}
		msg := r.Message
		if len(msg) > 500 {
			msg = msg[:500] + "..."
		}
		t := r.Time
		if t.IsZero() {
			t = time.Now().UTC()
		}
		h.buffer.Append(LogEntry{
			Time:  t.UTC(),
			Level: levelStr,
			Msg:   msg,
			Attrs: attrs,
		})
	}

	if h.inner != nil {
		return h.inner.Handle(ctx, r)
	}
	return nil
}

func (h *LogBufferHandler) observeTelemetry(r slog.Record) {
	msg := r.Message
	switch {
	case strings.Contains(msg, "[CacheLookup]"):
		r.Attrs(func(a slog.Attr) bool {
			if a.Key == "matched_by" {
				if a.Value.String() == "miss" {
					DefaultMetrics.RecordCacheMiss()
				} else {
					DefaultMetrics.RecordCacheHit()
				}
				return false
			}
			return true
		})
	case strings.Contains(msg, "[PlaybackTiming]"):
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "search_ms":
				if ms := a.Value.Int64(); ms > 0 {
					DefaultMetrics.RecordSearchLatency(ms)
				}
			case "download_ms":
				if ms := a.Value.Int64(); ms > 0 {
					DefaultMetrics.RecordDownloadLatency(ms)
				}
			case "vc_join_ms":
				if ms := a.Value.Int64(); ms > 0 {
					DefaultMetrics.RecordVCJoinLatency(ms)
				}
			}
			return true
		})
	case strings.Contains(strings.ToLower(msg), "typetube"):
		if r.Level >= slog.LevelWarn {
			if strings.Contains(strings.ToLower(msg), "timeout") {
				DefaultMetrics.RecordTypeTubeTimeout()
			}
			if strings.Contains(strings.ToLower(msg), "fallback") {
				DefaultMetrics.RecordTypeTubeFallback()
			}
		}
	case strings.Contains(strings.ToLower(msg), "onegrab"):
		if r.Level >= slog.LevelWarn {
			if strings.Contains(strings.ToLower(msg), "timeout") {
				DefaultMetrics.RecordOneGrabTimeout()
			}
			if strings.Contains(strings.ToLower(msg), "fallback") {
				DefaultMetrics.RecordOneGrabFallback()
			}
		}
	}
}

func (h *LogBufferHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	var nextInner slog.Handler
	if h.inner != nil {
		nextInner = h.inner.WithAttrs(attrs)
	}
	combined := make([]slog.Attr, 0, len(h.attrs)+len(attrs))
	combined = append(combined, h.attrs...)
	combined = append(combined, attrs...)
	return &LogBufferHandler{
		inner:  nextInner,
		buffer: h.buffer,
		attrs:  combined,
	}
}

func (h *LogBufferHandler) WithGroup(name string) slog.Handler {
	var nextInner slog.Handler
	if h.inner != nil {
		nextInner = h.inner.WithGroup(name)
	}
	return &LogBufferHandler{
		inner:  nextInner,
		buffer: h.buffer,
		attrs:  h.attrs,
	}
}

var initLoggingOnce sync.Once

// InitLogging wraps a stdout slog.TextHandler with DefaultLogBuffer once.
// Never wraps slog.Default().Handler() directly, because slog.SetDefault hooks
// log.Default() into the new handler and would recurse with slog's defaultHandler.
func InitLogging() {
	initLoggingOnce.Do(func() {
		base := slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
			Level: slog.LevelInfo,
		})
		slog.SetDefault(slog.New(NewLogBufferHandler(base, DefaultLogBuffer)))
	})
}
