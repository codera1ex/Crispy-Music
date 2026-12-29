/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"testing"

	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/utils"
)

func TestPlayNextForTrackDoesNotStopOnManualSkipWithQueuedTrack(t *testing.T) {
	const chatID int64 = -1007788990
	room.ChatCache.ClearChat(chatID)
	defer room.ChatCache.ClearChat(chatID)

	room.ChatCache.AddSong(chatID, &utils.PlayerCache{
		TrackID:  "trk-1",
		Name:     "Current Song",
		FilePath: repairMediaFixture(t),
		Duration: 180,
	})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{
		TrackID:  "trk-2",
		Name:     "Next Queued Song",
		FilePath: repairMediaFixture(t),
		Duration: 200,
	})

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.currentTrackID = "trk-1"
	activeRoom.Status = "playing"
	activeRoom.handoverPending = true
	activeRoom.vcMuted = true
	activeRoom.mu.Unlock()

	if err := playNextForTrack(nil, chatID, ""); err != nil {
		t.Fatalf("playNextForTrack manual skip returned error: %v", err)
	}

	cur := room.ChatCache.GetPlayingTrack(chatID)
	if cur == nil || cur.TrackID != "trk-2" {
		t.Fatalf("expected manual /skip to advance to trk-2 instead of stopping room, got %+v", cur)
	}
}
