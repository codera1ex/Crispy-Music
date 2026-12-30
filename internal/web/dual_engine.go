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
	CleanupPending  bool   `json:"cleanupPending,omitempty"`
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
	prewarmWorkers        sync.WaitGroup

	EmptyVCGrace *assistant.GraceManager
)

func init() {
	EmptyVCGrace = assistant.NewGraceManager(config.VCGracePeriod, nil)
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

// Reject additions when a durable unresolved voice transport cannot consume
// a queue safely. Never change ownership, drain existing entries or start audio here.
func blockedVCQueue(doc *session.SessionDoc, bootID string, now time.Time) bool {
	return doc != nil && doc.HasUnresolvedVC() && (doc.VCTransportState == session.VCStopping ||
		doc.IsExpired(now) || doc.OwnerBootID != bootID || !doc.HasExactVC())
}

// PrepareGroupCommandPlay checks whether a group `/play` command should proceed with VC Assistant
// or defer to an active Mini App session with live listeners. If WebApp is active with zero listeners,
// it cleanly stops the idle Mini App session so VC Assistant can take over.
func PrepareGroupCommandPlay(bot *td.Client, updater *td.Message, chatID int64, requestedTitle string) (bool, error) {
	if chatID >= 0 {
		return true, nil
	}
	EmptyVCGrace.OnNewTrackRequested(chatID)

	mgr := session.Default()
	ctxRead, cancelRead := context.WithTimeout(context.Background(), 3*time.Second)
	doc, eff, err := mgr.Current(ctxRead, chatID)
	cancelRead()
	if err != nil {
		return false, fmt.Errorf("playback state unavailable: %w", err)
	}
	if blockedVCQueue(doc, mgr.BootID(), time.Now()) {
		return false, session.ErrVCCleanupPending
	}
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
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	if activeRoom.emptyDrainToken != 0 || activeRoom.isTransitioning || activeRoom.startInFlight || activeRoom.stopInFlight {
		activeRoom.mu.Unlock()
		return false, session.ErrVCCleanupPending
	}
	activeRoom.stopInFlight = true
	handle := activeRoom.leaseHandle
	activeRoom.mu.Unlock()
	defer func() { activeRoom.mu.Lock(); activeRoom.stopInFlight = false; activeRoom.mu.Unlock() }()
	if handle == nil {
		return false, session.ErrLeaseLost
	}
	if err := session.Default().Release(ctx, handle); err != nil {
		return false, err
	}
	if !Manager.StopWebAppForTakeover(bot, chatID, handle, true) {
		return false, session.ErrLeaseLost
	}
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
	var guard []func(*assistant.Account) error
	if token, version, generation, ok := assistant.PlaybackFence(ctx); ok {
		h := &session.LeaseHandle{ChatID: req.ChatID, Engine: session.EngineVCAssistant, LeaseToken: token, Version: version}
		guard = []func(*assistant.Account) error{func(a *assistant.Account) error {
			if err := session.Default().BeginVCAttempt(ctx, h, a.ID, generation); err != nil {
				return fmt.Errorf("%w: attempt reservation not confirmed", session.ErrVCCleanupPending)
			}
			return nil
		}}
	}
	acc, playErr := pool.PlayWithFailover(ctx, req, nil, guard...)
	if playErr != nil && strings.Contains(playErr.Error(), "STALE_PLAYBACK") && ctx.Err() == nil {
		refCtx, cancelRef := context.WithTimeout(ctx, 3*time.Second)
		// A renew/commit increments the Mongo document version, not the
		// acquisition version used by bridge commands. Adopting that version
		// would defeat generation ordering and strand later controls.
		token, _, generation, fenced := assistant.PlaybackFence(ctx)
		r := Manager.getOrCreate(bot, req.ChatID)
		if doc, engine, curErr := session.Default().Current(refCtx, req.ChatID); fenced && curErr == nil && doc != nil &&
			engine == session.EngineVCAssistant && doc.OwnerBootID == session.Default().BootID() &&
			doc.LeaseToken == token && generation > 0 && r.isCurrentGen(generation) {
			// One replay under the identical still-owned fence. A genuinely
			// superseding bridge owner will reject it again, which is final.
			if acc != nil {
				req.AssistantID = acc.ID
				req.SessionString = acc.SessionString
				playErr = pool.Driver().Play(ctx, req)
				if playErr == nil {
					pool.MarkActive(acc.ID, req.ChatID)
				}
			}
		}
		cancelRef()
	}
	// An expired or invalid invite is not evidence of a ban. Do not create or retry a new invite here.
	return acc, playErr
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
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	doc, eff, err := session.Default().Current(ctx, chatID)
	if err != nil {
		return true, nil
	}
	return eff == session.EngineVCAssistant, doc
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
			"<pre>Listeners are currently streaming in the Web Player.\n"+
			"✦ ʀᴇǫᴜᴇsᴛ :- %s\n"+
			"Open the Web App to queue or listen along without interrupting active listeners.</pre>",
		title,
	)
	sendGroupNotice(bot, chatID, text, buildOpenWebAppKeyboard(bot, chatID))
	return true
}

