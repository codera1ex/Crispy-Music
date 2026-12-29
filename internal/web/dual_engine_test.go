/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"

	td "github.com/AshokShau/gotdbot"
)

func TestStaleOwnedPlaybackCannotAdvanceOrStop(t *testing.T) {
	mgr, _ := setupDualTestEnv(t, &mockVCDriver{})
	const chatID int64 = -100987654321
	ctx := context.Background()
	old, _, err := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineWebApp})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Release(ctx, old); err != nil {
		t.Fatal(err)
	}
	current, _, err := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineWebApp})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Commit(ctx, current, "", session.TrackSnapshot{TrackID: "new"}); err != nil {
		t.Fatal(err)
	}
	r := Manager.getOrCreate(nil, chatID)
	r.mu.Lock()
	r.leaseHandle, r.activeEngine, r.playbackGen = current, session.EngineWebApp, 2
	r.currentTrackID, r.Status = "new", "playing"
	r.mu.Unlock()
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "new"})
	t.Cleanup(func() { Manager.Stop(nil, chatID) })
	if err := playNextForOwnedTrack(nil, chatID, "new", old, 1); err != nil {
		t.Fatal(err)
	}
	Manager.stopOwned(nil, chatID, old, 1)
	if track := room.ChatCache.GetPlayingTrack(chatID); track == nil || track.TrackID != "new" {
		t.Fatal("stale operation changed current playback")
	}
	if _, engine, err := mgr.Current(ctx, chatID); err != nil || engine != session.EngineWebApp {
		t.Fatalf("current lease lost: %s %v", engine, err)
	}
}

type mockVCDriver struct {
	mu          sync.Mutex
	playCalls   []assistant.PlayRequest
	pauseCalls  int
	resumeCalls int
	unmuteCalls int
	seekCalls   []float64
	stopCalls   int
	leaveCalls  int
	playErr     error
	playFn      func(assistant.PlayRequest) error
}

func (m *mockVCDriver) Play(_ context.Context, req assistant.PlayRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.playCalls = append(m.playCalls, req)
	if m.playFn != nil {
		return m.playFn(req)
	}
	if m.playErr != nil {
		return m.playErr
	}
	return nil
}

func (m *mockVCDriver) Pause(context.Context, string, int64) error {
	m.mu.Lock()
	m.pauseCalls++
	m.mu.Unlock()
	return nil
}

func (m *mockVCDriver) Resume(context.Context, string, int64) error {
	m.mu.Lock()
	m.resumeCalls++
	m.mu.Unlock()
	return nil
}

func (m *mockVCDriver) Unmute(context.Context, string, int64) error {
	m.mu.Lock()
	m.unmuteCalls++
	m.mu.Unlock()
	return nil
}

func (m *mockVCDriver) Seek(_ context.Context, _ string, _ int64, pos float64) error {
	m.mu.Lock()
	m.seekCalls = append(m.seekCalls, pos)
	m.mu.Unlock()
	return nil
}

func (m *mockVCDriver) Stop(context.Context, string, int64) error {
	m.mu.Lock()
	m.stopCalls++
	m.mu.Unlock()
	return nil
}

func (m *mockVCDriver) Leave(context.Context, string, int64) error {
	m.mu.Lock()
	m.leaveCalls++
	m.mu.Unlock()
	return nil
}

func (m *mockVCDriver) CheckGroupAccess(context.Context, *assistant.Account, int64) error {
	return nil
}

func (m *mockVCDriver) ParticipantCount(context.Context, string, int64) (int, error) {
	return 1, nil
}

func setupDualTestEnv(t *testing.T, drv assistant.Driver) (*session.Manager, *assistant.Pool) {
	t.Helper()
	cleanupDB := store.SetTestDatabase(room.NewCache[*store.Chats](10 * time.Minute))
	t.Cleanup(cleanupDB)

	mgr := session.NewManager(session.NewMemoryBackend(), session.Config{BootID: "test-boot"})
	cleanupSess := session.SetDefault(mgr)
	t.Cleanup(cleanupSess)

	pool := assistant.NewPool(assistant.PoolOptions{
		Sessions: []config.AssistantSessionConfig{
			{ID: "vc-1", SessionString: "session-1"},
			{ID: "vc-2", SessionString: "session-2"},
		},
		RestrictionTTL: 2 * time.Hour,
		Driver:         drv,
	})
	cleanupPool := assistant.SetDefaultPool(pool)
	t.Cleanup(cleanupPool)

	return mgr, pool
}

