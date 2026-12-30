/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/disk"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"
	"log/slog"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	td "github.com/AshokShau/gotdbot"
)

type RoomPlayback struct {
	Status     string  `json:"status"`     // "playing", "paused", "stopped"
	Position   float64 `json:"position"`   // position in seconds
	ServerTime int64   `json:"serverTime"` // epoch ms
}

type TrackData struct {
	Ready     bool   `json:"ready"`
	ID        string `json:"id"`
	Title     string `json:"title"`
	Artist    string `json:"artist"`
	Duration  int32  `json:"duration"`
	AudioURL  string `json:"audioUrl,omitempty"`
	Thumbnail string `json:"thumbnail"`
	Platform  string `json:"platform"`
	User      string `json:"user"`
	URL       string `json:"url"`
}

type RoomStateData struct {
	Revision         uint64              `json:"revision"`
	Generation       uint64              `json:"generation"`
	RoomID           int64               `json:"roomId"`
	Track            *TrackData          `json:"track"`
	Playback         RoomPlayback        `json:"playback"`
	Queue            []*TrackData        `json:"queue"`
	Listeners        []ListenerInfo      `json:"listeners"`
	Loop             int                 `json:"loop"`
	Autoplay         bool                `json:"autoplay"`
	AutoplaySeed     *TrackData          `json:"autoplaySeed,omitempty"`
	ChatEnabled      bool                `json:"chatEnabled"`
	ChatCooldown     int                 `json:"chatCooldown"`
	ChatSettings     *store.ChatSettings `json:"chatSettings,omitempty"`
	VC               VCRoomState         `json:"vc"`
	ActiveEngine     string              `json:"activeEngine"`
	VCSession        *VCSessionInfo      `json:"vcSession,omitempty"`
	MiniAppListeners int                 `json:"miniAppListeners"`
}

type EventMessage struct {
	Event string `json:"event"`
	Data  any    `json:"data"`
}

type RoomState struct {
	mu                           sync.Mutex
	lastAccessUnixNano           atomic.Int64
	RoomID                       int64
	Status                       string  // "playing", "paused", "stopped"
	Position                     float64 // position at ServerTime
	ServerTime                   int64   // epoch ms
	BotClient                    *td.Client
	stopInFlight                 bool
	stopRetryCount               int
	emptyDrainToken              uint64
	emptyDrainTransportConfirmed bool
	controlMu                    sync.Mutex
	graceTimer                   *time.Timer
	graceGen                     uint64
	vcGracePlaybackGen           uint64
	vcGraceLease                 string
	trackEndTimer                *time.Timer
	trackTimerGen                uint64
	lingerTimer                  *time.Timer
	lingerGen                    uint64
	currentTrackID               string
	lastFinishedTrackID          string
	lastFinishedAt               time.Time
	lastFinishedGen              uint64
	hasFinishedGen               bool
	isTransitioning              bool
	transitionID                 uint64
	playbackGen                  uint64
	nextTracks                   []*utils.PlayerCache
	autoplaySeed                 *utils.PlayerCache
	autoplayCancel               context.CancelFunc
	recentManualSeeds            []sessionSeed
	recentPlayedIDs              []string
	recentPlayedTitles           []string
	leaseHandle                  *session.LeaseHandle
	startInFlight                bool
	currentEntryID               string
	activeEngine                 session.EngineType
	assistantID                  string
	vcMuted                      bool
	mutedTracksEnded             int
	vcBanned                     bool
	vcStreamActive               bool
	handoverPending              bool
	hadMiniAppListeners          bool
	vcBanCooldownUntil           time.Time
	vcBanRetryCount              int
	heartbeatCancel              context.CancelFunc
}

func (r *RoomState) cancelLingerTimerLocked() {
	r.lingerGen++
	if r.lingerTimer != nil {
		r.lingerTimer.Stop()
		r.lingerTimer = nil
	}
}

func (r *RoomState) nextPlaybackGenLocked() uint64 {
	r.playbackGen++
	return r.playbackGen
}

func (r *RoomState) isCurrentGen(gen uint64) bool {
	if gen == 0 {
		return true
	}
	r.mu.Lock()
	cur := r.playbackGen
	r.mu.Unlock()
	return cur == gen
}

