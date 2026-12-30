package web

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/utils"
)

type drainFixtureDriver struct {
	mockVCDriver
	blockChat int64
	entered   chan struct{}
	release   chan struct{}
	fail      atomic.Bool
	stops     atomic.Int32
}

func (d *drainFixtureDriver) Stop(ctx context.Context, _ string, id int64) error {
	d.stops.Add(1)
	if id == d.blockChat && d.entered != nil {
		d.entered <- struct{}{}
		select {
		case <-d.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if id == d.blockChat && d.fail.Load() {
		return errors.New("synthetic stop timeout")
	}
	return nil
}
func fixtureDrainTrack(t *testing.T, name string) *utils.PlayerCache {
	return &utils.PlayerCache{TrackID: name, Name: name, FilePath: repairMediaFixture(t), Duration: 90}
}
func fixtureBeginEmptyTransition(t *testing.T, id int64) (*RoomState, uint64) {
	t.Helper()
	head := room.ChatCache.GetPlayingTrack(id)
	if head == nil || room.ChatCache.RemoveCurrentEntry(id, head.QueueEntryID) == nil {
		t.Fatal("missing synthetic head")
	}
	r := Manager.getOrCreate(nil, id)
	r.mu.Lock()
	r.cancelTrackEndTimerLocked()
	r.isTransitioning = true
	r.transitionID++
	trans := r.transitionID
	r.mu.Unlock()
	return r, trans
}
func fixtureRejectDrainAdds(t *testing.T, id int64) {
	t.Helper()
	entry := fixtureDrainTrack(t, "rejected-fixture")
	another := fixtureDrainTrack(t, "rejected-other")
	for _, result := range []int{
		room.ChatCache.AddSong(id, entry),
		room.ChatCache.AddSongs(id, []*utils.PlayerCache{entry, another}),
		room.ChatCache.AddSongToFront(id, entry),
	} {
		if result != room.QueueAdmissionClosed {
			t.Fatalf("admitted during drain: %v", result)
		}
	}
	if entry.QueueEntryID != "" || another.QueueEntryID != "" || room.ChatCache.GetQueueLength(id) != 0 {
		t.Fatal("rejected enqueue mutated queue or request identity")
	}
}
func TestEmptyDrainNewQueueWinsBeforeAdmission(t *testing.T) {
	const id int64 = -902101
	d := &drainFixtureDriver{}
	auditScope(t, d, id, false)
	first := fixtureDrainTrack(t, "old")
	room.ChatCache.AddSong(id, first)
	if _, err := StartGroupVCPlayback(nil, nil, id, first, 0, false); err != nil {
		t.Fatal(err)
	}
	r, transition := fixtureBeginEmptyTransition(t, id)
	next := fixtureDrainTrack(t, "new")
	if room.ChatCache.AddSong(id, next) != 1 {
		t.Fatal("new occurrence wasn't admitted")
	}
	if err := handleNoSong(nil, id, transition, false); err != nil {
		t.Fatal(err)
	}
	head := room.ChatCache.GetPlayingTrack(id)
	r.mu.Lock()
	status, entry, token := r.Status, r.currentEntryID, r.emptyDrainToken
	r.mu.Unlock()
	if head == nil || head.QueueEntryID != next.QueueEntryID || entry != next.QueueEntryID || status != "playing" || token != 0 {
		t.Fatal("stale empty completion discarded new occurrence")
	}
}

func TestEmptyDrainDelayedAckAndRoomIsolation(t *testing.T) {
	const id int64 = -902102
	const other int64 = -902103
	d := &drainFixtureDriver{blockChat: id, entered: make(chan struct{}, 1), release: make(chan struct{})}
	auditScope(t, d, id, false)
	t.Cleanup(func() { Manager.Stop(nil, other); room.ChatCache.ClearChat(other) })
	old := fixtureDrainTrack(t, "old")
	room.ChatCache.AddSong(id, old)
	if _, err := StartGroupVCPlayback(nil, nil, id, old, 0, false); err != nil {
		t.Fatal(err)
	}
	r, transition := fixtureBeginEmptyTransition(t, id)
	done := make(chan error, 1)
	go func() { done <- handleNoSong(nil, id, transition, false) }()
	select {
	case <-d.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("no fake stop barrier")
	}
	fixtureRejectDrainAdds(t, id)
	r.mu.Lock()
	token, owner := r.emptyDrainToken, r.leaseHandle
	r.mu.Unlock()
	if token == 0 || owner == nil {
		t.Fatal("drain lost ownership")
	}
	otherTrack := fixtureDrainTrack(t, "other-room")
	if room.ChatCache.AddSong(other, otherTrack) != 1 {
		t.Fatal("drain spilled to another room")
	}
	if _, err := StartGroupVCPlayback(nil, nil, other, otherTrack, 0, false); err != nil {
		t.Fatal(err)
	}
	close(d.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("drain never completed")
	}
	fresh := fixtureDrainTrack(t, "after-ack")
	if room.ChatCache.AddSong(id, fresh) != 1 {
		t.Fatal("confirmed cleanup didn't reopen admission")
	}
	if _, err := StartGroupVCPlayback(nil, nil, id, fresh, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := handleNoSong(nil, id, transition, false); err != nil {
		t.Fatal(err)
	}
	for _, v := range []struct {
		id   int64
		want string
	}{{id, fresh.QueueEntryID}, {other, otherTrack.QueueEntryID}} {
		h := room.ChatCache.GetPlayingTrack(v.id)
		if h == nil || h.QueueEntryID != v.want {
			t.Fatal("late stale completion discarded current queue")
		}
	}
	// A late duplicate release token cannot reopen a newer drain.
	if room.ChatCache.EndEmptyDrain(id, token) {
		t.Fatal("old drain token accepted")
	}
	d.blockChat = 0 // no further barrier in synthetic cleanup
}

func TestEmptyDrainUnknownStopKeepsAdmissionClosed(t *testing.T) {
	const id int64 = -902104
	d := &drainFixtureDriver{blockChat: id}
	auditScope(t, d, id, false)
	old := fixtureDrainTrack(t, "old")
	room.ChatCache.AddSong(id, old)
	if _, err := StartGroupVCPlayback(nil, nil, id, old, 0, false); err != nil {
		t.Fatal(err)
	}
	r, transition := fixtureBeginEmptyTransition(t, id)
	d.fail.Store(true)
	if err := handleNoSong(nil, id, transition, false); !errors.Is(err, session.ErrVCCleanupPending) {
		t.Fatalf("uncertainty not reported: %v", err)
	}
	r.mu.Lock()
	token, owner, st := r.emptyDrainToken, r.leaseHandle, r.Status
	r.mu.Unlock()
	if token == 0 || owner == nil || st != "stopping" {
		t.Fatal("unknown teardown discarded owner")
	}
	fixtureRejectDrainAdds(t, id)
	d.fail.Store(false)
	if !Manager.Stop(nil, id) {
		t.Fatal("confirmed retry didn't complete")
	}
	if room.ChatCache.AddSong(id, fixtureDrainTrack(t, "new")) != 1 {
		t.Fatal("queue did not reopen")
	}
}

type drainReleaseFailBackend struct {
	session.Backend
	fail atomic.Bool
}

func (b *drainReleaseFailBackend) ReleaseLease(ctx context.Context, id int64, token string, now time.Time) error {
	if b.fail.Load() {
		return errors.New("synthetic lease release outage")
	}
	return b.Backend.ReleaseLease(ctx, id, token, now)
}
func TestEmptyDrainReleaseFailureKeepsExactRetry(t *testing.T) {
	const id int64 = -902105
	d := &drainFixtureDriver{}
	auditScope(t, d, id, false)
	b := &drainReleaseFailBackend{Backend: session.NewMemoryBackend()}
	m := session.NewManager(b, session.Config{BootID: "fixture"})
	restore := session.SetDefault(m)
	defer restore()
	old := fixtureDrainTrack(t, "old")
	room.ChatCache.AddSong(id, old)
	if _, err := StartGroupVCPlayback(nil, nil, id, old, 0, false); err != nil {
		t.Fatal(err)
	}
	r, transition := fixtureBeginEmptyTransition(t, id)
	b.fail.Store(true)
	if err := handleNoSong(nil, id, transition, false); !errors.Is(err, session.ErrVCCleanupPending) {
		t.Fatalf("release uncertainty not reported: %v", err)
	}
	fixtureRejectDrainAdds(t, id)
	r.mu.Lock()
	confirmed, owner := r.emptyDrainTransportConfirmed, r.leaseHandle
	r.mu.Unlock()
	if !confirmed || owner == nil {
		t.Fatal("acknowledged stop lost exact lease for retry")
	}
	b.fail.Store(false)
	if !Manager.Stop(nil, id) {
		t.Fatal("release retry didn't complete")
	}
	if d.stops.Load() != 1 {
		t.Fatal("duplicate physical stop on acknowledged cleanup")
	}
	if room.ChatCache.AddSong(id, fixtureDrainTrack(t, "new")) != 1 {
		t.Fatal("queue did not reopen")
	}
}

func TestEmptyDrainInitialGroupChoicePreserved(t *testing.T) {
	const id int64 = -902106
	d := &drainFixtureDriver{}
	mgr := auditScope(t, d, id, false)
	// The initial group start failed before an engine was installed.
	r := Manager.getOrCreate(nil, id)
	r.mu.Lock()
	r.isTransitioning = true
	r.transitionID++
	transition := r.transitionID
	r.mu.Unlock()
	track := fixtureDrainTrack(t, "fictional-next")
	if room.ChatCache.AddSong(id, track) != 1 {
		t.Fatal("new occurrence not admitted")
	}
	if err := handleNoSong(nil, id, transition, true); err != nil {
		t.Fatal(err)
	}
	if _, eng, err := mgr.Current(context.Background(), id); err != nil || eng != session.EngineVCAssistant {
		t.Fatalf("initial group continuation changed engine: %v %v", eng, err)
	}
}

// Another existing transport mutation must also reserve admission while waiting
// for the bridge. The natural end must not clear a room during a handoff.
func TestEmptyDrainDoesNotRaceHandoffAdmission(t *testing.T) {
	const id int64 = -902107
	d := &drainFixtureDriver{blockChat: id, entered: make(chan struct{}, 1), release: make(chan struct{})}
	mgr := auditScope(t, d, id, false)
	track := fixtureDrainTrack(t, "fixture-handoff")
	room.ChatCache.AddSong(id, track)
	if _, err := StartGroupVCPlayback(nil, nil, id, track, 0, false); err != nil {
		t.Fatal(err)
	}
	r := Manager.getOrCreate(nil, id)
	r.mu.Lock()
	owner, gen := r.leaseHandle, r.playbackGen
	r.mu.Unlock()
	done := make(chan bool, 1)
	go func() { done <- handoffToMiniAppOwned(nil, id, owner, gen) }()
	select {
	case <-d.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("handoff did not enter fake transport")
	}
	if err := playNextForOwnedTrack(nil, id, track.TrackID, owner, gen); err != nil {
		t.Fatal(err)
	}
	if h := room.ChatCache.GetPlayingTrack(id); h == nil || h.QueueEntryID != track.QueueEntryID {
		t.Fatal("natural callback cleared queue during handoff")
	}
	close(d.release)
	select {
	case ok := <-done:
		if !ok {
			t.Fatal("confirmed handoff failed")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("handoff hung")
	}
	if _, engine, err := mgr.Current(context.Background(), id); err != nil || engine != session.EngineWebApp {
		t.Fatalf("handoff didn't retain one engine: %s %v", engine, err)
	}
}