func TestMiniAppMusicBlockedWhileVCAssistantActiveAndPrivateTalkAllowed(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, _ := setupDualTestEnv(t, drv)
	chatID := int64(-1001234567890)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	ctx := context.Background()
	h, _, err := mgr.TryAcquireStarting(ctx, session.AcquireRequest{
		ChatID: chatID,
		Engine: session.EngineVCAssistant,
		Track: session.TrackSnapshot{
			TrackID:     "trk-vc-1",
			Title:       "Midnight City",
			URL:         "https://www.youtube.com/watch?v=dQw4w9WgXcQ",
			RequestedBy: "Alice",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixtureWebVCCommit(t, ctx, mgr, h, "vc-1", session.TrackSnapshot{
		TrackID:     "trk-vc-1",
		Title:       "Midnight City",
		URL:         "https://www.youtube.com/watch?v=dQw4w9WgXcQ",
		RequestedBy: "Alice",
	}, 1); err != nil {
		t.Fatal(err)
	}

	room.ChatCache.AddSong(chatID, &utils.PlayerCache{
		TrackID:  "trk-vc-1",
		Name:     "Midnight City",
		User:     "Alice",
		FilePath: repairMediaFixture(t),
		Duration: 240,
	})

	// 1) RoomStateData exposes activeEngine == "vc_assistant", VCSession metadata, JoinURL, and strips AudioURL.
	state := Manager.GetRoomStateData(nil, chatID)
	if state.ActiveEngine != string(session.EngineVCAssistant) {
		t.Fatalf("expected activeEngine vc_assistant, got %q", state.ActiveEngine)
	}
	if state.VCSession == nil || !state.VCSession.Active || state.VCSession.TrackTitle != "Midnight City" || state.VCSession.RequestedBy != "Alice" || state.VCSession.JoinURL == "" {
		t.Fatalf("unexpected vcSession metadata: %+v", state.VCSession)
	}
	if state.Track != nil && state.Track.AudioURL != "" {
		t.Fatalf("expected AudioURL stripped while vc_assistant owns room, got %q", state.Track.AudioURL)
	}

	// 2) WebSocket client music controls are rejected with "vc_assistant_active", while Private Talk (vc_join) stays allowed.
	client := voiceTestClient(chatID, 9001, true)
	client.sessionActive = true
	client.AllowsWriteToPM = true
	client.CanControl = true
	client.CanPlay = true

	handleClientMessage(nil, client, ClientMessage{
		Type:      "pause",
		RequestID: "req-pause",
	})
	var ev struct {
		Event string `json:"event"`
		Code  string `json:"code"`
	}
	raw := <-client.outbox
	if err := json.Unmarshal([]byte(raw), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Event != "error" || ev.Code != "vc_assistant_active" {
		t.Fatalf("expected vc_assistant_active error for WS pause, got %+v", ev)
	}
	// Drain ack.
	<-client.outbox

	// Private Talk join must succeed without vc_assistant_active error.
	handleClientMessage(nil, client, ClientMessage{
		Type:      "vc_join",
		RequestID: "req-vc",
	})
	vcRoom := VCManagerInstance.GetOrCreateRoom(chatID)
	if len(vcRoom.GetState().Participants) != 1 {
		t.Fatalf("expected Private Talk vc_join to succeed while vc_assistant music active")
	}

	// 3) HTTP /stream rejects Mini App audio fetch with 409 Conflict when vc_assistant owns lease.
	HubInstance.mu.Lock()
	client.streamToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	HubInstance.streamSessions[client.streamToken] = client
	HubInstance.mu.Unlock()
	t.Cleanup(func() {
		HubInstance.mu.Lock()
		delete(HubInstance.streamSessions, client.streamToken)
		HubInstance.mu.Unlock()
	})

	req := httptest.NewRequest(http.MethodGet, "/stream?chat_id=-1001234567890&track_id=trk-vc-1&session="+client.streamToken, nil)
	rec := httptest.NewRecorder()
	streamHandler(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict from /stream during vc_assistant playback, got %d", rec.Code)
	}
}

func TestActiveWebAppTakeoverVsCooldownProtectedNotice(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, _ := setupDualTestEnv(t, drv)
	chatID := int64(-100222333444)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
		RegisterGroupStatusNotifier(nil)
	})

	prevCooldown := config.VCNoticeCooldown
	config.VCNoticeCooldown = 60 * time.Second
	t.Cleanup(func() { config.VCNoticeCooldown = prevCooldown })

	ctx := context.Background()
	h, _, err := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineWebApp})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.Commit(ctx, h, "", session.TrackSnapshot{TrackID: "w1", Title: "Web Track"}); err != nil {
		t.Fatal(err)
	}
	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineWebApp
	activeRoom.leaseHandle = h
	activeRoom.Status = "playing"
	activeRoom.mu.Unlock()

	var noticeCount int
	RegisterGroupStatusNotifier(func(_ *td.Client, _ int64, _ string, _ *td.ReplyMarkupInlineKeyboard) error {
		noticeCount++
		return nil
	})

	// 1) Active Mini App listener present -> keep Mini App running & send deduplicated Open Web App notice.
	listener := voiceTestClient(chatID, 505, false)
	if _, accepted := HubInstance.claimSession(listener, false); !accepted {
		t.Fatal("failed to register active listener")
	}
	listener.touchHeartbeat()

	proceed, err := PrepareGroupCommandPlay(nil, nil, chatID, "Group Song")
	if err != nil || proceed {
		t.Fatalf("expected PrepareGroupCommandPlay to keep active WebApp (proceed=%v err=%v)", proceed, err)
	}
	if noticeCount != 1 {
		t.Fatalf("expected 1 notice sent, got %d", noticeCount)
	}

	// Second /play within cooldown must NOT spam another notice.
	proceed, err = PrepareGroupCommandPlay(nil, nil, chatID, "Group Song 2")
	if err != nil || proceed {
		t.Fatalf("expected PrepareGroupCommandPlay to keep active WebApp on repeat call")
	}
	if noticeCount != 1 {
		t.Fatalf("expected cooldown deduplication to keep noticeCount=1, got %d", noticeCount)
	}

	// 2) Listener leaves (0 active listeners) -> cleanly stops idle WebApp and allows VC Assistant takeover.
	HubInstance.Unregister(nil, listener)
	proceed, err = PrepareGroupCommandPlay(nil, nil, chatID, "Takeover Track")
	if err != nil || !proceed {
		t.Fatalf("expected takeover to proceed when 0 active WebApp listeners exist (proceed=%v err=%v)", proceed, err)
	}
	_, eff, _ := mgr.Current(ctx, chatID)
	if eff != session.EngineNone {
		t.Fatalf("expected idle webapp session stopped for fresh VC acquisition, got %s", eff)
	}
}

