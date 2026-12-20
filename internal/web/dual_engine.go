/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/disk"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/stream"
	"github.com/codera1ex/crispy-music/internal/utils"

	td "github.com/AshokShau/gotdbot"
)

// VCSessionInfo exposes active VC Assistant metadata to the Mini App UI while music is locked.
type VCSessionInfo struct {
	Active          bool   `json:"active"`
	Engine          string `json:"engine"`
	Muted           bool   `json:"muted,omitempty"`
	Banned          bool   `json:"banned,omitempty"`
	HandoverPending bool   `json:"handoverPending,omitempty"`
	TrackTitle      string `json:"trackTitle,omitempty"`
	TrackURL        string `json:"trackUrl,omitempty"`
	RequestedBy     string `json:"requestedBy,omitempty"`
	AssistantID     string `json:"assistantId,omitempty"`
	JoinURL         string `json:"joinUrl,omitempty"` // Telegram voice chat deep link if available
}

// GroupPlayOutcome reports the outcome of a `/play` dispatch in a group chat.
type GroupPlayOutcome string

const (
	OutcomeStartedVCAssistant GroupPlayOutcome = "started_vc_assistant"
	OutcomeFallbackWebApp     GroupPlayOutcome = "fallback_webapp"
	OutcomeWebAppKeptActive   GroupPlayOutcome = "webapp_kept_active"
	OutcomeTakeoverVC         GroupPlayOutcome = "takeover_vc_assistant"
)

// GroupPlayResult describes what happened when starting playback in a group.
type GroupPlayResult struct {
	Outcome     GroupPlayOutcome
	AssistantID string
	NoticeSent  bool
}

// GroupStatusNotifier posts concise status notices (e.g. Open Web App or Empty VC leave) to a group.
type GroupStatusNotifier func(bot *td.Client, chatID int64, htmlText string, markup *td.ReplyMarkupInlineKeyboard) error

var (
	groupStatusNotifierMu sync.RWMutex
	groupStatusNotifier   GroupStatusNotifier

	EmptyVCGrace *assistant.GraceManager
)

func init() {
	EmptyVCGrace = assistant.NewGraceManager(config.VCGracePeriod, handleEmptyVCGraceExpired)
}

const activeWebListenerHeartbeatWindow = 45 * time.Second

// WebNoticeCooldown controls deduplication of "Open Web App" notices when Mini App has active listeners.
var webNoticeTracker = struct {
	mu       sync.Mutex
	lastSent map[int64]time.Time
}{
	lastSent: make(map[int64]time.Time),
}

// RegisterGroupStatusNotifier registers an optional Telegram notice sender for dual-engine notifications.
func RegisterGroupStatusNotifier(fn GroupStatusNotifier) {
	groupStatusNotifierMu.Lock()
	groupStatusNotifier = fn
	groupStatusNotifierMu.Unlock()
}

func removeTrackFromQueueByID(chatID int64, trackID string) {
	if trackID == "" {
		return
	}
	q := room.ChatCache.GetQueue(chatID)
	for i := len(q) - 1; i >= 0; i-- {
		if q[i] != nil && q[i].TrackID == trackID {
			room.ChatCache.RemoveTrack(chatID, i)
			return
		}
	}
}

func snapshotFromTrack(song *utils.PlayerCache, requesterID int64) session.TrackSnapshot {
	if song == nil {
		return session.TrackSnapshot{}
	}
	return session.TrackSnapshot{
		TrackID:       song.TrackID,
		Title:         song.Name,
		URL:           song.URL,
		Duration:      song.Duration,
		RequestedBy:   song.User,
		RequestedByID: requesterID,
		Thumbnail:     song.Thumbnail,
		Platform:      song.Platform,
	}
}

// NotifyNewTrackRequested cancels any pending 35s empty-VC grace timer immediately.
func NotifyNewTrackRequested(chatID int64) {
	EmptyVCGrace.OnNewTrackRequested(chatID)
}

// PrepareGroupCommandPlay checks whether a group `/play` command should proceed with VC Assistant
// or defer to an active Mini App session with live listeners. If WebApp is active with zero listeners,
// it cleanly stops the idle Mini App session so VC Assistant can take over.
func PrepareGroupCommandPlay(bot *td.Client, updater *td.Message, chatID int64, requestedTitle string) (bool, error) {
	if chatID >= 0 {
		return true, nil
	}
	EmptyVCGrace.OnNewTrackRequested(chatID)

	eff, _ := activeEngineForChat(chatID)
	if eff != session.EngineWebApp {
		return true, nil
	}

	if HubInstance.HasActiveMusicListeners(chatID, activeWebListenerHeartbeatWindow) {
		if updater != nil && updater.Id != 0 && bot != nil {
			_ = updater.Delete(bot, &td.DeleteMessagesOpts{Revoke: true})
		}
		var preview *utils.PlayerCache
		if strings.TrimSpace(requestedTitle) != "" {
			preview = &utils.PlayerCache{Name: requestedTitle}
		}
		sendMiniAppActiveNotice(bot, chatID, preview)
		return false, nil
	}

	// No active listeners in Mini App -> stop idle WebApp session and clear stale queue for takeover.
	log.Info("[VC] Stopping idle WebApp session for VC Assistant takeover", "chat_id", chatID, "engine", eff)
	Manager.StopWebAppForTakeover(bot, chatID)
	room.ChatCache.ClearChat(chatID)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	_ = session.Default().ForceStop(ctx, chatID)
	cancel()
	return true, nil
}

// JoinVoiceChatURL builds a Telegram deep link into a supergroup's Voice Chat.
func JoinVoiceChatURL(chatID int64) string {
	if chatID >= -1000000000000 {
		return ""
	}
	internalID := -chatID - 1000000000000
	if internalID <= 0 {
		return ""
	}
	return fmt.Sprintf("https://t.me/c/%d?voicechat", internalID)
}

var (
	freshInviteMu       sync.Mutex
	freshInviteCache    = make(map[int64]string)
	groupInviteCreator  = createFreshGroupInviteLinkTD
	groupInviteResolver = resolveGroupInviteOrUsername
)

func invalidateGroupInviteCache(chatID int64) {
	freshInviteMu.Lock()
	delete(freshInviteCache, chatID)
	freshInviteMu.Unlock()
}

func createFreshGroupInviteLinkTD(bot *td.Client, chatID int64) string {
	if bot == nil || chatID >= 0 {
		return ""
	}
	if link, err := bot.CreateChatInviteLink(chatID, nil); err == nil && link != nil {
		fresh := strings.TrimSpace(link.InviteLink)
		if fresh != "" {
			freshInviteMu.Lock()
			freshInviteCache[chatID] = fresh
			freshInviteMu.Unlock()
			return fresh
		}
	}
	return ""
}

