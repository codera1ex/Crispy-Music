package web

import (
	"context"
	"fmt"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/utils"
	"testing"
)

func TestCollectionPlaybackFollowsManualQueue(t *testing.T) {
	const chatID int64 = -9171634
	t.Cleanup(func() { room.ChatCache.ClearChat(chatID) })
	current := &utils.PlayerCache{TrackID: "current"}
	manual := &utils.PlayerCache{TrackID: "manual"}
	first := &utils.PlayerCache{TrackID: "first"}
	second := &utils.PlayerCache{TrackID: "second"}
	room.ChatCache.AddSong(chatID, current)
	room.ChatCache.AddSong(chatID, manual)
	activeRoom := &RoomState{nextTracks: []*utils.PlayerCache{first, second}}

	room.ChatCache.RemoveCurrentSong(chatID)
	if got := activeRoom.nextQueuedOrPrepared(chatID); got == nil || got.TrackID != manual.TrackID || len(activeRoom.nextTracks) != 2 {
		t.Fatalf("manual queue did not take priority: %+v", got)
	}
	room.ChatCache.RemoveCurrentSong(chatID)
	if got := activeRoom.nextQueuedOrPrepared(chatID); got == nil || got.TrackID != first.TrackID || room.ChatCache.GetQueueLength(chatID) != 1 {
		t.Fatalf("first collection track did not become current: %+v", got)
	}
	room.ChatCache.RemoveCurrentSong(chatID)
	if got := activeRoom.nextQueuedOrPrepared(chatID); got == nil || got.TrackID != second.TrackID || room.ChatCache.GetQueueLength(chatID) != 1 {
		t.Fatalf("second collection track did not become current: %+v", got)
	}
	room.ChatCache.RemoveCurrentSong(chatID)
	if got := activeRoom.nextQueuedOrPrepared(chatID); got != nil {
		t.Fatalf("collection continued past its end: %+v", got)
	}
}

func TestSelectUpNextKeepsQueuePriorityAndCollectionRemainder(t *testing.T) {
	const chatID int64 = -9171642
	t.Cleanup(func() { room.ChatCache.ClearChat(chatID) })
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "current"})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "queued"})
	activeRoom := &RoomState{nextTracks: []*utils.PlayerCache{{TrackID: "first"}, {TrackID: "selected"}, {TrackID: "last"}}}
	activeRoom.isTransitioning = true
	if activeRoom.selectUpNext(chatID, 2, "selected") {
		t.Fatal("selected a track during a playback transition")
	}
	activeRoom.isTransitioning = false
	if activeRoom.selectUpNext(chatID, 1, "wrong") || !activeRoom.selectUpNext(chatID, 2, "selected") {
		t.Fatal("failed to select a prepared track by its current index and ID")
	}
	queue := room.ChatCache.GetQueue(chatID)
	if len(queue) != 3 || queue[1].TrackID != "selected" || queue[2].TrackID != "queued" || len(activeRoom.nextTracks) != 2 || activeRoom.nextTracks[0].TrackID != "first" || activeRoom.nextTracks[1].TrackID != "last" {
		t.Fatalf("selecting Up next changed the wrong tracks: queue=%+v prepared=%+v", queue, activeRoom.nextTracks)
	}
	if !activeRoom.selectUpNext(chatID, 1, "queued") || room.ChatCache.GetQueue(chatID)[1].TrackID != "queued" {
		t.Fatal("queued track did not move to the front")
	}
	for _, want := range []string{"queued", "selected", "first", "last"} {
		room.ChatCache.RemoveCurrentSong(chatID)
		if next := activeRoom.nextQueuedOrPrepared(chatID); next == nil || next.TrackID != want {
			t.Fatalf("next track = %+v, want %q", next, want)
		}
	}
}

func TestRemoveAndClearUpNext(t *testing.T) {
	const chatID int64 = -9171643
	t.Cleanup(func() { room.ChatCache.ClearChat(chatID) })
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "current"})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "manual"})
	activeRoom := &RoomState{nextTracks: []*utils.PlayerCache{{TrackID: "first"}, {TrackID: "last"}}}
	if activeRoom.removeUpNext(chatID, 2, "wrong") || !activeRoom.removeUpNext(chatID, 2, "first") {
		t.Fatal("failed to remove the selected collection track")
	}
	if !activeRoom.removeUpNext(chatID, 1, "manual") || len(room.ChatCache.GetQueue(chatID)) != 1 {
		t.Fatal("failed to remove the manually queued track")
	}
	activeRoom.clearUpNext(chatID)
	if len(activeRoom.nextTracks) != 0 || room.ChatCache.GetPlayingTrack(chatID).TrackID != "current" {
		t.Fatal("clearing Up next changed the playing track")
	}
}