func TestCommandRoutingBetweenVCAssistantAndWebApp(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, pool := setupDualTestEnv(t, drv)
	chatID := int64(-100444555666)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	ctx := context.Background()
	h, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineVCAssistant})
	_, _ = fixtureWebVCCommit(t, ctx, mgr, h, "vc-1", session.TrackSnapshot{TrackID: "trk1", Title: "Song"}, 1)
	pool.MarkActive("vc-1", chatID)

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineVCAssistant
	activeRoom.leaseHandle = h
	activeRoom.assistantID = "vc-1"
	activeRoom.Status = "playing"
	activeRoom.mu.Unlock()
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "trk1", Name: "Song", Duration: 180})

	if _, err := Manager.Pause(nil, chatID); err != nil {
		t.Fatal(err)
	}
	if _, err := Manager.Resume(nil, chatID); err != nil {
		t.Fatal(err)
	}
	if _, err := Manager.SeekRoom(nil, chatID, 42); err != nil {
		t.Fatal(err)
	}
	Manager.Stop(nil, chatID)

	drv.mu.Lock()
	defer drv.mu.Unlock()
	if drv.pauseCalls != 1 || drv.resumeCalls != 1 || len(drv.seekCalls) != 1 || drv.seekCalls[0] != 42 || drv.stopCalls != 1 || drv.leaveCalls != 0 {
		t.Fatalf("unexpected driver routing calls: pause=%d resume=%d seek=%v stop=%d leave=%d",
			drv.pauseCalls, drv.resumeCalls, drv.seekCalls, drv.stopCalls, drv.leaveCalls)
	}
	if _, eff, _ := mgr.Current(ctx, chatID); eff != session.EngineNone {
		t.Fatalf("expected session released after Stop, got %s", eff)
	}
}

func TestEmptyVCGraceWebhookAndExpiryCleanup(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, pool := setupDualTestEnv(t, drv)
	chatID := int64(-100999111222)
	t.Cleanup(func() {
		EmptyVCGrace.Cancel(chatID)
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
		RegisterGroupStatusNotifier(nil)
	})

	prevToken := config.VCBridgeToken
	config.VCBridgeToken = "secret-bridge-token"
	t.Cleanup(func() { config.VCBridgeToken = prevToken })

	ctx := context.Background()
	h, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineVCAssistant})
	_, _ = fixtureWebVCCommit(t, ctx, mgr, h, "vc-1", session.TrackSnapshot{TrackID: "trk1", Title: "Song"}, 1)
	pool.MarkActive("vc-1", chatID)

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineVCAssistant
	activeRoom.leaseHandle = h
	activeRoom.assistantID = "vc-1"
	activeRoom.Status = "playing"
	activeRoom.mu.Unlock()
	room.ChatCache.SetAutoplay(chatID, true)

	var notices []string
	RegisterGroupStatusNotifier(func(_ *td.Client, _ int64, htmlText string, _ *td.ReplyMarkupInlineKeyboard) error {
		notices = append(notices, htmlText)
		return nil
	})

	// Unauthorized webhook must fail.
	unauthReq := httptest.NewRequest(http.MethodPost, "/api/vc/events", bytes.NewBufferString(`{"type":"participants","chatId":-100999111222,"participantCount":0}`))
	unauthRec := httptest.NewRecorder()
	vcEventsHandler(nil, unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated webhook, got %d", unauthRec.Code)
	}

	// Authorized webhook with 0 participants starts 35s grace timer.
	bodyBytes, _ := json.Marshal(map[string]any{"type": "participants", "chatId": chatID, "participantCount": 0, "assistantId": "vc-1", "playbackVersion": h.Version, "playbackGeneration": 1, "playbackLease": h.LeaseToken})
	activeRoom.mu.Lock()
	activeRoom.playbackGen = 1
	activeRoom.mu.Unlock()
	body := string(bodyBytes)
	req := httptest.NewRequest(http.MethodPost, "/api/vc/events", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer secret-bridge-token")
	rec := httptest.NewRecorder()
	vcEventsHandler(nil, rec, req)
	if rec.Code != http.StatusOK || !EmptyVCGrace.IsPending(chatID) {
		t.Fatalf("expected webhook to arm grace timer (code=%d pending=%v)", rec.Code, EmptyVCGrace.IsPending(chatID))
	}

	// Listener rejoins -> cancels grace timer.
	rejoinBytes, _ := json.Marshal(map[string]any{"type": "participants", "chatId": chatID, "participantCount": 1, "assistantId": "vc-1", "playbackVersion": h.Version, "playbackGeneration": 1, "playbackLease": h.LeaseToken})
	rejoinReq := httptest.NewRequest(http.MethodPost, "/api/vc/events", bytes.NewReader(rejoinBytes))
	rejoinReq.Header.Set("Authorization", "Bearer secret-bridge-token")
	rejoinRec := httptest.NewRecorder()
	vcEventsHandler(nil, rejoinRec, rejoinReq)
	if EmptyVCGrace.IsPending(chatID) {
		t.Fatalf("expected rejoin webhook to cancel grace timer")
	}

	// A rejoin must leave the session and autoplay intact.
	if !room.ChatCache.GetAutoplay(chatID) {
		t.Fatal("rejoin disabled autoplay")
	}
	if _, eff, _ := mgr.Current(ctx, chatID); eff != session.EngineVCAssistant {
		t.Fatalf("rejoin lost session: %s", eff)
	}
	if len(notices) != 0 {
		t.Fatal("unexpected empty VC notice after rejoin")
	}
}

