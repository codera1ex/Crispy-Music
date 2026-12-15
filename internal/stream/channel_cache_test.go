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
	dlPath      string
	dlErr       error
	dlCalls     atomic.Int32
	uploadCalls atomic.Int32
	uploadErr   error
	uploadMsgID int64
	uploadFile  string
}

func (f *fakeChannelTransfer) DownloadFromChannel(_ context.Context, _ *td.Client, _ *store.CachedTrack) (string, error) {
	f.dlCalls.Add(1)
	return f.dlPath, f.dlErr
}

func (f *fakeChannelTransfer) UploadToChannel(_ context.Context, _ *td.Client, _ int64, _ string, _ *utils.PlayerCache, _, _ string) (int64, string, error) {
	f.uploadCalls.Add(1)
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

	fake := &fakeChannelTransfer{
		uploadMsgID: 901,
		uploadFile:  "CQACAg-901",
	}
	uploader := newChannelUploader(fake, 5*time.Millisecond)
	uploader.sleepFn = func(time.Duration) {}

	track := &utils.PlayerCache{
		TrackID:  "trk-dup-1",
		Name:     "Midnight City",
		Channel:  "M83",
		Duration: 243,
	}

	// Enqueue same track twice concurrently -> second enqueue is deduplicated.
	if ok := uploader.Enqueue(&td.Client{}, track, localAudio); !ok {
		t.Fatal("expected first enqueue to succeed")
	}
	if ok := uploader.Enqueue(&td.Client{}, track, localAudio); ok {
		t.Fatal("expected duplicate enqueue while in-flight to be deduplicated")
	}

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
		Name:     "Midnight City (Reupload)",
		Channel:  "M83",
		Duration: 243,
	}
	if ok := uploader.Enqueue(&td.Client{}, aliasTrack, localAudio); !ok {
		t.Fatal("expected alias enqueue to be accepted")
	}
	aliasKey := store.NormalizeTrackKey("trk-dup-alias", "Midnight City (Reupload)", "M83")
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
