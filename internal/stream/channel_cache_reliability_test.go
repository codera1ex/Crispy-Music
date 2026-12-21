package stream

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"
)

func setupCacheReliability(t *testing.T) (*utils.PlayerCache, *store.CachedTrack, func()) {
	t.Helper()
	cleanup := store.SetTestDatabase(room.NewCache[*store.Chats](time.Minute))
	oldChannel, oldBot := config.CacheChannelID, DlBot
	config.CacheChannelID = -100123456
	t.Cleanup(func() { config.CacheChannelID = oldChannel; DlBot = oldBot; cleanup() })
	track := &utils.PlayerCache{TrackID: "cache-reliability-track", Name: "Cache Reliability", Channel: "Tests", Duration: 120, Platform: utils.YouTube, URL: "https://www.youtube.com/watch?v=dQw4w9WgXcQ"}
	rec := &store.CachedTrack{TrackKey: store.NormalizeTrackKey(track.TrackID, track.Name, track.Channel), Title: track.Name, Artist: track.Channel, DurationSec: 120, ChannelID: config.CacheChannelID, MessageID: 114, FileID: "file-114"}
	if err := store.Instance.UpsertCachedTrack(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	return track, rec, cleanup
}

func TestCacheFetchPrefersDlBotAndFallsBackToMainOnDefinitiveFailure(t *testing.T) {
	track, rec, _ := setupCacheReliability(t)
	main, dl := &td.Client{}, &td.Client{}
	DlBot = dl
	fake := &fakeChannelTransfer{downloadFn: func(_ context.Context, client *td.Client, _ *store.CachedTrack) (string, error) {
		if client == dl {
			return "", errors.New("wrong bot file id")
		}
		return "main-hit", nil
	}}
	restore := SetChannelTransferForTest(fake)
	defer restore()
	got, ok := tryDownloadCachedRecord(context.Background(), track, main, rec)
	if !ok || got != "main-hit" {
		t.Fatalf("fallback got %q, ok=%v", got, ok)
	}
	if fake.dlCalls.Load() != 2 || fake.clients[0] != dl || fake.clients[1] != main {
		t.Fatalf("unexpected client attempts: calls=%d clients=%v", fake.dlCalls.Load(), fake.clients)
	}
}

func TestCacheHedgeStartsUpstreamButReturnsCacheWinner(t *testing.T) {
	track, _, _ := setupCacheReliability(t)
	oldDelay := cacheHedgeDelay
	cacheHedgeDelay = 10 * time.Millisecond
	defer func() { cacheHedgeDelay = oldDelay }()
	cachePath := filepath.Join(t.TempDir(), "cache.m4a")
	if err := os.WriteFile(cachePath, []byte("audio"), 0600); err != nil {
		t.Fatal(err)
	}
	cacheRelease := make(chan struct{})
	upstreamStarted := make(chan struct{})
	upstreamRelease := make(chan struct{})
	fake := &fakeChannelTransfer{downloadFn: func(ctx context.Context, _ *td.Client, _ *store.CachedTrack) (string, error) {
		select {
		case <-cacheRelease:
			return cachePath, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}}
	restore := SetChannelTransferForTest(fake)
	defer restore()
	restoreUp := SetUpstreamDownloaderForTest(func(*utils.PlayerCache, *td.Client) (string, error) {
		close(upstreamStarted)
		<-upstreamRelease
		return "https://media.invalid/audio", nil
	})
	defer restoreUp()
	var got string
	var gotErr error
	done := make(chan struct{})
	go func() { got, gotErr = DlCachedTrackForVC(track, &td.Client{}, nil); close(done) }()
	select {
	case <-upstreamStarted:
	case <-time.After(time.Second):
		t.Fatal("hedged upstream did not start")
	}
	close(cacheRelease)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cache winner did not return")
	}
	close(upstreamRelease)
	if gotErr != nil || got != cachePath {
		t.Fatalf("cache should win: path=%q err=%v", got, gotErr)
	}
}

func TestCacheHedgeUpstreamWinnerCancelsCache(t *testing.T) {
	track, _, _ := setupCacheReliability(t)
	oldDelay := cacheHedgeDelay
	cacheHedgeDelay = 5 * time.Millisecond
	defer func() { cacheHedgeDelay = oldDelay }()
	cacheCanceled := make(chan struct{})
	fake := &fakeChannelTransfer{downloadFn: func(ctx context.Context, _ *td.Client, _ *store.CachedTrack) (string, error) {
		<-ctx.Done()
		close(cacheCanceled)
		return "", ctx.Err()
	}}
	restore := SetChannelTransferForTest(fake)
	defer restore()
	restoreUp := SetUpstreamDownloaderForTest(func(*utils.PlayerCache, *td.Client) (string, error) { return "https://media.invalid/audio", nil })
	defer restoreUp()
	got, err := DlCachedTrackForVC(track, &td.Client{}, nil)
	if err != nil || got != "https://media.invalid/audio" {
		t.Fatalf("upstream winner got %q err=%v", got, err)
	}
	select {
	case <-cacheCanceled:
	case <-time.After(time.Second):
		t.Fatal("cache context was not canceled")
	}
}

func TestEarlyDefinitiveCacheFailureStartsUpstreamImmediately(t *testing.T) {
	track, _, _ := setupCacheReliability(t)
	oldDelay := cacheHedgeDelay
	cacheHedgeDelay = time.Second
	defer func() { cacheHedgeDelay = oldDelay }()
	fake := &fakeChannelTransfer{dlErr: errors.New("message was deleted")}
	restore := SetChannelTransferForTest(fake)
	defer restore()
	upstreamStarted := make(chan struct{})
	restoreUp := SetUpstreamDownloaderForTest(func(*utils.PlayerCache, *td.Client) (string, error) {
		close(upstreamStarted)
		return "https://media.invalid/early", nil
	})
	defer restoreUp()
	started := time.Now()
	got, err := DlCachedTrackForVC(track, &td.Client{}, nil)
	if err != nil || got != "https://media.invalid/early" {
		t.Fatalf("upstream fallback got %q err=%v", got, err)
	}
	if time.Since(started) > 500*time.Millisecond {
		t.Fatalf("early failure waited for hedge delay: %s", time.Since(started))
	}
	select {
	case <-upstreamStarted:
	default:
		t.Fatal("upstream did not start")
	}
}

func TestCacheFailureStreakExcludesTimeoutAndTriggersAtTwo(t *testing.T) {
	track, rec, _ := setupCacheReliability(t)
	key := rec.TrackKey
	cacheSuccess(key)
	cacheFailure(key, context.DeadlineExceeded)
	cacheFailure(key, context.DeadlineExceeded)
	cacheFailure(key, context.DeadlineExceeded)
	if cacheNeedsHeal(key) {
		t.Fatal("timeouts must not trigger healing")
	}
	cacheFailure(key, errors.New("deleted message"))
	if cacheNeedsHeal(key) {
		t.Fatal("first definitive failure triggered healing")
	}
	cacheFailure(key, errors.New("invalid file id"))
	if !cacheNeedsHeal(key) {
		t.Fatal("second definitive failure did not trigger healing")
	}
	cacheSuccess(key)
	if cacheNeedsHeal(key) {
		t.Fatal("success did not reset healing state")
	}
	_ = track
}

func TestLegacyMessageIDNormalizationIsReadOnly(t *testing.T) {
	_, rec, _ := setupCacheReliability(t)
	if rec.MessageID != 114 {
		t.Fatalf("test setup changed stored legacy ID: %d", rec.MessageID)
	}
	if got := normalizedCacheMessageID(rec.MessageID); got != 114<<20 {
		t.Fatalf("normalized ID=%d", got)
	}
	stored, err := store.Instance.GetCachedTrack(context.Background(), rec.TrackKey)
	if err != nil || stored.MessageID != 114 {
		t.Fatalf("read mutated DB record: %+v err=%v", stored, err)
	}
}

func TestForceReplaceHealsDeadCacheRecord(t *testing.T) {
	track, rec, _ := setupCacheReliability(t)
	cacheFailure(rec.TrackKey, errors.New("dead file id"))
	cacheFailure(rec.TrackKey, errors.New("deleted message"))
	local := filepath.Join(t.TempDir(), "fresh.m4a")
	if err := os.WriteFile(local, []byte("new encoded audio"), 0600); err != nil {
		t.Fatal(err)
	}
	fake := &fakeChannelTransfer{uploadMsgID: 909, uploadFile: "fresh-file-id"}
	uploader := newChannelUploader(fake, 0)
	uploader.processJob(uploadJob{bot: &td.Client{}, cached: *track, filePath: local, trackKey: rec.TrackKey, metaKey: store.MetaTrackKey(track.Name, track.Channel), forceReplace: true})
	updated, err := store.Instance.GetCachedTrack(context.Background(), rec.TrackKey)
	if err != nil || updated == nil || updated.MessageID != 909 || updated.FileID != "fresh-file-id" || updated.FileHash == "" {
		t.Fatalf("healed record not persisted: %+v err=%v", updated, err)
	}
	if cacheNeedsHeal(rec.TrackKey) {
		t.Fatal("successful heal did not reset failure state")
	}
}
