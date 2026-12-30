/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"context"
	"fmt"
	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/disk"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/stream"
	"github.com/codera1ex/crispy-music/internal/utils"
	"html"
	"log/slog"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	td "github.com/AshokShau/gotdbot"
)

// NowPlayingNotifier sends or updates the chat Now Playing card when a track begins playing.
type NowPlayingNotifier func(bot *td.Client, reply *td.Message, chatID int64, song *utils.PlayerCache) error

// AutoplayNotifier synchronizes Telegram inline playback buttons when autoplay changes in the Mini App.
type AutoplayNotifier func(bot *td.Client, chatID int64, enabled bool)

// QueueCompleteNotifier sends a custom chat card when the queue finishes and playback stops.
type QueueCompleteNotifier func(bot *td.Client, chatID int64) error

var (
	nowPlayingNotifierMu sync.RWMutex
	nowPlayingNotifier   NowPlayingNotifier

	autoplayNotifierMu sync.RWMutex
	autoplayNotifier   AutoplayNotifier

	queueCompleteNotifierMu sync.RWMutex
	queueCompleteNotifier   QueueCompleteNotifier
)

// RegisterNowPlayingNotifier sets a custom UI handler for active track announcements.
func RegisterNowPlayingNotifier(fn NowPlayingNotifier) {
	nowPlayingNotifierMu.Lock()
	nowPlayingNotifier = fn
	nowPlayingNotifierMu.Unlock()
}

// RegisterAutoplayNotifier registers a callback to sync Telegram inline keyboards when autoplay toggles.
func RegisterAutoplayNotifier(fn AutoplayNotifier) {
	autoplayNotifierMu.Lock()
	autoplayNotifier = fn
	autoplayNotifierMu.Unlock()
}

// RegisterQueueCompleteNotifier sets a custom UI handler for queue completion announcements.
func RegisterQueueCompleteNotifier(fn QueueCompleteNotifier) {
	queueCompleteNotifierMu.Lock()
	queueCompleteNotifier = fn
	queueCompleteNotifierMu.Unlock()
}

func notifyAutoplayChanged(bot *td.Client, chatID int64, enabled bool) {
	autoplayNotifierMu.RLock()
	notifier := autoplayNotifier
	autoplayNotifierMu.RUnlock()
	if notifier != nil && bot != nil {
		go notifier(bot, chatID, enabled)
	}
}

// SetAutoplay updates the room's autoplay state and notifies connected WebSocket clients.
func SetAutoplay(bot *td.Client, chatID int64, enabled bool) {
	setAutoplay(bot, chatID, enabled)
	HubInstance.BroadcastRoomState(bot, chatID)
}

// IsRoomPlaybackActiveOrTransitioning reports whether the chat has active, paused,
// loading, or transitioning playback even if Queue[0] was temporarily popped.
func IsRoomPlaybackActiveOrTransitioning(chatID int64) bool {
	if room.ChatCache.IsActive(chatID) {
		return true
	}
	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	defer activeRoom.mu.Unlock()
	return activeRoom.isTransitioning ||
		activeRoom.vcStreamActive ||
		activeRoom.Status == "playing" ||
		activeRoom.Status == "paused" ||
		activeRoom.Status == "loading"
}

// PlayNext plays the next song in the queue or handles loop/autoplay.
func PlayNext(bot *td.Client, chatID int64) error {
	return playNextForTrack(bot, chatID, "")
}

var (
	recommendationsFetcher = roomRecommendations
	searchFallbackFetcher  = func(seed string) ([]utils.GetUrlTrack, error) {
		res, err := stream.NewDlWrapper(seed).Search()
		if err != nil || res == nil {
			return nil, err
		}
		return res.Results, nil
	}
	trackDownloader = func(track *utils.PlayerCache, bot *td.Client) (string, error) {
		return stream.DlCachedTrack(track, bot, nil)
	}
	vcTrackDownloader = func(track *utils.PlayerCache, bot *td.Client) (string, error) {
		return stream.DlCachedTrackForVC(track, bot, nil)
	}
)

func playNextForTrack(bot *td.Client, chatID int64, fromTrackID string) error {
	return playNextForOwnedTrack(bot, chatID, fromTrackID, nil, 0)
}

func playNextForOwnedTrack(bot *td.Client, chatID int64, fromTrackID string, owner *session.LeaseHandle, gen uint64) error {
	return playNextForPlayback(bot, chatID, fromTrackID, owner, gen, nil)
}

func playNextForPlayback(bot *td.Client, chatID int64, fromTrackID string, owner *session.LeaseHandle, gen uint64, timerGen *uint64) error {
	return advancePlayback(bot, chatID, fromTrackID, owner, gen, timerGen, fromTrackID != "")
}

// AdvanceFailed skips only the failing queue head; it never repeats a broken track.
func AdvanceFailed(bot *td.Client, chatID int64, trackID string) error {
	if trackID == "" {
		return nil
	}
	r := Manager.getOrCreate(bot, chatID)
	r.mu.Lock()
	prior := r.lastFinishedTrackID == trackID
	r.mu.Unlock()
	if prior {
		return nil
	}
	return advancePlayback(bot, chatID, trackID, nil, 0, nil, false)
}
func AdvanceFailedEntry(bot *td.Client, chatID int64, song *utils.PlayerCache) error {
	if song == nil || song.QueueEntryID == "" {
		return nil
	}
	return advancePlayback(bot, chatID, song.TrackID, nil, 0, nil, false, song.QueueEntryID)
}

