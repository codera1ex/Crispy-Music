/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"

	td "github.com/AshokShau/gotdbot"
)

type fakeChannelTransfer struct {
	dlPath        string
	dlErr         error
	dlCalls       atomic.Int32
	uploadCalls   atomic.Int32
	uploadErr     error
	uploadMsgID   int64
	uploadFile    string
	uploadStarted chan struct{}
	uploadRelease <-chan struct{}
	downloadFn    func(context.Context, *td.Client, *store.CachedTrack) (string, error)
	uploadFn      func(context.Context, *td.Client, int64, string, *utils.PlayerCache, string, string) (int64, string, error)
	clientsMu     sync.Mutex
	clients       []*td.Client
}

func (f *fakeChannelTransfer) DownloadFromChannel(ctx context.Context, client *td.Client, rec *store.CachedTrack) (string, error) {
	f.dlCalls.Add(1)
	f.clientsMu.Lock()
	f.clients = append(f.clients, client)
	f.clientsMu.Unlock()
	if f.downloadFn != nil {
		return f.downloadFn(ctx, client, rec)
	}
	return f.dlPath, f.dlErr
}

func (f *fakeChannelTransfer) UploadToChannel(ctx context.Context, client *td.Client, channelID int64, filePath string, cached *utils.PlayerCache, trackKey, fileHash string) (int64, string, error) {
	f.uploadCalls.Add(1)
	if f.uploadStarted != nil {
		select {
		case f.uploadStarted <- struct{}{}:
		default:
		}
	}
	if f.uploadRelease != nil {
		<-f.uploadRelease
	}
	if f.uploadFn != nil {
		return f.uploadFn(ctx, client, channelID, filePath, cached, trackKey, fileHash)
	}
	if f.uploadErr != nil {
		return 0, "", f.uploadErr
	}
	return f.uploadMsgID, f.uploadFile, nil
}

func TestCacheChannelLookupHitAndFallbackOnError(t *testing.T) {
	cleanupDB := store.SetTestDatabase(room.NewCache[*store.Chats](5 * time.Minute))
	defer cleanupDB()

	prevChan := config.CacheChannelID
	config.CacheChannelID = -100555444
	defer func() { config.CacheChannelID = prevChan }()

	tmpFile := filepath.Join(t.TempDir(), "cached.m4a")
	if err := os.WriteFile(tmpFile, []byte("m4a-data"), 0o644); err != nil {
		t.Fatal(err)
	}

	key := store.NormalizeTrackKey("trk-chan-1", "Starlight", "Muse")
	_ = store.Instance.UpsertCachedTrack(context.Background(), &store.CachedTrack{
		TrackKey:  key,
		FileHash:  "hash1",
		Title:     "Starlight",
		Artist:    "Muse",
		ChannelID: -100555444,
		MessageID: 77,
		FileID:    "file-77",
	})

	fake := &fakeChannelTransfer{dlPath: tmpFile}
	restoreTransfer := SetChannelTransferForTest(fake)
	defer restoreTransfer()

	cached := &utils.PlayerCache{
		TrackID: "trk-chan-1",
		Name:    "Starlight",
		Channel: "Muse",
	}

	// 1) Cache channel hit returns downloaded file.
	gotPath, hit := TryDownloadFromCacheChannel(context.Background(), cached, &td.Client{})
	if !hit || gotPath != tmpFile || fake.dlCalls.Load() != 1 {
		t.Fatalf("expected cache channel hit, got hit=%v path=%q calls=%d", hit, gotPath, fake.dlCalls.Load())
	}

	// 2) Same song with a different TrackID & normalized title/artist still hits cache channel.
	sameSongDifferentSource := &utils.PlayerCache{
		TrackID: "trk-chan-reencoded",
		Name:    "  starlight  ",
		Channel: " MUSE ",
	}
	gotPath, hit = TryDownloadFromCacheChannel(context.Background(), sameSongDifferentSource, &td.Client{})
	if !hit || gotPath != tmpFile || fake.dlCalls.Load() != 2 {
		t.Fatalf("expected meta_key cache channel hit, got hit=%v path=%q calls=%d", hit, gotPath, fake.dlCalls.Load())
	}

	// 3) Channel download error falls back cleanly (hit=false).
	fake.dlPath = ""
	fake.dlErr = errors.New("message deleted")
	gotPath, hit = TryDownloadFromCacheChannel(context.Background(), cached, &td.Client{})
	if hit || gotPath != "" {
		t.Fatalf("expected fallback (hit=false) on channel error, got hit=%v path=%q", hit, gotPath)
	}
}