func TestResolveGroupInviteOrUsernameNilSafe(t *testing.T) {
	if got := resolveGroupInviteOrUsername(nil, -1001234567890); got != "" {
		t.Fatalf("expected empty string for nil bot, got %q", got)
	}
	if got := resolveGroupInviteOrUsername(nil, 12345); got != "" {
		t.Fatalf("expected empty string for private chat, got %q", got)
	}
}

func TestWebhookIgnoresStaleTrackEndDuringWebAppOrEmptyTrackID(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, _ := setupDualTestEnv(t, drv)
	chatID := int64(-100777999111)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	prevToken := config.VCBridgeToken
	config.VCBridgeToken = "tok-webhook"
	t.Cleanup(func() { config.VCBridgeToken = prevToken })

	ctx := context.Background()
	h, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineWebApp})
	_, _ = mgr.Commit(ctx, h, "", session.TrackSnapshot{TrackID: "web-1", Title: "Web Song"})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "web-1", Name: "Web Song", Duration: 180})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "web-2", Name: "Next Song", Duration: 180})

	// Stale track_end from vc-bridge while EngineWebApp is active must NOT advance WebApp queue.
	req := httptest.NewRequest(http.MethodPost, "/api/vc/events", bytes.NewBufferString(`{"type":"track_end","chatId":-100777999111,"trackId":"vc-old"}`))
	req.Header.Set("Authorization", "Bearer tok-webhook")
	rec := httptest.NewRecorder()
	vcEventsHandler(nil, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	time.Sleep(30 * time.Millisecond)
	playing := room.ChatCache.GetPlayingTrack(chatID)
	if playing == nil || playing.TrackID != "web-1" {
		t.Fatalf("expected web-1 to stay playing, got %+v", playing)
	}
}

func TestForcePlayConflictPreservesActiveWebAppTrack(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, _ := setupDualTestEnv(t, drv)
	chatID := int64(-100888222333)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
		RegisterGroupStatusNotifier(nil)
	})

	ctx := context.Background()
	h, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineWebApp})
	_, _ = mgr.Commit(ctx, h, "", session.TrackSnapshot{TrackID: "web-playing", Title: "Playing Web"})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "web-playing", Name: "Playing Web", Duration: 200})

	listener := voiceTestClient(chatID, 707, false)
	if _, accepted := HubInstance.claimSession(listener, false); !accepted {
		t.Fatal("failed to register active listener")
	}
	listener.touchHeartbeat()
	t.Cleanup(func() { HubInstance.Unregister(nil, listener) })

	RegisterGroupStatusNotifier(func(_ *td.Client, _ int64, _ string, _ *td.ReplyMarkupInlineKeyboard) error {
		return nil
	})

	res, err := StartGroupVCPlayback(nil, nil, chatID, &utils.PlayerCache{TrackID: "vc-req", Name: "VC Req", FilePath: repairMediaFixture(t)}, 99, true)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res == nil || res.Outcome != OutcomeWebAppKeptActive {
		t.Fatalf("expected OutcomeWebAppKeptActive, got %+v", res)
	}
	playing := room.ChatCache.GetPlayingTrack(chatID)
	if playing == nil || playing.TrackID != "web-playing" {
		t.Fatalf("expected active WebApp track web-playing to be preserved, got %+v", playing)
	}
}