func fencePlayback(ctx context.Context, handle *session.LeaseHandle, gen uint64) context.Context {
	if handle == nil {
		return ctx
	}
	return assistant.WithPlaybackFence(ctx, handle.LeaseToken, handle.Version, gen)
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
		lastRenewed := time.Now()
		period := session.Default().LeaseTTL() / 3
		if period <= 0 || period > 30*time.Second {
			period = 30 * time.Second
		}
		ticker := time.NewTicker(period)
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
					if errors.Is(err, session.ErrLeaseLost) || time.Since(lastRenewed) >= session.Default().LeaseTTL() {
						Manager.stopOwnedIf(bot, chatID, handle, 0, nil)
						return
					}
				} else {
					lastRenewed = time.Now()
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
func (m *RoomPlayerManager) StopWebAppForTakeover(bot *td.Client, chatID int64, expected *session.LeaseHandle, clearQueue bool) bool {
	activeRoom := m.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	if activeRoom.emptyDrainToken != 0 || expected == nil || activeRoom.leaseHandle == nil || activeRoom.leaseHandle.LeaseToken != expected.LeaseToken || activeRoom.activeEngine != session.EngineWebApp {
		activeRoom.mu.Unlock()
		return false
	}
	activeRoom.nextPlaybackGenLocked()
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
	if clearQueue {
		room.ChatCache.ClearPlayback(chatID)
	}
	activeRoom.mu.Unlock()

	clearWebAppActiveNoticeCooldown(chatID)
	HubInstance.BroadcastRoomState(bot, chatID)
	return true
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
		_ = existingAssistant
		_ = existingHandle
		if handoffToMiniApp(nil, chatID) {
			r := Manager.getOrCreate(nil, chatID)
			r.mu.Lock()
			h := r.leaseHandle
			r.mu.Unlock()
			return h, false, nil
		}
	}
	if err != nil {
		return nil, false, err
	}
	return handle, true, nil
}

