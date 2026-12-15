/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/disk"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"

	td "github.com/AshokShau/gotdbot"
)

const (
	channelDownloadTimeout = 20 * time.Second
	defaultUploadInterval  = 1500 * time.Millisecond
	uploadQueueCapacity    = 64
)

var floodWaitExtract = regexp.MustCompile(`(?i)(?:flood_wait|retry_after)[:_\s]+(\d+)`)

// ChannelTransfer abstracts TDLib channel download and audio upload for testability.
type ChannelTransfer interface {
	DownloadFromChannel(ctx context.Context, bot *td.Client, rec *store.CachedTrack) (string, error)
	UploadToChannel(ctx context.Context, bot *td.Client, channelID int64, filePath string, cached *utils.PlayerCache, trackKey, fileHash string) (msgID int64, fileID string, err error)
}

type tdChannelTransfer struct{}

func (tdChannelTransfer) DownloadFromChannel(ctx context.Context, bot *td.Client, rec *store.CachedTrack) (string, error) {
	if bot == nil || rec == nil || rec.ChannelID == 0 {
		return "", fmt.Errorf("cache channel client or record unavailable")
	}
	type result struct {
		path string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		if rec.MessageID > 0 {
			if msg, err := bot.GetMessage(rec.ChannelID, rec.MessageID); err == nil && msg != nil {
				if p, dlErr := downloadTelegramMessage(msg, bot); dlErr == nil && p != "" {
					ch <- result{path: p}
					return
				}
			}
		}
		if rec.FileID != "" {
			if p, dlErr := downloadTelegramFile(&utils.PlayerCache{TrackID: rec.FileID}, bot); dlErr == nil && p != "" {
				ch <- result{path: p}
				return
			} else if dlErr != nil {
				ch <- result{err: dlErr}
				return
			}
		}
		ch <- result{err: fmt.Errorf("cache channel message %d/%d unavailable", rec.ChannelID, rec.MessageID)}
	}()

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case res := <-ch:
		return res.path, res.err
	}
}

func (tdChannelTransfer) UploadToChannel(_ context.Context, bot *td.Client, channelID int64, filePath string, cached *utils.PlayerCache, trackKey, fileHash string) (int64, string, error) {
	if bot == nil || channelID == 0 {
		return 0, "", fmt.Errorf("cache channel upload disabled")
	}
	title := html.EscapeString(strings.TrimSpace(cached.Name))
	if title == "" {
		title = "Unknown Track"
	}
	artist := html.EscapeString(strings.TrimSpace(cached.Channel))
	if artist == "" {
		artist = "Unknown Artist"
	}
	dur := "LIVE"
	if cached.Duration > 0 {
		dur = utils.SecToMin(cached.Duration)
	}
	caption := fmt.Sprintf(
		"🎵 <b>%s</b>\n"+
			"👤 <b>Artist:</b> %s\n"+
			"⏱ <b>Duration:</b> <code>%s</code>\n"+
			"🔑 <b>Key:</b> <code>%s</code>\n"+
			"🔐 <b>Hash:</b> <code>%s</code>",
		title,
		artist,
		dur,
		html.EscapeString(trackKey),
		html.EscapeString(fileHash),
	)

	sent, err := bot.SendAudio(channelID, td.InputFileLocal{Path: filePath}, &td.SendAudioOpts{
		Caption:   caption,
		ParseMode: "HTML",
		Title:     cached.Name,
	})
	if err != nil {
		return 0, "", err
	}
	if sent == nil {
		return 0, "", fmt.Errorf("nil message returned from SendAudio")
	}
	return sent.Id, sent.RemoteFileID(), nil
}

type uploadJob struct {
	bot      *td.Client
	cached   utils.PlayerCache
	filePath string
	trackKey string
	metaKey  string
	release  func()
}

// ChannelUploader processes background cache-channel audio uploads one at a time with deduplication and FLOOD_WAIT backoff.
type ChannelUploader struct {
	mu           sync.Mutex
	started      bool
	queue        chan uploadJob
	inFlight     map[string]bool
	transfer     ChannelTransfer
	minInterval  time.Duration
	sleepFn      func(time.Duration)
}

func newChannelUploader(transfer ChannelTransfer, interval time.Duration) *ChannelUploader {
	if transfer == nil {
		transfer = tdChannelTransfer{}
	}
	if interval <= 0 {
		interval = defaultUploadInterval
	}
	return &ChannelUploader{
		queue:       make(chan uploadJob, uploadQueueCapacity),
		inFlight:    make(map[string]bool),
		transfer:    transfer,
		minInterval: interval,
		sleepFn:     time.Sleep,
	}
}