func resolveGroupInviteOrUsername(bot *td.Client, chatID int64) string {
	if bot == nil || chatID >= 0 {
		return ""
	}
	if chatID < -1000000000000 {
		rawID := -chatID - 1000000000000
		if rawID > 0 {
			if sg, err := bot.GetSupergroup(rawID); err == nil && sg != nil && sg.Usernames != nil {
				username := strings.TrimSpace(sg.Usernames.EditableUsername)
				if username == "" && len(sg.Usernames.ActiveUsernames) > 0 {
					username = strings.TrimSpace(sg.Usernames.ActiveUsernames[0])
				}
				if username != "" {
					return "https://t.me/" + username
				}
			}
		}
	}
	freshInviteMu.Lock()
	cached := freshInviteCache[chatID]
	freshInviteMu.Unlock()
	if cached != "" {
		return cached
	}
	if chatID < -1000000000000 {
		rawID := -chatID - 1000000000000
		if rawID > 0 {
			if fullInfo, err := bot.GetSupergroupFullInfo(rawID); err == nil && fullInfo != nil && fullInfo.InviteLink != nil {
				if link := strings.TrimSpace(fullInfo.InviteLink.InviteLink); link != "" {
					return link
				}
			}
		}
	}
	return createFreshGroupInviteLinkTD(bot, chatID)
}

func isInviteRetryableError(err error) bool {
	if err == nil {
		return false
	}
	upper := strings.ToUpper(err.Error())
	for _, token := range []string{
		"INVITE_HASH_EXPIRED",
		"INVITE_HASH_INVALID",
		"USER_NOT_PARTICIPANT",
		"CHANNEL_INVALID",
		"PEER_ID_INVALID",
	} {
		if strings.Contains(upper, token) {
			return true
		}
	}
	return false
}

// PrewarmVCAssistantForChat warms up the assistant session and group membership in parallel with audio download.
func PrewarmVCAssistantForChat(bot *td.Client, chatID int64) {
	if chatID >= 0 {
		return
	}
	pool := assistant.DefaultPool()
	if !pool.HasAssistants() || pool.Driver() == nil {
		return
	}
	if HubInstance.HasActiveMusicListeners(chatID, activeWebListenerHeartbeatWindow) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var inviteLink string
	if groupInviteResolver != nil {
		inviteLink = groupInviteResolver(bot, chatID)
	}
	_ = pool.PrepareChat(ctx, chatID, inviteLink)
}

func playVCWithInviteRecovery(ctx context.Context, bot *td.Client, pool *assistant.Pool, req assistant.PlayRequest) (*assistant.Account, error) {
	if req.InviteLink == "" && groupInviteResolver != nil {
		req.InviteLink = groupInviteResolver(bot, req.ChatID)
	}
	acc, playErr := pool.PlayWithFailover(ctx, req, nil)
	if playErr == nil || !isInviteRetryableError(playErr) {
		return acc, playErr
	}

	invalidateGroupInviteCache(req.ChatID)
	slog.Warn("[VCJoin] VC join/invite failed; requesting fresh invite link", "chat_id", req.ChatID, "track_id", req.TrackID, "error", playErr)

	var freshLink string
	if groupInviteCreator != nil {
		freshLink = strings.TrimSpace(groupInviteCreator(bot, req.ChatID))
	}
	if freshLink == "" || freshLink == req.InviteLink {
		slog.Warn("[VCJoin] Unable to obtain fresh invite link for retry (bot may lack invite permission)", "chat_id", req.ChatID)
		return acc, playErr
	}

	slog.Info("[VCJoin] Retrying VC playback with freshly created invite link", "chat_id", req.ChatID, "track_id", req.TrackID)
	req.InviteLink = freshLink
	retryAcc, retryErr := pool.PlayWithFailover(ctx, req, nil)
	if retryErr != nil && isInviteRetryableError(retryErr) {
		return retryAcc, fmt.Errorf("ASSISTANT_BANNED: %w", retryErr)
	}
	return retryAcc, retryErr
}

func activeEngineForChat(chatID int64) (session.EngineType, *session.SessionDoc) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	doc, eff, err := session.Default().Current(ctx, chatID)
	if err != nil {
		activeRoom := Manager.getOrCreate(nil, chatID)
		activeRoom.mu.Lock()
		localEngine := activeRoom.activeEngine
		activeRoom.mu.Unlock()
		if localEngine == "" {
			return session.EngineNone, nil
		}
		return localEngine, nil
	}
	return eff, doc
}

// IsMiniAppMusicBlocked reports whether vc_assistant owns the group lease and is actively unmuted/unbanned so Mini App music must stay locked.
func IsMiniAppMusicBlocked(chatID int64) (bool, *session.SessionDoc) {
	if chatID >= 0 {
		return false, nil
	}
	eff, doc := activeEngineForChat(chatID)
	if eff == session.EngineVCAssistant {
		activeRoom := Manager.getOrCreate(nil, chatID)
		activeRoom.mu.Lock()
		muted := activeRoom.vcMuted
		banned := activeRoom.vcBanned
		handover := activeRoom.handoverPending
		activeRoom.mu.Unlock()
		if muted || banned || handover {
			return false, doc
		}
		return true, doc
	}
	return false, doc
}

func buildOpenWebAppKeyboard(bot *td.Client, chatID int64) *td.ReplyMarkupInlineKeyboard {
	if bot == nil || bot.Me() == nil || bot.Me().Usernames == nil {
		return nil
	}
	username := strings.TrimSpace(bot.Me().Usernames.EditableUsername)
	if username == "" {
		return nil
	}
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  "ᴏᴘᴇɴ ᴡᴇʙ ᴀᴘᴘ",
					Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s/web?startapp=%d", username, chatID)},
					Style: td.ButtonStylePrimary{},
				},
			},
		},
	}
}

func shouldSendWebAppActiveNotice(chatID int64, now time.Time) bool {
	cooldown := config.VCNoticeCooldown
	if cooldown <= 0 {
		cooldown = 60 * time.Second
	}
	webNoticeTracker.mu.Lock()
	defer webNoticeTracker.mu.Unlock()
	if prev, ok := webNoticeTracker.lastSent[chatID]; ok && now.Sub(prev) < cooldown {
		return false
	}
	webNoticeTracker.lastSent[chatID] = now
	return true
}

func clearWebAppActiveNoticeCooldown(chatID int64) {
	webNoticeTracker.mu.Lock()
	delete(webNoticeTracker.lastSent, chatID)
	webNoticeTracker.mu.Unlock()
}