func TestAutoUnmuteVCAssistantWhenMiniAppListenerJoins(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, pool := setupDualTestEnv(t, drv)
	chatID := int64(-100333555777)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	ctx := context.Background()
	h, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineVCAssistant})
	_, _ = fixtureWebVCCommit(t, ctx, mgr, h, "vc-1", session.TrackSnapshot{TrackID: "trk1", Title: "Song"}, 1)
	pool.MarkActive("vc-1", chatID)

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineVCAssistant
	activeRoom.leaseHandle = h
	activeRoom.assistantID = "vc-1"
	activeRoom.currentTrackID = "trk1"
	activeRoom.Status = "paused"
	activeRoom.vcMuted = true
	activeRoom.vcStreamActive = true
	activeRoom.mu.Unlock()
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "trk1", Name: "Song", FilePath: repairMediaFixture(t), Duration: 180})

	// Private Talk-only connection must NOT trigger VC assistant auto-unmute.
	ptClient := voiceTestClient(chatID, 1001, false)
	ptClient.SetPrivateTalkOnly(true)
	if _, accepted := HubInstance.claimSession(ptClient, false); !accepted {
		t.Fatal("failed to register private talk client")
	}
	ptClient.touchHeartbeat()
	t.Cleanup(func() { HubInstance.Unregister(nil, ptClient) })

	if unmuted := EnsureVCUnmutedForActiveListeners(nil, chatID); unmuted {
		t.Fatal("expected Private Talk-only client NOT to trigger VC assistant unmute")
	}

	// Regular Mini App listener connects -> must auto-unmute VC assistant and clear vcMuted.
	listener := voiceTestClient(chatID, 1002, false)
	if _, accepted := HubInstance.claimSession(listener, false); !accepted {
		t.Fatal("failed to register Mini App listener")
	}
	listener.touchHeartbeat()
	t.Cleanup(func() { HubInstance.Unregister(nil, listener) })

	if unmuted := EnsureVCUnmutedForActiveListeners(nil, chatID); !unmuted {
		t.Fatal("expected active Mini App listener to trigger VC assistant auto-unmute")
	}

	drv.mu.Lock()
	calls := drv.unmuteCalls
	drv.mu.Unlock()
	if calls != 1 {
		t.Fatalf("expected 1 Unmute call, got %d", calls)
	}

	state := Manager.GetRoomStateData(nil, chatID)
	if state.VCSession == nil || state.VCSession.Muted {
		t.Fatalf("expected VCSession.Muted to be false after auto-unmute, got %+v", state.VCSession)
	}
	if state.Playback.Status != "paused" {
		t.Fatalf("auto-unmute must preserve user pause, got %q", state.Playback.Status)
	}
}

func TestPlayVCWithInviteRecoveryOnExpiredHash(t *testing.T) {
	chatID := int64(-1002899628782)
	invalidateGroupInviteCache(chatID)
	defer invalidateGroupInviteCache(chatID)

	drv := &mockVCDriver{
		playFn: func(req assistant.PlayRequest) error {
			if req.InviteLink == "https://t.me/+expired123" {
				return &assistant.BridgeError{
					Code:       "INVITE_HASH_EXPIRED",
					Message:    "InviteHashExpired: The invite link is no longer valid",
					StatusCode: 400,
				}
			}
			if req.InviteLink != "https://t.me/+fresh456" {
				t.Fatalf("unexpected retry invite link %q", req.InviteLink)
			}
			return nil
		},
	}

	pool := assistant.NewPool(assistant.PoolOptions{
		Sessions: []config.AssistantSessionConfig{
			{ID: "assistant-1", SessionString: "sess-1"},
		},
		Driver: drv,
	})

	prevResolver := groupInviteResolver
	prevCreator := groupInviteCreator
	creatorCalls := 0
	groupInviteResolver = func(_ *td.Client, _ int64) string {
		return "https://t.me/+expired123"
	}
	groupInviteCreator = func(_ *td.Client, _ int64) string {
		creatorCalls++
		return "https://t.me/+fresh456"
	}
	defer func() {
		groupInviteResolver = prevResolver
		groupInviteCreator = prevCreator
	}()

	acc, err := playVCWithInviteRecovery(context.Background(), nil, pool, assistant.PlayRequest{
		ChatID:  chatID,
		TrackID: "b8VXFul_Tzs",
		Title:   "Test Track",
	})
	if err == nil || assistant.ClassifyVCFailure(err) != "invite_invalid" {
		t.Fatalf("expected accurate invite invalid error: %v", err)
	}
	if acc == nil || acc.ID != "assistant-1" {
		t.Fatalf("expected assistant-1, got %+v", acc)
	}
	if creatorCalls != 0 {
		t.Fatalf("expected no fresh invite creation call, got %d", creatorCalls)
	}
	drv.mu.Lock()
	defer drv.mu.Unlock()
	if len(drv.playCalls) != 1 {
		t.Fatalf("expected one Play call, got %d", len(drv.playCalls))
	}
}