// StartGroupVCPlayback executes dual-mode group `/play` start/takeover with commit-only-after-start.
// In groups (`chatID < 0`), VC Assistant is the default engine unless active Mini App listeners exist.
func StartGroupVCPlayback(bot *td.Client, reply *td.Message, chatID int64, song *utils.PlayerCache, requesterID int64, force bool, onStarted ...func(uint64)) (*GroupPlayResult, error) {
	if song == nil {
		return nil, errors.New("nil track")
	}
	if chatID >= 0 {
		// Private chats always run on WebApp mode.
		if err := PlayTrackWithMessage(bot, reply, chatID, song, onStarted...); err != nil {
			return nil, err
		}
		return &GroupPlayResult{Outcome: OutcomeFallbackWebApp}, nil
	}

	tStart := time.Now()
	snap := snapshotFromTrack(song, requesterID)
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	if activeRoom.Status == "stopping" {
		activeRoom.mu.Unlock()
		return nil, session.ErrVCCleanupPending
	}
	if activeRoom.startInFlight || activeRoom.stopInFlight {
		activeRoom.mu.Unlock()
		return nil, session.ErrEngineConflict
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
	localEngine := activeRoom.activeEngine
	localHandle := activeRoom.leaseHandle
	localAssistant := activeRoom.assistantID
	localBanned := activeRoom.vcBanned
	localBanCooldown := activeRoom.vcBanCooldownUntil
	activeRoom.mu.Unlock()

	if localBanned && time.Now().Before(localBanCooldown) {
		dropAdmission()
		if err := PlayTrackWithMessage(bot, reply, chatID, song, onStarted...); err != nil {
			return nil, err
		}
		return &GroupPlayResult{Outcome: OutcomeFallbackWebApp}, nil
	}

	var handle *session.LeaseHandle
	var outcome = OutcomeStartedVCAssistant
	needCommit := true

	leaseCtx, cancelLease := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelLease()

	if localEngine == session.EngineVCAssistant && localHandle != nil {
		// Already holding vc_assistant lease -> keep lease and switch/start track cleanly.
		if _, err := session.Default().RenewHeartbeat(leaseCtx, localHandle, localAssistant, &snap); err == nil {
			handle = localHandle
			needCommit = false
		}
	}

	if handle == nil {
		var acquireErr error
		handle, _, acquireErr = session.Default().TryAcquireStarting(leaseCtx, session.AcquireRequest{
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
				takeoverHandle, _, takeoverErr := session.Default().TakeoverFromWebApp(leaseCtx, chatID, conflict.Current, snap)
				if takeoverErr != nil {
					return nil, takeoverErr
				}
				if !Manager.StopWebAppForTakeover(bot, chatID, localHandle, false) {
					_ = session.Default().Release(leaseCtx, takeoverHandle)
					return nil, session.ErrLeaseLost
				}
				activeRoom.mu.Lock()
				gen = activeRoom.playbackGen
				activeRoom.mu.Unlock()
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

	if !needCommit {
		if err := stopPreviousVC(chatID, activeRoom, handle); err != nil {
			return nil, err
		}
	}

	activeRoom.mu.Lock()
	activeRoom.cancelLingerTimerLocked()
	gen = activeRoom.nextPlaybackGenLocked()
	activeRoom.mu.Unlock()
	EmptyVCGrace.OnNewTrackRequested(chatID)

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
	current := room.ChatCache.GetPlayingTrack(chatID)
	if current == nil || current.TrackID != songCopy.TrackID || (songCopy.QueueEntryID != "" && songCopy.QueueEntryID != current.QueueEntryID) {
		return nil, session.ErrLeaseLost
	}
	songCopy.QueueEntryID = current.QueueEntryID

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
		return nil, session.ErrLeaseLost
	}

	releaseDisk := disk.Hold(songCopy.FilePath)
	defer releaseDisk()
	if err := localAudioReady(songCopy.FilePath, !useVC); err != nil {
		return nil, fmt.Errorf("cached audio unavailable: %w", err)
	}

	if songCopy.Duration == 0 {
		songCopy.Duration = utils.GetMediaDuration(songCopy.FilePath)
	}
	if useVC && songCopy.Duration <= 0 {
		return nil, ErrVCUnknownDuration
	}
	if !room.ChatCache.UpdatePlayingEntryMedia(chatID, songCopy.TrackID, songCopy.QueueEntryID, songCopy.FilePath, songCopy.Duration) {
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
			dropAdmission()
			if err := PlayTrackWithMessage(bot, reply, chatID, songCopy, onStarted...); err != nil {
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
	playCtx, cancelPlay := context.WithTimeout(context.Background(), 50*time.Second)
	if needCommit && !handle.StartingExpiresAt.IsZero() {
		var cancelDeadline context.CancelFunc
		playCtx, cancelDeadline = context.WithDeadline(playCtx, handle.StartingExpiresAt)
		defer cancelDeadline()
		if err := playCtx.Err(); err != nil {
			cancelPlay()
			return nil, session.ErrLeaseLost
		}
	}
	playCtx = fencePlayback(playCtx, handle, gen)
	acc, playErr := playVCWithInviteRecovery(playCtx, bot, pool, assistant.PlayRequest{
		ChatID:   chatID,
		TrackID:  songCopy.TrackID,
		Title:    songCopy.Name,
		FilePath: songCopy.FilePath,
		Duration: songCopy.Duration,
	})
	cancelPlay()
	vcJoinMs := time.Since(tVC).Milliseconds()
	if playErr != nil {
		// Never assume a lost response means the transport is absent. Keep the
		// exact persisted attempt until its own transport acknowledges stop.
		if acc != nil {
			if !settleVCAttempt(chatID, activeRoom, handle, gen, acc.ID, pool) {
				return nil, session.ErrVCCleanupPending
			}
			// An acknowledged stop makes this attempt terminal. Report the actual
			// reason; a later request may choose an authorized playback mode.
			category := assistant.ClassifyVCFailure(playErr)
			if needCommit && (category == "banned" || category == "kicked" || category == "permission_denied") && config.VCAllowWebAppFallback {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				err := session.Default().Release(ctx, handle)
				cancel()
				if err != nil {
					return nil, session.ErrVCCleanupPending
				}
				handle = nil
				dropAdmission()
				if err := PlayTrackWithMessage(bot, reply, chatID, songCopy, onStarted...); err != nil {
					return nil, err
				}
				return &GroupPlayResult{Outcome: OutcomeFallbackWebApp}, nil
			}
			return nil, fmt.Errorf("vc_%s: %w", category, playErr)
		}
		return nil, playErr
	}
	if !activeRoom.isCurrentGen(gen) {
		if acc != nil && !settleVCAttempt(chatID, activeRoom, handle, gen, acc.ID, pool) {
			return nil, session.ErrVCCleanupPending
		}
		return nil, session.ErrLeaseLost
	}
	log.Info("[PlaybackTiming]", "chat_id", chatID, "track_id", songCopy.TrackID, "download_ms", downloadMs, "vc_join_ms", vcJoinMs, "playback_start_ms", time.Since(tStart).Milliseconds())

	commitCtx, cancelCommit := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelCommit()
	if needCommit {
		if _, commitErr := session.Default().Commit(commitCtx, handle, acc.ID, snapshotFromTrack(songCopy, requesterID), gen); commitErr != nil {
			if !settleVCAttempt(chatID, activeRoom, handle, gen, acc.ID, pool) {
				return nil, session.ErrVCCleanupPending
			}
			return nil, commitErr
		}
	} else {
		if _, err := session.Default().RenewHeartbeat(commitCtx, handle, acc.ID, &snap); err != nil {
			if !settleVCAttempt(chatID, activeRoom, handle, gen, acc.ID, pool) {
				return nil, session.ErrVCCleanupPending
			}
			return nil, err
		}
		if err := session.Default().ConfirmVCActive(commitCtx, handle, acc.ID, gen); err != nil {
			if !settleVCAttempt(chatID, activeRoom, handle, gen, acc.ID, pool) {
				return nil, session.ErrVCCleanupPending
			}
			return nil, err
		}
	}
	committed = true

	activeRoom.mu.Lock()
	if activeRoom.playbackGen != gen {
		activeRoom.mu.Unlock()
		if !settleVCAttempt(chatID, activeRoom, handle, gen, acc.ID, pool) {
			return nil, session.ErrVCCleanupPending
		}
		if needCommit {
			_ = session.Default().Release(commitCtx, handle)
		}
		return nil, session.ErrLeaseLost
	}
	activeRoom.activeEngine = session.EngineVCAssistant
	activeRoom.leaseHandle = handle
	activeRoom.assistantID = acc.ID
	activeRoom.vcMuted = false
	activeRoom.vcBanned = false
	activeRoom.handoverPending = false
	activeRoom.vcStreamActive = true
	activeRoom.startLeaseHeartbeatLocked(bot, handle, acc.ID)
	activeRoom.mu.Unlock()

	Manager.playTrack(bot, chatID, songCopy, gen)
	for _, notify := range onStarted {
		if notify != nil {
			notify(gen)
		}
	}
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
	handle, gen := activeRoom.leaseHandle, activeRoom.playbackGen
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
	err := drv.Unmute(fencePlayback(ctx, handle, gen), aid, chatID)
	cancel()
	if err != nil {
		log.Warn("[VC] Auto-unmute failed", "chat_id", chatID, "assistant_id", aid, "error", err)
		return false
	}

	activeRoom.mu.Lock()
	if activeRoom.leaseHandle == nil || handle == nil || activeRoom.leaseHandle.LeaseToken != handle.LeaseToken || activeRoom.playbackGen != gen {
		activeRoom.mu.Unlock()
		return false
	}
	activeRoom.vcMuted = false
	// Muting and user pause are independent. Never resume or change clock here.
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
	return handoffToMiniAppOwned(bot, chatID, nil, 0)
}

func handoffToMiniAppOwned(bot *td.Client, chatID int64, expected *session.LeaseHandle, expectedGen uint64) bool {
	r := Manager.getOrCreate(bot, chatID)
	r.mu.Lock()
	aid, old, gen := r.assistantID, r.leaseHandle, r.playbackGen
	if r.isTransitioning || r.startInFlight || r.stopInFlight || r.emptyDrainToken != 0 || r.Status == "stopping" || r.activeEngine != session.EngineVCAssistant || old == nil || aid == "" ||
		(expected != nil && (old.LeaseToken != expected.LeaseToken || gen != expectedGen)) {
		r.mu.Unlock()
		return false
	}
	track := room.ChatCache.GetPlayingTrack(chatID)
	// Reserve the same local mutation gate used by empty completion.
	// A queue-end drain cannot begin while this transport handoff awaits.
	r.stopInFlight = true
	r.mu.Unlock()
	ownsAdmission := true
	dropAdmission := func() {
		if ownsAdmission {
			r.mu.Lock()
			r.stopInFlight = false
			r.mu.Unlock()
			ownsAdmission = false
		}
	}
	defer dropAdmission()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	drv := assistant.DefaultPool().Driver()
	if drv == nil {
		return false
	}
	fenced := fencePlayback(ctx, old, gen)
	if gen > 0 {
		if err := session.Default().PrepareVCStop(ctx, old, aid, gen); err != nil {
			return false
		}
	}
	if err := drv.Stop(fenced, aid, chatID); err != nil {
		return false
	}
	if err := clearConfirmedAttempt(ctx, old, gen); err != nil {
		return false
	}
	if err := session.Default().Release(ctx, old); err != nil {
		return false
	}
	assistant.DefaultPool().MarkInactive(aid, chatID)
	var snap session.TrackSnapshot
	if track != nil {
		snap = snapshotFromTrack(track, 0)
	}
	h, _, err := session.Default().TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineWebApp, Track: snap})
	if err != nil {
		dropAdmission()
		Manager.stopOwned(bot, chatID, old, gen)
		return false
	}
	if _, err = session.Default().Commit(ctx, h, "", snap); err != nil {
		_ = session.Default().Release(ctx, h)
		dropAdmission()
		Manager.stopOwned(bot, chatID, old, gen)
		return false
	}
	r.mu.Lock()
	if r.emptyDrainToken != 0 || r.leaseHandle == nil || r.leaseHandle.LeaseToken != old.LeaseToken || r.playbackGen != gen {
		r.mu.Unlock()
		_ = session.Default().Release(ctx, h)
		return false
	}
	r.stopLeaseHeartbeatLocked()
	r.activeEngine, r.leaseHandle, r.assistantID = session.EngineWebApp, h, ""
	r.vcStreamActive, r.handoverPending, r.hadMiniAppListeners = false, false, true
	r.startLeaseHeartbeatLocked(bot, h, "")
	if track != nil && track.Duration > 0 {
		pos := r.Position
		if r.Status == "playing" {
			pos += float64(time.Now().UnixMilli()-r.ServerTime) / 1000
		}
		r.scheduleTrackEndTimerLocked(track.Duration, pos)
	}
	r.stopInFlight = false
	ownsAdmission = false
	r.mu.Unlock()
	EmptyVCGrace.Cancel(chatID)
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
	handleAssistantBannedOwned(bot, chatID, assistantUserID, assistantID, assistantUsername, nil, 0)
}

func handleAssistantBannedOwned(bot *td.Client, chatID, assistantUserID int64, assistantID, assistantUsername string, owner *session.LeaseHandle, gen uint64) {
	if chatID >= 0 {
		return
	}
	now := time.Now()
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	if owner != nil && (activeRoom.leaseHandle == nil || activeRoom.leaseHandle.LeaseToken != owner.LeaseToken || activeRoom.playbackGen != gen) {
		activeRoom.mu.Unlock()
		return
	}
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
		handoffToMiniAppOwned(bot, chatID, owner, gen)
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
					"<pre>%s was unbanned automatically. Send /play to resume Voice Chat playback.</pre>",
				mention,
			), nil)
			return
		} else {
			log.Warn("[VC] Auto-unban failed for banned assistant", "chat_id", chatID, "assistant_id", assistantID, "error", err)
		}
	}

	sendGroupNotice(bot, chatID, fmt.Sprintf(
		"🚫 <b>ᴀssɪsᴛᴀɴᴛ ʙᴀɴɴᴇᴅ</b>\n\n"+
			"<pre>%s is banned from this group.\n"+
			"Admins: please unban %s (or grant me ban/unban rights) to play in Voice Chat.\n"+
			"🌐 Music is now playing in the Mini App room — tap below to listen.</pre>",
		mention,
		mention,
	), buildOpenWebAppKeyboard(bot, chatID))
}