func advancePlayback(bot *td.Client, chatID int64, fromTrackID string, owner *session.LeaseHandle, gen uint64, timerGen *uint64, natural bool, occurrence ...string) error {
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	if timerGen != nil && activeRoom.trackTimerGen != *timerGen {
		activeRoom.mu.Unlock()
		return nil
	}
	if gen != 0 && activeRoom.playbackGen != gen {
		activeRoom.mu.Unlock()
		return nil
	}
	if owner != nil && (activeRoom.leaseHandle == nil || activeRoom.leaseHandle.LeaseToken != owner.LeaseToken || activeRoom.playbackGen != gen) {
		activeRoom.mu.Unlock()
		return nil
	}

	if activeRoom.isTransitioning || activeRoom.startInFlight || activeRoom.stopInFlight || activeRoom.Status == "stopping" {
		activeRoom.mu.Unlock()
		return nil
	}
	ownedHandle, ownedGen := activeRoom.leaseHandle, activeRoom.playbackGen

	if !natural && fromTrackID != "" {
		// A pre-start failure callback has no acquired lease or playback generation.
		// Verify the occurrence and its phase while holding the mutation lock,
		// not in a separate preliminary check that can race a successful start.
		if owner == nil && gen == 0 && len(occurrence) > 0 &&
			(activeRoom.Status == "playing" || activeRoom.Status == "paused") &&
			activeRoom.currentEntryID == occurrence[0] {
			activeRoom.mu.Unlock()
			return nil
		}
		head := room.ChatCache.GetPlayingTrack(chatID)
		if head == nil || head.TrackID != fromTrackID || (len(occurrence) > 0 && head.QueueEntryID != occurrence[0]) {
			activeRoom.mu.Unlock()
			return nil
		}
	}
	if natural && activeRoom.Status == "paused" {
		activeRoom.mu.Unlock()
		return nil
	}
	if natural && fromTrackID != "" && activeRoom.currentTrackID != "" && activeRoom.currentTrackID != fromTrackID {
		activeRoom.mu.Unlock()
		return nil
	}
	if natural && fromTrackID != "" && activeRoom.hasFinishedGen && activeRoom.lastFinishedGen == activeRoom.playbackGen {
		activeRoom.mu.Unlock()
		return nil
	}
	if natural && fromTrackID != "" {
		activeRoom.hasFinishedGen = true
		activeRoom.lastFinishedGen = activeRoom.playbackGen
	}

	activeRoom.isTransitioning = true
	activeRoom.transitionID++
	transitionID := activeRoom.transitionID
	activeRoom.cancelTrackEndTimerLocked()

	hasUpcoming := room.ChatCache.GetUpcomingTrack(chatID) != nil
	if activeRoom.vcMuted && fromTrackID != "" {
		activeRoom.mutedTracksEnded++
	}
	if activeRoom.handoverPending && activeRoom.vcMuted && fromTrackID != "" && (!hasUpcoming || activeRoom.mutedTracksEnded >= 2) && HubInstance.CountActiveMusicListeners(chatID) == 0 {
		activeRoom.isTransitioning = false
		activeRoom.mu.Unlock()
		slog.Info("[Playback] Stopping room from playNextForTrack", "chat_id", chatID, "reason", "handover_pending", "from_track_id", fromTrackID)
		Manager.stopOwned(bot, chatID, ownedHandle, ownedGen)
		return nil
	}
	if fromTrackID == "" && !activeRoom.vcMuted && !activeRoom.vcBanned {
		activeRoom.handoverPending = false
	}
	if activeRoom.activeEngine == session.EngineWebApp && (activeRoom.hadMiniAppListeners || fromTrackID != "") && HubInstance.CountActiveMusicListeners(chatID) == 0 {
		activeRoom.isTransitioning = false
		activeRoom.mu.Unlock()
		slog.Info("[Playback] Stopping room from playNextForTrack", "chat_id", chatID, "reason", "webapp_no_listeners", "from_track_id", fromTrackID)
		Manager.stopOwned(bot, chatID, ownedHandle, ownedGen)
		return nil
	}

	loop := room.ChatCache.GetLoopCount(chatID)
	if !natural {
		room.ChatCache.SetLoopCount(chatID, 0)
	}
	if natural && loop > 0 {
		room.ChatCache.SetLoopCount(chatID, loop-1)
		if currentsSong := room.ChatCache.GetPlayingTrack(chatID); currentsSong != nil {
			activeRoom.currentTrackID = currentsSong.TrackID
			activeRoom.Status = "playing"
			activeRoom.Position = 0
			activeRoom.ServerTime = time.Now().UnixMilli()
			activeRoom.isTransitioning = false
			activeRoom.mu.Unlock()
			return playTrack(bot, chatID, currentsSong)
		}
	}

	var finishedTrack *utils.PlayerCache
	if current := room.ChatCache.GetPlayingTrack(chatID); current != nil && (fromTrackID == "" || current.TrackID == fromTrackID) {
		finishedTrack = room.ChatCache.RemoveCurrentEntry(chatID, current.QueueEntryID)
		if finishedTrack == nil {
			activeRoom.isTransitioning = false
			activeRoom.mu.Unlock()
			return nil
		}
	}
	finishedID := fromTrackID
	if finishedTrack != nil && finishedTrack.TrackID != "" {
		finishedID = finishedTrack.TrackID
	}
	if finishedID != "" {
		activeRoom.lastFinishedTrackID = finishedID
		activeRoom.lastFinishedAt = time.Now()
	}

	// Failure of the initial group request has no established engine yet.
	// Carry that same existing choice through the no-next cleanup gap.
	startGroup := !natural && fromTrackID != "" && chatID < 0 && activeRoom.leaseHandle == nil && activeRoom.activeEngine != session.EngineWebApp
	if nextSong := activeRoom.nextQueuedOrPrepared(chatID); nextSong != nil {
		activeRoom.prepareNextLocked(nextSong)
		activeRoom.mu.Unlock()
		if startGroup {
			_, err := StartGroupVCPlayback(bot, nil, chatID, nextSong, 0, false)
			return err
		}
		return playTrack(bot, chatID, nextSong)
	}

	seedTrack := finishedTrack
	if seedTrack == nil && room.ChatCache.GetAutoplay(chatID) {
		if activeRoom.autoplaySeed != nil {
			seedTrack = activeRoom.autoplaySeed
		} else if n := len(activeRoom.recentManualSeeds); n > 0 {
			last := activeRoom.recentManualSeeds[n-1]
			seedTrack = &utils.PlayerCache{
				TrackID: last.TrackID,
				Name:    last.Title,
				URL:     last.URL,
			}
		}
	}

	shouldFetch := seedTrack != nil && room.ChatCache.GetAutoplay(chatID)
	var fetchContext context.Context
	if shouldFetch {
		activeRoom.currentTrackID = ""
		var cancel context.CancelFunc
		fetchContext, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		activeRoom.autoplayCancel = cancel
	}
	activeRoom.mu.Unlock()

	if shouldFetch {
		return prepareAutoplay(bot, chatID, seedTrack, transitionID, fetchContext)
	}

	return handleNoSong(bot, chatID, transitionID, startGroup)
}

