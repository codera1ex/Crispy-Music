/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package session

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestStartingLeaseCannotBeReplacedWithoutExplicitPreemption(t *testing.T) {
	ctx := context.Background()
	mgr := NewManager(NewMemoryBackend(), Config{})
	first, _, err := mgr.TryAcquireStarting(ctx, AcquireRequest{ChatID: -901, Engine: EngineWebApp})
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []AcquireRequest{
		{ChatID: -901, Engine: EngineWebApp},
		{ChatID: -901, Engine: EngineVCAssistant},
	} {
		if _, _, err := mgr.TryAcquireStarting(ctx, req); err == nil {
			t.Fatal("unexpired starting lease was overwritten")
		}
	}
	next, _, err := mgr.TryAcquireStarting(ctx, AcquireRequest{ChatID: -901, Engine: EngineVCAssistant, PreemptStartingWebApp: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Commit(ctx, first, "", TrackSnapshot{}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale commit: %v", err)
	}
	if err := mgr.Release(ctx, first); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("stale release: %v", err)
	}
	version := next.Version
	if _, err := fixtureVCCommit(t, ctx, mgr, next, "assistant-1", TrackSnapshot{}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.RenewHeartbeat(ctx, next, "assistant-1", nil); err != nil {
		t.Fatal(err)
	}
	if next.Version != version {
		t.Fatal("lease acquisition version must remain immutable")
	}
}

func TestCommitOnlyAfterStartAndReleaseOnFailure(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	mgr := NewManager(NewMemoryBackend(), Config{
		BootID:      "boot-a",
		StartingTTL: 20 * time.Second,
		LeaseTTL:    60 * time.Second,
		Clock:       func() time.Time { return now },
	})
	ctx := context.Background()
	chatID := int64(-100123456)

	handle, doc, err := mgr.TryAcquireStarting(ctx, AcquireRequest{
		ChatID: chatID,
		Engine: EngineVCAssistant,
		Track:  TrackSnapshot{TrackID: "trk1", Title: "Song One"},
	})
	if err != nil {
		t.Fatalf("acquire failed: %v", err)
	}
	if doc.State != StateStarting || doc.Engine != EngineNone {
		t.Fatalf("expected StateStarting with committed EngineNone before Commit, got state=%s engine=%s", doc.State, doc.Engine)
	}

	// Simulate startup failure -> release lock so room returns to idle.
	if err := mgr.Release(ctx, handle); err != nil {
		t.Fatalf("release failed: %v", err)
	}
	_, eff, err := mgr.Current(ctx, chatID)
	if err != nil || eff != EngineNone {
		t.Fatalf("expected EngineNone after failed-start Release, got %s (err=%v)", eff, err)
	}

	// Acquire again and commit after successful start.
	handle, _, err = mgr.TryAcquireStarting(ctx, AcquireRequest{
		ChatID: chatID,
		Engine: EngineVCAssistant,
		Track:  TrackSnapshot{TrackID: "trk2", Title: "Song Two"},
	})
	if err != nil {
		t.Fatalf("re-acquire failed: %v", err)
	}
	committed, err := fixtureVCCommit(t, ctx, mgr, handle, "assistant-1", TrackSnapshot{TrackID: "trk2", Title: "Song Two"})
	if err != nil {
		t.Fatalf("commit failed: %v", err)
	}
	if committed.State != StateActive || committed.Engine != EngineVCAssistant || committed.AssistantID != "assistant-1" {
		t.Fatalf("unexpected committed doc: %+v", committed)
	}

	// WebApp must be blocked while vc_assistant holds the lease.
	_, _, err = mgr.TryAcquireStarting(ctx, AcquireRequest{
		ChatID: chatID,
		Engine: EngineWebApp,
	})
	if !errors.Is(err, ErrVCAssistantActive) {
		t.Fatalf("expected ErrVCAssistantActive, got %v", err)
	}
}

func TestApplicationLevelLeaseExpiryWithoutTTLIndex(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	mgr := NewManager(NewMemoryBackend(), Config{
		BootID:      "boot-a",
		StartingTTL: 15 * time.Second,
		LeaseTTL:    60 * time.Second,
		Clock:       func() time.Time { return now },
	})
	ctx := context.Background()
	chatID := int64(-100999888)

	handle, _, err := mgr.TryAcquireStarting(ctx, AcquireRequest{
		ChatID: chatID,
		Engine: EngineWebApp,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Commit(ctx, handle, "", TrackSnapshot{TrackID: "t1", Title: "Track 1"}); err != nil {
		t.Fatal(err)
	}

	// Advance 30s and renew heartbeat -> still valid past original 60s.
	now = now.Add(30 * time.Second)
	if _, err := mgr.RenewHeartbeat(ctx, handle, "", nil); err != nil {
		t.Fatalf("heartbeat renewal failed: %v", err)
	}
	now = now.Add(50 * time.Second) // 80s from start, 50s from renewal -> still active.
	_, eff, _ := mgr.Current(ctx, chatID)
	if eff != EngineWebApp {
		t.Fatalf("expected renewed lease to stay active, got %s", eff)
	}

	// Advance past renewed expiry (another 20s -> 70s from last renewal).
	now = now.Add(20 * time.Second)
	_, eff, _ = mgr.Current(ctx, chatID)
	if eff != EngineNone {
		t.Fatalf("expected expired lease to read as EngineNone, got %s", eff)
	}

	// New engine can now atomically acquire the expired lock.
	newHandle, _, err := mgr.TryAcquireStarting(ctx, AcquireRequest{
		ChatID: chatID,
		Engine: EngineWebApp,
	})
	if err != nil {
		t.Fatalf("expected acquisition after lease expiry, got %v", err)
	}
	if _, err := mgr.Commit(ctx, newHandle, "", TrackSnapshot{TrackID: "w1", Title: "Web Song"}); err != nil {
		t.Fatalf("commit after expiry failed: %v", err)
	}
}

func TestCrashRestartStaleLockRecovery(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	backend := NewMemoryBackend()
	crashedMgr := NewManager(backend, Config{
		BootID:      "boot-old-crashed",
		StartingTTL: 20 * time.Second,
		LeaseTTL:    90 * time.Second,
		Clock:       func() time.Time { return now },
	})
	ctx := context.Background()
	chatID := int64(-100777666)

	h, _, err := crashedMgr.TryAcquireStarting(ctx, AcquireRequest{
		ChatID: chatID,
		Engine: EngineWebApp,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := crashedMgr.Commit(ctx, h, "", TrackSnapshot{TrackID: "t1"}); err != nil {
		t.Fatal(err)
	}

	// Simulate process restart with new BootID while lease TTL hasn't elapsed yet.
	now = now.Add(5 * time.Second)
	restartedMgr := NewManager(backend, Config{
		BootID:      "boot-new-live",
		StartingTTL: 20 * time.Second,
		LeaseTTL:    90 * time.Second,
		Clock:       func() time.Time { return now },
	})

	if n, err := restartedMgr.RecoverStaleBootLocks(ctx); err != nil || n != 0 {
		t.Fatalf("fresh lease stolen during overlap: %d %v", n, err)
	}
	now = now.Add(91 * time.Second)
	recovered, err := restartedMgr.RecoverStaleBootLocks(ctx)
	if err != nil || recovered != 1 {
		t.Fatalf("expected 1 recovered stale boot lock, got %d (err=%v)", recovered, err)
	}

	_, eff, _ := restartedMgr.Current(ctx, chatID)
	if eff != EngineNone {
		t.Fatalf("expected EngineNone after boot recovery, got %s", eff)
	}

	// Old boot's commit/heartbeat must fail.
	if _, err := crashedMgr.RenewHeartbeat(ctx, h, "", nil); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("expected ErrLeaseLost for old boot handle, got %v", err)
	}
}

func TestConcurrentPlayVsMiniAppRaceVCAssistantWins(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	mgr := NewManager(NewMemoryBackend(), Config{
		BootID:      "boot-race",
		StartingTTL: 20 * time.Second,
		LeaseTTL:    90 * time.Second,
		Clock:       func() time.Time { return now },
	})
	ctx := context.Background()
	chatID := int64(-100555444)

	// 1) WebApp acquires starting lock first, then /play (vc_assistant) races before WebApp commits.
	webHandle, _, err := mgr.TryAcquireStarting(ctx, AcquireRequest{
		ChatID: chatID,
		Engine: EngineWebApp,
		Track:  TrackSnapshot{TrackID: "web1", Title: "Web Track"},
	})
	if err != nil {
		t.Fatalf("webapp starting acquire failed: %v", err)
	}

	vcHandle, _, err := mgr.TryAcquireStarting(ctx, AcquireRequest{
		ChatID:                chatID,
		Engine:                EngineVCAssistant,
		Track:                 TrackSnapshot{TrackID: "vc1", Title: "VC Track"},
		PreemptStartingWebApp: true,
	})
	if err != nil {
		t.Fatalf("vc_assistant preemption of starting webapp failed: %v", err)
	}

	// Racing WebApp attempt to commit must fail and stay blocked.
	if _, err := mgr.Commit(ctx, webHandle, "", TrackSnapshot{TrackID: "web1"}); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("expected preempted webapp Commit to fail with ErrLeaseLost, got %v", err)
	}

	if _, err := fixtureVCCommit(t, ctx, mgr, vcHandle, "assistant-1", TrackSnapshot{TrackID: "vc1", Title: "VC Track"}); err != nil {
		t.Fatalf("vc_assistant Commit failed: %v", err)
	}

	// 2) Parallel goroutine storm: verify invariant One Group = One Active Engine.
	chatID2 := int64(-100555445)
	var wg sync.WaitGroup
	var vcErr, webErr error
	var vcH, webH *LeaseHandle

	startGate := make(chan struct{})
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-startGate
		vcH, _, vcErr = mgr.TryAcquireStarting(ctx, AcquireRequest{
			ChatID:                chatID2,
			Engine:                EngineVCAssistant,
			Track:                 TrackSnapshot{TrackID: "vc-race"},
			PreemptStartingWebApp: true,
		})
	}()
	go func() {
		defer wg.Done()
		<-startGate
		webH, _, webErr = mgr.TryAcquireStarting(ctx, AcquireRequest{
			ChatID: chatID2,
			Engine: EngineWebApp,
			Track:  TrackSnapshot{TrackID: "web-race"},
		})
	}()
	close(startGate)
	wg.Wait()

	if vcErr != nil {
		t.Fatalf("vc_assistant must always win starting race against webapp, got err=%v (webErr=%v)", vcErr, webErr)
	}
	if _, err := fixtureVCCommit(t, ctx, mgr, vcH, "assistant-1", TrackSnapshot{TrackID: "vc-race"}); err != nil {
		t.Fatalf("vc_assistant commit failed: %v", err)
	}
	if webErr == nil {
		// If webapp ran before preemption, its commit must fail.
		if _, commitErr := mgr.Commit(ctx, webH, "", TrackSnapshot{TrackID: "web-race"}); !errors.Is(commitErr, ErrLeaseLost) {
			t.Fatalf("expected losing webapp commit to fail with ErrLeaseLost, got %v", commitErr)
		}
	}

	_, eff, _ := mgr.Current(ctx, chatID2)
	if eff != EngineVCAssistant {
		t.Fatalf("expected final active engine vc_assistant, got %s", eff)
	}
}

func TestTakeoverFromIdleWebApp(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	mgr := NewManager(NewMemoryBackend(), Config{
		BootID: "boot-takeover",
		Clock:  func() time.Time { return now },
	})
	ctx := context.Background()
	chatID := int64(-100333222)

	webH, _, err := mgr.TryAcquireStarting(ctx, AcquireRequest{ChatID: chatID, Engine: EngineWebApp})
	if err != nil {
		t.Fatal(err)
	}
	activeWeb, err := mgr.Commit(ctx, webH, "", TrackSnapshot{TrackID: "w1", Title: "Web Track"})
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = mgr.TryAcquireStarting(ctx, AcquireRequest{ChatID: chatID, Engine: EngineVCAssistant})
	var conflict *ConflictError
	if !errors.As(err, &conflict) || !errors.Is(err, ErrWebAppActive) || conflict.Current == nil {
		t.Fatalf("expected ErrWebAppActive with snapshot, got %v", err)
	}

	vcH, _, err := mgr.TakeoverFromWebApp(ctx, chatID, activeWeb, TrackSnapshot{TrackID: "v1", Title: "VC Track"})
	if err != nil {
		t.Fatalf("takeover failed: %v", err)
	}
	if _, err := fixtureVCCommit(t, ctx, mgr, vcH, "assistant-1", TrackSnapshot{TrackID: "v1", Title: "VC Track"}); err != nil {
		t.Fatal(err)
	}

	// WebApp's old heartbeat must now fail.
	if _, err := mgr.RenewHeartbeat(ctx, webH, "", nil); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("expected old webapp lease to be rejected after takeover, got %v", err)
	}
}

func fixtureVCCommit(t *testing.T, ctx context.Context, m *Manager, h *LeaseHandle, aid string, tr TrackSnapshot) (*SessionDoc, error) {
	t.Helper()
	if err := m.BeginVCAttempt(ctx, h, aid, 1); err != nil {
		return nil, err
	}
	return m.Commit(ctx, h, aid, tr, 1)
}