type RoomPlayerManager struct {
	mu       sync.RWMutex
	rooms    map[int64]*RoomState
	accesses uint64
}

const (
	idleRoomTTL        = 30 * time.Minute
	idleRoomHighWater  = 4096
	idleRoomSweepEvery = 64
)

var Manager = &RoomPlayerManager{
	rooms: make(map[int64]*RoomState),
}

func (m *RoomPlayerManager) getOrCreate(bot *td.Client, chatID int64) *RoomState {
	m.mu.Lock()
	activeRoom, ok := m.rooms[chatID]
	if !ok {
		activeRoom = &RoomState{
			RoomID:     chatID,
			Status:     "stopped",
			Position:   0,
			ServerTime: time.Now().UnixMilli(),
			BotClient:  bot,
		}
		activeRoom.lastAccessUnixNano.Store(time.Now().UnixNano())
		m.rooms[chatID] = activeRoom
	}
	activeRoom.lastAccessUnixNano.Store(time.Now().UnixNano())
	m.accesses++
	sweep := m.accesses%idleRoomSweepEvery == 0 || len(m.rooms) > idleRoomHighWater
	m.mu.Unlock()
	if ok && bot != nil {
		activeRoom.mu.Lock()
		if activeRoom.BotClient == nil {
			activeRoom.BotClient = bot
		}
		activeRoom.mu.Unlock()
	}
	if sweep {
		m.pruneIdleRooms(time.Now(), idleRoomTTL, chatID)
		room.ChatCache.PruneExpiredCooldowns(time.Now())
	}
	return activeRoom
}

func (m *RoomPlayerManager) pruneIdleRooms(now time.Time, ttl time.Duration, protectedIDs ...int64) int {
	cutoff := now.Add(-ttl).UnixNano()
	type candidate struct {
		id       int64
		room     *RoomState
		accessed int64
	}
	m.mu.RLock()
	candidates := make([]candidate, 0)
	for id, r := range m.rooms {
		accessed := r.lastAccessUnixNano.Load()
		if accessed != 0 && accessed < cutoff {
			candidates = append(candidates, candidate{id: id, room: r, accessed: accessed})
		}
	}
	m.mu.RUnlock()

	evicted := 0
	for _, item := range candidates {
		if len(protectedIDs) != 0 && item.id == protectedIDs[0] {
			continue
		}
		if HubInstance != nil && len(HubInstance.GetListeners(item.id)) != 0 {
			continue
		}
		item.room.mu.Lock()
		idle := item.room.Status != "playing" && item.room.Status != "paused" &&
			item.room.activeEngine != session.EngineVCAssistant && item.room.leaseHandle == nil && item.room.emptyDrainToken == 0
		item.room.mu.Unlock()
		if !idle || item.room.lastAccessUnixNano.Load() != item.accessed {
			continue
		}
		m.mu.Lock()
		if m.rooms[item.id] == item.room && item.room.lastAccessUnixNano.Load() == item.accessed {
			item.room.mu.Lock()
			idle = item.room.Status != "playing" && item.room.Status != "paused" &&
				item.room.activeEngine != session.EngineVCAssistant && item.room.leaseHandle == nil && item.room.emptyDrainToken == 0
			pastTTL := item.accessed < cutoff
			if idle && pastTTL {
				noConnectedClients := HubInstance == nil
				if HubInstance != nil {
					HubInstance.mu.RLock()
					noConnectedClients = len(HubInstance.clients[item.id]) == 0
				}
				if noConnectedClients {
					delete(m.rooms, item.id)
					evicted++
				}
				if HubInstance != nil {
					HubInstance.mu.RUnlock()
				}
			}
			item.room.mu.Unlock()
		}
		m.mu.Unlock()
	}
	return evicted
}

func (r *RoomState) getCurrentPosition() float64 {
	r.mu.Lock()
	defer r.mu.Unlock()

	if r.Status != "playing" {
		return r.Position
	}

	track := room.ChatCache.GetPlayingTrack(r.RoomID)
	if track != nil {
		isReady := track.FilePath != ""
		if !isReady {
			return 0
		}
	}

	elapsed := float64(time.Now().UnixMilli()-r.ServerTime) / 1000.0
	currPos := r.Position + elapsed

	if track != nil && track.Duration > 0 && currPos >= float64(track.Duration) {
		currPos = float64(track.Duration)
	}

	return currPos
}