func (r *RoomState) nextQueuedOrPrepared(chatID int64) *utils.PlayerCache {
	if next := room.ChatCache.GetPlayingTrack(chatID); next != nil {
		r.recordPlayedLocked(next)
		if room.ChatCache.GetAutoplay(chatID) && next.User != utils.AutoPlay {
			r.nextTracks = nil
			r.autoplaySeed = nil
		}
		return next
	}
	for len(r.nextTracks) > 0 {
		next := r.nextTracks[0]
		r.nextTracks[0] = nil
		r.nextTracks = r.nextTracks[1:]
		if next == nil || (next.User == utils.AutoPlay && !room.ChatCache.GetAutoplay(chatID)) {
			continue
		}
		if room.ChatCache.AddSong(chatID, next) == room.QueueAdmissionClosed {
			return nil
		}
		return next
	}
	return nil
}

func (r *RoomState) selectUpNext(chatID int64, index int, trackID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	queue := room.ChatCache.GetQueue(chatID)
	if r.isTransitioning || len(queue) == 0 {
		return false
	}
	queued := len(queue) - 1
	if index < 0 || trackID == "" || index >= queued+len(r.nextTracks) {
		return false
	}
	if index < queued {
		return queue[index+1] != nil && queue[index+1].TrackID == trackID && room.ChatCache.MoveTrackToFront(chatID, trackID)
	}
	index -= queued
	next := r.nextTracks[index]
	if next == nil || next.TrackID != trackID {
		return false
	}
	copy(r.nextTracks[index:], r.nextTracks[index+1:])
	r.nextTracks[len(r.nextTracks)-1] = nil
	r.nextTracks = r.nextTracks[:len(r.nextTracks)-1]
	return room.ChatCache.AddSongToFront(chatID, next) != room.QueueAdmissionClosed
}

func (r *RoomState) shuffleUpNext(chatID int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isTransitioning {
		return false
	}

	queue := room.ChatCache.GetQueue(chatID)
	if len(queue) == 0 {
		return false
	}
	upcoming := make([]*utils.PlayerCache, 0, len(queue)-1+len(r.nextTracks))
	for _, track := range append(queue[1:], r.nextTracks...) {
		if track != nil {
			upcoming = append(upcoming, track)
		}
	}
	if len(upcoming) < 2 {
		return false
	}
	first, second := upcoming[0], upcoming[1]
	rand.Shuffle(len(upcoming), func(i, j int) { upcoming[i], upcoming[j] = upcoming[j], upcoming[i] })
	if upcoming[0] == first && upcoming[1] == second {
		upcoming[0], upcoming[1] = upcoming[1], upcoming[0]
	}
	if !room.ChatCache.ReplaceUpcoming(chatID, upcoming) {
		return false
	}
	r.nextTracks = nil
	return true
}

func (r *RoomState) removeUpNext(chatID int64, index int, trackID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	queue := room.ChatCache.GetQueue(chatID)
	if index < 1 {
		return false
	}
	if index < len(queue) {
		return queue[index] != nil && (trackID == "" || queue[index].TrackID == trackID) && room.ChatCache.RemoveTrack(chatID, index)
	}
	index -= max(1, len(queue))
	if index >= len(r.nextTracks) || r.nextTracks[index] == nil || (trackID != "" && r.nextTracks[index].TrackID != trackID) {
		return false
	}
	copy(r.nextTracks[index:], r.nextTracks[index+1:])
	r.nextTracks[len(r.nextTracks)-1] = nil
	r.nextTracks = r.nextTracks[:len(r.nextTracks)-1]
	return true
}

