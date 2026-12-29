/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/utils"

	td "github.com/AshokShau/gotdbot"
)

func setupAutoplayTestHooks(t *testing.T, recs []utils.GetUrlTrack, audioFile string) *atomic.Int32 {
	t.Helper()
	oldDir := config.DownloadsDir
	config.DownloadsDir = filepath.Dir(audioFile)
	t.Cleanup(func() { config.DownloadsDir = oldDir })
	var dlCalls atomic.Int32

	prevRec := recommendationsFetcher
	prevSearch := searchFallbackFetcher
	prevDL := trackDownloader
	prevVCDL := vcTrackDownloader

	recommendationsFetcher = func(_ context.Context, _ int64, _ string, _ int) ([]utils.GetUrlTrack, error) {
		return recs, nil
	}
	searchFallbackFetcher = func(_ string) ([]utils.GetUrlTrack, error) {
		return recs, nil
	}
	trackDownloader = func(track *utils.PlayerCache, _ *td.Client) (string, error) {
		dlCalls.Add(1)
		return audioFile, nil
	}
	vcTrackDownloader = trackDownloader

	t.Cleanup(func() {
		prewarmWorkers.Wait()
		recommendationsFetcher = prevRec
		searchFallbackFetcher = prevSearch
		trackDownloader = prevDL
		vcTrackDownloader = prevVCDL
	})
	return &dlCalls
}