var queuedPrewarms sync.Map

// PrewarmQueued starts warming the next track when it is added during playback.
func PrewarmQueued(bot *td.Client, chatID int64) {
	queue := room.ChatCache.GetQueue(chatID)
	if len(queue) < 2 || queue[1] == nil || queue[1].TrackID == "" || queue[1].FilePath != "" {
		return
	}
	activeRoom := Manager.getOrCreate(bot, chatID)
	activeRoom.mu.Lock()
	isVC := activeRoom.activeEngine == session.EngineVCAssistant
	activeRoom.mu.Unlock()
	prewarmQueuedTrack(bot, chatID, *queue[1], isVC)
}

func prewarmQueuedTrack(bot *td.Client, chatID int64, nextTrack utils.PlayerCache, isVC bool) {
	key := fmt.Sprintf("%d:%s", chatID, nextTrack.TrackID)
	if _, loaded := queuedPrewarms.LoadOrStore(key, struct{}{}); loaded {
		return
	}
	regularDL, voiceChatDL := trackDownloader, vcTrackDownloader
	prewarmWorkers.Add(1)
	go func() {
		defer prewarmWorkers.Done()
		defer queuedPrewarms.Delete(key)
		if isVC {
			time.Sleep(1500 * time.Millisecond)
		}
		// The queue may have changed while the VC startup settled.
		queue := room.ChatCache.GetQueue(chatID)
		if len(queue) < 2 || queue[1] == nil || queue[1].TrackID != nextTrack.TrackID || queue[1].FilePath != "" {
			return
		}
		dl := regularDL
		if isVC {
			dl = voiceChatDL
		}
		dlPath, err := dl(&nextTrack, bot)
		if err != nil || dlPath == "" {
			return
		}
		dur := nextTrack.Duration
		if dur == 0 {
			dur = utils.GetMediaDuration(dlPath)
		}
		room.ChatCache.UpdateQueuedMedia(chatID, nextTrack.TrackID, dlPath, dur)
	}()
}