func (r *RoomState) clearUpNext(chatID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	queue := room.ChatCache.GetQueue(chatID)
	for i := len(queue) - 1; i >= 1; i-- {
		room.ChatCache.RemoveTrack(chatID, i)
	}
	r.nextTracks = nil
}

func (r *RoomState) prepareNextLocked(next *utils.PlayerCache) {
	r.currentTrackID = next.TrackID
	r.Status = "loading"
	r.vcStreamActive = false
	r.Position = 0
	r.ServerTime = time.Now().UnixMilli()
	r.isTransitioning = false
}

func (r *RoomState) startNextLocked(next *utils.PlayerCache) {
	r.currentTrackID = next.TrackID
	r.Status = "playing"
	r.Position = 0
	r.ServerTime = time.Now().UnixMilli()
	r.isTransitioning = false
}

func recommendationSeed(track *utils.PlayerCache) string {
	if track == nil {
		return ""
	}
	if track.Platform != utils.Telegram && track.URL != "" {
		return track.URL
	}
	if (track.Platform == "" || track.Platform == utils.YouTube) && len(track.TrackID) == 11 {
		return "https://www.youtube.com/watch?v=" + track.TrackID
	}
	return strings.TrimSpace(track.Name + " " + track.Channel)
}

func setAutoplay(bot *td.Client, chatID int64, enabled bool) {
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	if activeRoom.emptyDrainToken != 0 || room.ChatCache.GetAutoplay(chatID) == enabled {
		activeRoom.mu.Unlock()
		return
	}
	room.ChatCache.SetAutoplay(chatID, enabled)
	activeRoom.nextTracks = nil
	activeRoom.autoplaySeed = nil
	if activeRoom.autoplayCancel != nil {
		activeRoom.autoplayCancel()
		activeRoom.autoplayCancel = nil
	}
	activeRoom.transitionID++
	activeRoom.isTransitioning = false
	activeRoom.mu.Unlock()
	notifyAutoplayChanged(bot, chatID, enabled)
}

// Apply only a request which actually started this exact generation. A rejected
// or merely queued group command must not replace the active listener's queue.
func SetMoodSequenceIfPlaying(bot *td.Client, chatID int64, trackID string, gen uint64, tracks []*utils.PlayerCache) bool {
	r := Manager.getOrCreate(bot, chatID)
	r.mu.Lock()
	if gen == 0 || r.playbackGen != gen || r.currentTrackID != trackID || r.Status != "playing" {
		r.mu.Unlock()
		return false
	}
	if r.autoplayCancel != nil {
		r.autoplayCancel()
		r.autoplayCancel = nil
	}
	changed := !room.ChatCache.GetAutoplay(chatID)
	room.ChatCache.SetAutoplay(chatID, true)
	r.nextTracks, r.autoplaySeed = tracks, nil
	r.transitionID++
	r.mu.Unlock()
	if changed {
		notifyAutoplayChanged(bot, chatID, true)
	}
	HubInstance.BroadcastRoomState(bot, chatID)
	return true
}

func SetPlaybackSequence(bot *td.Client, chatID int64, tracks []*utils.PlayerCache, collection bool) {
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	if activeRoom.emptyDrainToken != 0 {
		activeRoom.mu.Unlock()
		return
	}
	if activeRoom.autoplayCancel != nil {
		activeRoom.autoplayCancel()
		activeRoom.autoplayCancel = nil
	}
	activeRoom.isTransitioning = false
	activeRoom.transitionID++
	autoplayChanged := false
	if collection && room.ChatCache.GetAutoplay(chatID) {
		room.ChatCache.SetAutoplay(chatID, false)
		autoplayChanged = true
	}
	activeRoom.nextTracks = tracks
	activeRoom.autoplaySeed = nil
	activeRoom.mu.Unlock()
	if autoplayChanged {
		notifyAutoplayChanged(bot, chatID, false)
	}
}

func roomRecommendations(ctx context.Context, chatID int64, seed string, limit int) ([]utils.GetUrlTrack, error) {
	if tracks := room.ChatCache.GetRecommendations(chatID, seed, limit); tracks != nil {
		return tracks, nil
	}
	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	revision := activeRoom.transitionID
	activeRoom.mu.Unlock()
	tracks, err := stream.GetRecommendations(ctx, seed, maxRecommendationTracks)
	activeRoom.mu.Lock()
	if err == nil && ctx.Err() == nil && activeRoom.transitionID == revision {
		room.ChatCache.SetRecommendations(chatID, seed, tracks)
	}
	activeRoom.mu.Unlock()
	return tracks[:min(limit, len(tracks))], err
}