func TestPlayVCAlreadyJoinedSkipsFreshInvite(t *testing.T) {
	chatID := int64(-1002899628783)
	drv := &mockVCDriver{}
	pool := assistant.NewPool(assistant.PoolOptions{
		Sessions: []config.AssistantSessionConfig{
			{ID: "assistant-1", SessionString: "sess-1"},
		},
		Driver: drv,
	})

	prevResolver := groupInviteResolver
	prevCreator := groupInviteCreator
	creatorCalls := 0
	groupInviteResolver = func(_ *td.Client, _ int64) string {
		return "https://t.me/+cached_ok"
	}
	groupInviteCreator = func(_ *td.Client, _ int64) string {
		creatorCalls++
		return "https://t.me/+unused"
	}
	defer func() {
		groupInviteResolver = prevResolver
		groupInviteCreator = prevCreator
	}()

	_, err := playVCWithInviteRecovery(context.Background(), nil, pool, assistant.PlayRequest{
		ChatID:  chatID,
		TrackID: "trk-ok",
		Title:   "Already Joined",
	})
	if err != nil {
		t.Fatalf("expected immediate success for already-joined chat, got err=%v", err)
	}
	if creatorCalls != 0 {
		t.Fatalf("expected 0 fresh invite calls when already joined, got %d", creatorCalls)
	}
}

func TestMutedVCAssistantBlocksUntilConfirmedHandoff(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, pool := setupDualTestEnv(t, drv)
	chatID := int64(-1002664307340)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	ctx := context.Background()
	h, _, err := mgr.TryAcquireStarting(ctx, session.AcquireRequest{
		ChatID: chatID,
		Engine: session.EngineVCAssistant,
		Track:  session.TrackSnapshot{TrackID: "trk-muted", Title: "Muted VC Song"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixtureWebVCCommit(t, ctx, mgr, h, "vc-1", session.TrackSnapshot{TrackID: "trk-muted", Title: "Muted VC Song"}, 1); err != nil {
		t.Fatal(err)
	}
	pool.MarkActive("vc-1", chatID)

	room.ChatCache.AddSong(chatID, &utils.PlayerCache{
		TrackID:  "trk-muted",
		Name:     "Muted VC Song",
		FilePath: repairMediaFixture(t),
		Duration: 180,
	})

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineVCAssistant
	activeRoom.leaseHandle = h
	activeRoom.assistantID = "vc-1"
	activeRoom.currentTrackID = "trk-muted"
	activeRoom.vcMuted = true
	activeRoom.vcStreamActive = true
	activeRoom.Status = "playing"
	activeRoom.mu.Unlock()

	if blocked, _ := IsMiniAppMusicBlocked(chatID); !blocked {
		t.Fatal("muted transport is not proof of physical exit")
	}

	state := Manager.GetRoomStateData(nil, chatID)
	if state.ActiveEngine != string(session.EngineVCAssistant) {
		t.Fatalf("expected VC ownership until confirmed handoff, got %q", state.ActiveEngine)
	}
	if state.VCSession == nil || state.VCSession.Active || !state.VCSession.Muted {
		t.Fatalf("expected VCSession Active=false Muted=true, got %+v", state.VCSession)
	}
	if state.Track == nil || state.Track.AudioURL != "" {
		t.Fatalf("Mini App audio URL exposed before confirmed handoff, got %+v", state.Track)
	}

	webHandle, needCommit, err := AcquireWebAppLeaseForPlayback(ctx, chatID, &utils.PlayerCache{
		TrackID: "trk-web-1",
		Name:    "Mini App Takeover",
	}, 42)
	if err != nil || webHandle == nil || needCommit || webHandle.Engine != session.EngineWebApp {
		t.Fatalf("expected AcquireWebAppLeaseForPlayback to take over from muted VC assistant, got handle=%+v needCommit=%v err=%v", webHandle, needCommit, err)
	}
}

func TestMutedVCAssistantHandoverWindowAndMiniAppLifecycle(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, pool := setupDualTestEnv(t, drv)
	chatID := int64(-1002664307399)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	ctx := context.Background()
	h, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{
		ChatID: chatID,
		Engine: session.EngineVCAssistant,
		Track:  session.TrackSnapshot{TrackID: "trk-ho-1", Title: "Handover Song"},
	})
	_, _ = fixtureWebVCCommit(t, ctx, mgr, h, "vc-1", session.TrackSnapshot{TrackID: "trk-ho-1", Title: "Handover Song"}, 1)
	pool.MarkActive("vc-1", chatID)

	room.ChatCache.AddSong(chatID, &utils.PlayerCache{
		TrackID:  "trk-ho-1",
		Name:     "Handover Song",
		FilePath: repairMediaFixture(t),
		Duration: 180,
	})
	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineVCAssistant
	activeRoom.leaseHandle = h
	activeRoom.assistantID = "vc-1"
	activeRoom.currentTrackID = "trk-ho-1"
	activeRoom.vcStreamActive = true
	activeRoom.Status = "playing"
	activeRoom.mu.Unlock()

	// 1) VC assistant gets muted while 0 Mini App listeners exist -> handoverPending opens.
	HandleAssistantMutedInVC(nil, chatID)
	activeRoom.mu.Lock()
	if !activeRoom.vcMuted || !activeRoom.handoverPending {
		activeRoom.mu.Unlock()
		t.Fatalf("expected vcMuted and handoverPending to be true")
	}
	activeRoom.mu.Unlock()

	// 2) User joins Mini App during handover window -> VC stops/leaves and Mini App continues playback.
	listener := voiceTestClient(chatID, 8001, false)
	if _, accepted := HubInstance.claimSession(listener, false); !accepted {
		t.Fatal("failed to register Mini App listener")
	}
	listener.touchHeartbeat()

	if handedOff := EnsureVCUnmutedForActiveListeners(nil, chatID); !handedOff {
		t.Fatal("expected EnsureVCUnmutedForActiveListeners to hand off to Mini App during handoverPending")
	}
	drv.mu.Lock()
	stopCalls, leaveCalls := drv.stopCalls, drv.leaveCalls
	drv.mu.Unlock()
	if stopCalls != 1 || leaveCalls != 0 {
		t.Fatalf("expected VC stop=1 leave=0 on handover, got stop=%d leave=%d", stopCalls, leaveCalls)
	}
	activeRoom.mu.Lock()
	if activeRoom.activeEngine != session.EngineWebApp || activeRoom.Status != "playing" || activeRoom.handoverPending {
		activeRoom.mu.Unlock()
		t.Fatalf("expected EngineWebApp playing after handover, got engine=%q status=%q handover=%v", activeRoom.activeEngine, activeRoom.Status, activeRoom.handoverPending)
	}
	activeRoom.mu.Unlock()

	// 3) Mini App listener leaves, then track finishes -> playback turns off (idle).
	HubInstance.Unregister(nil, listener)
	if err := playNextForTrack(nil, chatID, "trk-ho-1"); err != nil {
		t.Fatalf("playNextForTrack failed: %v", err)
	}
	activeRoom.mu.Lock()
	if activeRoom.Status != "stopped" || activeRoom.activeEngine != session.EngineNone {
		activeRoom.mu.Unlock()
		t.Fatalf("expected playback stopped/idle after Mini App listener left and song ended, got status=%q engine=%q", activeRoom.Status, activeRoom.activeEngine)
	}
	activeRoom.mu.Unlock()

	// 4) HandoverPending with NO Mini App listener joining by track end -> stops cleanly.
	h2, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{
		ChatID: chatID,
		Engine: session.EngineVCAssistant,
		Track:  session.TrackSnapshot{TrackID: "trk-ho-2", Title: "No Listener Song"},
	})
	_, _ = fixtureWebVCCommit(t, ctx, mgr, h2, "vc-1", session.TrackSnapshot{TrackID: "trk-ho-2", Title: "No Listener Song"}, 1)
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "trk-ho-2", Name: "No Listener Song", FilePath: repairMediaFixture(t), Duration: 120})
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineVCAssistant
	activeRoom.leaseHandle = h2
	activeRoom.assistantID = "vc-1"
	activeRoom.currentTrackID = "trk-ho-2"
	activeRoom.handoverPending = true
	activeRoom.Status = "playing"
	activeRoom.mu.Unlock()

	if err := playNextForTrack(nil, chatID, "trk-ho-2"); err != nil {
		t.Fatalf("playNextForTrack failed: %v", err)
	}
	activeRoom.mu.Lock()
	if activeRoom.Status != "stopped" || activeRoom.handoverPending {
		activeRoom.mu.Unlock()
		t.Fatalf("expected stopped playback when no Mini App listener joined by track end, got status=%q handover=%v", activeRoom.Status, activeRoom.handoverPending)
	}
	activeRoom.mu.Unlock()
}