func sendGroupNotice(bot *td.Client, chatID int64, htmlText string, markup *td.ReplyMarkupInlineKeyboard) {
	groupStatusNotifierMu.RLock()
	notifier := groupStatusNotifier
	groupStatusNotifierMu.RUnlock()
	if notifier != nil {
		_ = notifier(bot, chatID, htmlText, markup)
		return
	}
	if bot == nil || chatID == 0 {
		return
	}
	_, _ = bot.SendMessage(chatID, htmlText, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
}

func sendMiniAppActiveNotice(bot *td.Client, chatID int64, song *utils.PlayerCache) bool {
	if !shouldSendWebAppActiveNotice(chatID, time.Now()) {
		return false
	}
	title := "Mini App session"
	if song != nil && strings.TrimSpace(song.Name) != "" {
		title = html.EscapeString(song.Name)
	}
	text := fmt.Sprintf(
		"🌐 <b>ᴍɪɴɪ ᴀᴘᴘ ᴍᴜsɪᴄ ᴀᴄᴛɪᴠᴇ</b>\n\n"+
			"<blockquote>Listeners are currently streaming in the Web Player.\n"+
			"✦ <b>ʀᴇǫᴜᴇsᴛ :-</b> %s\n\n"+
			"Open the Web App to queue or listen along without interrupting active listeners.</blockquote>",
		title,
	)
	sendGroupNotice(bot, chatID, text, buildOpenWebAppKeyboard(bot, chatID))
	return true
}

func (r *RoomState) startLeaseHeartbeatLocked(bot *td.Client, handle *session.LeaseHandle, assistantID string) {
	r.stopLeaseHeartbeatLocked()
	if handle == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.heartbeatCancel = cancel
	chatID := r.RoomID
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				track := room.ChatCache.GetPlayingTrack(chatID)
				var snap *session.TrackSnapshot
				if track != nil {
					s := snapshotFromTrack(track, 0)
					snap = &s
				}
				renewCtx, cancelRenew := context.WithTimeout(context.Background(), 3*time.Second)
				_, err := session.Default().RenewHeartbeat(renewCtx, handle, assistantID, snap)
				cancelRenew()
				if err != nil {
					if errors.Is(err, session.ErrLeaseLost) {
						return
					}
				}
			}
		}
	}()
	_ = bot
}

func (r *RoomState) stopLeaseHeartbeatLocked() {
	if r.heartbeatCancel != nil {
		r.heartbeatCancel()
		r.heartbeatCancel = nil
	}
}

// StopWebAppForTakeover cleanly shuts down an idle Mini App playback session before VC Assistant takeover.
func (m *RoomPlayerManager) StopWebAppForTakeover(bot *td.Client, chatID int64) {
	activeRoom := m.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	activeRoom.cancelGraceTimerLocked()
	activeRoom.cancelTrackEndTimerLocked()
	activeRoom.stopLeaseHeartbeatLocked()
	if activeRoom.autoplayCancel != nil {
		activeRoom.autoplayCancel()
		activeRoom.autoplayCancel = nil
	}
	activeRoom.Status = "stopped"
	activeRoom.Position = 0
	activeRoom.ServerTime = time.Now().UnixMilli()
	activeRoom.currentTrackID = ""
	activeRoom.leaseHandle = nil
	activeRoom.activeEngine = session.EngineNone
	activeRoom.assistantID = ""
	activeRoom.vcStreamActive = false
	disk.SetPlaying(chatID, "")
	activeRoom.isTransitioning = false
	activeRoom.transitionID++
	activeRoom.nextTracks = nil
	activeRoom.autoplaySeed = nil
	activeRoom.mu.Unlock()

	clearWebAppActiveNoticeCooldown(chatID)
	HubInstance.BroadcastRoomState(bot, chatID)
}

// AcquireWebAppLeaseForPlayback attempts to acquire or reuse a WebApp starting/active lease.
// It fails with session.ErrVCAssistantActive if vc_assistant currently owns the room.
func AcquireWebAppLeaseForPlayback(ctx context.Context, chatID int64, song *utils.PlayerCache, requesterID int64) (*session.LeaseHandle, bool, error) {
	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	existingEngine := activeRoom.activeEngine
	existingHandle := activeRoom.leaseHandle
	existingMuted := activeRoom.vcMuted
	existingBanned := activeRoom.vcBanned
	existingHandover := activeRoom.handoverPending
	existingAssistant := activeRoom.assistantID
	activeRoom.mu.Unlock()

	if existingEngine == session.EngineWebApp && existingHandle != nil {
		snap := snapshotFromTrack(song, requesterID)
		if _, err := session.Default().RenewHeartbeat(ctx, existingHandle, "", &snap); err == nil {
			return existingHandle, false, nil
		}
	}

	handle, _, err := session.Default().TryAcquireStarting(ctx, session.AcquireRequest{
		ChatID: chatID,
		Engine: session.EngineWebApp,
		Track:  snapshotFromTrack(song, requesterID),
	})
	if err != nil && existingEngine == session.EngineVCAssistant && (existingMuted || existingBanned || existingHandover) {
		// VC assistant is muted, banned, or handing over: release the VC lease so Mini App playback can take over.
		pool := assistant.DefaultPool()
		if drv := pool.Driver(); drv != nil && existingAssistant != "" {
			_ = drv.Stop(ctx, existingAssistant, chatID)
			_ = drv.Leave(ctx, existingAssistant, chatID)
		}
		if existingAssistant != "" {
			pool.MarkInactive(existingAssistant, chatID)
		}
		if existingHandle != nil {
			_ = session.Default().Release(ctx, existingHandle)
		}
		activeRoom.mu.Lock()
		activeRoom.stopLeaseHeartbeatLocked()
		activeRoom.activeEngine = session.EngineNone
		activeRoom.leaseHandle = nil
		activeRoom.assistantID = ""
		activeRoom.vcMuted = false
		activeRoom.vcStreamActive = false
		activeRoom.handoverPending = false
		activeRoom.mu.Unlock()

		handle, _, err = session.Default().TryAcquireStarting(ctx, session.AcquireRequest{
			ChatID: chatID,
			Engine: session.EngineWebApp,
			Track:  snapshotFromTrack(song, requesterID),
		})
	}
	if err != nil {
		return nil, false, err
	}
	return handle, true, nil
}