func prepareAutoplay(bot *td.Client, chatID int64, finished *utils.PlayerCache, transitionID uint64, ctx context.Context) error {
	seed := recommendationSeed(finished)
	activeRoom := Manager.getOrCreate(bot, chatID)
	defer func() {
		activeRoom.mu.Lock()
		if activeRoom.transitionID == transitionID && activeRoom.autoplayCancel != nil {
			activeRoom.autoplayCancel()
			activeRoom.autoplayCancel = nil
		}
		activeRoom.mu.Unlock()
	}()
	activeRoom.mu.Lock()
	activeRoom.recordPlayedLocked(finished)
	secondarySeed, recentIDs, recentTitles, moodTokens := activeRoom.snapshotSessionContextLocked(finished.TrackID)
	activeRoom.mu.Unlock()

	var secCh chan []utils.GetUrlTrack
	if secondarySeed != "" && secondarySeed != seed {
		secCh = make(chan []utils.GetUrlTrack, 1)
		go func(sURL string) {
			secCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			defer cancel()
			if secTracks, secErr := recommendationsFetcher(secCtx, chatID, sURL, 10); secErr == nil {
				secCh <- secTracks
				return
			}
			secCh <- nil
		}(secondarySeed)
	}

	tracks, err := recommendationsFetcher(ctx, chatID, seed, 10)
	var secondaryTracks []utils.GetUrlTrack
	if secCh != nil {
		select {
		case secondaryTracks = <-secCh:
		case <-ctx.Done():
		}
	}
	if err == nil && len(tracks) > 0 {
		if merged := mergeSessionRecommendations(tracks, secondaryTracks, recentIDs, recentTitles, moodTokens, 10); len(merged) > 0 {
			tracks = merged
		}
	}
	if (err != nil || len(tracks) == 0) && seed != "" {
		slog.Warn("[Autoplay] Primary recommendations failed; trying search fallback", "chat_id", chatID, "seed", seed, "error", err)
		if fallbackTracks, fbErr := searchFallbackFetcher(seed); fbErr == nil && len(fallbackTracks) > 0 {
			tracks = fallbackTracks
			err = nil
		} else if titleSeed := strings.TrimSpace(finished.Name + " " + finished.Channel); titleSeed != "" && titleSeed != seed {
			if fallbackTracks, titleErr := searchFallbackFetcher(titleSeed); titleErr == nil && len(fallbackTracks) > 0 {
				tracks = fallbackTracks
				err = nil
			} else if fbErr != nil {
				slog.Warn("[Autoplay] Search fallback also failed", "chat_id", chatID, "seed", seed, "error", fbErr)
			}
		} else if fbErr != nil {
			slog.Warn("[Autoplay] Search fallback also failed", "chat_id", chatID, "seed", seed, "error", fbErr)
		}
	}
	activeRoom.mu.Lock()
	if activeRoom.transitionID != transitionID || !activeRoom.isTransitioning {
		activeRoom.mu.Unlock()
		return nil
	}
	if err == nil && room.ChatCache.GetAutoplay(chatID) {
		activeRoom.autoplaySeed = finished
		for _, track := range tracks {
			if track.Id == "" || track.Title == "" || track.Duration > config.SongDurationLimit || track.Id == finished.TrackID || room.ChatCache.GetTrackIfExists(chatID, track.Id) != nil {
				continue
			}
			platform := track.Platform
			if platform == "" {
				platform = utils.YouTube
			}
			activeRoom.nextTracks = append(activeRoom.nextTracks, &utils.PlayerCache{URL: track.Url, Name: track.Title, User: utils.AutoPlay, Thumbnail: track.Thumbnail, TrackID: track.Id, Duration: track.Duration, Channel: track.Channel, Views: track.Views, Platform: platform})
		}
	}
	if next := activeRoom.nextQueuedOrPrepared(chatID); next != nil {
		activeRoom.prepareNextLocked(next)
		activeRoom.mu.Unlock()
		return playTrack(bot, chatID, next)
	}
	activeRoom.mu.Unlock()
	return handleNoSong(bot, chatID, transitionID, false)
}

func StopPlayback(c *td.Client, chatID int64) bool { return Manager.Stop(c, chatID) }

const vcIdleLingerDuration = 90 * time.Second

func handleNoSong(bot *td.Client, chatID int64, transitionID uint64, startGroup bool) error {
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	if !activeRoom.isTransitioning || activeRoom.transitionID != transitionID || activeRoom.startInFlight || activeRoom.stopInFlight || activeRoom.emptyDrainToken != 0 {
		activeRoom.mu.Unlock()
		return nil
	}
	// A newly accepted queue occurrence wins over a stale empty decision.
	token, admitted := room.ChatCache.BeginEmptyDrain(chatID)
	if !admitted {
		if room.ChatCache.GetQueueLength(chatID) == 0 {
			activeRoom.mu.Unlock()
			return nil
		}
		next := activeRoom.nextQueuedOrPrepared(chatID)
		if next != nil {
			activeRoom.prepareNextLocked(next)
		}
		activeRoom.mu.Unlock()
		if next != nil {
			if startGroup {
				_, err := StartGroupVCPlayback(bot, nil, chatID, next, 0, false)
				return err
			}
			return playTrack(bot, chatID, next)
		}
		return nil
	}
	activeRoom.emptyDrainToken = token
	activeRoom.emptyDrainTransportConfirmed = false
	activeRoom.Status = "stopping"
	handle, gen := activeRoom.leaseHandle, activeRoom.playbackGen
	activeRoom.mu.Unlock()

	// Stop may await the bridge. The cache drain remains closed through an
	// ambiguous response, and release/clear are tied to this exact operation.
	stopped := Manager.stopOwnedIf(bot, chatID, handle, gen, func() bool {
		return activeRoom.emptyDrainToken == token && activeRoom.transitionID == transitionID && activeRoom.playbackGen == gen
	})
	if !stopped {
		return session.ErrVCCleanupPending
	}

	if bot != nil {
		queueCompleteNotifierMu.RLock()
		notifier := queueCompleteNotifier
		queueCompleteNotifierMu.RUnlock()
		if notifier != nil {
			if err := notifier(bot, chatID); err != nil {
				bot.Logger.Error("Failed to send custom queue complete message", "chatID", chatID, "error", err)
			}
		} else {
			_, _ = bot.SendMessage(chatID, "🎶 <b>ǫᴜᴇᴜᴇ ᴄᴏᴍᴘʟᴇᴛᴇ</b>\n\n<pre>✦ sᴛᴀᴛᴜs :- ɪᴅʟᴇ\n✦ All queued tracks have finished playing.\nUse /play song anytime to start another session.</pre>", &td.SendMessageOpts{ParseMode: "HTML"})
		}
	}
	return nil
}

