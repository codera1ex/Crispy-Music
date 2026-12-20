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