func TestAssistantBannedAutoUnbanAndAdminNotifyCooldown(t *testing.T) {
	drv := &mockVCDriver{}
	setupDualTestEnv(t, drv)
	chatID := int64(-1002664307411)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	var notices []string
	var noticeMu sync.Mutex
	RegisterGroupStatusNotifier(func(_ *td.Client, _ int64, htmlText string, _ *td.ReplyMarkupInlineKeyboard) error {
		noticeMu.Lock()
		notices = append(notices, htmlText)
		noticeMu.Unlock()
		return nil
	})
	t.Cleanup(func() { RegisterGroupStatusNotifier(nil) })

	prevCanRestrict := botCanRestrictHook
	prevUnban := botUnbanMemberHook
	defer func() {
		botCanRestrictHook = prevCanRestrict
		botUnbanMemberHook = prevUnban
	}()

	// Case 1: Bot has can_restrict_members -> auto-unbans assistant and sends unban notice.
	unbanCalls := 0
	botCanRestrictHook = func(_ *td.Client, _ int64) bool { return true }
	botUnbanMemberHook = func(_ *td.Client, _ int64, _ int64) error {
		unbanCalls++
		return nil
	}
	HandleAssistantBannedInGroup(nil, chatID, 777001, "vc-1", "crispy_assistant")
	if unbanCalls != 1 {
		t.Fatalf("expected 1 auto-unban call, got %d", unbanCalls)
	}

	// Repeated ban within cooldown must be suppressed (no spam/loop).
	HandleAssistantBannedInGroup(nil, chatID, 777001, "vc-1", "crispy_assistant")
	if unbanCalls != 1 {
		t.Fatalf("expected cooldown to suppress duplicate unban call, got %d", unbanCalls)
	}

	// Case 2: Bot lacks can_restrict_members -> notifies admins with assistant @username.
	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.vcBanCooldownUntil = time.Time{}
	activeRoom.mu.Unlock()
	botCanRestrictHook = func(_ *td.Client, _ int64) bool { return false }
	HandleAssistantBannedInGroup(nil, chatID, 777001, "vc-1", "crispy_assistant")

	noticeMu.Lock()
	gotNotices := append([]string(nil), notices...)
	noticeMu.Unlock()
	if len(gotNotices) != 2 || !strings.Contains(gotNotices[0], "ᴜɴʙᴀɴɴᴇᴅ") || !strings.Contains(gotNotices[1], "@crispy_assistant") {
		t.Fatalf("unexpected ban/unban notices: %+v", gotNotices)
	}

	// Retry limit guard: once assistantBanMaxRetries is reached, even after cooldown reset,
	// auto-unban stops firing and asks admins to unban.
	botCanRestrictHook = func(_ *td.Client, _ int64) bool { return true }
	activeRoom.mu.Lock()
	activeRoom.vcBanRetryCount = assistantBanMaxRetries
	activeRoom.vcBanCooldownUntil = time.Now().Add(-time.Second)
	activeRoom.mu.Unlock()
	HandleAssistantBannedInGroup(nil, chatID, 777001, "vc-1", "crispy_assistant")
	if unbanCalls != 1 {
		t.Fatalf("expected retry limit to block auto-unban beyond %d attempts, got %d", assistantBanMaxRetries, unbanCalls)
	}
}