// Validate the same file boundary served by /stream. Read one byte as a
// readiness check; neither this nor a successful bridge RPC proves audibility.
func localAudioReady(filePath string, web bool) error {
	if strings.HasPrefix(filePath, "https://") || strings.HasPrefix(filePath, "http://") {
		return nil
	}
	resolved, err := filepath.Abs(filePath)
	if err != nil {
		return err
	}
	var file *os.File
	if web {
		base, err := filepath.Abs(config.DownloadsDir)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(base, resolved)
		if err != nil || !filepath.IsLocal(rel) || rel == "." {
			return fmt.Errorf("audio outside configured media directory")
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			return err
		}
		defer root.Close()
		file, err = root.Open(rel)
		if err != nil {
			return err
		}
	} else {
		file, err = os.Open(resolved)
		if err != nil {
			return err
		}
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("empty or non-regular audio file")
	}
	var one [1]byte
	_, err = file.Read(one[:])
	return err
}

func playTrack(bot *td.Client, chatID int64, song *utils.PlayerCache) error {
	if song == nil {
		return nil
	}
	var reply *td.Message
	if bot != nil {
		var err error
		reply, err = bot.SendMessage(chatID, fmt.Sprintf("<pre>✦ ᴍᴇʟᴏᴅʏ ᴍᴜsɪᴄ · SYNCING\n🎵 %s\nPreparing room &amp; audio stream…</pre>", html.EscapeString(song.Name)), &td.SendMessageOpts{ParseMode: "HTML", DisableWebPagePreview: true})
		if err != nil {
			slog.Warn("[PlayTrack] Failed to send syncing message; continuing playback", "chat_id", chatID, "error", err)
			reply = nil
		}
	}

	return PlayTrackWithMessage(bot, reply, chatID, song)
}

