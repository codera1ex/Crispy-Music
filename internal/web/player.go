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
	mu                  sync.Mutex
	RoomID              int64
	Status              string  // "playing", "paused", "stopped"
	Position            float64 // position at ServerTime
	ServerTime          int64   // epoch ms
	BotClient           *td.Client
	graceTimer          *time.Timer
	trackEndTimer       *time.Timer
	lingerTimer         *time.Timer
	lingerGen           uint64
	currentTrackID      string
	lastFinishedTrackID string
	lastFinishedAt      time.Time
	isTransitioning     bool
	transitionID        uint64
	playbackGen         uint64
	nextTracks          []*utils.PlayerCache
	autoplaySeed        *utils.PlayerCache
	autoplayCancel      context.CancelFunc
	recentManualSeeds   []sessionSeed
	recentPlayedIDs     []string
	recentPlayedTitles  []string
	leaseHandle         *session.LeaseHandle
	activeEngine        session.EngineType
	assistantID         string
	vcMuted             bool
	mutedTracksEnded    int
	vcBanned            bool
	vcStreamActive      bool
	handoverPending     bool
	hadMiniAppListeners bool
	vcBanCooldownUntil  time.Time
	vcBanRetryCount     int
	heartbeatCancel     context.CancelFunc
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
	mu    sync.RWMutex
	rooms map[int64]*RoomState
}

var Manager = &RoomPlayerManager{
	rooms: make(map[int64]*RoomState),
}

func (m *RoomPlayerManager) getOrCreate(bot *td.Client, chatID int64) *RoomState {
	m.mu.Lock()
	defer m.mu.Unlock()

	activeRoom, ok := m.rooms[chatID]
	if !ok {
		activeRoom = &RoomState{
			RoomID:     chatID,
			Status:     "stopped",
			Position:   0,
			ServerTime: time.Now().UnixMilli(),
			BotClient:  bot,
		}
		m.rooms[chatID] = activeRoom
	} else if activeRoom.BotClient == nil && bot != nil {
		activeRoom.BotClient = bot
	}
	return activeRoom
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
	disk.SetPlaying(chatID, track.FilePath)
	activeRoom.scheduleTrackEndTimerLocked(track.Duration, 0)

	activeRoom.mu.Unlock()
	HubInstance.BroadcastRoomState(bot, chatID)
}

func (r *RoomState) cancelGraceTimerLocked() {
	if r.graceTimer != nil {
		r.graceTimer.Stop()
		r.graceTimer = nil
	}
}