func (m *RoomPlayerManager) playTrack(bot *td.Client, chatID int64, track *utils.PlayerCache, gen uint64) {
	activeRoom := m.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	current := room.ChatCache.GetPlayingTrack(chatID)
	if track == nil || current == nil || current.TrackID != track.TrackID || activeRoom.playbackGen != gen {
		activeRoom.mu.Unlock()
		return
	}
	activeRoom.cancelGraceTimerLocked()
	activeRoom.Status = "playing"
	activeRoom.Position = 0
	activeRoom.ServerTime = time.Now().UnixMilli()
	activeRoom.isTransitioning = false

	activeRoom.currentTrackID = track.TrackID
	activeRoom.currentEntryID = track.QueueEntryID
	disk.SetPlaying(chatID, track.FilePath)
	activeRoom.scheduleTrackEndTimerLocked(track.Duration, 0)

	activeRoom.mu.Unlock()
	HubInstance.BroadcastRoomState(bot, chatID)
}

func (r *RoomState) cancelGraceTimerLocked() {
	r.graceGen++
	if r.graceTimer != nil {
		r.graceTimer.Stop()
		r.graceTimer = nil
	}
}

func (r *RoomState) cancelTrackEndTimerLocked() {
	r.trackTimerGen++
	if r.trackEndTimer != nil {
		r.trackEndTimer.Stop()
		r.trackEndTimer = nil
	}
}

func (r *RoomState) scheduleTrackEndTimerLocked(durationSec int32, startPosSec float64) {
	r.cancelTrackEndTimerLocked()
	if durationSec <= 0 {
		return
	}

	remSec := float64(durationSec) - startPosSec
	if remSec <= 0 {
		remSec = 0.1
	}

	chatID := r.RoomID
	trackID := r.currentTrackID
	expectedGen := r.playbackGen
	timerGen := r.trackTimerGen
	d := time.Duration(remSec * float64(time.Second))

	r.trackEndTimer = time.AfterFunc(d, func() {
		r.mu.Lock()
		if r.Status != "playing" || r.currentTrackID != trackID || r.playbackGen != expectedGen || r.trackTimerGen != timerGen {
			r.mu.Unlock()
			return
		}
		bot := r.BotClient
		owner := r.leaseHandle
		r.mu.Unlock()

		_ = playNextForPlayback(bot, chatID, trackID, owner, expectedGen, &timerGen)
	})
}

func (m *RoomPlayerManager) CheckListenersCount(bot *td.Client, chatID int64) {
	activeRoom := m.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	defer activeRoom.mu.Unlock()

	if activeRoom.Status == "stopped" || activeRoom.activeEngine == session.EngineVCAssistant {
		return
	}

	listenerCount := len(HubInstance.GetListeners(chatID))
	if listenerCount == 0 {
		if activeRoom.graceTimer == nil {
			activeRoom.graceGen++
			gen := activeRoom.graceGen
			playGen, owner := activeRoom.playbackGen, activeRoom.leaseHandle
			log.Debug("[WebApp] VC empty, starting 40s grace timer", "chatID", chatID)
			activeRoom.graceTimer = time.AfterFunc(40*time.Second, func() {
				activeRoom.mu.Lock()
				if activeRoom.graceTimer == nil || activeRoom.graceGen != gen {
					activeRoom.mu.Unlock()
					return
				}
				activeRoom.graceTimer = nil
				if activeRoom.playbackGen != playGen || len(HubInstance.GetListeners(chatID)) != 0 {
					activeRoom.mu.Unlock()
					return
				}
				b := activeRoom.BotClient
				status := activeRoom.Status
				activeRoom.mu.Unlock()

				log.Debug("[WebApp] 40s grace timer expired, stopping playback session", "chatID", chatID)
				if status != "stopped" {
					m.stopOwnedIf(b, chatID, owner, playGen, func() bool {
						return activeRoom.graceGen == gen && activeRoom.playbackGen == playGen &&
							activeRoom.Status != "stopped" && len(HubInstance.GetListeners(chatID)) == 0
					})
				}
			})
		}
	} else {
		if activeRoom.graceTimer != nil {
			log.Info("[WebApp] Listener rejoined, canceling grace timer", "chatID", chatID)
			activeRoom.cancelGraceTimerLocked()
		}
	}
}