var (
	defaultChannelTransferMu sync.RWMutex
	defaultChannelTransfer   ChannelTransfer = tdChannelTransfer{}
	defaultUploader                          = newChannelUploader(nil, defaultUploadInterval)
)

// SetChannelTransferForTest swaps the channel transfer implementation for unit tests.
func SetChannelTransferForTest(t ChannelTransfer) func() {
	defaultChannelTransferMu.Lock()
	prev := defaultChannelTransfer
	if t == nil {
		defaultChannelTransfer = tdChannelTransfer{}
	} else {
		defaultChannelTransfer = t
	}
	defaultChannelTransferMu.Unlock()

	defaultUploader.mu.Lock()
	prevUp := defaultUploader.transfer
	defaultUploader.transfer = defaultChannelTransfer
	defaultUploader.mu.Unlock()

	return func() {
		defaultChannelTransferMu.Lock()
		defaultChannelTransfer = prev
		defaultChannelTransferMu.Unlock()
		defaultUploader.mu.Lock()
		defaultUploader.transfer = prevUp
		defaultUploader.mu.Unlock()
	}
}

func currentChannelTransfer() ChannelTransfer {
	defaultChannelTransferMu.RLock()
	t := defaultChannelTransfer
	defaultChannelTransferMu.RUnlock()
	return t
}

func (u *ChannelUploader) ensureStarted() {
	u.mu.Lock()
	if !u.started {
		u.started = true
		go u.run()
	}
	u.mu.Unlock()
}

// Enqueue schedules a non-blocking background upload for trackKey if not already queued/in-flight.
func (u *ChannelUploader) Enqueue(bot *td.Client, cached *utils.PlayerCache, filePath string) bool {
	if bot == nil || cached == nil || config.CacheChannelID == 0 {
		return false
	}
	if strings.TrimSpace(filePath) == "" || strings.Contains(filePath, "://") {
		return false
	}
	trackKey := store.NormalizeTrackKey(cached.TrackID, cached.Name, cached.Channel)
	if trackKey == "" {
		return false
	}
	metaKey := store.MetaTrackKey(cached.Name, cached.Channel)

	u.ensureStarted()

	u.mu.Lock()
	if u.inFlight[trackKey] || (metaKey != "" && u.inFlight[metaKey]) {
		u.mu.Unlock()
		return false
	}
	u.inFlight[trackKey] = true
	if metaKey != "" {
		u.inFlight[metaKey] = true
	}
	u.mu.Unlock()

	release := disk.Hold(filePath)
	job := uploadJob{
		bot:      bot,
		cached:   *cached,
		filePath: filePath,
		trackKey: trackKey,
		metaKey:  metaKey,
		release:  release,
	}

	select {
	case u.queue <- job:
		return true
	default:
		release()
		u.mu.Lock()
		delete(u.inFlight, trackKey)
		if metaKey != "" {
			delete(u.inFlight, metaKey)
		}
		u.mu.Unlock()
		return false
	}
}

func (u *ChannelUploader) run() {
	var lastRun time.Time
	for job := range u.queue {
		if !lastRun.IsZero() {
			if wait := u.minInterval - time.Since(lastRun); wait > 0 {
				u.sleepFn(wait)
			}
		}
		u.processJob(job)
		lastRun = time.Now()
		if job.release != nil {
			job.release()
		}
		u.mu.Lock()
		delete(u.inFlight, job.trackKey)
		if job.metaKey != "" {
			delete(u.inFlight, job.metaKey)
		}
		u.mu.Unlock()
	}
}

