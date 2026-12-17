/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package admin

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"testing"
	"time"
)

func TestLogRingBufferWrapAroundAndSanitization(t *testing.T) {
	buf := NewLogRingBuffer(500)
	handler := NewLogBufferHandler(nil, buf)
	logger := slog.New(handler)

	// Info logs should not enter the Warn/Error ring buffer.
	logger.Info("info message should not be stored")
	if got := buf.Query("ALL", 100); len(got) != 0 {
		t.Fatalf("expected 0 entries for Info log, got %d", len(got))
	}

	// Write 650 Warn/Error logs to test 500-entry wrap-around.
	for i := 0; i < 650; i++ {
		if i%2 == 0 {
			logger.Warn(fmt.Sprintf("warn-%d", i), "token", "secret-bot-token", "chat_id", int64(-100123))
		} else {
			logger.Error(fmt.Sprintf("err-%d", i), "api_key", "secret-key")
		}
	}

	all := buf.Query("ALL", 500)
	if len(all) != 500 {
		t.Fatalf("expected capacity 500 after wrap-around, got %d", len(all))
	}
	if all[0].Msg != "err-649" {
		t.Fatalf("expected newest entry err-649 first, got %q", all[0].Msg)
	}
	if all[len(all)-1].Msg != "warn-150" {
		t.Fatalf("expected oldest retained entry warn-150, got %q", all[len(all)-1].Msg)
	}
	if all[0].Attrs["api_key"] != "[REDACTED]" {
		t.Fatalf("expected api_key to be redacted, got %v", all[0].Attrs["api_key"])
	}
	if all[1].Attrs["token"] != "[REDACTED]" {
		t.Fatalf("expected token to be redacted, got %v", all[1].Attrs["token"])
	}
	if all[1].Attrs["chat_id"] != int64(-100123) {
		t.Fatalf("expected non-secret chat_id preserved, got %v", all[1].Attrs["chat_id"])
	}

	errsOnly := buf.Query("ERROR", 10)
	if len(errsOnly) != 10 {
		t.Fatalf("expected 10 ERROR entries, got %d", len(errsOnly))
	}
	for _, e := range errsOnly {
		if e.Level != "ERROR" {
			t.Fatalf("expected ERROR level only, got %s", e.Level)
		}
	}
}

func TestMetricsRegistryAtomicAndPercentiles(t *testing.T) {
	reg := NewMetricsRegistry()
	buf := NewLogRingBuffer(10)
	handler := NewLogBufferHandler(nil, buf)

	reg.RecordSongPlayed()
	reg.RecordSongPlayed()
	for _, ms := range []int64{10, 20, 30, 40, 50, 60, 70, 80, 90, 100} {
		reg.RecordSearchLatency(ms)
	}

	// Simulate [CacheLookup] log observation via handler.
	_ = handler.Handle(context.Background(), slog.NewRecord(
		time.Now(), slog.LevelInfo, "[CacheLookup]", 0,
	))

	snap := reg.Snapshot()
	if snap.SongsPlayedTotal != 2 || snap.SongsPlayed24h != 2 {
		t.Fatalf("unexpected songs played counts: %+v", snap)
	}
	if snap.SearchLatency.Samples != 10 || snap.SearchLatency.P50Ms != 50 || snap.SearchLatency.P95Ms != 100 {
		t.Fatalf("unexpected search latency percentiles: %+v", snap.SearchLatency)
	}
}

func TestInitLoggingDoesNotRecurseWithStdLog(t *testing.T) {
	InitLogging()
	slog.Info("[Test] slog info after InitLogging")
	slog.Warn("[Test] slog warn after InitLogging")
	log.Println("[Test] stdlib log after InitLogging")
	entries := DefaultLogBuffer.Query("WARN", 10)
	found := false
	for _, e := range entries {
		if e.Msg == "[Test] slog warn after InitLogging" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("expected warn log to be recorded in DefaultLogBuffer")
	}
}