// StartGroupVCPlayback executes dual-mode group `/play` start/takeover with commit-only-after-start.
// In groups (`chatID < 0`), VC Assistant is the default engine unless active Mini App listeners exist.
func StartGroupVCPlayback(bot *td.Client, reply *td.Message, chatID int64, song *utils.PlayerCache, requesterID int64, force bool) (*GroupPlayResult, error) {
	if song == nil {
		return nil, errors.New("nil track")
	}
	if chatID >= 0 {
		// Private chats always run on WebApp mode.
		if err := PlayTrackWithMessage(bot, reply, chatID, song); err != nil {
			return nil, err
		}
		return &GroupPlayResult{Outcome: OutcomeFallbackWebApp}, nil
	}

	EmptyVCGrace.OnNewTrackRequested(chatID)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	tStart := time.Now()
	snap := snapshotFromTrack(song, requesterID)
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	activeRoom.cancelLingerTimerLocked()
	gen := activeRoom.nextPlaybackGenLocked()
	localEngine := activeRoom.activeEngine
	localHandle := activeRoom.leaseHandle
	localAssistant := activeRoom.assistantID
	localBanned := activeRoom.vcBanned
	localBanCooldown := activeRoom.vcBanCooldownUntil
	activeRoom.mu.Unlock()

	if localBanned && time.Now().Before(localBanCooldown) {
		if err := PlayTrackWithMessage(bot, reply, chatID, song); err != nil {
			return nil, err
		}
		return &GroupPlayResult{Outcome: OutcomeFallbackWebApp}, nil
	}

	var handle *session.LeaseHandle
	var outcome = OutcomeStartedVCAssistant
	needCommit := true

	if localEngine == session.EngineVCAssistant && localHandle != nil {
		// Already holding vc_assistant lease -> keep lease and switch/start track cleanly.
		if _, err := session.Default().RenewHeartbeat(ctx, localHandle, localAssistant, &snap); err == nil {
			handle = localHandle
			needCommit = false
		}
	}

	if handle == nil {
		var acquireErr error
		handle, _, acquireErr = session.Default().TryAcquireStarting(ctx, session.AcquireRequest{
			ChatID:                chatID,
			Engine:                session.EngineVCAssistant,
			Track:                 snap,
			PreemptStartingWebApp: true,
		})
		if acquireErr != nil {
			var conflict *session.ConflictError
			if errors.As(acquireErr, &conflict) && errors.Is(acquireErr, session.ErrWebAppActive) {
				if HubInstance.HasActiveMusicListeners(chatID, activeWebListenerHeartbeatWindow) {
					// Active Mini App listeners exist -> keep Mini App running & send deduplicated Open Web App notice.
					removeTrackFromQueueByID(chatID, song.TrackID)
					if reply != nil && reply.Id != 0 && bot != nil {
						_ = reply.Delete(bot, &td.DeleteMessagesOpts{Revoke: true})
					}
					sent := sendMiniAppActiveNotice(bot, chatID, song)
					log.Info("[VC] Kept active Mini App playback running", "chat_id", chatID, "engine", session.EngineWebApp, "notice_sent", sent)
					return &GroupPlayResult{
						Outcome:    OutcomeWebAppKeptActive,
						NoticeSent: sent,
					}, nil
				}

				// No active Mini App listeners -> cleanly close WebApp music session & take over with VC Assistant.
				Manager.StopWebAppForTakeover(bot, chatID)
				takeoverHandle, _, takeoverErr := session.Default().TakeoverFromWebApp(ctx, chatID, conflict.Current, snap)
				if takeoverErr != nil {
					return nil, takeoverErr
				}
				handle = takeoverHandle
				outcome = OutcomeTakeoverVC
			} else if errors.Is(acquireErr, session.ErrVCAssistantActive) {
				// Another concurrent /play already started vc_assistant; check if we hold active lease or retry acquire.
				return nil, acquireErr
			} else {
				return nil, acquireErr
			}
		}
	}

	// Ensure uncommitted starting lock is ALWAYS released on failure (commit-only-after-start).
	committed := false
	defer func() {
		if !committed && needCommit && handle != nil {
			relCtx, cancelRel := context.WithTimeout(context.Background(), 3*time.Second)
			_ = session.Default().Release(relCtx, handle)
			cancelRel()
		}
	}()

	value := *song
	songCopy := &value

	pool := assistant.DefaultPool()
	useVC := pool.HasAssistants() && pool.Driver() != nil

	var downloadMs int64
	if songCopy.FilePath == "" {
		tDl := time.Now()
		var (
			dlPath string
			err    error
		)
		if useVC {
			dlPath, err = stream.DlCachedTrackForVC(songCopy, bot, nil)
		} else {
			dlPath, err = stream.DlCachedTrack(songCopy, bot, nil)
		}
		downloadMs = time.Since(tDl).Milliseconds()
		songCopy.FilePath = dlPath
		if err != nil || songCopy.FilePath == "" {
			return nil, fmt.Errorf("track download failed: %w", err)
		}
	}
	if !activeRoom.isCurrentGen(gen) {
		log.Info("[PlaybackGen] Discarding stale group playback after download", "chat_id", chatID, "track_id", songCopy.TrackID, "gen", gen)
		return nil, errors.New("playback superseded by newer request")
	}

	releaseDisk := disk.Hold(songCopy.FilePath)
	defer releaseDisk()

	if songCopy.Duration == 0 {
		songCopy.Duration = utils.GetMediaDuration(songCopy.FilePath)
	}
	if !room.ChatCache.UpdatePlayingMedia(chatID, songCopy.TrackID, songCopy.FilePath, songCopy.Duration) {
		return nil, errors.New("track was removed from queue before start")
	}

	if !useVC {
		if config.VCAllowWebAppFallback {
			if needCommit && handle != nil {
				relCtx, cancelRel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = session.Default().Release(relCtx, handle)
				cancelRel()
				handle = nil
			}
			if err := PlayTrackWithMessage(bot, reply, chatID, songCopy); err != nil {
				return nil, err
			}
			return &GroupPlayResult{Outcome: OutcomeFallbackWebApp}, nil
		}
		if !pool.HasAssistants() {
			return nil, assistant.ErrNoAssistantsConfigured
		}
		return nil, assistant.ErrBridgeNotConfigured
	}

	tVC := time.Now()
	acc, playErr := playVCWithInviteRecovery(ctx, bot, pool, assistant.PlayRequest{
		ChatID:   chatID,
		TrackID:  songCopy.TrackID,
		Title:    songCopy.Name,
		FilePath: songCopy.FilePath,
		Duration: songCopy.Duration,
	})
	vcJoinMs := time.Since(tVC).Milliseconds()
	if playErr != nil {
		category := assistant.ClassifyVCFailure(playErr)
		log.Warn("[VC] StartGroupVCPlayback failed", "chat_id", chatID, "track_id", songCopy.TrackID, "category", category, "vc_join_ms", vcJoinMs, "error", playErr)
		if category == "telegram_server_error" && acc != nil {
			leaveCtx, cancelLeave := context.WithTimeout(context.Background(), 5*time.Second)
			_ = pool.Driver().Leave(leaveCtx, acc.ID, chatID)
			cancelLeave()
			time.Sleep(1 * time.Second)
			if retryAcc, retryErr := playVCWithInviteRecovery(ctx, bot, pool, assistant.PlayRequest{
				ChatID:   chatID,
				TrackID:  songCopy.TrackID,
				Title:    songCopy.Name,
				FilePath: songCopy.FilePath,
				Duration: songCopy.Duration,
			}); retryErr == nil && retryAcc != nil {
				acc = retryAcc
				playErr = nil
			} else if retryErr != nil {
				playErr = retryErr
				category = assistant.ClassifyVCFailure(playErr)
				log.Warn("[VC] StartGroupVCPlayback retry after TelegramServerError failed", "chat_id", chatID, "track_id", songCopy.TrackID, "category", category, "error", playErr)
			}
		}
		if playErr != nil && (category == "banned" || category == "kicked") {
			var banUserID int64
			var banAssistantID, banUsername string
			if acc != nil {
				banUserID = acc.UserID
				banAssistantID = acc.ID
				banUsername = acc.Username
			}
			HandleAssistantBannedInGroup(bot, chatID, banUserID, banAssistantID, banUsername)
			activeRoom.mu.Lock()
			stillBanned := activeRoom.vcBanned
			activeRoom.mu.Unlock()
			if category == "banned" && !stillBanned {
				if retryAcc, retryErr := playVCWithInviteRecovery(ctx, bot, pool, assistant.PlayRequest{
					ChatID:   chatID,
					TrackID:  songCopy.TrackID,
					Title:    songCopy.Name,
					FilePath: songCopy.FilePath,
					Duration: songCopy.Duration,
				}); retryErr == nil && retryAcc != nil {
					acc = retryAcc
					playErr = nil
				}
			}
		}
	}
	if playErr != nil {
		if acc != nil {
			cleanCtx, cancelClean := context.WithTimeout(context.Background(), 5*time.Second)
			_ = pool.Driver().Leave(cleanCtx, acc.ID, chatID)
			cancelClean()
			pool.MarkInactive(acc.ID, chatID)
		}
		category := assistant.ClassifyVCFailure(playErr)
		if category == "banned" || category == "kicked" || HubInstance.CountActiveMusicListeners(chatID) > 0 || config.VCAllowWebAppFallback {
			if needCommit && handle != nil {
				relCtx, cancelRel := context.WithTimeout(context.Background(), 3*time.Second)
				_ = session.Default().Release(relCtx, handle)
				cancelRel()
				handle = nil
			}
			if fbErr := PlayTrackWithMessage(bot, reply, chatID, songCopy); fbErr == nil {
				return &GroupPlayResult{Outcome: OutcomeFallbackWebApp}, nil
			}
		}
		return nil, fmt.Errorf("vc_%s: %w", category, playErr)
	}
	if !activeRoom.isCurrentGen(gen) {
		_ = pool.Driver().Stop(ctx, acc.ID, chatID)
		_ = pool.Driver().Leave(ctx, acc.ID, chatID)
		pool.MarkInactive(acc.ID, chatID)
		return nil, errors.New("playback superseded by newer request")
	}
	log.Info("[PlaybackTiming]", "chat_id", chatID, "track_id", songCopy.TrackID, "download_ms", downloadMs, "vc_join_ms", vcJoinMs, "playback_start_ms", time.Since(tStart).Milliseconds())

	if needCommit {
		if _, commitErr := session.Default().Commit(ctx, handle, acc.ID, snapshotFromTrack(songCopy, requesterID)); commitErr != nil {
			_ = pool.Driver().Stop(ctx, acc.ID, chatID)
			_ = pool.Driver().Leave(ctx, acc.ID, chatID)
			pool.MarkInactive(acc.ID, chatID)
			return nil, commitErr
		}
	} else {
		_, _ = session.Default().RenewHeartbeat(ctx, handle, acc.ID, &snap)
	}
	committed = true

	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineVCAssistant
	activeRoom.leaseHandle = handle
	activeRoom.assistantID = acc.ID
	activeRoom.vcMuted = false
	activeRoom.vcBanned = false
	activeRoom.handoverPending = false
	activeRoom.vcStreamActive = true
	activeRoom.startLeaseHeartbeatLocked(bot, handle, acc.ID)
	activeRoom.mu.Unlock()

	Manager.playTrack(bot, chatID, songCopy)
	clearWebAppActiveNoticeCooldown(chatID)
	prewarmUpcomingOrAutoplay(bot, chatID, songCopy)

	nowPlayingNotifierMu.RLock()
	notifier := nowPlayingNotifier
	nowPlayingNotifierMu.RUnlock()
	if notifier != nil && bot != nil {
		go func() {
			if err := notifier(bot, reply, chatID, songCopy); err != nil {
				bot.Logger.Error("Failed to send custom playback message", "chatID", chatID, "error", err)
			}
		}()
	}

	return &GroupPlayResult{
		Outcome:     outcome,
		AssistantID: acc.ID,
	}, nil
}