func (u *ChannelUploader) processJob(job uploadJob) {
	if store.Instance != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		existing, _ := store.Instance.FindCachedTrack(ctx, job.cached.TrackID, job.cached.Name, job.cached.Channel)
		cancel()
		if existing != nil && existing.ChannelID != 0 && (existing.MessageID > 0 || existing.FileID != "") {
			if existing.TrackKey != job.trackKey {
				aliasCtx, cancelAlias := context.WithTimeout(context.Background(), 5*time.Second)
				_ = store.Instance.UpsertCachedTrack(aliasCtx, &store.CachedTrack{
					TrackKey:    job.trackKey,
					MetaKey:     job.metaKey,
					FileHash:    existing.FileHash,
					Title:       job.cached.Name,
					Artist:      job.cached.Channel,
					DurationSec: job.cached.Duration,
					ChannelID:   existing.ChannelID,
					MessageID:   existing.MessageID,
					FileID:      existing.FileID,
				})
				cancelAlias()
			}
			return
		}
	}

	fileHash, err := FileSHA256(job.filePath)
	if err != nil {
		slog.Warn("[CacheChannel] Failed hashing local file", "path", job.filePath, "error", err)
		return
	}

	if store.Instance != nil && fileHash != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		existingByHash, _ := store.Instance.GetCachedTrackByHash(ctx, fileHash)
		cancel()
		if existingByHash != nil && existingByHash.MessageID > 0 {
			if existingByHash.TrackKey != job.trackKey {
				aliasCtx, cancelAlias := context.WithTimeout(context.Background(), 5*time.Second)
				_ = store.Instance.UpsertCachedTrack(aliasCtx, &store.CachedTrack{
					TrackKey:    job.trackKey,
					FileHash:    fileHash,
					Title:       job.cached.Name,
					Artist:      job.cached.Channel,
					DurationSec: job.cached.Duration,
					ChannelID:   existingByHash.ChannelID,
					MessageID:   existingByHash.MessageID,
					FileID:      existingByHash.FileID,
				})
				cancelAlias()
			}
			return
		}
	}

	u.mu.Lock()
	transfer := u.transfer
	u.mu.Unlock()

	var msgID int64
	var fileID string
	for attempt := range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		msgID, fileID, err = transfer.UploadToChannel(ctx, job.bot, config.CacheChannelID, job.filePath, &job.cached, job.trackKey, fileHash)
		cancel()
		if err == nil {
			break
		}
		if backoff := parseFloodWait(err); backoff > 0 && attempt == 0 {
			slog.Warn("[CacheChannel] Hit FLOOD_WAIT during upload; backing off", "track_key", job.trackKey, "backoff", backoff)
			u.sleepFn(backoff)
			continue
		}
		slog.Warn("[CacheChannel] Upload failed", "track_key", job.trackKey, "error", err)
		return
	}

	if store.Instance != nil && msgID > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		upsertErr := store.Instance.UpsertCachedTrack(ctx, &store.CachedTrack{
			TrackKey:    job.trackKey,
			FileHash:    fileHash,
			Title:       job.cached.Name,
			Artist:      job.cached.Channel,
			DurationSec: job.cached.Duration,
			ChannelID:   config.CacheChannelID,
			MessageID:   msgID,
			FileID:      fileID,
			CreatedAt:   time.Now().UTC(),
		})
		cancel()
		if upsertErr != nil {
			slog.Warn("[CacheChannel] Failed upserting cached_tracks", "track_key", job.trackKey, "error", upsertErr)
		}
	}
}

func parseFloodWait(err error) time.Duration {
	if err == nil {
		return 0
	}
	if m := floodWaitExtract.FindStringSubmatch(err.Error()); len(m) == 2 {
		if sec, convErr := strconv.Atoi(m[1]); convErr == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return 0
}

// FileSHA256 computes the SHA-256 hex digest of a local file.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// LookupLocalHotCache checks whether cached.FilePath or a deterministic downloads/<id>.<ext> file exists on disk.
func LookupLocalHotCache(cached *utils.PlayerCache) string {
	if cached == nil {
		return ""
	}
	if p := strings.TrimSpace(cached.FilePath); p != "" && !strings.Contains(p, "://") {
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Size() > 0 {
			return p
		}
	}
	id := strings.TrimSpace(cached.TrackID)
	if id == "" || strings.ContainsAny(id, `/\..`) {
		return ""
	}
	for _, ext := range []string{".m4a", ".mp3", ".opus", ".ogg", ".webm"} {
		candidate := filepath.Join(config.DownloadsDir, id+ext)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Size() > 0 {
			return candidate
		}
	}
	return ""
}

// TryDownloadFromCacheChannel checks MongoDB cached_tracks and downloads from CACHE_CHANNEL_ID if available.
func TryDownloadFromCacheChannel(ctx context.Context, cached *utils.PlayerCache, bot *td.Client) (string, bool) {
	if cached == nil || bot == nil || config.CacheChannelID == 0 || store.Instance == nil {
		return "", false
	}
	rec, err := store.Instance.FindCachedTrack(ctx, cached.TrackID, cached.Name, cached.Channel)
	if err != nil || rec == nil || rec.ChannelID == 0 || (rec.MessageID == 0 && rec.FileID == "") {
		return "", false
	}

	dlCtx, cancel := context.WithTimeout(ctx, channelDownloadTimeout)
	defer cancel()

	path, dlErr := currentChannelTransfer().DownloadFromChannel(dlCtx, bot, rec)
	if dlErr != nil || path == "" {
		slog.Warn("[CacheChannel] Download failed; falling back to upstream", "track_key", rec.TrackKey, "channel_id", rec.ChannelID, "message_id", rec.MessageID, "error", dlErr)
		return "", false
	}
	return path, true
}

// EnqueueChannelUpload queues a non-blocking background upload to CACHE_CHANNEL_ID.
func EnqueueChannelUpload(bot *td.Client, cached *utils.PlayerCache, localPath string) bool {
	return defaultUploader.Enqueue(bot, cached, localPath)
}