// controlPlayback serializes controls without holding the room lock during bridge I/O.
func (m *RoomPlayerManager) controlPlayback(c *td.Client, chatID int64, action string, seconds float64) (float64, error) {
	r := m.getOrCreate(c, chatID)
	r.controlMu.Lock()
	defer r.controlMu.Unlock()
	r.mu.Lock()
	if r.startInFlight || r.stopInFlight || r.isTransitioning || (r.Status != "playing" && r.Status != "paused") {
		r.mu.Unlock()
		return 0, fmt.Errorf("no stable playback")
	}
	gen, handle, engine, aid := r.playbackGen, r.leaseHandle, r.activeEngine, r.assistantID
	status, position, serverTime := r.Status, r.Position, r.ServerTime
	track := room.ChatCache.GetPlayingTrack(chatID)
	if (action == "resume" && status == "playing") || (action == "pause" && status == "paused") {
		pos := position
		if status == "playing" {
			pos += float64(time.Now().UnixMilli()-serverTime) / 1000
		}
		if track != nil && track.Duration > 0 && pos > float64(track.Duration) {
			pos = float64(track.Duration)
		}
		r.mu.Unlock()
		return pos, nil
	}
	if action == "seek" {
		if seconds < 0 {
			seconds = 0
		}
		if track != nil && track.Duration > 0 && seconds > float64(track.Duration) {
			seconds = float64(track.Duration)
		}
	}
	// Hold the same per-room admission guard during the transport mutation.
	r.startInFlight = true
	// Invalidate an already-running timer before sending the control.
	r.cancelTrackEndTimerLocked()
	r.mu.Unlock()

	var controlErr error
	attempted := false
	if engine == session.EngineVCAssistant {
		pool := assistant.DefaultPool()
		drv := pool.Driver()
		if aid == "" {
			aid = pool.ActiveAssistantForChat(chatID)
		}
		if drv == nil || aid == "" || handle == nil {
			controlErr = fmt.Errorf("voice chat playback unavailable")
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			ctx = fencePlayback(ctx, handle, gen)
			if gen > 0 {
				controlErr = session.Default().BeginVCAttempt(ctx, handle, aid, gen)
			}
			if controlErr == nil {
				attempted = true
				switch action {
				case "pause":
					controlErr = drv.Pause(ctx, aid, chatID)
				case "resume":
					controlErr = drv.Resume(ctx, aid, chatID)
				case "seek":
					controlErr = drv.Seek(ctx, aid, chatID, seconds)
				}
				if gen > 0 && controlErr == nil {
					controlErr = session.Default().ConfirmVCActive(ctx, handle, aid, gen)
				}
			}
			cancel()
		}
	}

	r.mu.Lock()
	r.startInFlight = false
	if r.playbackGen != gen || r.leaseHandle != handle {
		r.mu.Unlock()
		return 0, session.ErrLeaseLost
	}
	now := time.Now().UnixMilli()
	pos := position
	if status == "playing" {
		pos += float64(now-serverTime) / 1000
	}
	if track != nil && track.Duration > 0 {
		if pos < 0 {
			pos = 0
		} else if pos > float64(track.Duration) {
			pos = float64(track.Duration)
		}
	}
	finishedWhilePausing := controlErr == nil && action == "pause" && status == "playing" && track != nil && track.Duration > 0 && pos >= float64(track.Duration)
	if controlErr == nil {
		switch action {
		case "pause":
			if !finishedWhilePausing {
				r.Status, r.Position, r.ServerTime = "paused", pos, now
			}
		case "resume":
			if track != nil && track.Duration > 0 && position > float64(track.Duration) {
				position = float64(track.Duration)
			}
			r.Status, r.Position, r.ServerTime = "playing", position, now
			pos = position
			if engine == session.EngineVCAssistant {
				r.vcMuted = false
				r.mutedTracksEnded = 0
			}
		case "seek":
			r.Position, r.ServerTime = seconds, now
			pos = seconds
		}
	}
	if r.Status == "playing" && track != nil {
		timerPos := r.Position + float64(now-r.ServerTime)/1000
		r.currentTrackID = track.TrackID
		r.scheduleTrackEndTimerLocked(track.Duration, timerPos)
	}
	r.mu.Unlock()
	if controlErr != nil {
		if engine == session.EngineVCAssistant && attempted {
			m.stopOwnedIf(c, chatID, handle, gen, nil)
		}
		return pos, controlErr
	}
	if finishedWhilePausing {
		if err := playNextForPlayback(c, chatID, track.TrackID, handle, gen, nil); err != nil {
			return pos, err
		}
		return pos, nil
	}
	HubInstance.BroadcastRoomState(c, chatID)
	return pos, nil
}