func (r *RoomState) cancelTrackEndTimerLocked() {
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
	d := time.Duration(remSec * float64(time.Second))

	r.trackEndTimer = time.AfterFunc(d, func() {
		r.mu.Lock()
		if r.Status != "playing" || r.currentTrackID != trackID || (expectedGen != 0 && r.playbackGen != expectedGen) {
			r.mu.Unlock()
			return
		}
		bot := r.BotClient
		owner := r.leaseHandle
		r.mu.Unlock()

		_ = playNextForOwnedTrack(bot, chatID, trackID, owner, expectedGen)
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
			log.Debug("[WebApp] VC empty, starting 40s grace timer", "chatID", chatID)
			activeRoom.graceTimer = time.AfterFunc(40*time.Second, func() {
				activeRoom.mu.Lock()
				if activeRoom.graceTimer == nil {
					activeRoom.mu.Unlock()
					return
				}
				activeRoom.graceTimer = nil
				b := activeRoom.BotClient
				status := activeRoom.Status
				activeRoom.mu.Unlock()

				log.Debug("[WebApp] 40s grace timer expired, stopping playback session", "chatID", chatID)
				if status != "stopped" {
					_ = handleNoSong(b, chatID)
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

func (m *RoomPlayerManager) Pause(c *td.Client, chatID int64) (float64, error) {
	activeRoom := m.getOrCreate(c, chatID)
	activeRoom.mu.Lock()
	pos := activeRoom.Position
	if activeRoom.Status == "playing" {
		elapsed := float64(time.Now().UnixMilli()-activeRoom.ServerTime) / 1000.0
		pos += elapsed
	}
	activeRoom.Status = "paused"
	activeRoom.Position = pos
	activeRoom.ServerTime = time.Now().UnixMilli()
	activeRoom.cancelTrackEndTimerLocked()
	handle, gen := activeRoom.leaseHandle, activeRoom.playbackGen
	activeRoom.mu.Unlock()

	if aid, drv, ok := vcControlActive(chatID); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		ctx = fencePlayback(ctx, handle, gen)
		err := drv.Pause(ctx, aid, chatID)
		cancel()
		if err != nil {
			assistant.DefaultPool().RecordError(aid, chatID, err)
			return pos, err
		}
	}

	HubInstance.BroadcastRoomState(c, chatID)
	return pos, nil
}

func (m *RoomPlayerManager) Resume(c *td.Client, chatID int64) (float64, error) {
	activeRoom := m.getOrCreate(c, chatID)
	activeRoom.mu.Lock()
	activeRoom.Status = "playing"
	activeRoom.ServerTime = time.Now().UnixMilli()
	pos := activeRoom.Position
	track := room.ChatCache.GetPlayingTrack(chatID)
	if track != nil {
		activeRoom.currentTrackID = track.TrackID
		activeRoom.scheduleTrackEndTimerLocked(track.Duration, pos)
	}
	handle, gen := activeRoom.leaseHandle, activeRoom.playbackGen
	activeRoom.mu.Unlock()

	if aid, drv, ok := vcControlActive(chatID); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		ctx = fencePlayback(ctx, handle, gen)
		err := drv.Resume(ctx, aid, chatID)
		cancel()
		if err != nil {
			assistant.DefaultPool().RecordError(aid, chatID, err)
			return pos, err
		}
		activeRoom.mu.Lock()
		activeRoom.vcMuted = false
		activeRoom.mutedTracksEnded = 0
		activeRoom.mu.Unlock()
	}

	HubInstance.BroadcastRoomState(c, chatID)
	return pos, nil
}

func (m *RoomPlayerManager) SeekRoom(c *td.Client, chatID int64, seconds float64) (float64, error) {
	activeRoom := m.getOrCreate(c, chatID)
	activeRoom.mu.Lock()
	if seconds < 0 {
		seconds = 0
	}
	track := room.ChatCache.GetPlayingTrack(chatID)
	if track != nil && track.Duration > 0 && seconds > float64(track.Duration) {
		seconds = float64(track.Duration)
	}
	activeRoom.Position = seconds
	activeRoom.ServerTime = time.Now().UnixMilli()
	pos := activeRoom.Position
	if activeRoom.Status == "playing" && track != nil {
		activeRoom.currentTrackID = track.TrackID
		activeRoom.scheduleTrackEndTimerLocked(track.Duration, pos)
	}
	handle, gen := activeRoom.leaseHandle, activeRoom.playbackGen
	activeRoom.mu.Unlock()

	if aid, drv, ok := vcControlActive(chatID); ok {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		ctx = fencePlayback(ctx, handle, gen)
		err := drv.Seek(ctx, aid, chatID, pos)
		cancel()
		if err != nil {
			assistant.DefaultPool().RecordError(aid, chatID, err)
			return pos, err
		}
	}

	HubInstance.BroadcastRoomState(c, chatID)
	return pos, nil
}

func (m *RoomPlayerManager) Stop(c *td.Client, chatID int64) {
	m.stopOwned(c, chatID, nil, 0)
}

// stopOwned only tears down the specified generation when one is supplied.
func (m *RoomPlayerManager) stopOwned(c *td.Client, chatID int64, expected *session.LeaseHandle, generation uint64) {
	activeRoom := m.getOrCreate(c, chatID)
	activeRoom.mu.Lock()
	if expected != nil && (activeRoom.leaseHandle == nil || activeRoom.leaseHandle.LeaseToken != expected.LeaseToken || activeRoom.playbackGen != generation) {
		activeRoom.mu.Unlock()
		return
	}
	handle, gen := activeRoom.leaseHandle, activeRoom.playbackGen
	activeRoom.cancelGraceTimerLocked()
	activeRoom.cancelTrackEndTimerLocked()
	activeRoom.cancelLingerTimerLocked()
	activeRoom.stopLeaseHeartbeatLocked()
	prevEngine := activeRoom.activeEngine
	prevAssistant := activeRoom.assistantID
	if activeRoom.autoplayCancel != nil {
		activeRoom.autoplayCancel()
		activeRoom.autoplayCancel = nil
	}
	activeRoom.Status = "stopped"
	activeRoom.Position = 0
	activeRoom.ServerTime = time.Now().UnixMilli()
	activeRoom.currentTrackID = ""
	activeRoom.lastFinishedTrackID = ""
	activeRoom.lastFinishedAt = time.Time{}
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
	room.ChatCache.ClearChat(chatID)
	activeRoom.mu.Unlock()

	EmptyVCGrace.Cancel(chatID)
	clearWebAppActiveNoticeCooldown(chatID)

	pool := assistant.DefaultPool()
	if prevEngine == session.EngineVCAssistant || prevAssistant != "" {
		if drv := pool.Driver(); drv != nil && prevAssistant != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			ctx = fencePlayback(ctx, handle, gen)
			if err := drv.Stop(ctx, prevAssistant, chatID); err != nil {
				slog.Warn("[VC] drv.Stop failed", "chat_id", chatID, "assistant_id", prevAssistant, "error", err)
			}
			if err := drv.Leave(ctx, prevAssistant, chatID); err != nil {
				slog.Warn("[VC] drv.Leave failed", "chat_id", chatID, "assistant_id", prevAssistant, "error", err)
			}
			cancel()
		}
		if prevAssistant != "" {
			pool.MarkInactive(prevAssistant, chatID)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	if handle != nil {
		_ = session.Default().Release(ctx, handle)
	}
	cancel()

	HubInstance.BroadcastRoomState(c, chatID)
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
		if vcMuted || vcBanned {
			// When VC assistant is muted or banned, do not lock Mini App audio or strip trackData.AudioURL.
			reportedEngine = session.EngineNone
		} else if trackData != nil {
			trackData.AudioURL = ""
		}
		vcSession = &VCSessionInfo{
			Active:          !vcMuted && !vcBanned,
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
