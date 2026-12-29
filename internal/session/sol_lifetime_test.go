package session

import (
	"context"
	"errors"
	"testing"
	"time"
)

func checkLifetime(t *testing.T, b Backend) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	cfg := Config{BootID: "boot-a", Clock: func() time.Time { return now }, LeaseTTL: time.Second}
	m := NewManager(b, cfg)
	h, _, err := m.TryAcquireStarting(ctx, AcquireRequest{ChatID: -90101, Engine: EngineVCAssistant})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Commit(ctx, h, "fixture", TrackSnapshot{}, 1); err == nil {
		t.Fatal("unreserved commit succeeded")
	}
	if err = m.BeginVCAttempt(ctx, h, "fixture", 1); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Commit(ctx, h, "fixture", TrackSnapshot{}, 2); err == nil {
		t.Fatal("wrong generation commit succeeded")
	}
	if _, err = m.Commit(ctx, h, "fixture", TrackSnapshot{}, 1); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Second)
	cfg.BootID = "boot-b"
	m = NewManager(b, cfg)
	if n, err := m.RecoverStaleBootLocks(ctx); err != nil || n != 0 {
		t.Fatalf("confirmed active transport cleared: %d %v", n, err)
	}
	doc, eng, err := m.Current(ctx, h.ChatID)
	if err != nil || eng != EngineVCAssistant || !doc.HasExactVC() || doc.VCTransportState != VCActive {
		t.Fatalf("lost exact owner: %+v %s %v", doc, eng, err)
	}
	for _, engine := range []EngineType{EngineWebApp, EngineVCAssistant} {
		if _, _, err = m.TryAcquireStarting(ctx, AcquireRequest{ChatID: h.ChatID, Engine: engine}); err == nil {
			t.Fatalf("%s admitted", engine)
		}
	}
	if err = m.ForceStop(ctx, h.ChatID); !errors.Is(err, ErrVCCleanupPending) {
		t.Fatalf("force stop=%v", err)
	}
	if err = m.PrepareVCStop(ctx, h, "foreign", 1); err == nil {
		t.Fatal("foreign stop admitted")
	}
	if err = m.PrepareVCStop(ctx, h, "fixture", 1); err != nil {
		t.Fatal(err)
	}
	if err = m.ClearVCAttempt(ctx, h, 2); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale ack=%v", err)
	}
	if err = m.Release(ctx, h); !errors.Is(err, ErrVCCleanupPending) {
		t.Fatalf("unconfirmed release=%v", err)
	}
	if err = m.ClearVCAttempt(ctx, h, 1); err != nil {
		t.Fatal(err)
	}
	if err = m.Release(ctx, h); err != nil {
		t.Fatal(err)
	}
	if _, _, err = m.TryAcquireStarting(ctx, AcquireRequest{ChatID: h.ChatID, Engine: EngineWebApp}); err != nil {
		t.Fatal(err)
	}
}
func TestSOLConfirmedVCLifetime(t *testing.T) { checkLifetime(t, NewMemoryBackend()) }
func TestSOLLegacyVCQuarantine(t *testing.T) {
	now := time.Now()
	ctx := context.Background()
	b := NewMemoryBackend()
	b.docs[-90102] = &SessionDoc{ChatID: -90102, Engine: EngineVCAssistant, State: StateActive, LeaseToken: "legacy", LeaseExpiresAt: now.Add(-time.Hour)}
	m := NewManager(b, Config{Clock: func() time.Time { return now }})
	if n, err := m.RecoverStaleBootLocks(ctx); err != nil || n != 0 {
		t.Fatalf("legacy recovered: %v %v", n, err)
	}
	if _, _, err := m.TryAcquireStarting(ctx, AcquireRequest{ChatID: -90102, Engine: EngineWebApp}); err == nil {
		t.Fatal("legacy admitted")
	}
	if err := m.ForceStop(ctx, -90102); !errors.Is(err, ErrVCCleanupPending) {
		t.Fatal(err)
	}
}