func (m *RoomPlayerManager) Pause(c *td.Client, chatID int64) (float64, error) {
	return m.controlPlayback(c, chatID, "pause", 0)
}
func (m *RoomPlayerManager) Resume(c *td.Client, chatID int64) (float64, error) {
	return m.controlPlayback(c, chatID, "resume", 0)
}
func (m *RoomPlayerManager) SeekRoom(c *td.Client, chatID int64, seconds float64) (float64, error) {
	return m.controlPlayback(c, chatID, "seek", seconds)
}

func (m *RoomPlayerManager) Stop(c *td.Client, chatID int64) bool {
	r := m.getOrCreate(c, chatID)
	r.mu.Lock()
	local := r.leaseHandle
	busy := r.startInFlight
	r.mu.Unlock()
	if busy {
		return false
	}
	if local == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		doc, engine, err := session.Default().Current(ctx, chatID)
		cancel()
		if err != nil {
			return false
		}
		if doc != nil && doc.HasExactVC() {
			h := &session.LeaseHandle{ChatID: chatID, Engine: session.EngineVCAssistant, LeaseToken: doc.LeaseToken, BootID: doc.OwnerBootID, Version: doc.AttemptVersion}
			r.mu.Lock()
			if r.leaseHandle != nil || r.startInFlight {
				r.mu.Unlock()
				return false
			}
			r.leaseHandle = h
			r.assistantID = doc.AttemptAssistant
			r.activeEngine = session.EngineVCAssistant
			r.playbackGen = doc.AttemptGeneration
			r.Status = "stopping"
			r.mu.Unlock()
		} else if engine != session.EngineNone {
			return false
		}
	}
	return m.stopOwnedIf(c, chatID, nil, 0, nil)
}

// stopOwned only tears down the specified generation when one is supplied.
func (m *RoomPlayerManager) stopOwned(c *td.Client, chatID int64, expected *session.LeaseHandle, generation uint64) {
	m.stopOwnedIf(c, chatID, expected, generation, nil)
}