func TestShuffleUpNextKeepsCurrentAndEveryUpcomingTrack(t *testing.T) {
	const chatID int64 = -9171660
	t.Cleanup(func() { room.ChatCache.ClearChat(chatID) })
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "current"})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "queued"})
	activeRoom := &RoomState{nextTracks: []*utils.PlayerCache{{TrackID: "first"}, {TrackID: "second"}}}
	activeRoom.isTransitioning = true
	if activeRoom.shuffleUpNext(chatID) {
		t.Fatal("shuffled during playback transition")
	}
	activeRoom.isTransitioning = false
	if !activeRoom.shuffleUpNext(chatID) {
		t.Fatal("failed to shuffle upcoming tracks")
	}
	queue := room.ChatCache.GetQueue(chatID)
	if len(queue) != 4 || queue[0].TrackID != "current" || len(activeRoom.nextTracks) != 0 {
		t.Fatalf("shuffle changed the current track or lost prepared tracks: queue=%+v prepared=%+v", queue, activeRoom.nextTracks)
	}
	seen := make(map[string]bool)
	for _, track := range queue[1:] {
		seen[track.TrackID] = true
	}
	for _, id := range []string{"queued", "first", "second"} {
		if !seen[id] {
			t.Fatalf("shuffle lost %s: %+v", id, queue)
		}
	}
}

func TestEnablingAutoplayReplacesCollectionContinuation(t *testing.T) {
	const chatID int64 = -9171638
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.mu.Lock()
		delete(Manager.rooms, chatID)
		Manager.mu.Unlock()
	})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "current"})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "manual"})
	tracks := make([]*utils.PlayerCache, maxCollectionTracks)
	for i := range tracks {
		tracks[i] = &utils.PlayerCache{TrackID: fmt.Sprintf("collection-%d", i)}
	}
	SetPlaybackSequence(nil, chatID, tracks, true)
	activeRoom := Manager.getOrCreate(nil, chatID)
	setAutoplay(nil, chatID, true)
	if !room.ChatCache.GetAutoplay(chatID) || len(activeRoom.nextTracks) != 0 || room.ChatCache.GetQueueLength(chatID) != 2 {
		t.Fatalf("enabling autoplay did not replace collection continuation: %+v", activeRoom.nextTracks)
	}
	room.ChatCache.RemoveCurrentSong(chatID)
	if got := activeRoom.nextQueuedOrPrepared(chatID); got == nil || got.TrackID != "manual" {
		t.Fatalf("manual queue lost priority: %+v", got)
	}
	if len(activeRoom.nextTracks) != 0 {
		t.Fatalf("collection reappeared after manual queue: %+v", activeRoom.nextTracks)
	}
}

func TestSequenceReplacedAcrossAutoplayModes(t *testing.T) {
	const chatID int64 = -9171640
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.mu.Lock()
		delete(Manager.rooms, chatID)
		Manager.mu.Unlock()
	})
	SetPlaybackSequence(nil, chatID, []*utils.PlayerCache{{TrackID: "old"}}, true)
	SetPlaybackSequence(nil, chatID, []*utils.PlayerCache{{TrackID: "new"}}, true)
	activeRoom := Manager.getOrCreate(nil, chatID)
	if len(activeRoom.nextTracks) != 1 || activeRoom.nextTracks[0].TrackID != "new" {
		t.Fatalf("autoplay off did not replace sequence: %+v", activeRoom.nextTracks)
	}
	setAutoplay(nil, chatID, true)
	activeRoom.autoplaySeed = &utils.PlayerCache{TrackID: "seed"}
	activeRoom.nextTracks = []*utils.PlayerCache{{TrackID: "auto", User: utils.AutoPlay}}
	SetPlaybackSequence(nil, chatID, nil, false)
	if !room.ChatCache.GetAutoplay(chatID) || len(activeRoom.nextTracks) != 0 || activeRoom.autoplaySeed != nil {
		t.Fatalf("manual play kept stale autoplay continuation: %+v", activeRoom.nextTracks)
	}
	activeRoom.nextTracks = []*utils.PlayerCache{{TrackID: "auto2", User: utils.AutoPlay}}
	SetPlaybackSequence(nil, chatID, []*utils.PlayerCache{{TrackID: "first"}, {TrackID: "second"}}, true)
	if room.ChatCache.GetAutoplay(chatID) || len(activeRoom.nextTracks) != 2 || activeRoom.nextTracks[0].TrackID != "first" || activeRoom.nextTracks[1].TrackID != "second" {
		t.Fatalf("collection did not replace autoplay: %+v", activeRoom.nextTracks)
	}
}

