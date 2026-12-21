package web

import (
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/utils"
)

func TestSeekRejectsOldEndTimer(t *testing.T) {
	const chatID int64 = -9172001
	r := Manager.getOrCreate(nil, chatID)
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "track", Duration: 3600})
	t.Cleanup(func() { Manager.Stop(nil, chatID); room.ChatCache.ClearChat(chatID) })
	r.mu.Lock()
	r.Status, r.activeEngine, r.currentTrackID, r.playbackGen = "playing", session.EngineWebApp, "track", 1
	r.ServerTime = time.Now().UnixMilli()
	r.scheduleTrackEndTimerLocked(3600, 0)
	old := r.trackTimerGen
	r.mu.Unlock()
	if _, err := Manager.SeekRoom(nil, chatID, 120); err != nil {
		t.Fatal(err)
	}
	if err := playNextForPlayback(nil, chatID, "track", nil, 1, &old); err != nil {
		t.Fatal(err)
	}
	if track := room.ChatCache.GetPlayingTrack(chatID); track == nil || track.TrackID != "track" {
		t.Fatal("old timer advanced playback after seek")
	}
}

func TestLoopCompletionDeduplicatedPerInstance(t *testing.T) {
	const chatID int64 = -9172002
	r := Manager.getOrCreate(nil, chatID)
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "loop", Loop: 2})
	t.Cleanup(func() { Manager.Stop(nil, chatID); room.ChatCache.ClearChat(chatID) })
	r.mu.Lock()
	r.Status, r.currentTrackID, r.playbackGen = "playing", "loop", 7
	r.hasFinishedGen, r.lastFinishedGen = true, 7
	r.mu.Unlock()
	if err := playNextForOwnedTrack(nil, chatID, "loop", nil, 7); err != nil {
		t.Fatal(err)
	}
	if got := room.ChatCache.GetLoopCount(chatID); got != 2 {
		t.Fatalf("duplicate consumed loop: %d", got)
	}
}

func TestStopPreservesChatHistoryAndCooldown(t *testing.T) {
	const chatID int64 = -9172003
	t.Cleanup(func() { room.ChatCache.ClearChat(chatID) })
	room.ChatCache.AddChatMessage(chatID, &room.ChatMessage{ID: "message"})
	room.ChatCache.CheckAndSetCooldown(chatID, 42, true, 60)
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "track"})
	Manager.Stop(nil, chatID)
	if len(room.ChatCache.GetChatHistory(chatID)) != 1 || room.ChatCache.GetQueueLength(chatID) != 0 {
		t.Fatal("stop did not preserve chat while clearing playback")
	}
	if allowed, _ := room.ChatCache.CheckAndSetCooldown(chatID, 42, true, 60); allowed {
		t.Fatal("stop cleared the chat cooldown")
	}
}

func TestDelayedPauseAtTrackEndAdvancesInsteadOfStranding(t *testing.T) {
	const chatID int64 = -9172004
	r := Manager.getOrCreate(nil, chatID)
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "short", Duration: 10})
	t.Cleanup(func() { Manager.Stop(nil, chatID); room.ChatCache.ClearChat(chatID) })
	r.mu.Lock()
	r.Status, r.Position, r.ServerTime = "playing", 9, time.Now().Add(-2*time.Second).UnixMilli()
	r.activeEngine, r.currentTrackID, r.playbackGen = session.EngineNone, "short", r.playbackGen+1
	r.mu.Unlock()
	pos, err := Manager.Pause(nil, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if pos < 0 || pos > 10 {
		t.Fatalf("position was not clamped: %v", pos)
	}
	r.mu.Lock()
	status, current := r.Status, r.currentTrackID
	r.mu.Unlock()
	if status == "paused" && current == "short" {
		t.Fatal("completed track was stranded in paused state")
	}
}

func TestIdleRoomCleanupPreservesActiveRoomsAndBoundsChurn(t *testing.T) {
	m := &RoomPlayerManager{rooms: make(map[int64]*RoomState)}
	previousHub := HubInstance
	t.Cleanup(func() { HubInstance = previousHub })
	HubInstance = &Hub{clients: make(map[int64][]*Client)}
	now := time.Now()
	for id := int64(1); id <= 14; id++ {
		r := &RoomState{RoomID: id, Status: "stopped"}
		r.lastAccessUnixNano.Store(now.Add(-time.Hour).UnixNano())
		m.rooms[id] = r
	}
	recent := m.rooms[14]
	recent.lastAccessUnixNano.Store(now.Add(-time.Minute).UnixNano())
	playing := m.rooms[1]
	playing.Status = "playing"
	paused := m.rooms[2]
	paused.Status = "paused"
	leased := m.rooms[3]
	leased.activeEngine = session.EngineVCAssistant
	leased.leaseHandle = &session.LeaseHandle{LeaseToken: "active"}
	connected := m.rooms[4]
	HubInstance.clients[4] = []*Client{{RoomID: 4, UserID: 99}}
	if evicted := m.pruneIdleRooms(now, 30*time.Minute); evicted != 9 {
		t.Fatalf("evicted %d rooms, want 9", evicted)
	}
	if len(m.rooms) != 5 || m.rooms[1] != playing || m.rooms[2] != paused || m.rooms[3] != leased || m.rooms[4] != connected || m.rooms[14] != recent {
		t.Fatalf("cleanup removed active room state: %#v", m.rooms)
	}
}