// SetVCMuted updates the tracked mute flag for a chat's VC assistant.
func SetVCMuted(chatID int64, muted bool) {
	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.vcMuted = muted
	activeRoom.mu.Unlock()
}

// EnsureVCUnmutedForActiveListeners unmutes the VC assistant automatically if vc_assistant
// is active and muted without a pending handover, OR completes handover to the Mini App when
// handoverPending or vcBanned is set.
func EnsureVCUnmutedForActiveListeners(bot *td.Client, chatID int64) bool {
	if chatID >= 0 {
		return false
	}
	if HubInstance.CountActiveMusicListeners(chatID) > 0 {
		activeRoom := Manager.getOrCreate(bot, chatID)
		activeRoom.mu.Lock()
		activeRoom.hadMiniAppListeners = true
		activeRoom.mu.Unlock()
	}

	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	engine := activeRoom.activeEngine
	aid := activeRoom.assistantID
	muted := activeRoom.vcMuted
	banned := activeRoom.vcBanned
	handover := activeRoom.handoverPending
	activeRoom.mu.Unlock()

	if engine == session.EngineVCAssistant && (handover || banned) {
		if HubInstance.CountActiveMusicListeners(chatID) > 0 {
			return handoffToMiniApp(bot, chatID)
		}
		return false
	}

	if engine != session.EngineVCAssistant || !muted {
		return false
	}
	if !HubInstance.HasActiveMusicListeners(chatID, activeWebListenerHeartbeatWindow) {
		return false
	}

	pool := assistant.DefaultPool()
	if aid == "" {
		aid = pool.ActiveAssistantForChat(chatID)
	}
	drv := pool.Driver()
	if drv == nil || aid == "" {
		return false
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	err := drv.Unmute(ctx, aid, chatID)
	cancel()
	if err != nil {
		log.Warn("[VC] Auto-unmute failed", "chat_id", chatID, "assistant_id", aid, "error", err)
		return false
	}

	activeRoom.mu.Lock()
	activeRoom.vcMuted = false
	activeRoom.Status = "playing"
	activeRoom.ServerTime = time.Now().UnixMilli()
	activeRoom.mu.Unlock()

	log.Info("[VC] Auto-unmuted VC assistant for active Mini App listeners", "chat_id", chatID, "assistant_id", aid)
	HubInstance.BroadcastRoomState(bot, chatID)
	return true
}

const (
	assistantBanCooldown   = 2 * time.Minute
	assistantBanMaxRetries = 2
)

var (
	botCanRestrictHook = func(bot *td.Client, chatID int64) bool {
		if bot == nil || bot.Me() == nil {
			return false
		}
		member, err := bot.GetChatMember(chatID, &td.MessageSenderUser{UserId: bot.Me().Id})
		if err != nil || member == nil || member.Status == nil {
			return false
		}
		switch s := member.Status.(type) {
		case *td.ChatMemberStatusCreator:
			return true
		case *td.ChatMemberStatusAdministrator:
			return s.Rights != nil && s.Rights.CanRestrictMembers
		default:
			return false
		}
	}
	botUnbanMemberHook = func(bot *td.Client, chatID, userID int64) error {
		if bot == nil || userID <= 0 {
			return errors.New("bot or user unavailable")
		}
		return bot.SetChatMemberStatus(chatID, &td.MessageSenderUser{UserId: userID}, &td.ChatMemberStatusLeft{})
	}
)

func isAssistantBanError(err error) bool {
	if err == nil {
		return false
	}
	c := assistant.ClassifyError(err)
	switch c.Code {
	case "USER_BANNED_IN_CHAT", "USER_BANNED_IN_CHANNEL", "PARTICIPANT_BANNED", "KICKED_FROM_CHAT", "USER_KICKED", "ASSISTANT_BANNED":
		return true
	}
	upper := strings.ToUpper(err.Error())
	return strings.Contains(upper, "USER_BANNED_IN_CHAT") || strings.Contains(upper, "ASSISTANT_BANNED")
}

// handoffToMiniApp stops VC playback (if active) and transitions playback seamlessly to the Mini App.
func handoffToMiniApp(bot *td.Client, chatID int64) bool {
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	aid := activeRoom.assistantID
	oldHandle := activeRoom.leaseHandle
	wasPlaying := room.ChatCache.GetPlayingTrack(chatID)
	activeRoom.stopLeaseHeartbeatLocked()
	activeRoom.activeEngine = session.EngineWebApp
	activeRoom.assistantID = ""
	activeRoom.vcStreamActive = false
	activeRoom.handoverPending = false
	activeRoom.hadMiniAppListeners = true
	if wasPlaying != nil {
		activeRoom.currentTrackID = wasPlaying.TrackID
		activeRoom.Status = "playing"
		activeRoom.ServerTime = time.Now().UnixMilli()
	}
	activeRoom.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()

	pool := assistant.DefaultPool()
	if aid == "" {
		aid = pool.ActiveAssistantForChat(chatID)
	}
	if drv := pool.Driver(); drv != nil && aid != "" {
		_ = drv.Stop(ctx, aid, chatID)
		_ = drv.Leave(ctx, aid, chatID)
	}
	if aid != "" {
		pool.MarkInactive(aid, chatID)
	}
	EmptyVCGrace.Cancel(chatID)

	if oldHandle != nil {
		_ = session.Default().Release(ctx, oldHandle)
	}
	var snap session.TrackSnapshot
	if wasPlaying != nil {
		snap = snapshotFromTrack(wasPlaying, 0)
	}
	if h, _, acqErr := session.Default().TryAcquireStarting(ctx, session.AcquireRequest{
		ChatID: chatID,
		Engine: session.EngineWebApp,
		Track:  snap,
	}); acqErr == nil && h != nil {
		_, _ = session.Default().Commit(ctx, h, "", snap)
		activeRoom.mu.Lock()
		activeRoom.leaseHandle = h
		activeRoom.startLeaseHeartbeatLocked(bot, h, "")
		activeRoom.mu.Unlock()
	}

	if wasPlaying != nil && wasPlaying.Duration > 0 {
		activeRoom.mu.Lock()
		if bot != nil {
			activeRoom.BotClient = bot
		}
		activeRoom.scheduleTrackEndTimerLocked(wasPlaying.Duration, activeRoom.Position)
		activeRoom.mu.Unlock()
	}
	log.Info("[VC] Handed off playback to Mini App", "chat_id", chatID, "track_id", activeRoom.currentTrackID)
	HubInstance.BroadcastRoomState(bot, chatID)
	return true
}

// HandleAssistantMutedInVC opens a handover window through track end when the VC assistant is muted;
// if Mini App listeners are already present, it immediately hands off to Mini App playback.
func HandleAssistantMutedInVC(bot *td.Client, chatID int64) {
	if chatID >= 0 {
		return
	}
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	activeRoom.vcMuted = true
	if activeRoom.activeEngine == session.EngineVCAssistant {
		activeRoom.handoverPending = true
	}
	activeRoom.mu.Unlock()

	if HubInstance.CountActiveMusicListeners(chatID) > 0 {
		handoffToMiniApp(bot, chatID)
		return
	}
	HubInstance.BroadcastRoomState(bot, chatID)
}

// HandleAssistantBannedInGroup handles an assistant ban event: opens Mini App handover,
// attempts auto-unban when the bot has can_restrict_members (with cooldown), or notifies admins.
func HandleAssistantBannedInGroup(bot *td.Client, chatID, assistantUserID int64, assistantID, assistantUsername string) {
	if chatID >= 0 {
		return
	}
	now := time.Now()
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	if now.Before(activeRoom.vcBanCooldownUntil) {
		activeRoom.vcBanned = true
		activeRoom.handoverPending = true
		activeRoom.mu.Unlock()
		return
	}
	if now.Sub(activeRoom.vcBanCooldownUntil) > 10*time.Minute {
		activeRoom.vcBanRetryCount = 0
	}
	activeRoom.vcBanRetryCount++
	retryCount := activeRoom.vcBanRetryCount
	activeRoom.vcBanned = true
	activeRoom.handoverPending = true
	activeRoom.vcStreamActive = false
	activeRoom.vcBanCooldownUntil = now.Add(assistantBanCooldown)
	if assistantID == "" {
		assistantID = activeRoom.assistantID
	}
	activeRoom.mu.Unlock()

	pool := assistant.DefaultPool()
	var assistantDisplayName string
	fillFromPool := func() {
		if assistantID != "" {
			if acc, ok := pool.AccountByID(assistantID); ok && acc != nil {
				if assistantUserID == 0 {
					assistantUserID = acc.UserID
				}
				if assistantUsername == "" {
					assistantUsername = acc.Username
				}
				if assistantDisplayName == "" && acc.Name != "" && acc.Name != acc.ID {
					assistantDisplayName = acc.Name
				}
			}
		} else if accs := pool.Accounts(); len(accs) > 0 && accs[0] != nil {
			if assistantUserID == 0 {
				assistantUserID = accs[0].UserID
			}
			if assistantUsername == "" {
				assistantUsername = accs[0].Username
			}
			if assistantDisplayName == "" && accs[0].Name != "" && accs[0].Name != accs[0].ID {
				assistantDisplayName = accs[0].Name
			}
			assistantID = accs[0].ID
		}
	}
	fillFromPool()
	if assistantUsername == "" || assistantUserID == 0 {
		syncCtx, cancelSync := context.WithTimeout(context.Background(), 3*time.Second)
		pool.SyncProfilesFromBridge(syncCtx)
		cancelSync()
		fillFromPool()
	}

	if HubInstance.CountActiveMusicListeners(chatID) > 0 {
		handoffToMiniApp(bot, chatID)
	} else {
		HubInstance.BroadcastRoomState(bot, chatID)
	}

	mention := "the Voice Chat assistant"
	u := strings.TrimPrefix(strings.TrimSpace(assistantUsername), "@")
	switch {
	case u != "" && assistantUserID > 0:
		mention = fmt.Sprintf("@%s (ID: <code>%d</code>)", html.EscapeString(u), assistantUserID)
	case u != "":
		mention = "@" + html.EscapeString(u)
	case assistantUserID > 0:
		label := strings.TrimSpace(assistantDisplayName)
		if label == "" {
			label = "Voice Chat Assistant"
		}
		mention = fmt.Sprintf(`<a href="tg://user?id=%d">%s</a> (ID: <code>%d</code>)`, assistantUserID, html.EscapeString(label), assistantUserID)
	}

	if assistantUserID > 0 && retryCount <= assistantBanMaxRetries && botCanRestrictHook(bot, chatID) {
		if err := botUnbanMemberHook(bot, chatID, assistantUserID); err == nil {
			pool.ClearRestriction(assistantID, chatID)
			activeRoom.mu.Lock()
			activeRoom.vcBanned = false
			activeRoom.mu.Unlock()
			HubInstance.BroadcastRoomState(bot, chatID)
			sendGroupNotice(bot, chatID, fmt.Sprintf(
				"🔓 <b>ᴀssɪsᴛᴀɴᴛ ᴜɴʙᴀɴɴᴇᴅ</b>\n\n"+
					"<blockquote>%s was unbanned automatically. Send <code>/play</code> to resume Voice Chat playback.</blockquote>",
				mention,
			), nil)
			return
		} else {
			log.Warn("[VC] Auto-unban failed for banned assistant", "chat_id", chatID, "assistant_id", assistantID, "error", err)
		}
	}

	sendGroupNotice(bot, chatID, fmt.Sprintf(
		"🚫 <b>ᴀssɪsᴛᴀɴᴛ ʙᴀɴɴᴇᴅ</b>\n\n"+
			"<blockquote>%s is banned from this group.\n"+
			"Admins: please unban %s (or grant me ban/unban rights) to play in Voice Chat.\n\n"+
			"🌐 <b>Music is now playing in the Mini App room</b> — tap below to listen.</blockquote>",
		mention,
		mention,
	), buildOpenWebAppKeyboard(bot, chatID))
}

func prewarmUpcomingOrAutoplay(bot *td.Client, chatID int64, current *utils.PlayerCache) {
	prewarmDL := trackDownloader
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	isVC := activeRoom.activeEngine == session.EngineVCAssistant
	activeRoom.mu.Unlock()
	if isVC {
		prewarmDL = vcTrackDownloader
	}

	queue := room.ChatCache.GetQueue(chatID)
	if len(queue) >= 2 && queue[1] != nil {
		nextTrack := *queue[1]
		if nextTrack.TrackID != "" && nextTrack.FilePath == "" {
			go func() {
				if isVC {
					time.Sleep(1500 * time.Millisecond)
				}
				dlPath, err := prewarmDL(&nextTrack, bot)
				if err != nil || dlPath == "" {
					return
				}
				dur := nextTrack.Duration
				if dur == 0 {
					dur = utils.GetMediaDuration(dlPath)
				}
				_ = room.ChatCache.UpdateQueuedMedia(chatID, nextTrack.TrackID, dlPath, dur)
			}()
		}
		return
	}

	if !room.ChatCache.GetAutoplay(chatID) || current == nil {
		return
	}
	seed := recommendationSeed(current)
	currentTrackID := current.TrackID
	go func() {
		activeRoom := Manager.getOrCreate(bot, chatID)
		activeRoom.mu.Lock()
		hasPrepared := len(activeRoom.nextTracks) > 0
		var nextTrack *utils.PlayerCache
		if hasPrepared && activeRoom.nextTracks[0] != nil {
			cp := *activeRoom.nextTracks[0]
			nextTrack = &cp
		}
		activeRoom.mu.Unlock()

		if !hasPrepared && seed != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			tracks, err := recommendationsFetcher(ctx, chatID, seed, 10)
			cancel()
			if err != nil && seed != "" {
				tracks, _ = searchFallbackFetcher(seed)
			}
			if len(tracks) > 0 {
				activeRoom.mu.Lock()
				if activeRoom.currentTrackID == currentTrackID && room.ChatCache.GetAutoplay(chatID) && len(activeRoom.nextTracks) == 0 {
					activeRoom.autoplaySeed = current
					for _, tr := range tracks {
						if tr.Id == "" || tr.Title == "" || tr.Duration > config.SongDurationLimit || tr.Id == currentTrackID || room.ChatCache.GetTrackIfExists(chatID, tr.Id) != nil {
							continue
						}
						platform := tr.Platform
						if platform == "" {
							platform = utils.YouTube
						}
						activeRoom.nextTracks = append(activeRoom.nextTracks, &utils.PlayerCache{
							URL: tr.Url, Name: tr.Title, User: utils.AutoPlay,
							Thumbnail: tr.Thumbnail, TrackID: tr.Id, Duration: tr.Duration,
							Channel: tr.Channel, Views: tr.Views, Platform: platform,
						})
					}
					if len(activeRoom.nextTracks) > 0 && activeRoom.nextTracks[0] != nil {
						cp := *activeRoom.nextTracks[0]
						nextTrack = &cp
					}
				}
				activeRoom.mu.Unlock()
			}
		}

		if nextTrack != nil && nextTrack.TrackID != "" && nextTrack.FilePath == "" {
			if isVC {
				time.Sleep(1500 * time.Millisecond)
			}
			dlPath, err := prewarmDL(nextTrack, bot)
			if err != nil || dlPath == "" {
				return
			}
			dur := nextTrack.Duration
			if dur == 0 {
				dur = utils.GetMediaDuration(dlPath)
			}
			activeRoom.mu.Lock()
			if len(activeRoom.nextTracks) > 0 && activeRoom.nextTracks[0] != nil && activeRoom.nextTracks[0].TrackID == nextTrack.TrackID {
				activeRoom.nextTracks[0].FilePath = dlPath
				if dur > 0 {
					activeRoom.nextTracks[0].Duration = dur
				}
			}
			activeRoom.mu.Unlock()
		}
	}()
}