func TestMiniAppAutoplayAdvancesAndPrewarms(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, _ := setupDualTestEnv(t, drv)
	chatID := int64(-100911222333)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	audioFile := filepath.Join(t.TempDir(), "auto.m4a")
	if err := os.WriteFile(audioFile, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	recs := []utils.GetUrlTrack{
		{Id: "auto-1", Title: "Auto Track 1", Url: "https://www.youtube.com/watch?v=auto1", Duration: 180, Platform: utils.YouTube},
		{Id: "auto-2", Title: "Auto Track 2", Url: "https://www.youtube.com/watch?v=auto2", Duration: 190, Platform: utils.YouTube},
	}
	setupAutoplayTestHooks(t, recs, audioFile)

	ctx := context.Background()
	h, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineWebApp})
	_, _ = mgr.Commit(ctx, h, "", session.TrackSnapshot{TrackID: "seed-1", Title: "Seed Song"})

	room.ChatCache.AddSong(chatID, &utils.PlayerCache{
		TrackID:  "seed-1",
		Name:     "Seed Song",
		FilePath: audioFile,
		Duration: 180,
		Platform: utils.YouTube,
	})
	room.ChatCache.SetAutoplay(chatID, true)

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineWebApp
	activeRoom.leaseHandle = h
	activeRoom.currentTrackID = "seed-1"
	activeRoom.Status = "playing"
	activeRoom.mu.Unlock()

	listener := voiceTestClient(chatID, 9001, false)
	if _, accepted := HubInstance.claimSession(listener, false); !accepted {
		t.Fatal("failed to register active listener")
	}
	listener.touchHeartbeat()
	t.Cleanup(func() { HubInstance.Unregister(nil, listener) })

	// Simulate track_end on seed-1 -> Autoplay must pick auto-1 automatically and prewarm auto-2.
	if err := playNextForTrack(nil, chatID, "seed-1"); err != nil {
		t.Fatalf("playNextForTrack failed: %v", err)
	}

	playing := room.ChatCache.GetPlayingTrack(chatID)
	if playing == nil || playing.TrackID != "auto-1" {
		t.Fatalf("expected autoplay to advance to auto-1, got %+v", playing)
	}

	// Wait briefly for background pre-preparation of auto-2.
	deadline := time.Now().Add(time.Second)
	var prewarmed bool
	for time.Now().Before(deadline) {
		activeRoom.mu.Lock()
		if len(activeRoom.nextTracks) > 0 && activeRoom.nextTracks[0] != nil && activeRoom.nextTracks[0].FilePath == audioFile {
			prewarmed = true
		}
		activeRoom.mu.Unlock()
		if prewarmed {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !prewarmed {
		t.Fatalf("expected upcoming autoplay track auto-2 to be pre-warmed in background")
	}
}

func TestVCAssistantAutoplayAdvancesOnWebhookAndPrewarms(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, pool := setupDualTestEnv(t, drv)
	chatID := int64(-100922333444)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	prevToken := config.VCBridgeToken
	config.VCBridgeToken = "autoplay-tok"
	t.Cleanup(func() { config.VCBridgeToken = prevToken })

	audioFile := filepath.Join(t.TempDir(), "vc_auto.m4a")
	if err := os.WriteFile(audioFile, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	recs := []utils.GetUrlTrack{
		{Id: "vc-auto-1", Title: "VC Auto 1", Url: "https://www.youtube.com/watch?v=vcauto1", Duration: 200, Platform: utils.YouTube},
		{Id: "vc-auto-2", Title: "VC Auto 2", Url: "https://www.youtube.com/watch?v=vcauto2", Duration: 210, Platform: utils.YouTube},
	}
	setupAutoplayTestHooks(t, recs, audioFile)

	ctx := context.Background()
	h, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineVCAssistant})
	_, _ = fixtureWebVCCommit(t, ctx, mgr, h, "vc-1", session.TrackSnapshot{TrackID: "vc-seed", Title: "VC Seed"}, 1)
	pool.MarkActive("vc-1", chatID)

	room.ChatCache.AddSong(chatID, &utils.PlayerCache{
		TrackID:  "vc-seed",
		Name:     "VC Seed",
		FilePath: audioFile,
		Duration: 180,
		Platform: utils.YouTube,
	})
	room.ChatCache.SetAutoplay(chatID, true)

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineVCAssistant
	activeRoom.leaseHandle = h
	activeRoom.assistantID = "vc-1"
	activeRoom.currentTrackID = "vc-seed"
	activeRoom.Status = "playing"
	playbackGen := activeRoom.playbackGen
	activeRoom.mu.Unlock()

	// Bridge emits track_end webhook -> Autoplay must start vc-auto-1 via driver.Play.
	payload := fmt.Sprintf(`{"type":"track_end","chatId":-100922333444,"assistantId":"vc-1","trackId":"vc-seed","playbackLease":%q,"playbackVersion":%d,"playbackGeneration":%d}`, h.LeaseToken, h.Version, playbackGen)
	req := httptest.NewRequest(http.MethodPost, "/api/vc/events", bytes.NewBufferString(payload))
	req.Header.Set("Authorization", "Bearer autoplay-tok")
	rec := httptest.NewRecorder()
	vcEventsHandler(nil, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK from webhook, got %d", rec.Code)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		playing := room.ChatCache.GetPlayingTrack(chatID)
		drv.mu.Lock()
		playedCount := len(drv.playCalls)
		drv.mu.Unlock()
		if playing != nil && playing.TrackID == "vc-auto-1" && playedCount == 1 {
			activeRoom.mu.Lock()
			prewarmed := len(activeRoom.nextTracks) > 0 && activeRoom.nextTracks[0] != nil && activeRoom.nextTracks[0].FilePath == audioFile
			activeRoom.mu.Unlock()
			if prewarmed {
				// The state publication happens before the worker returns. Waiting here
				// ensures test cleanup cannot restore hooks while it is still running.
				prewarmWorkers.Wait()
				return
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("expected VC assistant autoplay to advance to vc-auto-1 and invoke driver.Play")
}

func TestDuplicateTrackEndRaceDoesNotDoubleAdvance(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, _ := setupDualTestEnv(t, drv)
	chatID := int64(-100933444555)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	audioFile := filepath.Join(t.TempDir(), "race.m4a")
	if err := os.WriteFile(audioFile, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	setupAutoplayTestHooks(t, nil, audioFile)

	ctx := context.Background()
	h, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineWebApp})
	_, _ = mgr.Commit(ctx, h, "", session.TrackSnapshot{TrackID: "trk-1", Title: "Track 1"})

	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "trk-1", Name: "Track 1", FilePath: audioFile, Duration: 180})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "trk-2", Name: "Track 2", FilePath: audioFile, Duration: 180})
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "trk-3", Name: "Track 3", FilePath: audioFile, Duration: 180})

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineWebApp
	activeRoom.leaseHandle = h
	activeRoom.currentTrackID = "trk-1"
	activeRoom.Status = "playing"
	activeRoom.mu.Unlock()

	listener := voiceTestClient(chatID, 9002, false)
	if _, accepted := HubInstance.claimSession(listener, false); !accepted {
		t.Fatal("failed to register active listener")
	}
	listener.touchHeartbeat()
	t.Cleanup(func() { HubInstance.Unregister(nil, listener) })

	var wg sync.WaitGroup
	startGate := make(chan struct{})
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-startGate
			_ = playNextForTrack(nil, chatID, "trk-1")
		}()
	}
	close(startGate)
	wg.Wait()

	playing := room.ChatCache.GetPlayingTrack(chatID)
	if playing == nil || playing.TrackID != "trk-2" {
		t.Fatalf("expected duplicate track_end race to advance strictly once to trk-2, got %+v", playing)
	}
}