func (m *RoomPlayerManager) stopOwnedIf(c *td.Client, chatID int64, expected *session.LeaseHandle, generation uint64, check func() bool) bool {
	activeRoom := m.getOrCreate(c, chatID)
	activeRoom.mu.Lock()
	if expected != nil && (activeRoom.leaseHandle == nil || activeRoom.leaseHandle.LeaseToken != expected.LeaseToken || (generation != 0 && activeRoom.playbackGen != generation)) {
		activeRoom.mu.Unlock()
		return false
	}
	if check != nil && !check() {
		activeRoom.mu.Unlock()
		return false
	}
	handle, gen := activeRoom.leaseHandle, activeRoom.playbackGen
	drainToken := activeRoom.emptyDrainToken
	activeRoom.cancelGraceTimerLocked()
	activeRoom.cancelTrackEndTimerLocked()
	activeRoom.cancelLingerTimerLocked()
	prevAssistant := activeRoom.assistantID
	if activeRoom.startInFlight || activeRoom.stopInFlight {
		activeRoom.mu.Unlock()
		return false
	}
	if (activeRoom.activeEngine == session.EngineVCAssistant || prevAssistant != "") && handle != nil && !(drainToken != 0 && activeRoom.emptyDrainTransportConfirmed) {
		activeRoom.Status = "stopping"
		activeRoom.stopInFlight = true
		activeRoom.mu.Unlock()
		var stopErr error
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		doc, _, readErr := session.Default().Current(ctx, chatID)
		switch {
		case readErr != nil || doc == nil || doc.LeaseToken != handle.LeaseToken:
			stopErr = session.ErrLeaseLost
		case !doc.HasUnresolvedVC():
			if doc.VCTransportState != session.VCReserved && doc.VCTransportState != session.VCReleased {
				stopErr = session.ErrVCCleanupPending
			}
		case !doc.HasExactVC() || doc.AttemptVersion != handle.Version:
			stopErr = session.ErrVCCleanupPending
		default:
			drv := assistant.DefaultPool().Driver()
			if drv == nil {
				stopErr = session.ErrVCCleanupPending
			} else {
				ackGen, ackAid := doc.AttemptGeneration, doc.AttemptAssistant
				stopErr = session.Default().PrepareVCStop(ctx, handle, ackAid, ackGen)
				if stopErr == nil {
					stopErr = drv.Stop(fencePlayback(ctx, handle, ackGen), ackAid, chatID)
				}
				if stopErr == nil {
					stopErr = clearConfirmedAttempt(ctx, handle, ackGen)
				}
			}
		}
		cancel()
		activeRoom.mu.Lock()
		activeRoom.stopInFlight = false
		if activeRoom.leaseHandle != handle || activeRoom.playbackGen != gen || activeRoom.emptyDrainToken != drainToken {
			activeRoom.mu.Unlock()
			return false
		}
		if stopErr != nil {
			// Preserve the fence and assistant assignment. Never release a room
			// for takeover while the previous call might still be streaming.
			activeRoom.stopRetryCount++
			retry := activeRoom.stopRetryCount <= 3
			activeRoom.mu.Unlock()
			if retry {
				time.AfterFunc(3*time.Second, func() { m.stopOwnedIf(c, chatID, handle, gen, func() bool { return activeRoom.Status == "stopping" }) })
			}
			slog.Warn("[VC] stop not confirmed", "chat_id", chatID)
			HubInstance.BroadcastRoomState(c, chatID)
			return false
		}
	}
	// If this is automatic empty completion, do not discard the exact local
	// ownership or reopen queue admission until the durable release is known.
	releasedBeforeReset := false
	if drainToken != 0 {
		activeRoom.emptyDrainTransportConfirmed = true
		if handle != nil {
			activeRoom.stopInFlight = true
			activeRoom.mu.Unlock()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			releaseErr := session.Default().Release(ctx, handle)
			cancel()
			activeRoom.mu.Lock()
			activeRoom.stopInFlight = false
			if activeRoom.leaseHandle != handle || activeRoom.playbackGen != gen || activeRoom.emptyDrainToken != drainToken {
				activeRoom.mu.Unlock()
				return false
			}
			if releaseErr != nil && !errors.Is(releaseErr, session.ErrLeaseLost) {
				activeRoom.stopRetryCount++
				retry := activeRoom.stopRetryCount <= 3
				activeRoom.mu.Unlock()
				if retry {
					time.AfterFunc(3*time.Second, func() {
						m.stopOwnedIf(c, chatID, handle, gen, func() bool { return activeRoom.emptyDrainToken == drainToken && activeRoom.Status == "stopping" })
					})
				}
				HubInstance.BroadcastRoomState(c, chatID)
				return false
			}
			releasedBeforeReset = true
		}
	}
	activeRoom.stopRetryCount = 0
	activeRoom.stopLeaseHeartbeatLocked()
	if activeRoom.autoplayCancel != nil {
		activeRoom.autoplayCancel()
		activeRoom.autoplayCancel = nil
	}
	activeRoom.Status = "stopped"
	activeRoom.Position = 0
	activeRoom.ServerTime = time.Now().UnixMilli()
	activeRoom.currentTrackID = ""
	activeRoom.currentEntryID = ""
	activeRoom.lastFinishedTrackID = ""
	activeRoom.lastFinishedAt = time.Time{}
	activeRoom.hasFinishedGen = false
	activeRoom.leaseHandle = nil
	activeRoom.activeEngine = session.EngineNone
	activeRoom.assistantID = ""
	activeRoom.vcMuted = false
	activeRoom.mutedTracksEnded = 0
	activeRoom.vcBanned = false
	activeRoom.vcStreamActive = false
	activeRoom.handoverPending = false
	activeRoom.hadMiniAppListeners = false
	disk.SetPlaying(chatID, "")
	activeRoom.isTransitioning = false
	activeRoom.transitionID++
	activeRoom.nextPlaybackGenLocked()
	activeRoom.nextTracks = nil
	activeRoom.autoplaySeed = nil
	room.ChatCache.ClearPlayback(chatID)
	if drainToken != 0 {
		room.ChatCache.EndEmptyDrain(chatID, drainToken)
		activeRoom.emptyDrainToken = 0
		activeRoom.emptyDrainTransportConfirmed = false
	}
	EmptyVCGrace.Cancel(chatID)
	activeRoom.mu.Unlock()

	clearWebAppActiveNoticeCooldown(chatID)

	if prevAssistant != "" {
		assistant.DefaultPool().MarkInactive(prevAssistant, chatID)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	releaseOK := true
	if handle != nil && !releasedBeforeReset {
		if err := session.Default().Release(ctx, handle); err != nil && !errors.Is(err, session.ErrLeaseLost) {
			releaseOK = false
		}
	}
	cancel()
	HubInstance.BroadcastRoomState(c, chatID)
	return releaseOK
}

func (m *RoomPlayerManager) PlayedTime(c *td.Client, chatID int64) (float64, error) {
	activeRoom := m.getOrCreate(c, chatID)
	return activeRoom.getCurrentPosition(), nil
}

func trackDataFromCache(track *utils.PlayerCache) *TrackData {
	return &TrackData{
		ID: track.TrackID, Ready: track.FilePath != "", Title: track.Name,
		Artist: track.Channel, Duration: track.Duration, Thumbnail: track.Thumbnail,
		Platform: track.Platform, User: track.User, URL: track.URL,
	}
}

func streamURL(chatID int64, trackID, filePath string) string {
	version := "missing"
	if info, err := os.Stat(filePath); err == nil {
		version = streamVersion(filePath, info)
	}
	return "/stream?track_id=" + url.QueryEscape(trackID) + "&chat_id=" + strconv.FormatInt(chatID, 10) + "&v=" + version
}

func streamVersion(filePath string, info os.FileInfo) string {
	identity := filePath + ":" + strconv.FormatInt(info.Size(), 10) + ":" + strconv.FormatInt(info.ModTime().UnixNano(), 10)
	digest := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(digest[:8])
}

func (m *RoomPlayerManager) GetRoomStateData(c *td.Client, chatID int64) RoomStateData {
	activeRoom := m.getOrCreate(c, chatID)
	snapshotTime := time.Now().UnixMilli()
	activeRoom.mu.Lock()
	currentTrackID := activeRoom.currentTrackID
	status := activeRoom.Status
	pos := activeRoom.Position
	sTime := activeRoom.ServerTime
	vcMuted := activeRoom.vcMuted
	vcBanned := activeRoom.vcBanned
	vcStreamActive := activeRoom.vcStreamActive
	handoverPending := activeRoom.handoverPending
	playbackGen := activeRoom.playbackGen
	autoplaySeed := activeRoom.autoplaySeed
	preparedTracks := append([]*utils.PlayerCache(nil), activeRoom.nextTracks...)
	autoplayState := room.ChatCache.GetAutoplay(chatID)
	if status == "playing" {
		elapsed := float64(snapshotTime-sTime) / 1000.0
		pos += elapsed
	}
	activeRoom.mu.Unlock()
	queueTracks := room.ChatCache.GetQueue(chatID)
	var playingTrack *utils.PlayerCache
	if len(queueTracks) > 0 {
		playingTrack = queueTracks[0]
	}
	var autoplaySeedData *TrackData
	if autoplaySeed != nil && autoplayState && playingTrack != nil && playingTrack.User == utils.AutoPlay {
		autoplaySeedData = trackDataFromCache(autoplaySeed)
	}
	var trackData *TrackData
	if playingTrack != nil {
		isReady := currentTrackID == playingTrack.TrackID && status != "loading" && playingTrack.FilePath != ""
		if !isReady {
			pos = 0
		}

		var audioURL string
		if !strings.EqualFold(playingTrack.Platform, utils.Spotify) && playingTrack.FilePath != "" && (strings.HasPrefix(playingTrack.FilePath, "http://") || strings.HasPrefix(playingTrack.FilePath, "https://")) {
			audioURL = playingTrack.FilePath
		} else {
			audioURL = streamURL(chatID, playingTrack.TrackID, playingTrack.FilePath)
		}

		if !isReady {
			audioURL = ""
			status = "loading"
		}
		trackData = trackDataFromCache(playingTrack)
		trackData.Ready = isReady
		trackData.AudioURL = audioURL
	} else {
		status = "stopped"
		pos = 0
	}

	var queueData []*TrackData
	if len(queueTracks) > 1 {
		for _, q := range queueTracks[1:] {
			if q == nil {
				continue
			}
			queueData = append(queueData, trackDataFromCache(q))
		}
	}
	for _, next := range preparedTracks {
		if next != nil {
			queueData = append(queueData, trackDataFromCache(next))
		}
	}

	listenersList := HubInstance.GetListeners(chatID)
	loopCount := room.ChatCache.GetLoopCount(chatID)
	chatEnabled := store.Instance.GetChatEnabled(chatID)
	chatCooldown := store.Instance.GetChatCooldown(chatID)
	chatSettings, settingsErr := store.Instance.GetChatSettings(chatID)
	if settingsErr != nil {
		log.Warn("Unable to load group settings", "chat_id", chatID)
	}

	vcRoom := VCManagerInstance.GetOrCreateRoom(chatID)
	vcState := vcRoom.GetState()

	miniAppListeners := HubInstance.CountActiveMusicListeners(chatID)
	effEngine, sessionDoc := activeEngineForChat(chatID)
	reportedEngine := effEngine
	var vcSession *VCSessionInfo
	if effEngine == session.EngineVCAssistant {
		if !vcStreamActive && !vcMuted && !vcBanned && status == "playing" {
			status = "stopped"
			pos = 0
		}
		if playingTrack == nil && !vcMuted && !vcBanned && vcStreamActive && status == "stopped" {
			activeRoom.mu.Lock()
			if activeRoom.Status == "playing" {
				status = "playing"
			}
			activeRoom.mu.Unlock()
		}
		cleanupPending := sessionDoc == nil || sessionDoc.VCTransportState != session.VCActive || sessionDoc.IsExpired(time.Now()) || sessionDoc.OwnerBootID != session.Default().BootID() || vcMuted || vcBanned || handoverPending || status == "stopping"
		if trackData != nil {
			trackData.AudioURL = ""
		}
		if cleanupPending {
			status = "stopping"
			pos = 0
		}
		vcSession = &VCSessionInfo{
			Active:          !cleanupPending,
			CleanupPending:  cleanupPending,
			Engine:          string(session.EngineVCAssistant),
			Muted:           vcMuted,
			Banned:          vcBanned,
			HandoverPending: handoverPending,
			JoinURL:         JoinVoiceChatURL(chatID),
		}
		if sessionDoc != nil {
			vcSession.TrackTitle = sessionDoc.Track.Title
			vcSession.TrackURL = sessionDoc.Track.URL
			vcSession.RequestedBy = sessionDoc.Track.RequestedBy
			vcSession.AssistantID = sessionDoc.AssistantID
		}
		if vcSession.TrackTitle == "" && playingTrack != nil {
			vcSession.TrackTitle = playingTrack.Name
			vcSession.TrackURL = playingTrack.URL
			vcSession.RequestedBy = playingTrack.User
		}
	}

	return RoomStateData{
		RoomID:     chatID,
		Generation: playbackGen,
		Track:      trackData,
		Playback: RoomPlayback{
			Status:     status,
			Position:   pos,
			ServerTime: snapshotTime,
		},
		Queue:            queueData,
		Listeners:        listenersList,
		Loop:             loopCount,
		Autoplay:         autoplayState,
		AutoplaySeed:     autoplaySeedData,
		ChatEnabled:      chatEnabled,
		ChatCooldown:     chatCooldown,
		ChatSettings:     chatSettings,
		VC:               vcState,
		ActiveEngine:     string(reportedEngine),
		VCSession:        vcSession,
		MiniAppListeners: miniAppListeners,
	}
}