func prewarmUpcomingOrAutoplay(bot *td.Client, chatID int64, current *utils.PlayerCache) {
	prewarmDL := trackDownloader
	recommendations := recommendationsFetcher
	searchFallback := searchFallbackFetcher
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
			prewarmQueuedTrack(bot, chatID, nextTrack, isVC)
		}
		return
	}

	if !room.ChatCache.GetAutoplay(chatID) || current == nil {
		return
	}
	seed := recommendationSeed(current)
	currentTrackID := current.TrackID
	prewarmWorkers.Add(1)
	go func() {
		defer prewarmWorkers.Done()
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
			tracks, err := recommendations(ctx, chatID, seed, 10)
			cancel()
			if err != nil && seed != "" {
				tracks, _ = searchFallback(seed)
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

// onVCParticipantsLocked binds the grace timer to this playback owner.
func onVCParticipantsLocked(r *RoomState, chatID int64, count int) {
	handle, gen, aid := r.leaseHandle, r.playbackGen, r.assistantID
	active := r.activeEngine == session.EngineVCAssistant && handle != nil && aid != ""
	token := ""
	if handle != nil {
		token = handle.LeaseToken
	}
	if r.vcGracePlaybackGen != gen || r.vcGraceLease != token {
		EmptyVCGrace.Cancel(chatID)
		r.vcGracePlaybackGen, r.vcGraceLease = gen, token
	}
	EmptyVCGrace.OnParticipantCountOwned(chatID, count, active, func(ticket uint64) {
		handleEmptyVCGraceExpired(chatID, ticket, handle, gen, aid)
	})
}

func handleEmptyVCGraceExpired(chatID int64, ticket uint64, handle *session.LeaseHandle, gen uint64, aid string) {
	r := Manager.getOrCreate(nil, chatID)
	r.mu.Lock()
	valid := handle != nil && r.leaseHandle != nil && r.leaseHandle.LeaseToken == handle.LeaseToken &&
		r.playbackGen == gen && r.activeEngine == session.EngineVCAssistant && r.assistantID == aid
	bot := r.BotClient
	r.mu.Unlock()
	if !valid {
		EmptyVCGrace.ClaimExpired(chatID, ticket)
		return
	}
	drv := assistant.DefaultPool().Driver()
	count, err := 0, errors.New("VC driver unavailable")
	if drv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		count, err = drv.ParticipantCount(ctx, aid, chatID)
		cancel()
	}
	stopped := Manager.stopOwnedIf(bot, chatID, handle, gen, func() bool {
		if !EmptyVCGrace.ClaimExpired(chatID, ticket) {
			return false
		}
		if err != nil {
			// Unknown is not zero. Re-arm one fenced grace ticket, allowing a
			// later confirmed count to stop or retain this very same call.
			if r.Status != "stopping" && r.activeEngine == session.EngineVCAssistant {
				onVCParticipantsLocked(r, chatID, 0)
			}
			return false
		}
		if count > 0 || r.activeEngine != session.EngineVCAssistant {
			return false
		}
		room.ChatCache.SetAutoplay(chatID, false)
		return true
	})
	if !stopped {
		EmptyVCGrace.ClaimExpired(chatID, ticket)
		if err != nil {
			log.Warn("[VC] Could not recheck empty voice chat", "chat_id", chatID, "error", err)
		}
		return
	}
	notice := fmt.Sprintf("🔇 <b>ᴠᴏɪᴄᴇ ᴄʜᴀᴛ ᴇᴍᴘᴛʏ</b>\n\n<pre>No listeners stayed in Voice Chat for %ds.\nAutoplay stopped and the assistant left the call.</pre>", int(EmptyVCGrace.Duration().Seconds()))
	sendGroupNotice(bot, chatID, notice, nil)
}

// HandleVCParticipantUpdate routes participant count updates into the empty-VC grace timer.
func HandleVCParticipantUpdate(chatID int64, participantCount int) {
	r := Manager.getOrCreate(nil, chatID)
	r.mu.Lock()
	onVCParticipantsLocked(r, chatID, participantCount)
	r.mu.Unlock()
}

func vcEventsHandler(bot *td.Client, w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	expectedToken := strings.TrimSpace(config.VCBridgeToken)
	if expectedToken == "" {
		http.Error(w, "bridge authentication not configured", http.StatusServiceUnavailable)
		return
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	gotToken, bearer := strings.CutPrefix(auth, "Bearer ")
	if !bearer || subtle.ConstantTimeCompare([]byte(gotToken), []byte(expectedToken)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var evt struct {
		Type               string `json:"type"`
		ChatID             int64  `json:"chatId"`
		AssistantID        string `json:"assistantId,omitempty"`
		ParticipantCount   int    `json:"participantCount,omitempty"`
		AssistantMuted     *bool  `json:"assistantMuted,omitempty"`
		TrackID            string `json:"trackId,omitempty"`
		PlaybackVersion    int64  `json:"playbackVersion,omitempty"`
		PlaybackGeneration uint64 `json:"playbackGeneration,omitempty"`
		PlaybackLease      string `json:"playbackLease,omitempty"`
		Code               string `json:"code,omitempty"`
		Error              string `json:"error,omitempty"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&evt); err != nil {
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	if evt.ChatID == 0 {
		http.Error(w, "chatId required", http.StatusBadRequest)
		return
	}
	// Bridge callbacks must still belong to the locally committed VC generation.
	activeRoom := Manager.getOrCreate(bot, evt.ChatID)
	activeRoom.mu.Lock()
	handle := activeRoom.leaseHandle
	owned := activeRoom.activeEngine == session.EngineVCAssistant &&
		handle != nil && handle.LeaseToken == evt.PlaybackLease &&
		handle.Version == evt.PlaybackVersion && activeRoom.playbackGen == evt.PlaybackGeneration &&
		activeRoom.assistantID == evt.AssistantID
	activeRoom.mu.Unlock()
	if !owned {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"ignored":true}`))
		return
	}

	switch evt.Type {
	case "participants":
		log.Debug("[VC] Webhook event", "chat_id", evt.ChatID, "session_id", evt.AssistantID, "event", evt.Type, "count", evt.ParticipantCount)
		activeRoom.mu.Lock()
		if activeRoom.leaseHandle == nil || activeRoom.leaseHandle.LeaseToken != handle.LeaseToken || activeRoom.playbackGen != evt.PlaybackGeneration || activeRoom.activeEngine != session.EngineVCAssistant {
			activeRoom.mu.Unlock()
			break
		}
		becameMuted := false
		if evt.AssistantMuted != nil {
			becameMuted = *evt.AssistantMuted && !activeRoom.vcMuted
			if becameMuted {
				activeRoom.vcMuted = true
				activeRoom.handoverPending = true
			} else if !*evt.AssistantMuted && activeRoom.vcMuted {
				activeRoom.vcMuted = false
				activeRoom.mutedTracksEnded = 0
				activeRoom.handoverPending = false
			}
		}
		onVCParticipantsLocked(activeRoom, evt.ChatID, evt.ParticipantCount)
		activeRoom.mu.Unlock()
		if becameMuted && HubInstance.CountActiveMusicListeners(evt.ChatID) > 0 {
			handoffToMiniAppOwned(bot, evt.ChatID, handle, evt.PlaybackGeneration)
		}
		HubInstance.BroadcastRoomState(bot, evt.ChatID)
	case "track_end":
		eff, _ := activeEngineForChat(evt.ChatID)
		if eff != session.EngineVCAssistant || strings.TrimSpace(evt.TrackID) == "" {
			log.Debug("[VC] Ignoring stale track_end webhook", "chat_id", evt.ChatID, "session_id", evt.AssistantID, "engine", eff, "track_id", evt.TrackID)
			break
		}
		log.Info("[VC] Webhook event", "chat_id", evt.ChatID, "session_id", evt.AssistantID, "engine", eff, "event", evt.Type, "track_id", evt.TrackID)
		prewarmWorkers.Add(1)
		go func() {
			defer prewarmWorkers.Done()
			_ = playNextForOwnedTrack(bot, evt.ChatID, evt.TrackID, handle, evt.PlaybackGeneration)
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
			handleAssistantBannedOwned(bot, evt.ChatID, 0, evt.AssistantID, "", handle, evt.PlaybackGeneration)
		}
	default:
		http.Error(w, "unknown event type", http.StatusBadRequest)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

func clearConfirmedAttempt(ctx context.Context, h *session.LeaseHandle, gen uint64) error {
	err := session.Default().ClearVCAttempt(ctx, h, gen)
	if errors.Is(err, session.ErrLeaseLost) {
		doc, _, readErr := session.Default().Current(ctx, h.ChatID)
		if readErr == nil && (doc == nil || doc.LeaseToken != h.LeaseToken) {
			return nil
		}
	}
	return err
}
func settleVCAttempt(chatID int64, r *RoomState, h *session.LeaseHandle, gen uint64, aid string, p *assistant.Pool) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if h == nil || aid == "" || p.Driver() == nil || session.Default().PrepareVCStop(ctx, h, aid, gen) != nil || p.Driver().Stop(fencePlayback(ctx, h, gen), aid, chatID) != nil || clearConfirmedAttempt(ctx, h, gen) != nil {
		r.mu.Lock()
		if r.playbackGen == gen {
			r.Status = "stopping"
			r.leaseHandle = h
			r.assistantID = aid
			r.activeEngine = session.EngineVCAssistant
			r.vcStreamActive = false
		}
		r.mu.Unlock()
		return false
	}
	p.MarkInactive(aid, chatID)
	return true
}

func NonTerminalStartError(err error) bool {
	return errors.Is(err, session.ErrEngineConflict) || errors.Is(err, session.ErrVCAssistantActive) || errors.Is(err, session.ErrWebAppActive) || errors.Is(err, session.ErrLeaseLost) || errors.Is(err, session.ErrVCCleanupPending)
}

// A raw bridge end event cannot be proven to belong to a particular track.
var ErrVCUnknownDuration = errors.New("voice playback requires a known track duration; choose a supported track")

// Retain the real prior transport until its exact stop is acknowledged.
func stopPreviousVC(chatID int64, r *RoomState, h *session.LeaseHandle) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	doc, _, err := session.Default().Current(ctx, chatID)
	if err != nil || doc == nil || h == nil || doc.LeaseToken != h.LeaseToken {
		return session.ErrLeaseLost
	}
	if !doc.HasUnresolvedVC() {
		return nil
	}
	if !doc.HasExactVC() || doc.AttemptVersion != h.Version {
		return session.ErrVCCleanupPending
	}
	p := assistant.DefaultPool()
	if !settleVCAttempt(chatID, r, h, doc.AttemptGeneration, doc.AttemptAssistant, p) {
		return session.ErrVCCleanupPending
	}
	r.mu.Lock()
	if r.leaseHandle == h {
		r.cancelTrackEndTimerLocked()
		r.vcStreamActive = false
		r.Status = "loading"
	}
	r.mu.Unlock()
	return nil
}