func TestPlaybackGenerationGuardBlocksStaleState(t *testing.T) {
	setupDualTestEnv(t, &mockVCDriver{})
	chatID := int64(-1002664307499)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	gen1 := activeRoom.nextPlaybackGenLocked()
	gen2 := activeRoom.nextPlaybackGenLocked()
	activeRoom.mu.Unlock()

	if activeRoom.isCurrentGen(gen1) {
		t.Fatalf("expected stale generation %d to be rejected once generation %d started", gen1, gen2)
	}
	if !activeRoom.isCurrentGen(gen2) {
		t.Fatalf("expected current generation %d to be accepted", gen2)
	}
	state := Manager.GetRoomStateData(nil, chatID)
	if state.Generation != gen2 {
		t.Fatalf("expected RoomStateData.Generation=%d, got %d", gen2, state.Generation)
	}
}

func TestBannedAssistantFreshInviteExpiredFallsBackToMiniAppRoom(t *testing.T) {
	drv := &mockVCDriver{
		playErr: &assistant.BridgeError{
			Code:    "INVITE_HASH_EXPIRED",
			Message: "InviteHashExpired: The invite link is no longer valid.",
		},
	}
	setupDualTestEnv(t, drv)
	chatID := int64(-1002664307499)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	var notices []string
	var noticeMu sync.Mutex
	RegisterGroupStatusNotifier(func(_ *td.Client, _ int64, htmlText string, _ *td.ReplyMarkupInlineKeyboard) error {
		noticeMu.Lock()
		notices = append(notices, htmlText)
		noticeMu.Unlock()
		return nil
	})
	t.Cleanup(func() { RegisterGroupStatusNotifier(nil) })

	prevCanRestrict := botCanRestrictHook
	prevInviteCreator := groupInviteCreator
	botCanRestrictHook = func(_ *td.Client, _ int64) bool { return false }
	groupInviteCreator = func(_ *td.Client, _ int64) string { return "https://t.me/+freshBannedLink" }
	t.Cleanup(func() {
		botCanRestrictHook = prevCanRestrict
		groupInviteCreator = prevInviteCreator
	})

	song := &utils.PlayerCache{
		TrackID:  "ban-fb-1",
		Name:     "Fallback Song",
		Duration: 180,
		FilePath: repairMediaFixture(t),
	}
	room.ChatCache.AddSong(chatID, song)

	res, err := StartGroupVCPlayback(nil, nil, chatID, song, 9001, false)
	if err == nil || assistant.ClassifyVCFailure(err) != "invite_invalid" || res != nil {
		t.Fatalf("expected explicit invalid invite, no fallback: %v %v", res, err)
	}

	noticeMu.Lock()
	gotNotices := append([]string(nil), notices...)
	noticeMu.Unlock()
	for _, n := range gotNotices {
		if strings.Contains(n, "ᴀssɪsᴛᴀɴᴛ ʙᴀɴɴᴇᴅ") {
			t.Fatal("expired invite incorrectly reported banned")
		}
	}
}

func fixtureWebVCCommit(t *testing.T, ctx context.Context, m *session.Manager, h *session.LeaseHandle, aid string, tr session.TrackSnapshot, gen uint64) (*session.SessionDoc, error) {
	t.Helper()
	if h == nil {
		return nil, session.ErrLeaseLost
	}
	if err := m.BeginVCAttempt(ctx, h, aid, gen); err != nil {
		return nil, err
	}
	doc, err := m.Commit(ctx, h, aid, tr, gen)
	if err == nil {
		r := Manager.getOrCreate(nil, h.ChatID)
		r.mu.Lock()
		r.playbackGen = gen
		r.mu.Unlock()
	}
	return doc, err
}
