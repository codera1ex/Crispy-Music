package session

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSOLAttemptSurvivesExpiryAndBootRecovery(t *testing.T) {
	ctx := context.Background()
	b := NewMemoryBackend()
	now := time.Now()
	cfg := Config{BootID: "fixture-boot-a", StartingTTL: time.Second, Clock: func() time.Time { return now }}
	m := NewManager(b, cfg)
	h, _, err := m.TryAcquireStarting(ctx, AcquireRequest{ChatID: -4001, Engine: EngineVCAssistant})
	if err != nil {
		t.Fatal(err)
	}
	if err = m.BeginVCAttempt(ctx, h, "fixture-assistant", 1); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Second)
	cfg.BootID = "fixture-boot-b"
	m = NewManager(b, cfg)
	n, err := m.RecoverStaleBootLocks(ctx)
	if err != nil || n != 0 {
		t.Fatalf("expired pending marker cleared: %v %v", n, err)
	}
	if _, _, err = m.TryAcquireStarting(ctx, AcquireRequest{ChatID: -4001, Engine: EngineWebApp}); err == nil {
		t.Fatal("alternate acquired")
	}
	if err = m.Release(ctx, h); !errors.Is(err, ErrVCCleanupPending) {
		t.Fatalf("unconfirmed release: %v", err)
	}
	if err = m.ClearVCAttempt(ctx, h, 2); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("wrong generation cleared: %v", err)
	}
	if err = m.PrepareVCStop(ctx, h, "fixture-assistant", 1); err != nil {
		t.Fatal(err)
	}
	if err = m.ClearVCAttempt(ctx, h, 1); err != nil {
		t.Fatal(err)
	}
	if err = m.Release(ctx, h); err != nil {
		t.Fatal(err)
	}
	if _, _, err = m.TryAcquireStarting(ctx, AcquireRequest{ChatID: -4001, Engine: EngineWebApp}); err != nil {
		t.Fatal(err)
	}
}
