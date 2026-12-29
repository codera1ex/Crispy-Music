package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/utils"
)

var repairDirs = map[*testing.T]string{}

// Synthetic silence; never open an external provider or user media.
func repairMediaFixture(t *testing.T) string {
	t.Helper()
	dir := repairDirs[t]
	if dir == "" {
		dir = t.TempDir()
		old := config.DownloadsDir
		config.DownloadsDir = dir
		repairDirs[t] = dir
		t.Cleanup(func() { config.DownloadsDir = old; delete(repairDirs, t) })
	}
	p := filepath.Join(dir, "silence.pcm")
	if err := os.WriteFile(p, make([]byte, 640), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRepairResumeKeepsClock(t *testing.T) {
	const id int64 = 815012
	setupDualTestEnv(t, &mockVCDriver{})
	r := Manager.getOrCreate(nil, id)
	r.mu.Lock()
	r.Status = "playing"
	r.Position = 4
	r.ServerTime = time.Now().Add(-15 * time.Second).UnixMilli()
	clock := r.ServerTime
	r.mu.Unlock()
	got, err := Manager.Resume(nil, id)
	if err != nil || got < 18.9 || r.ServerTime != clock {
		t.Fatalf("resume position %v err %v", got, err)
	}
}
func TestRepairFailedHeadAndManualSkipIgnoreLoop(t *testing.T) {
	for i, manual := range []bool{false, true} {
		id := int64(815030 + i)
		setupDualTestEnv(t, &mockVCDriver{})
		p := repairMediaFixture(t)
		for _, key := range []string{"A", "B", "C"} {
			room.ChatCache.AddSong(id, &utils.PlayerCache{TrackID: key, FilePath: p, Duration: 60})
		}
		room.ChatCache.SetLoopCount(id, 2)
		var err error
		if manual {
			err = PlayNext(nil, id)
		} else {
			err = AdvanceFailed(nil, id, "A")
			if err == nil {
				err = AdvanceFailed(nil, id, "A")
			}
		}
		if err != nil {
			t.Fatal(err)
		}
		if h := room.ChatCache.GetPlayingTrack(id); h == nil || h.TrackID != "B" {
			t.Fatalf("head=%v", h)
		}
		Manager.Stop(nil, id)
	}
}
func TestRepairMissingAudioNeverCommitsPlaying(t *testing.T) {
	const id int64 = 815035
	mgr, _ := setupDualTestEnv(t, &mockVCDriver{})
	path := filepath.Join(filepath.Dir(repairMediaFixture(t)), "absent.pcm")
	song := &utils.PlayerCache{TrackID: "absent", Duration: 60, FilePath: path}
	room.ChatCache.AddSong(id, song)
	if err := PlayTrackWithMessage(nil, nil, id, song); err == nil {
		t.Fatal("missing file accepted")
	}
	_, engine, err := mgr.Current(context.Background(), id)
	if err != nil || engine != session.EngineNone {
		t.Fatalf("engine=%s %v", engine, err)
	}
	r := Manager.getOrCreate(nil, id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.Status == "playing" || r.Status == "loading" {
		t.Fatalf("status=%s", r.Status)
	}
}

type repairStopDriver struct {
	mockVCDriver
	fail bool
}

func (d *repairStopDriver) Stop(context.Context, string, int64) error {
	if d.fail {
		return errors.New("temporary timeout")
	}
	return nil
}
func TestRepairStopRetainsOwnershipUntilConfirmed(t *testing.T) {
	const id int64 = -815040
	ctx := context.Background()
	drv := &repairStopDriver{fail: true}
	mgr, _ := setupDualTestEnv(t, drv)
	h, _, err := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: id, Engine: session.EngineVCAssistant})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fixtureWebVCCommit(t, ctx, mgr, h, "assistant-1", session.TrackSnapshot{TrackID: "x"}, 2); err != nil {
		t.Fatal(err)
	}
	r := Manager.getOrCreate(nil, id)
	r.mu.Lock()
	r.activeEngine, r.leaseHandle, r.assistantID, r.Status, r.playbackGen = session.EngineVCAssistant, h, "assistant-1", "playing", 2
	r.mu.Unlock()
	Manager.Stop(nil, id)
	if r.Status != "stopping" || r.leaseHandle != h {
		t.Fatal("lost call on uncertain stop")
	}
	drv.fail = false
	Manager.Stop(nil, id)
	if r.Status != "stopped" || r.leaseHandle != nil {
		t.Fatal("did not clear confirmed stop")
	}
}
func TestRepairMoodRequiresStartedGeneration(t *testing.T) {
	const id int64 = 815046
	r := Manager.getOrCreate(nil, id)
	r.mu.Lock()
	r.playbackGen, r.currentTrackID, r.Status = 5, "A", "playing"
	r.mu.Unlock()
	if SetMoodSequenceIfPlaying(nil, id, "A", 4, nil) || SetMoodSequenceIfPlaying(nil, id, "B", 5, nil) {
		t.Fatal("stale mood mutated room")
	}
	if !SetMoodSequenceIfPlaying(nil, id, "A", 5, nil) {
		t.Fatal("current mood rejected")
	}
	room.ChatCache.ClearChat(id)
}
func TestRepairLeaseLossAfterTrackChanges(t *testing.T) {
	const id int64 = -815060
	ctx := context.Background()
	d := &mockVCDriver{}
	setupDualTestEnv(t, d)
	mgr := session.NewManager(session.NewMemoryBackend(), session.Config{BootID: "test-lease", LeaseTTL: 180 * time.Millisecond})
	t.Cleanup(session.SetDefault(mgr))
	p := repairMediaFixture(t)
	for _, key := range []string{"X", "Y"} {
		room.ChatCache.AddSong(id, &utils.PlayerCache{TrackID: key, FilePath: p, Duration: 60})
	}
	if _, err := StartGroupVCPlayback(nil, nil, id, room.ChatCache.GetPlayingTrack(id), 1, false); err != nil {
		t.Fatal(err)
	}
	if err := PlayNext(nil, id); err != nil {
		t.Fatal(err)
	}
	r := Manager.getOrCreate(nil, id)
	r.mu.Lock()
	if r.currentTrackID != "Y" || !r.vcStreamActive {
		t.Fatal("Y not active")
	}
	r.mu.Unlock()
	if err := mgr.ForceStop(ctx, id); !errors.Is(err, session.ErrVCCleanupPending) {
		t.Fatalf("force idle must not clear transport: %v", err)
	}
	doc, _, err := mgr.Current(ctx, id)
	if err != nil || doc.VCTransportState != session.VCActive {
		t.Fatalf("lost durable successor: %v %v", doc, err)
	}
	if err = mgr.ClearVCAttempt(ctx, r.leaseHandle, doc.AttemptGeneration-1); !errors.Is(err, session.ErrLeaseLost) {
		t.Fatalf("stale ack cleared successor: %v", err)
	}
	if !Manager.Stop(nil, id) {
		t.Fatal("confirmed current generation stop failed")
	}
	if _, _, err = mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: id, Engine: session.EngineWebApp}); err != nil {
		t.Fatal("handoff after confirmed exit failed", err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		stopped := r.Status == "stopped" && !r.vcStreamActive
		r.mu.Unlock()
		if stopped {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("active VC survived lease loss")
}
func TestRepairConcurrentFakeVCGroups(t *testing.T) {
	for _, n := range []int{2, 3, 10, 12, 48} {
		setupDualTestEnv(t, &mockVCDriver{})
		path := repairMediaFixture(t)
		ids := make([]int64, n)
		results := make(chan error, n)
		for i := range n {
			ids[i] = -815100 - int64(n*100+i)
			id := ids[i]
			song := &utils.PlayerCache{TrackID: "synthetic", FilePath: path, Duration: 60}
			room.ChatCache.AddSong(id, song)
			go func() {
				res, err := StartGroupVCPlayback(nil, nil, id, song, 1, false)
				if err == nil && (res == nil || res.Outcome != OutcomeStartedVCAssistant) {
					err = errors.New("unexpected start outcome")
				}
				results <- err
			}()
		}
		for range n {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		for _, id := range ids {
			r := Manager.getOrCreate(nil, id)
			r.mu.Lock()
			active := r.vcStreamActive && r.Status == "playing"
			r.mu.Unlock()
			if !active {
				t.Fatalf("not active: %d", id)
			}
			Manager.Stop(nil, id)
		}
	}
}

type repairFenceDriver struct {
	mockVCDriver
	seen [][3]any
}

func (d *repairFenceDriver) Play(ctx context.Context, req assistant.PlayRequest) error {
	token, version, gen, ok := assistant.PlaybackFence(ctx)
	if !ok {
		return errors.New("missing fixture fence")
	}
	d.seen = append(d.seen, [3]any{token, version, gen})
	if len(d.seen) == 1 {
		return &assistant.BridgeError{Code: "STALE_PLAYBACK", Message: "synthetic stale response", StatusCode: 409}
	}
	return nil
}
func TestRepairStaleBridgeReplaysOnlyIdenticalOwnedFence(t *testing.T) {
	for i, owned := range []bool{true, false} {
		ctx := context.Background()
		id := int64(-815250 - i)
		drv := &repairFenceDriver{}
		mgr, pool := setupDualTestEnv(t, drv)
		h, _, err := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: id, Engine: session.EngineVCAssistant})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = fixtureWebVCCommit(t, ctx, mgr, h, "vc-1", session.TrackSnapshot{TrackID: "synthetic"}, 4); err != nil {
			t.Fatal(err)
		}
		r := Manager.getOrCreate(nil, id)
		r.mu.Lock()
		r.playbackGen = 4
		r.mu.Unlock()
		tok := h.LeaseToken
		if !owned {
			tok = "different-owner"
		}
		_, err = playVCWithInviteRecovery(assistant.WithPlaybackFence(ctx, tok, h.Version, 4), nil, pool, assistant.PlayRequest{ChatID: id, TrackID: "synthetic"})
		if owned && (err != nil || len(drv.seen) != 2 || drv.seen[0] != drv.seen[1]) {
			t.Fatal("owned fence changed or not replayed", err, len(drv.seen))
		}
		if !owned && (err == nil || len(drv.seen) != 0) {
			t.Fatal("foreign owner adopted", err, len(drv.seen))
		}
	}
}
func TestRepairInitialGroupFailureStartsNextInVoice(t *testing.T) {
	const id int64 = -815077
	setupDualTestEnv(t, &mockVCDriver{})
	p := repairMediaFixture(t)
	for _, k := range []string{"failed", "next", "later"} {
		room.ChatCache.AddSong(id, &utils.PlayerCache{TrackID: k, Duration: 60, FilePath: p})
	}
	if err := AdvanceFailed(nil, id, "failed"); err != nil {
		t.Fatal(err)
	}
	r := Manager.getOrCreate(nil, id)
	r.mu.Lock()
	ok := r.currentTrackID == "next" && r.vcStreamActive && r.activeEngine == session.EngineVCAssistant
	r.mu.Unlock()
	if !ok {
		t.Fatal("failed group request silently started a web room or skipped next entry")
	}
	Manager.Stop(nil, id)
}
