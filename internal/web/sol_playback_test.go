package web

import (
	"context"
	"errors"
	"testing"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/utils"
)

func auditScope(t *testing.T, driver assistant.Driver, id int64, fallback bool) *session.Manager {
	t.Helper()
	mgr, _ := setupDualTestEnv(t, driver)
	old := config.VCAllowWebAppFallback
	config.VCAllowWebAppFallback = fallback
	oldDL, oldVC := trackDownloader, vcTrackDownloader
	trackDownloader = func(*utils.PlayerCache, *td.Client) (string, error) { return "", errors.New("synthetic unavailable") }
	vcTrackDownloader = trackDownloader
	t.Cleanup(func() {
		Manager.Stop(nil, id)
		room.ChatCache.ClearChat(id)
		config.VCAllowWebAppFallback = old
		trackDownloader = oldDL
		vcTrackDownloader = oldVC
	})
	room.ChatCache.SetAutoplay(id, false)
	return mgr
}

func TestCrosscheckAmbiguousStartNoAlternativePlayback(t *testing.T) {
	const id int64 = -900001
	d := &mockVCDriver{playErr: context.DeadlineExceeded}
	mgr := auditScope(t, d, id, true)
	track := &utils.PlayerCache{TrackID: "fixture", FilePath: repairMediaFixture(t), Duration: 90}
	room.ChatCache.AddSong(id, track)
	result, err := StartGroupVCPlayback(nil, nil, id, track, 0, false)
	_, engine, e := mgr.Current(context.Background(), id)
	if e != nil {
		t.Fatal(e)
	}
	if engine == session.EngineWebApp || (err == nil && result != nil && result.Outcome == OutcomeFallbackWebApp) {
		t.Fatalf("fallback proceeded after ambiguous start; result=%+v err=%v engine=%s stop=%d leave=%d", result, err, engine, d.stopCalls, d.leaveCalls)
	}
}

func TestCrosscheckDeniedConcurrentStartCannotInvalidateWinner(t *testing.T) {
	const id int64 = -900002
	entered, release := make(chan struct{}), make(chan struct{})
	d := &mockVCDriver{playFn: func(assistant.PlayRequest) error { close(entered); <-release; return nil }}
	mgr := auditScope(t, d, id, false)
	track := &utils.PlayerCache{TrackID: "fixture", FilePath: repairMediaFixture(t), Duration: 90}
	room.ChatCache.AddSong(id, track)
	first := make(chan error, 1)
	go func() { _, err := StartGroupVCPlayback(nil, nil, id, track, 0, false); first <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first didn't enter driver")
	}
	_, secondErr := StartGroupVCPlayback(nil, nil, id, track, 0, false)
	close(release)
	var firstErr error
	select {
	case firstErr = <-first:
	case <-time.After(time.Second):
		t.Fatal("first did not complete")
	}
	_, engine, e := mgr.Current(context.Background(), id)
	if firstErr != nil || secondErr == nil || e != nil || engine != session.EngineVCAssistant {
		t.Fatalf("first=%v second=%v engine=%v readErr=%v stop=%d leave=%d", firstErr, secondErr, engine, e, d.stopCalls, d.leaveCalls)
	}
}

func TestCrosscheckFailedColdWebAppLeaseAllowsNext(t *testing.T) {
	const id int64 = 900003
	mgr := auditScope(t, &mockVCDriver{}, id, false)
	bad := &utils.PlayerCache{TrackID: "bad", Duration: 90}
	good := &utils.PlayerCache{TrackID: "good", FilePath: repairMediaFixture(t), Duration: 90}
	room.ChatCache.AddSong(id, bad)
	room.ChatCache.AddSong(id, good)
	err := PlayTrackWithMessage(nil, nil, id, bad)
	r := Manager.getOrCreate(nil, id)
	r.mu.Lock()
	status := r.Status
	current := r.currentTrackID
	r.mu.Unlock()
	_, engine, e := mgr.Current(context.Background(), id)
	if err != nil || engine != session.EngineWebApp || status != "playing" || current != "good" || e != nil {
		t.Fatalf("start=%v engine=%v room=%s current=%s lease_read=%v", err, engine, status, current, e)
	}
}

func TestCrosscheckDuplicateCatalogFailureDoesNotConsumeNextEntry(t *testing.T) {
	const id int64 = -900004
	auditScope(t, &mockVCDriver{}, id, false)
	p := repairMediaFixture(t)
	for _, track := range []*utils.PlayerCache{
		{TrackID: "same", Name: "entry 1", FilePath: p, Duration: 90},
		{TrackID: "same", Name: "entry 2", FilePath: p, Duration: 90},
		{TrackID: "after", Name: "entry 3", FilePath: p, Duration: 90},
	} {
		room.ChatCache.AddSong(id, track)
	}
	if err := AdvanceFailed(nil, id, "same"); err != nil {
		t.Fatal(err)
	}
	before := room.ChatCache.GetPlayingTrack(id)
	if before == nil || before.Name != "entry 2" {
		t.Fatalf("first callback did not advance correctly: %+v", before)
	}
	if err := AdvanceFailed(nil, id, "same"); err != nil {
		t.Fatal(err)
	}
	after := room.ChatCache.GetPlayingTrack(id)
	if after == nil || after.Name != "entry 2" {
		t.Fatalf("replayed callback consumed second entry: %+v", after)
	}
}