func TestAutoplayReusesSimilarTracksForTheSameSong(t *testing.T) {
	const chatID int64 = -9171639
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.mu.Lock()
		delete(Manager.rooms, chatID)
		Manager.mu.Unlock()
	})
	seed := "https://www.youtube.com/watch?v=abcdefghijk"
	room.ChatCache.SetRecommendations(chatID, seed, []utils.GetUrlTrack{{Id: "lmnopqrstuv", Title: "Related song"}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tracks, err := roomRecommendations(ctx, chatID, seed, 10)
	if err != nil || len(tracks) != 1 || tracks[0].Id != "lmnopqrstuv" {
		t.Fatalf("cached similar tracks were not reused: tracks=%+v err=%v", tracks, err)
	}
}

func TestManualPlayReplacesAutoplayBatch(t *testing.T) {
	const chatID int64 = -9171641
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.mu.Lock()
		delete(Manager.rooms, chatID)
		Manager.mu.Unlock()
	})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "old", URL: "https://www.youtube.com/watch?v=abcdefghijk"})
	setAutoplay(nil, chatID, true)
	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.nextTracks = []*utils.PlayerCache{{TrackID: "old-auto", User: utils.AutoPlay}}
	activeRoom.autoplaySeed = &utils.PlayerCache{TrackID: "old"}
	SetPlaybackSequence(nil, chatID, nil, false)
	if !room.ChatCache.GetAutoplay(chatID) || len(activeRoom.nextTracks) != 0 || activeRoom.autoplaySeed != nil {
		t.Fatalf("manual play did not reset autoplay batch: %+v", activeRoom.nextTracks)
	}
	room.ChatCache.AddSongToFront(chatID, &utils.PlayerCache{TrackID: "manual", URL: "https://www.youtube.com/watch?v=lmnopqrstuv"})
	room.ChatCache.RemoveCurrentSong(chatID)
	if next := activeRoom.nextQueuedOrPrepared(chatID); next == nil || recommendationSeed(next) != "https://www.youtube.com/watch?v=lmnopqrstuv" {
		t.Fatalf("next autoplay seed is not the manually played track: %+v", next)
	}
}

func TestPreparedPlaybackOrderAndAutoplayToggle(t *testing.T) {
	const chatID int64 = -9171636
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.mu.Lock()
		delete(Manager.rooms, chatID)
		Manager.mu.Unlock()
	})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "current"})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "manual"})
	setAutoplay(nil, chatID, true)
	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.nextTracks = []*utils.PlayerCache{{TrackID: "auto", User: utils.AutoPlay}, {TrackID: "auto2", User: utils.AutoPlay}}
	for _, want := range []string{"manual"} {
		room.ChatCache.RemoveCurrentSong(chatID)
		if got := activeRoom.nextQueuedOrPrepared(chatID); got == nil || got.TrackID != want {
			t.Fatalf("next track = %+v, want %q", got, want)
		}
	}
	if len(activeRoom.nextTracks) != 0 {
		t.Fatalf("manual queue did not clear stale autoplay batch: %+v", activeRoom.nextTracks)
	}
	room.ChatCache.RemoveCurrentSong(chatID)
	if got := activeRoom.nextQueuedOrPrepared(chatID); got != nil {
		t.Fatalf("prepared playback continued past its batch: %+v", got)
	}

	activeRoom.nextTracks = []*utils.PlayerCache{{TrackID: "auto3", User: utils.AutoPlay}}
	ctx, cancel := context.WithCancel(context.Background())
	activeRoom.autoplayCancel = cancel
	setAutoplay(nil, chatID, false)
	if room.ChatCache.GetAutoplay(chatID) || len(activeRoom.nextTracks) != 0 || ctx.Err() != context.Canceled {
		t.Fatalf("disabling autoplay kept autoplay tracks: %+v", activeRoom.nextTracks)
	}
	if got := activeRoom.nextQueuedOrPrepared(chatID); got != nil {
		t.Fatalf("autoplay continued after being disabled: %+v", got)
	}
}

func TestPlayingTrackCanStartCollectionContinuation(t *testing.T) {
	const chatID int64 = -9171635
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.mu.Lock()
		delete(Manager.rooms, chatID)
		Manager.mu.Unlock()
	})
	current := &utils.PlayerCache{TrackID: "abcdefghijk"}
	room.ChatCache.AddSong(chatID, current)
	setAutoplay(nil, chatID, true)
	client := voiceTestClient(chatID, 42, false)
	client.CanControl, client.CanPlay, client.AllowsWriteToPM, client.sessionActive = true, true, true, true
	tracks := []*TrackData{
		{ID: current.TrackID, URL: "https://www.youtube.com/watch?v=" + current.TrackID, Title: "First", Platform: utils.YouTube, Duration: 180},
		{ID: "lmnopqrstuv", URL: "https://www.youtube.com/watch?v=lmnopqrstuv", Title: "Second", Platform: utils.YouTube, Duration: 180},
	}
	for len(tracks) <= maxCollectionTracks {
		id := fmt.Sprintf("%011d", len(tracks))
		tracks = append(tracks, &TrackData{ID: id, URL: "https://www.youtube.com/watch?v=" + id, Title: "Later", Platform: utils.YouTube, Duration: 180})
	}
	tracks[1] = nil
	handleClientMessage(nil, client, ClientMessage{Type: "play_collection", Tracks: tracks})
	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	defer activeRoom.mu.Unlock()
	if room.ChatCache.GetAutoplay(chatID) || len(activeRoom.nextTracks) != maxCollectionTracks-1 || activeRoom.nextTracks[0].TrackID != tracks[2].ID || activeRoom.nextTracks[len(activeRoom.nextTracks)-1].TrackID != tracks[maxCollectionTracks].ID || room.ChatCache.GetQueueLength(chatID) != 1 {
		t.Fatalf("collection continuation changed the visible queue: %+v", activeRoom.nextTracks)
	}
}