func TestRoomStateDoesNotReportPlayingWhenVCStreamInactive(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, _ := setupDualTestEnv(t, drv)
	chatID := int64(-100944555666)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	ctx := context.Background()
	h, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineVCAssistant})
	_, _ = fixtureWebVCCommit(t, ctx, mgr, h, "vc-1", session.TrackSnapshot{TrackID: "trk-ghost", Title: "Ghost"}, 1)
	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "trk-ghost", Name: "Ghost", FilePath: "/tmp/g.m4a", Duration: 120})

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineVCAssistant
	activeRoom.leaseHandle = h
	activeRoom.currentTrackID = "trk-ghost"
	activeRoom.Status = "playing"
	activeRoom.vcStreamActive = false
	activeRoom.mu.Unlock()

	state := Manager.GetRoomStateData(nil, chatID)
	if state.Playback.Status == "playing" {
		t.Fatalf("expected room_state NOT to report playing while vcStreamActive is false, got %q", state.Playback.Status)
	}
}

func TestVCAssistantAutoplayAdvancesEvenIfLocalEngineUnset(t *testing.T) {
	drv := &mockVCDriver{}
	mgr, pool := setupDualTestEnv(t, drv)
	chatID := int64(-100955666777)
	t.Cleanup(func() {
		room.ChatCache.ClearChat(chatID)
		Manager.Stop(nil, chatID)
	})

	audioFile := filepath.Join(t.TempDir(), "auto_recover.m4a")
	if err := os.WriteFile(audioFile, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	recs := []utils.GetUrlTrack{
		{Id: "vc-rec-1", Title: "Recovered Auto", Url: "https://www.youtube.com/watch?v=rec1", Duration: 180, Platform: utils.YouTube},
	}
	setupAutoplayTestHooks(t, recs, audioFile)

	ctx := context.Background()
	h, _, _ := mgr.TryAcquireStarting(ctx, session.AcquireRequest{ChatID: chatID, Engine: session.EngineVCAssistant})
	_, _ = fixtureWebVCCommit(t, ctx, mgr, h, "vc-1", session.TrackSnapshot{TrackID: "seed-rec", Title: "Seed Rec"}, 1)
	pool.MarkActive("vc-1", chatID)

	room.ChatCache.AddSong(chatID, &utils.PlayerCache{TrackID: "seed-rec", Name: "Seed Rec", FilePath: audioFile, Duration: 180, Platform: utils.YouTube})
	room.ChatCache.SetAutoplay(chatID, true)

	activeRoom := Manager.getOrCreate(nil, chatID)
	activeRoom.mu.Lock()
	activeRoom.activeEngine = session.EngineNone
	activeRoom.leaseHandle = h
	activeRoom.currentTrackID = "seed-rec"
	activeRoom.Status = "playing"
	activeRoom.mu.Unlock()

	if err := playNextForTrack(nil, chatID, "seed-rec"); err != nil {
		t.Fatalf("playNextForTrack failed: %v", err)
	}

	drv.mu.Lock()
	played := len(drv.playCalls)
	drv.mu.Unlock()
	if played != 1 {
		t.Fatalf("expected VC driver Play to be called once after session engine lookup, got %d", played)
	}
	state := Manager.GetRoomStateData(nil, chatID)
	if state.Playback.Status != "playing" || state.ActiveEngine != string(session.EngineVCAssistant) {
		t.Fatalf("expected active vc_assistant playing state, got engine=%q status=%q", state.ActiveEngine, state.Playback.Status)
	}
}