func PlayTrackWithMessage(bot *td.Client, reply *td.Message, chatID int64, song *utils.PlayerCache, onStarted ...func(uint64)) error {
	if song == nil {
		return nil
	}
	value := *song
	song = &value
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	if activeRoom.Status == "stopping" {
		activeRoom.mu.Unlock()
		return fmt.Errorf("previous voice chat stop not confirmed")
	}
	current := room.ChatCache.GetPlayingTrack(chatID)
	if current == nil || current.TrackID != song.TrackID || (song.QueueEntryID != "" && song.QueueEntryID != current.QueueEntryID) {
		activeRoom.mu.Unlock()
		if reply != nil && reply.Id != 0 && bot != nil {
			_ = reply.Delete(bot, &td.DeleteMessagesOpts{Revoke: true})
		}
		return nil
	}
	song.QueueEntryID = current.QueueEntryID
	currentEngine := activeRoom.activeEngine
	currentLease := activeRoom.leaseHandle
	if activeRoom.startInFlight || activeRoom.stopInFlight {
		activeRoom.mu.Unlock()
		return session.ErrEngineConflict
	}
	activeRoom.startInFlight = true
	ownsAdmission := true
	dropAdmission := func() {
		if ownsAdmission {
			activeRoom.mu.Lock()
			activeRoom.startInFlight = false
			activeRoom.mu.Unlock()
			ownsAdmission = false
		}
	}
	defer dropAdmission()
	gen := activeRoom.playbackGen
	activeRoom.mu.Unlock()
	if currentEngine != session.EngineVCAssistant {
		if eff, doc := activeEngineForChat(chatID); eff == session.EngineVCAssistant {
			if doc != nil && doc.HasUnresolvedVC() && doc.VCTransportState != session.VCActive {
				return session.ErrVCCleanupPending
			}
			if doc == nil || currentLease == nil || doc.LeaseToken != currentLease.LeaseToken {
				return session.ErrVCAssistantActive
			}
			currentEngine = session.EngineVCAssistant
		}
	}
	var webHandle *session.LeaseHandle
	var webNeedCommit bool
	leaseCommitted := false
	defer func() {
		if !leaseCommitted && webNeedCommit && webHandle != nil {
			relCtx, cancelRel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = session.Default().Release(relCtx, webHandle)
			cancelRel()
		}
	}()

	if currentEngine != session.EngineVCAssistant {
		acqCtx, cancelAcq := context.WithTimeout(context.Background(), 3*time.Second)
		h, needCommit, acqErr := AcquireWebAppLeaseForPlayback(acqCtx, chatID, song, 0)
		cancelAcq()
		if acqErr != nil {
			if reply != nil && reply.Id != 0 && bot != nil {
				_ = reply.Delete(bot, &td.DeleteMessagesOpts{Revoke: true})
			}
			HubInstance.BroadcastRoomState(bot, chatID)
			return acqErr
		}
		webHandle = h
		webNeedCommit = needCommit
	}

	if currentEngine == session.EngineVCAssistant {
		if err := stopPreviousVC(chatID, activeRoom, currentLease); err != nil {
			return err
		}
	}

	activeRoom.mu.Lock()
	current = room.ChatCache.GetPlayingTrack(chatID)
	if current == nil || current.QueueEntryID != song.QueueEntryID {
		activeRoom.mu.Unlock()
		return session.ErrLeaseLost
	}
	activeRoom.currentTrackID = song.TrackID
	gen = activeRoom.nextPlaybackGenLocked()
	activeRoom.cancelTrackEndTimerLocked()
	activeRoom.Status = "loading"
	activeRoom.vcStreamActive = false
	activeRoom.Position = 0
	activeRoom.ServerTime = time.Now().UnixMilli()
	activeRoom.isTransitioning = false
	activeRoom.mu.Unlock()
	HubInstance.BroadcastRoomState(bot, chatID)

	tStart := time.Now()
	var downloadMs int64
	if song.FilePath == "" {
		tDl := time.Now()
		dlFn := trackDownloader
		if currentEngine == session.EngineVCAssistant {
			dlFn = vcTrackDownloader
		}
		dlPath, err := dlFn(song, bot)
		downloadMs = time.Since(tDl).Milliseconds()
		song.FilePath = dlPath
		if !activeRoom.isCurrentGen(gen) {
			log.Info("[PlaybackGen] Discarding stale transition after download", "chat_id", chatID, "track_id", song.TrackID, "gen", gen)
			if reply != nil && reply.Id != 0 && bot != nil {
				_ = reply.Delete(bot, &td.DeleteMessagesOpts{Revoke: true})
			}
			return nil
		}
		if err != nil || song.FilePath == "" {
			activeRoom.mu.Lock()
			current := room.ChatCache.GetPlayingTrack(chatID)
			if activeRoom.playbackGen != gen || current == nil || current.TrackID != song.TrackID {
				activeRoom.mu.Unlock()
				return nil
			}
			activeRoom.isTransitioning = false
			activeRoom.mu.Unlock()
			if reply != nil && reply.Id != 0 {
				_, _ = reply.EditText(bot, "⚠ <b>Stream Unavailable</b> · Skipping to next track…", &td.EditMessageTextOpts{ParseMode: "HTML"})
			} else if bot != nil {
				_, _ = bot.SendMessage(chatID, "⚠ <b>Stream Unavailable</b> · Skipping to next track…", &td.SendMessageOpts{ParseMode: "HTML"})
			}
			if webNeedCommit && webHandle != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				err := session.Default().Release(ctx, webHandle)
				cancel()
				if err != nil {
					return err
				}
				webNeedCommit = false
			}
			dropAdmission()
			return advancePlayback(bot, chatID, song.TrackID, currentLease, gen, nil, false, song.QueueEntryID)
		}
	}
	release := disk.Hold(song.FilePath)
	defer release()
	if err := localAudioReady(song.FilePath, currentEngine != session.EngineVCAssistant); err != nil {
		if webNeedCommit && webHandle != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			relErr := session.Default().Release(ctx, webHandle)
			cancel()
			if relErr != nil {
				return relErr
			}
			webNeedCommit = false
		}
		dropAdmission()
		nextErr := advancePlayback(bot, chatID, song.TrackID, currentLease, gen, nil, false, song.QueueEntryID)
		if nextErr != nil {
			return nextErr
		}
		return fmt.Errorf("cached audio unavailable: %w", err)
	}

	if song.Duration == 0 {
		song.Duration = utils.GetMediaDuration(song.FilePath)
	}

	if currentEngine == session.EngineVCAssistant && song.Duration <= 0 {
		dropAdmission()
		if err := advancePlayback(bot, chatID, song.TrackID, currentLease, gen, nil, false, song.QueueEntryID); err != nil {
			return err
		}
		return ErrVCUnknownDuration
	}
	if !room.ChatCache.UpdatePlayingEntryMedia(chatID, song.TrackID, song.QueueEntryID, song.FilePath, song.Duration) {
		if reply != nil && reply.Id != 0 && bot != nil {
			_ = reply.Delete(bot, &td.DeleteMessagesOpts{Revoke: true})
		}
		return nil
	}
	if song.Platform == utils.Telegram && song.Thumbnail != "" {
		room.ChatCache.UpdatePlayingArtwork(chatID, song.TrackID, song.Thumbnail)
	}

	if currentEngine == session.EngineVCAssistant {
		if currentLease == nil {
			return session.ErrLeaseLost
		}
		if !activeRoom.isCurrentGen(gen) {
			return session.ErrLeaseLost
		}
		tVC := time.Now()
		pool := assistant.DefaultPool()
		vcCtx, cancelVC := context.WithTimeout(context.Background(), 20*time.Second)
		vcCtx = fencePlayback(vcCtx, currentLease, gen)
		acc, vcErr := playVCWithInviteRecovery(vcCtx, bot, pool, assistant.PlayRequest{
			ChatID:   chatID,
			TrackID:  song.TrackID,
			Title:    song.Name,
			FilePath: song.FilePath,
			Duration: song.Duration,
		})
		cancelVC()
		vcJoinMs := time.Since(tVC).Milliseconds()
		if !activeRoom.isCurrentGen(gen) {
			if acc != nil && !settleVCAttempt(chatID, activeRoom, currentLease, gen, acc.ID, pool) {
				return session.ErrVCCleanupPending
			}
			return session.ErrLeaseLost
		}
		if vcErr != nil {
			if acc == nil {
				return vcErr
			}
			if !settleVCAttempt(chatID, activeRoom, currentLease, gen, acc.ID, pool) {
				return session.ErrVCCleanupPending
			}
			dropAdmission()
			return advancePlayback(bot, chatID, song.TrackID, currentLease, gen, nil, false, song.QueueEntryID)
		}
		log.Info("[PlaybackTiming]", "chat_id", chatID, "track_id", song.TrackID, "download_ms", downloadMs, "vc_join_ms", vcJoinMs, "queue_transition_ms", time.Since(tStart).Milliseconds())
		if currentLease != nil {
			snap := snapshotFromTrack(song, 0)
			renewCtx, cancelRenew := context.WithTimeout(context.Background(), 3*time.Second)
			_, renewErr := session.Default().RenewHeartbeat(renewCtx, currentLease, acc.ID, &snap)
			if renewErr == nil {
				renewErr = session.Default().ConfirmVCActive(renewCtx, currentLease, acc.ID, gen)
			}
			cancelRenew()
			if renewErr != nil {
				if !settleVCAttempt(chatID, activeRoom, currentLease, gen, acc.ID, pool) {
					return session.ErrVCCleanupPending
				}
				return renewErr
			}
		}
		activeRoom.mu.Lock()
		if activeRoom.playbackGen != gen || activeRoom.leaseHandle == nil || activeRoom.leaseHandle.LeaseToken != currentLease.LeaseToken {
			activeRoom.mu.Unlock()
			_ = settleVCAttempt(chatID, activeRoom, currentLease, gen, acc.ID, pool)
			return session.ErrLeaseLost
		}
		activeRoom.assistantID = acc.ID
		activeRoom.vcStreamActive = true
		activeRoom.vcMuted = false
		activeRoom.mu.Unlock()
	} else {
		commitCtx, cancelCommit := context.WithTimeout(context.Background(), 3*time.Second)
		if webNeedCommit {
			_, commitErr := session.Default().Commit(commitCtx, webHandle, "", snapshotFromTrack(song, 0))
			cancelCommit()
			if commitErr != nil {
				if reply != nil && reply.Id != 0 && bot != nil {
					_ = reply.Delete(bot, &td.DeleteMessagesOpts{Revoke: true})
				}
				HubInstance.BroadcastRoomState(bot, chatID)
				return commitErr
			}
		} else {
			snap := snapshotFromTrack(song, 0)
			_, renewErr := session.Default().RenewHeartbeat(commitCtx, webHandle, "", &snap)
			cancelCommit()
			if renewErr != nil {
				return renewErr
			}
		}
		leaseCommitted = true
		activeRoom.mu.Lock()
		if activeRoom.playbackGen != gen {
			activeRoom.mu.Unlock()
			if webNeedCommit {
				relCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = session.Default().Release(relCtx, webHandle)
				cancel()
			}
			return session.ErrLeaseLost
		}
		activeRoom.activeEngine = session.EngineWebApp
		activeRoom.leaseHandle = webHandle
		activeRoom.assistantID = ""
		activeRoom.startLeaseHeartbeatLocked(bot, webHandle, "")
		activeRoom.mu.Unlock()
	}

	title := html.EscapeString(song.Name)
	if strings.TrimSpace(song.URL) != "" {
		title = fmt.Sprintf("<a href='%s'>%s</a>", html.EscapeString(song.URL), title)
	}
	durTag := "LIVE"
	if song.Duration > 0 {
		durTag = utils.SecToMin(song.Duration)
	}
	text := fmt.Sprintf(
		"▸ <b>Now Playing</b>  <code>PLAYING</code>\n"+
			"────────────────────\n"+
			"🎵 %s\n"+
			"⏱ <b>Duration</b> · <code>%s</code>\n"+
			"👤 <b>Requested by</b> · %s",
		title,
		durTag,
		html.EscapeString(song.User),
	)

	Manager.playTrack(bot, chatID, song, gen)
	for _, notify := range onStarted {
		if notify != nil {
			notify(gen)
		}
	}
	Manager.CheckListenersCount(bot, chatID)
	prewarmUpcomingOrAutoplay(bot, chatID, song)

	nowPlayingNotifierMu.RLock()
	notifier := nowPlayingNotifier
	nowPlayingNotifierMu.RUnlock()
	if notifier != nil && bot != nil {
		if err := notifier(bot, reply, chatID, song); err != nil {
			bot.Logger.Error("Failed to send custom playback message", "chatID", chatID, "error", err)
			return nil
		}
		return nil
	}

	if reply == nil || reply.Id == 0 || bot == nil {
		return nil
	}
	markup := WebAppControlButtons("play", bot.Me().Usernames.EditableUsername, chatID)

	if _, err := reply.EditText(bot, text, &td.EditMessageTextOpts{
		ReplyMarkup:           markup,
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	}); err != nil {
		bot.Logger.Error("Failed to update playback message", "chatID", chatID, "error", err)
		return nil
	}

	return nil
}