// Failed teardown retains the exact persisted attempt; a new Go manager
// cannot treat starting TTL expiration as proof of transport exit.
func TestSOLUncertainStartAndTruthfulStop(t *testing.T) {
	const id int64 = -900005
	drv := &repairStopDriver{mockVCDriver: mockVCDriver{playErr: context.DeadlineExceeded}, fail: true}
	mgr := auditScope(t, drv, id, true)
	tr := &utils.PlayerCache{TrackID: "fixture", FilePath: repairMediaFixture(t), Duration: 90}
	room.ChatCache.AddSong(id, tr)
	_, err := StartGroupVCPlayback(nil, nil, id, tr, 0, false)
	if !errors.Is(err, session.ErrVCCleanupPending) {
		t.Fatalf("pending start=%v", err)
	}
	doc, engine, err := mgr.Current(context.Background(), id)
	if err != nil || doc == nil || !doc.VCAttemptPending || doc.AttemptAssistant == "" || engine != session.EngineVCAssistant {
		t.Fatalf("uncertain attempt was not durably recorded")
	}
	if StopPlayback(nil, id) {
		t.Fatal("failed stop reported success")
	}
	if _, _, err = mgr.TryAcquireStarting(context.Background(), session.AcquireRequest{ChatID: id, Engine: session.EngineWebApp}); err == nil {
		t.Fatal("alternate engine admitted")
	}
	drv.fail = false
	if !StopPlayback(nil, id) {
		t.Fatal("confirmed stop not reported")
	}
	_, engine, err = mgr.Current(context.Background(), id)
	if err != nil || engine != session.EngineNone {
		t.Fatalf("confirmed cleanup not released: %v %v", engine, err)
	}
}
func TestSOLQueueOccurrence(t *testing.T) {
	const id int64 = -900006
	auditScope(t, &mockVCDriver{}, id, false)
	p := repairMediaFixture(t)
	a := &utils.PlayerCache{TrackID: "same", Name: "first", FilePath: p, Duration: 90}
	b := &utils.PlayerCache{TrackID: "same", Name: "second", FilePath: p, Duration: 90}
	c := &utils.PlayerCache{TrackID: "other", Name: "third", FilePath: p, Duration: 90}
	for _, x := range []*utils.PlayerCache{a, b, c} {
		room.ChatCache.AddSong(id, x)
	}
	if a.QueueEntryID == "" || a.QueueEntryID == b.QueueEntryID {
		t.Fatal("occurrences are not distinct")
	}
	if err := AdvanceFailedEntry(nil, id, a); err != nil {
		t.Fatal(err)
	}
	if err := AdvanceFailedEntry(nil, id, a); err != nil {
		t.Fatal(err)
	}
	if h := room.ChatCache.GetPlayingTrack(id); h == nil || h.QueueEntryID != b.QueueEntryID {
		t.Fatal("duplicate callback removed later occurrence")
	}
	// A pre-start stale terminal notification cannot remove a successfully playing occurrence.
	if err := AdvanceFailedEntry(nil, id, b); err != nil {
		t.Fatal(err)
	}
	if h := room.ChatCache.GetPlayingTrack(id); h == nil || h.QueueEntryID != b.QueueEntryID {
		t.Fatal("playing occurrence was removed by stale pre-start result")
	}
	if err := PlayNext(nil, id); err != nil {
		t.Fatal(err)
	}
	if h := room.ChatCache.GetPlayingTrack(id); h == nil || h.QueueEntryID != c.QueueEntryID {
		t.Fatal("explicit next did not advance")
	}
}

// Exercise the mutation boundary directly. A stale pre-start callback may
// already have passed its caller-side observation while this occurrence started.
func TestAtomicLateStartFailureCannotRemovePlayingOccurrence(t *testing.T) {
	for i, status := range []string{"playing", "paused"} {
		t.Run(status, func(t *testing.T) {
			id := int64(-910020 - i)
			auditScope(t, &mockVCDriver{}, id, false)
			p := repairMediaFixture(t)
			first := &utils.PlayerCache{TrackID: "fixture-A", Name: "first", FilePath: p, Duration: 90}
			next := &utils.PlayerCache{TrackID: "fixture-B", Name: "next", FilePath: p, Duration: 90}
			room.ChatCache.AddSong(id, first)
			room.ChatCache.AddSong(id, next)
			h := room.ChatCache.GetPlayingTrack(id)
			if h == nil || h.QueueEntryID == "" { t.Fatal("missing fixture head identity") }
			r := Manager.getOrCreate(nil, id)
			r.mu.Lock()
			r.Status, r.currentTrackID, r.currentEntryID = status, h.TrackID, h.QueueEntryID
			r.mu.Unlock()
			if err := advancePlayback(nil, id, h.TrackID, nil, 0, nil, false, h.QueueEntryID); err != nil { t.Fatal(err) }
			got := room.ChatCache.GetPlayingTrack(id)
			if got == nil || got.QueueEntryID != h.QueueEntryID { t.Fatal("late failure removed acknowledged playback") }
			r.mu.Lock()
			gotStatus, gotEntry := r.Status, r.currentEntryID
			r.mu.Unlock()
			if gotStatus != status || gotEntry != h.QueueEntryID { t.Fatal("late failure mutated acknowledged room state") }
		})
	}
}
