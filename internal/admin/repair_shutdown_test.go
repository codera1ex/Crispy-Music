package admin

import (
	"context"
	"testing"
	"time"
)

func TestRepairStopJoinsFinalFlusher(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	flusherMu.Lock()
	flusherCancel = cancel
	flusherDone = done
	flusherMu.Unlock()
	returned := make(chan struct{})
	go func() { StopMetricsFlusher(); close(returned) }()
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("did not cancel")
	}
	select {
	case <-returned:
		t.Fatal("returned before final flush")
	case <-time.After(10 * time.Millisecond):
	}
	close(done)
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("flusher did not join")
	}
	StopMetricsFlusher()
}
