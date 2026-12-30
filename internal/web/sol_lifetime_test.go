package web

import (
	"context"
	"errors"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/utils"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type failStopIntent struct {
	session.Backend
	fail atomic.Bool
}

func (b *failStopIntent) PrepareVCStop(ctx context.Context, id int64, token, aid string, version int64, gen uint64) error {
	if b.fail.Load() {
		return errors.New("synthetic durable stop write unavailable")
	}
	return b.Backend.PrepareVCStop(ctx, id, token, aid, version, gen)
}
func TestSOLStopIntentFailureAndRestartReconciliation(t *testing.T) {
	const id int64 = -90111
	d := &mockVCDriver{}
	auditScope(t, d, id, false)
	b := &failStopIntent{Backend: session.NewMemoryBackend()}
	clock := time.Now()
	cfg := session.Config{BootID: "fixture-original", LeaseTTL: time.Second, Clock: func() time.Time { return clock }}
	mgr := session.NewManager(b, cfg)
	restore := session.SetDefault(mgr)
	defer restore()
	t.Cleanup(func() { room.ChatCache.ClearChat(id) })
	song := &utils.PlayerCache{TrackID: "fixture", FilePath: repairMediaFixture(t), Duration: 90}
	room.ChatCache.AddSong(id, song)
	if _, err := StartGroupVCPlayback(nil, nil, id, song, 0, false); err != nil {
		t.Fatal(err)
	}
	r := Manager.getOrCreate(nil, id)
	r.mu.Lock()
	r.stopLeaseHeartbeatLocked()
	r.mu.Unlock()
	b.fail.Store(true)
	if Manager.Stop(nil, id) {
		t.Fatal("false stop success")
	}
	d.mu.Lock()
	calls := d.stopCalls
	d.mu.Unlock()
	if calls != 0 {
		t.Fatal("driver called despite journal failure")
	}
	clock = clock.Add(3 * time.Second)
	cfg.BootID = "fixture-restarted"
	mgr = session.NewManager(b, cfg)
	undo := session.SetDefault(mgr)
	defer undo()
	if n, err := mgr.RecoverStaleBootLocks(context.Background()); err != nil || n != 0 {
		t.Fatalf("released ownership: %d %v", n, err)
	}
	if _, _, err := mgr.TryAcquireStarting(context.Background(), session.AcquireRequest{ChatID: id, Engine: session.EngineWebApp}); err == nil {
		t.Fatal("admitted alternate engine")
	}
	// An unresolved persisted attempt must not accept a new group request.
	before := room.ChatCache.GetQueueLength(id)
	if proceed, err := PrepareGroupCommandPlay(nil, nil, id, "fixture-next"); proceed || !errors.Is(err, session.ErrVCCleanupPending) {
		t.Fatalf("stale queue admitted: %v %v", proceed, err)
	}
	if room.ChatCache.GetQueueLength(id) != before {
		t.Fatal("guard modified existing queue")
	}
	// Fresh local manager/operator stop uses persisted fenced identity, not new generation.
	restarted := &RoomPlayerManager{rooms: make(map[int64]*RoomState)}
	b.fail.Store(false)
	if !restarted.Stop(nil, id) {
		t.Fatal("exact operator reconciliation failed")
	}
	if _, _, err := mgr.TryAcquireStarting(context.Background(), session.AcquireRequest{ChatID: id, Engine: session.EngineWebApp}); err != nil {
		t.Fatal(err)
	}
}
func TestSOLUnknownDurationVCDenied(t *testing.T) {
	const id int64 = -90112
	d := &mockVCDriver{}
	mgr := auditScope(t, d, id, false)
	path := filepath.Join(t.TempDir(), "invalid-fixture.pcm")
	if err := os.WriteFile(path, []byte("fictional bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	tr := &utils.PlayerCache{TrackID: "unknown", FilePath: path, Duration: 0}
	room.ChatCache.AddSong(id, tr)
	if _, err := StartGroupVCPlayback(nil, nil, id, tr, 0, false); !errors.Is(err, ErrVCUnknownDuration) {
		t.Fatalf("want explicit unknown duration: %v", err)
	}
	d.mu.Lock()
	n := len(d.playCalls)
	d.mu.Unlock()
	if n != 0 {
		t.Fatal("unbounded voice playback started")
	}
	if _, eff, err := mgr.Current(context.Background(), id); err != nil || eff != session.EngineNone {
		t.Fatalf("unsupported track held ownership: %s %v", eff, err)
	}
}