func vcControlActive(chatID int64) (assistantID string, drv assistant.Driver, ok bool) {
	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	engine := activeRoom.activeEngine
	aid := activeRoom.assistantID
	activeRoom.mu.Unlock()

	if engine != session.EngineVCAssistant {
		return "", nil, false
	}
	pool := assistant.DefaultPool()
	if aid == "" {
		aid = pool.ActiveAssistantForChat(chatID)
	}
	return aid, pool.Driver(), pool.Driver() != nil && aid != ""
}

func handleEmptyVCGraceExpired(chatID int64) {
	room.ChatCache.SetAutoplay(chatID, false)

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	bot := activeRoom.BotClient
	engine := activeRoom.activeEngine
	aid := activeRoom.assistantID
	activeRoom.mu.Unlock()

	if engine != session.EngineVCAssistant {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool := assistant.DefaultPool()
	if aid == "" {
		aid = pool.ActiveAssistantForChat(chatID)
	}
	if drv := pool.Driver(); drv != nil && aid != "" {
		_ = drv.Stop(ctx, aid, chatID)
		_ = drv.Leave(ctx, aid, chatID)
	}
	pool.MarkInactive(aid, chatID)

	log.Info("[VC] Empty VC grace timer expired; leaving call", "chat_id", chatID, "assistant_id", aid, "engine", engine, "grace_seconds", int(EmptyVCGrace.Duration().Seconds()))
	Manager.Stop(bot, chatID)

	notice := fmt.Sprintf(
		"🔇 <b>ᴠᴏɪᴄᴇ ᴄʜᴀᴛ ᴇᴍᴘᴛʏ</b>\n\n"+
			"<blockquote>No listeners stayed in Voice Chat for <code>%ds</code>.\n"+
			"Autoplay stopped and the assistant left the call.</blockquote>",
		int(EmptyVCGrace.Duration().Seconds()),
	)
	sendGroupNotice(bot, chatID, notice, nil)
}

// HandleVCParticipantUpdate routes participant count updates into the 35s empty-VC grace timer.
func HandleVCParticipantUpdate(chatID int64, participantCount int) {
	eff, _ := activeEngineForChat(chatID)
	vcActive := eff == session.EngineVCAssistant
	EmptyVCGrace.OnParticipantCount(chatID, participantCount, vcActive)
}

func vcEventsHandler(bot *td.Client, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	expectedToken := strings.TrimSpace(config.VCBridgeToken)
	if expectedToken != "" {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		gotToken := strings.TrimPrefix(auth, "Bearer ")
		if subtle.ConstantTimeCompare([]byte(gotToken), []byte(expectedToken)) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}

	var evt struct {
		Type             string `json:"type"`
		ChatID           int64  `json:"chatId"`
		AssistantID      string `json:"assistantId,omitempty"`
		ParticipantCount int    `json:"participantCount,omitempty"`
		AssistantMuted   *bool  `json:"assistantMuted,omitempty"`
		TrackID          string `json:"trackId,omitempty"`
		Code             string `json:"code,omitempty"`
		Error            string `json:"error,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&evt); err != nil {
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	if evt.ChatID == 0 {
		http.Error(w, "chatId required", http.StatusBadRequest)
		return
	}

	switch evt.Type {
	case "participants":
		log.Debug("[VC] Webhook event", "chat_id", evt.ChatID, "session_id", evt.AssistantID, "event", evt.Type, "count", evt.ParticipantCount)
		if evt.AssistantMuted != nil {
			activeRoom := Manager.getOrCreate(bot, evt.ChatID)
			activeRoom.mu.Lock()
			prevMuted := activeRoom.vcMuted
			activeRoom.mu.Unlock()
			if *evt.AssistantMuted && !prevMuted {
				HandleAssistantMutedInVC(bot, evt.ChatID)
			} else if !*evt.AssistantMuted && prevMuted {
				activeRoom.mu.Lock()
				activeRoom.vcMuted = false
				activeRoom.handoverPending = false
				activeRoom.mu.Unlock()
				HubInstance.BroadcastRoomState(bot, evt.ChatID)
			}
		}
		HandleVCParticipantUpdate(evt.ChatID, evt.ParticipantCount)
	case "track_end":
		eff, _ := activeEngineForChat(evt.ChatID)
		if eff != session.EngineVCAssistant || strings.TrimSpace(evt.TrackID) == "" {
			log.Debug("[VC] Ignoring stale track_end webhook", "chat_id", evt.ChatID, "session_id", evt.AssistantID, "engine", eff, "track_id", evt.TrackID)
			break
		}
		log.Info("[VC] Webhook event", "chat_id", evt.ChatID, "session_id", evt.AssistantID, "engine", eff, "event", evt.Type, "track_id", evt.TrackID)
		go func() {
			_ = playNextForTrack(bot, evt.ChatID, evt.TrackID)
		}()
	case "error":
		log.Warn("[VC] Webhook error event", "chat_id", evt.ChatID, "session_id", evt.AssistantID, "event", evt.Type, "code", evt.Code, "error", evt.Error)
		if evt.AssistantID != "" && evt.Error != "" {
			assistant.DefaultPool().RecordError(evt.AssistantID, evt.ChatID, &assistant.BridgeError{
				Code:    evt.Code,
				Message: evt.Error,
			})
		}
		if isAssistantBanError(&assistant.BridgeError{Code: evt.Code, Message: evt.Error}) {
			HandleAssistantBannedInGroup(bot, evt.ChatID, 0, evt.AssistantID, "")
		}
	default:
		http.Error(w, "unknown event type", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}