func TestBackgroundChannelUploadQueueDeduplication(t *testing.T) {
	cleanupDB := store.SetTestDatabase(room.NewCache[*store.Chats](5 * time.Minute))
	defer cleanupDB()

	prevChan := config.CacheChannelID
	config.CacheChannelID = -100777888
	defer func() { config.CacheChannelID = prevChan }()

	localAudio := filepath.Join(t.TempDir(), "song.m4a")
	if err := os.WriteFile(localAudio, []byte("audio-bytes-for-hash"), 0o644); err != nil {
		t.Fatal(err)
	}

	uploadStarted := make(chan struct{}, 1)
	uploadRelease := make(chan struct{})
	var releaseUpload sync.Once
	fake := &fakeChannelTransfer{
		uploadMsgID:   901,
		uploadFile:    "CQACAg-901",
		uploadStarted: uploadStarted,
		uploadRelease: uploadRelease,
	}
	uploader := newChannelUploader(fake, 5*time.Millisecond)
	uploader.sleepFn = func(time.Duration) {}

	track := &utils.PlayerCache{
		TrackID:  "trk-dup-1",
		Name:     "Midnight City",
		Channel:  "M83",
		Duration: 243,
	}

	// Hold the first job inside the transfer so the duplicate is guaranteed to
	// overlap its in-flight reservation rather than racing worker completion.
	defer waitUploaderIdle(t, uploader)
	defer releaseUpload.Do(func() { close(uploadRelease) })
	if ok := uploader.Enqueue(&td.Client{}, track, localAudio); !ok {
		t.Fatal("expected first enqueue to succeed")
	}
	select {
	case <-uploadStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("first upload did not reach the controlled in-flight point")
	}
	if ok := uploader.Enqueue(&td.Client{}, track, localAudio); ok {
		t.Fatal("expected duplicate enqueue while in-flight to be deduplicated")
	}
	releaseUpload.Do(func() { close(uploadRelease) })

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := store.Instance.GetCachedTrack(context.Background(), store.NormalizeTrackKey("trk-dup-1", "Midnight City", "M83"))
		if rec != nil && rec.MessageID == 901 {
			if fake.uploadCalls.Load() != 1 {
				t.Fatalf("expected 1 upload call, got %d", fake.uploadCalls.Load())
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Enqueuing a second track with a different trackID but identical file_hash must NOT re-upload.
	aliasTrack := &utils.PlayerCache{
		TrackID:  "trk-dup-alias",
		Name:     "Hash Dedup Distinct Track",
		Channel:  "Different Artist",
		Duration: 243,
	}
	if ok := uploader.Enqueue(&td.Client{}, aliasTrack, localAudio); !ok {
		t.Fatal("expected alias enqueue to be accepted")
	}
	aliasKey := store.NormalizeTrackKey("trk-dup-alias", "Hash Dedup Distinct Track", "Different Artist")
	deadline = time.Now().Add(2 * time.Second)
	aliasMatched := false
	for time.Now().Before(deadline) {
		rec, _ := store.Instance.GetCachedTrack(context.Background(), aliasKey)
		if rec != nil && rec.MessageID == 901 {
			if fake.uploadCalls.Load() != 1 {
				t.Fatalf("expected duplicate file_hash NOT to trigger a second upload, got %d", fake.uploadCalls.Load())
			}
			aliasMatched = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !aliasMatched {
		t.Fatal("timed out waiting for hash-deduplicated alias record in cached_tracks")
	}

	// Enqueuing the same song with a NEW file_hash and a different TrackID must ALSO hit
	// normalized title|artist identity and NOT re-upload to CACHE_CHANNEL_ID.
	reencodedAudio := filepath.Join(t.TempDir(), "song_reencoded.m4a")
	if err := os.WriteFile(reencodedAudio, []byte("different-bitrate-reencoded-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	reencodedTrack := &utils.PlayerCache{
		TrackID:  "trk-new-source-hash",
		Name:     "  midnight   city ",
		Channel:  " m83 ",
		Duration: 243,
	}
	if ok := uploader.Enqueue(&td.Client{}, reencodedTrack, reencodedAudio); !ok {
		t.Fatal("expected reencoded track enqueue to be accepted")
	}
	reencodedKey := store.NormalizeTrackKey("trk-new-source-hash", "  midnight   city ", " m83 ")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		rec, _ := store.Instance.GetCachedTrack(context.Background(), reencodedKey)
		if rec != nil && rec.MessageID == 901 {
			if fake.uploadCalls.Load() != 1 {
				t.Fatalf("expected same song with new file_hash NOT to trigger a second upload, got %d", fake.uploadCalls.Load())
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for title|artist-deduplicated record in cached_tracks")
}

func TestDlCachedTrackCacheFirstSkipsUpstreamAndSyncsSharedChannel(t *testing.T) {
	indexPath := filepath.Join(t.TempDir(), "cache_index.json")
	prevDB := store.Instance
	defer func() { store.Instance = prevDB }()
	if _, err := store.InitFileCacheIndex(indexPath); err != nil {
		t.Fatalf("InitFileCacheIndex failed: %v", err)
	}

	prevChan := config.CacheChannelID
	config.CacheChannelID = -100888999
	defer func() { config.CacheChannelID = prevChan }()

	// Another bot posts audio to the shared CACHE_CHANNEL_ID with deterministic caption tags.
	caption := FormatCacheChannelCaption(&utils.PlayerCache{
		TrackID:  "other-bot-id",
		Name:     "Instant Crush",
		Channel:  "Daft Punk",
		Duration: 337,
	}, "id:other-bot-id", "deadbeef0123456789abcdef01234567")

	incomingMsg := &td.Message{
		Id:     707,
		ChatId: config.CacheChannelID,
		Content: &td.MessageAudio{
			Audio: &td.Audio{
				Title:     "Instant Crush",
				Performer: "Daft Punk",
				Duration:  337,
				Audio: &td.File{
					Remote: &td.RemoteFile{Id: "remote-file-707"},
				},
			},
			Caption: &td.FormattedText{Text: caption},
		},
	}
	if ok := SyncChannelAudioMessage(context.Background(), incomingMsg, config.CacheChannelID); !ok {
		t.Fatal("expected SyncChannelAudioMessage to index incoming channel post")
	}

	// Also verify UpdateMessageContent syncs updated metadata into cache_index.json.
	if ok := SyncChannelAudioContent(context.Background(), config.CacheChannelID, 707, incomingMsg.Content); !ok {
		t.Fatal("expected SyncChannelAudioContent to succeed")
	}

	cachedFile := filepath.Join(t.TempDir(), "instant_crush.m4a")
	if err := os.WriteFile(cachedFile, []byte("cached-m4a"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeTransfer := &fakeChannelTransfer{dlPath: cachedFile}
	restoreTransfer := SetChannelTransferForTest(fakeTransfer)
	defer restoreTransfer()

	var upstreamCalls atomic.Int32
	missFile := filepath.Join(t.TempDir(), "miss.m4a")
	if err := os.WriteFile(missFile, []byte("upstream-m4a"), 0o644); err != nil {
		t.Fatal(err)
	}
	restoreUpstream := SetUpstreamDownloaderForTest(func(_ *utils.PlayerCache, _ *td.Client) (string, error) {
		upstreamCalls.Add(1)
		return missFile, nil
	})
	defer restoreUpstream()

	restoreProbe := SetAudioCompatibleCheckerForTest(func(string) (bool, error) {
		return true, nil
	})
	defer restoreProbe()

	// Cache HIT by meta_key (different TrackID, same normalized title/artist) must skip yt-dlp/upstream.
	hitTrack := &utils.PlayerCache{
		TrackID:  "different-yt-id",
		Name:     "  instant   crush ",
		Channel:  " daft punk ",
		Platform: utils.YouTube,
		URL:      "https://www.youtube.com/watch?v=a5uQMwRMHcs",
	}
	defer waitUploaderIdle(t, defaultUploader)
	gotPath, err := DlCachedTrack(hitTrack, &td.Client{}, nil)
	if err != nil || gotPath != cachedFile {
		t.Fatalf("expected cache-first path %q, got %q err=%v", cachedFile, gotPath, err)
	}
	if upstreamCalls.Load() != 0 {
		t.Fatalf("expected yt-dlp/upstream to be skipped on cache hit, got %d calls", upstreamCalls.Load())
	}

	// Cache MISS must invoke upstream downloader.
	missTrack := &utils.PlayerCache{
		TrackID:  "uncached-yt-id",
		Name:     "Completely Uncached Song",
		Channel:  "Unknown",
		Platform: utils.YouTube,
		URL:      "https://www.youtube.com/watch?v=dQw4w9WgXcQ",
	}
	gotMissPath, err := DlCachedTrack(missTrack, &td.Client{}, nil)
	if err != nil || gotMissPath != missFile {
		t.Fatalf("expected upstream miss path %q, got %q err=%v", missFile, gotMissPath, err)
	}
	if upstreamCalls.Load() != 1 {
		t.Fatalf("expected 1 upstream call on cache miss, got %d", upstreamCalls.Load())
	}
}

func TestImportedVioletEntriesSkipUpstreamAndPreUploadDeduplication(t *testing.T) {
	indexPath := filepath.Join(t.TempDir(), "cache_index.json")
	prevDB := store.Instance
	defer func() { store.Instance = prevDB }()
	if _, err := store.InitFileCacheIndex(indexPath); err != nil {
		t.Fatalf("InitFileCacheIndex failed: %v", err)
	}

	prevChan := config.CacheChannelID
	config.CacheChannelID = -1005686199439
	defer func() { config.CacheChannelID = prevChan }()

	ctx := context.Background()
	_ = store.Instance.UpsertCachedTrack(ctx, &store.CachedTrack{
		TrackKey:  "id:vid12345",
		Title:     "Tu Bhi Royega - Bhavin, S",
		Artist:    "",
		ChannelID: config.CacheChannelID,
		MessageID: 501,
		FileID:    "file-501",
	})

	cachedFile := filepath.Join(t.TempDir(), "tu_bhi_royega.m4a")
	if err := os.WriteFile(cachedFile, []byte("cached-audio"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeTransfer := &fakeChannelTransfer{
		dlPath:      cachedFile,
		uploadMsgID: 999,
		uploadFile:  "dup-file",
	}
	restoreTransfer := SetChannelTransferForTest(fakeTransfer)
	defer restoreTransfer()

	var upstreamCalls atomic.Int32
	restoreUpstream := SetUpstreamDownloaderForTest(func(_ *utils.PlayerCache, _ *td.Client) (string, error) {
		upstreamCalls.Add(1)
		return "", errors.New("should not invoke yt-dlp")
	})
	defer restoreUpstream()

	restoreProbe := SetAudioCompatibleCheckerForTest(func(string) (bool, error) {
		return true, nil
	})
	defer restoreProbe()
	defer waitUploaderIdle(t, defaultUploader)

	// 1) Playing with "yt:vid12345" hits "id:vid12345" and skips yt-dlp.
	p1, err := DlCachedTrack(&utils.PlayerCache{
		TrackID:  "yt:vid12345",
		Name:     "Tu Bhi Royega",
		Channel:  "Bhavin, Shaan",
		Duration: 215,
		Platform: utils.YouTube,
		URL:      "https://www.youtube.com/watch?v=vid12345",
	}, &td.Client{}, nil)
	if err != nil || p1 != cachedFile || upstreamCalls.Load() != 0 {
		t.Fatalf("expected yt: prefix hit without yt-dlp, got path=%q err=%v upstream=%d", p1, err, upstreamCalls.Load())
	}

	// 2) Playing with a different TrackID hits via title_fallback ("Tu Bhi Royega - Bhavin, S")
	// and enriches artist/duration on the existing record.
	p2, err := DlCachedTrack(&utils.PlayerCache{
		TrackID:  "new-yt-id-999",
		Name:     "Tu Bhi Royega",
		Channel:  "Bhavin, Shaan",
		Duration: 215,
		Platform: utils.YouTube,
		URL:      "https://www.youtube.com/watch?v=new_id_999",
	}, &td.Client{}, nil)
	if err != nil || p2 != cachedFile || upstreamCalls.Load() != 0 {
		t.Fatalf("expected title_fallback hit without yt-dlp, got path=%q err=%v upstream=%d", p2, err, upstreamCalls.Load())
	}

	enriched, _ := store.Instance.GetCachedTrack(ctx, "id:vid12345")
	if enriched == nil || enriched.Artist != "Bhavin, Shaan" || enriched.DurationSec != 215 {
		t.Fatalf("expected metadata enriched on id:vid12345, got %+v", enriched)
	}

	// 3) Pre-upload deduplication gate must block duplicate upload for the same song.
	uploader := newChannelUploader(fakeTransfer, time.Millisecond)
	uploader.sleepFn = func(time.Duration) {}
	newTrack := &utils.PlayerCache{
		TrackID:  "new-yt-id-999",
		Name:     "Tu Bhi Royega",
		Channel:  "Bhavin, Shaan",
		Duration: 215,
	}
	defer waitUploaderIdle(t, uploader)
	if ok := uploader.Enqueue(&td.Client{}, newTrack, cachedFile); !ok {
		t.Fatal("expected enqueue accepted")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		alias, _ := store.Instance.GetCachedTrack(ctx, "id:new-yt-id-999")
		if alias != nil && alias.MessageID == 501 {
			if fakeTransfer.uploadCalls.Load() != 0 {
				t.Fatalf("expected 0 duplicate uploads, got %d", fakeTransfer.uploadCalls.Load())
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for pre-upload deduplication alias record")
}

func TestTDChannelTransferFallbackAndFileIDBackfill(t *testing.T) {
	indexPath := filepath.Join(t.TempDir(), "cache_index.json")
	prevDB := store.Instance
	defer func() { store.Instance = prevDB }()
	if _, err := store.InitFileCacheIndex(indexPath); err != nil {
		t.Fatalf("InitFileCacheIndex failed: %v", err)
	}

	ctx := context.Background()
	rec := &store.CachedTrack{
		TrackKey:  "id:legacy-196",
		Title:     "Legacy Cached Track",
		ChannelID: -1005686199439,
		MessageID: 196,
		FileID:    "foreign-bot-file-id",
	}
	_ = store.Instance.UpsertCachedTrack(ctx, rec)

	fwdFile := filepath.Join(t.TempDir(), "forwarded.m4a")
	if err := os.WriteFile(fwdFile, []byte("forwarded-audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	var fileCalls, fwdCalls atomic.Int32
	restoreHooks := SetChannelFetchHooksForTest(
		func(_ context.Context, _ *td.Client, fileID string) (string, error) {
			fileCalls.Add(1)
			if fileID == "foreign-bot-file-id" {
				return "", errors.New("TDLib error 400: File download has failed or was canceled")
			}
			return fwdFile, nil
		},
		func(_ context.Context, _ *td.Client, channelID, messageID int64) (string, string, error) {
			fwdCalls.Add(1)
			if channelID != -1005686199439 || messageID != 196 {
				return "", "", errors.New("unexpected channel/message")
			}
			return fwdFile, "fresh-bot-file-id", nil
		},
	)
	defer restoreHooks()

	gotPath, err := (tdChannelTransfer{}).DownloadFromChannel(ctx, &td.Client{}, rec)
	if err != nil || gotPath != fwdFile {
		t.Fatalf("expected forward_message_id recovery to return %q, got %q err=%v", fwdFile, gotPath, err)
	}
	if fileCalls.Load() != 1 || fwdCalls.Load() != 1 {
		t.Fatalf("expected 1 file_id attempt and 1 forward attempt, got file=%d fwd=%d", fileCalls.Load(), fwdCalls.Load())
	}

	updated, _ := store.Instance.GetCachedTrack(ctx, "id:legacy-196")
	if updated == nil || updated.FileID != "fresh-bot-file-id" {
		t.Fatalf("expected FileID backfilled to fresh-bot-file-id, got %+v", updated)
	}

	// Next fetch with the backfilled FileID must hit file_id directly without forwarding.
	gotPath2, err := (tdChannelTransfer{}).DownloadFromChannel(ctx, &td.Client{}, updated)
	if err != nil || gotPath2 != fwdFile || fwdCalls.Load() != 1 || fileCalls.Load() != 2 {
		t.Fatalf("expected second fetch to hit file_id directly, got path=%q err=%v file=%d fwd=%d", gotPath2, err, fileCalls.Load(), fwdCalls.Load())
	}

	// Both file_id and forward failing returns clean error without panic.
	restoreFail := SetChannelFetchHooksForTest(
		func(_ context.Context, _ *td.Client, _ string) (string, error) {
			return "", errors.New("file_id invalid")
		},
		func(_ context.Context, _ *td.Client, _, _ int64) (string, string, error) {
			return "", "", errors.New("message deleted")
		},
	)
	defer restoreFail()
	if p, failErr := (tdChannelTransfer{}).DownloadFromChannel(ctx, &td.Client{}, rec); failErr == nil || p != "" {
		t.Fatalf("expected clean error when both file_id and forward fail, got path=%q err=%v", p, failErr)
	}
}

func TestDlCachedTrackSingleflightDeduplicatesConcurrentRequests(t *testing.T) {
	prevDB := store.Instance
	store.SetTestDatabase(room.NewCache[*store.Chats](5 * time.Minute))
	defer func() { store.Instance = prevDB }()

	prevChan := config.CacheChannelID
	config.CacheChannelID = 0
	defer func() { config.CacheChannelID = prevChan }()

	audioFile := filepath.Join(t.TempDir(), "dedup_concurrent.m4a")
	if err := os.WriteFile(audioFile, []byte("dedup-audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	restoreUpstream := SetUpstreamDownloaderForTest(func(_ *utils.PlayerCache, _ *td.Client) (string, error) {
		calls.Add(1)
		time.Sleep(40 * time.Millisecond)
		return audioFile, nil
	})
	defer restoreUpstream()

	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := DlCachedTrackForVC(&utils.PlayerCache{
				TrackID:  "concurrent-sf-1",
				Name:     "Concurrent Track",
				Channel:  "Artist",
				Platform: utils.YouTube,
				URL:      "https://www.youtube.com/watch?v=concurrent1",
			}, &td.Client{}, nil)
			if err != nil || got != audioFile {
				t.Errorf("expected %q, got %q err=%v", audioFile, got, err)
			}
		}()
	}
	wg.Wait()

	if calls.Load() != 1 {
		t.Fatalf("expected singleflight to coalesce 4 concurrent requests into 1 upstream call, got %d", calls.Load())
	}
}

func waitUploaderIdle(t *testing.T, u *ChannelUploader) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		u.inflight.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("channel uploader did not go idle")
	}
}

func TestTitleFallbackDurationRejectAndConservativeAliasing(t *testing.T) {
	prevDB := store.Instance
	defer func() { store.Instance = prevDB }()
	if _, err := store.InitFileCacheIndex(filepath.Join(t.TempDir(), "cache_index.json")); err != nil {
		t.Fatalf("InitFileCacheIndex: %v", err)
	}
	prevChan := config.CacheChannelID
	config.CacheChannelID = -1005686199439
	defer func() { config.CacheChannelID = prevChan }()

	restoreTransfer := SetChannelTransferForTest(&fakeChannelTransfer{dlPath: "fake.ogg"})
	defer restoreTransfer()

	_ = store.Instance.UpsertCachedTrack(context.Background(), &store.CachedTrack{
		TrackKey:    "id:orig1",
		Title:       "Zara Sa",
		Artist:      "",
		DurationSec: 300,
		ChannelID:   config.CacheChannelID,
		MessageID:   99,
		FileID:      "f99",
	})

	// Duration diff > 20s must reject title_fallback in TryDownloadFromCacheChannel.
	if path, ok := TryDownloadFromCacheChannel(context.Background(), &utils.PlayerCache{
		TrackID:  "other-id",
		Name:     "Zara Sa",
		Channel:  "KK",
		Duration: 250,
	}, &td.Client{}); ok || path != "" {
		t.Fatalf("expected >20s duration mismatch to reject title_fallback, got ok=%v path=%q", ok, path)
	}

	// Conservative cross-ID aliasing checks.
	existing := &store.CachedTrack{Title: "Zara Sa", Artist: "KK", DurationSec: 300}
	if canAliasTitleFallback(uploadJob{cached: utils.PlayerCache{Name: "Zara Sa", Channel: "KK", Duration: 280}}, existing) {
		t.Fatal("expected >15s duration diff to skip cross-ID aliasing")
	}
	if canAliasTitleFallback(uploadJob{cached: utils.PlayerCache{Name: "Zara Sa (Remix)", Channel: "KK", Duration: 300}}, existing) {
		t.Fatal("expected incompatible version modifier to skip cross-ID aliasing")
	}
	if canAliasTitleFallback(uploadJob{cached: utils.PlayerCache{Name: "Zara Sa", Channel: "Other Singer", Duration: 300}}, existing) {
		t.Fatal("expected incompatible artist to skip cross-ID aliasing")
	}
	if !canAliasTitleFallback(uploadJob{cached: utils.PlayerCache{Name: "Zara Sa", Channel: "KK", Duration: 305}}, existing) {
		t.Fatal("expected compatible <=15s title+artist+version to allow cross-ID aliasing")
	}
}

func TestCacheForwardTargetUsesCacheChannelSelfForward(t *testing.T) {
	prevLogger := config.LoggerId
	config.LoggerId = -1002664307340
	defer func() { config.LoggerId = prevLogger }()

	const cacheChannelID int64 = -1005686199439
	if got := cacheForwardTargetChatID(cacheChannelID); got != cacheChannelID {
		t.Fatalf("expected self-forward target %d (ignoring LoggerId=%d), got %d", cacheChannelID, config.LoggerId, got)
	}
}
