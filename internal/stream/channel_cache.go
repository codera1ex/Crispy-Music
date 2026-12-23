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
	"errors"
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
	channelDownloadTimeout = 6 * time.Second
	defaultUploadInterval  = 1500 * time.Millisecond
	uploadQueueCapacity    = 64
)

var ErrTelegramDownloadInactive = errors.New("telegram download became inactive without progress")

var cacheFailures = struct {
	sync.Mutex
	byTrack map[string]int
	heal    map[string]bool
}{byTrack: make(map[string]int), heal: make(map[string]bool)}

func cacheFailureIsDefinitive(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || parseFloodWait(err) > 0 {
		return false
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		causes := joined.Unwrap()
		if len(causes) == 0 {
			return false
		}
		for _, cause := range causes {
			if !cacheFailureIsDefinitive(cause) {
				return false
			}
		}
		return true
	}
	var netErr interface{ Timeout() bool }
	return !(errors.As(err, &netErr) && netErr.Timeout())
}
func cacheFailure(track string, err error) {
	if track == "" || !cacheFailureIsDefinitive(err) {
		return
	}
	cacheFailures.Lock()
	cacheFailures.byTrack[track]++
	if cacheFailures.byTrack[track] >= 2 {
		cacheFailures.heal[track] = true
	}
	cacheFailures.Unlock()
}
func cacheSuccess(track string) {
	cacheFailures.Lock()
	delete(cacheFailures.byTrack, track)
	delete(cacheFailures.heal, track)
	cacheFailures.Unlock()
}
func cacheNeedsHeal(track string) bool {
	cacheFailures.Lock()
	defer cacheFailures.Unlock()
	return cacheFailures.heal[track]
}

var cacheHealBypass = struct {
	sync.Mutex
	keys map[string]time.Time
}{keys: map[string]time.Time{}}

func markCacheHealBypass(keys ...string) {
	cacheHealBypass.Lock()
	defer cacheHealBypass.Unlock()
	now := time.Now()
	for k, exp := range cacheHealBypass.keys {
		if now.After(exp) {
			delete(cacheHealBypass.keys, k)
		}
	}
	for _, k := range keys {
		if k != "" {
			cacheHealBypass.keys[k] = now.Add(30 * time.Minute)
		}
	}
}

func shouldBypassCacheDuplicateSkip(keys ...string) bool {
	cacheHealBypass.Lock()
	defer cacheHealBypass.Unlock()
	now := time.Now()
	for _, k := range keys {
		if k == "" {
			continue
		}
		if exp, ok := cacheHealBypass.keys[k]; ok {
			if now.Before(exp) {
				return true
			}
			delete(cacheHealBypass.keys, k)
		}
	}
	return false
}

func clearCacheHealBypass(keys ...string) {
	cacheHealBypass.Lock()
	defer cacheHealBypass.Unlock()
	for _, k := range keys {
		if k != "" {
			delete(cacheHealBypass.keys, k)
		}
	}
}

func normalizedCacheMessageID(messageID int64) int64 {
	if messageID > 0 && messageID < (1<<20) {
		return messageID << 20
	}
	return messageID
}

var (
	floodWaitExtract   = regexp.MustCompile(`(?i)(?:flood_wait|retry_after)[:_\s]+(\d+)`)
	captionKeyRegex    = regexp.MustCompile(`(?i)\bkey:\s*([^\s|]+)`)
	captionHashRegex   = regexp.MustCompile(`(?i)\bhash:\s*([a-f0-9]{16,64})`)
	captionMetaRegex   = regexp.MustCompile(`(?i)#meta_([a-f0-9]{64})\b`)
	captionTitleRegex  = regexp.MustCompile(`(?i)\btitle:\s*([^|\n]+)`)
	captionArtistRegex = regexp.MustCompile(`(?i)\bartist:\s*([^|\n]+)`)
)

// ChannelTransfer abstracts TDLib channel download and audio upload for testability.
type ChannelTransfer interface {
	DownloadFromChannel(ctx context.Context, bot *td.Client, rec *store.CachedTrack) (string, error)
	UploadToChannel(ctx context.Context, bot *td.Client, channelID int64, filePath string, cached *utils.PlayerCache, trackKey, fileHash string) (msgID int64, fileID string, err error)
}

type tdChannelTransfer struct{}

var (
	fetchChannelByFileIDFn = func(ctx context.Context, c *td.Client, fileID string) (string, error) {
		p, err := downloadTelegramFileContext(ctx, &utils.PlayerCache{TrackID: fileID}, c)
		if err != nil {
			return "", err
		}
		if info, statErr := os.Stat(p); statErr != nil || info.Size() == 0 {
			return "", fmt.Errorf("downloaded file_id empty or missing: %s", p)
		}
		return p, nil
	}
	fetchChannelByForwardFn = func(_ context.Context, c *td.Client, channelID, messageID int64) (string, string, error) {
		// Warm up TDLib chat state before self-forwarding inside the private cache channel.
		if _, err := c.GetChat(channelID); err != nil {
			slog.Warn("[CacheChannelFetch] GetChat source failed", "chat_id", channelID, "error", err)
		}

		targetChatID := cacheForwardTargetChatID(channelID)
		readID := normalizedCacheMessageID(messageID)
		if readID != messageID {
			slog.Info("[CacheChannelFetch] normalized_message_id", "original", messageID, "normalized", readID)
		}
		fwd, err := c.ForwardMessages(targetChatID, channelID, []int64{readID}, nil)
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "scheduled messages") {
			return "", "", err
		}
		if (err != nil || fwd == nil || len(fwd.Messages) == 0 || fwd.Messages[0].Id == 0) && readID != messageID {
			fwd, err = c.ForwardMessages(targetChatID, channelID, []int64{messageID}, nil)
		}
		if err != nil {
			return "", "", err
		}
		if fwd == nil || len(fwd.Messages) == 0 || fwd.Messages[0].Id == 0 {
			return "", "", fmt.Errorf("ForwardMessages returned no message for %d/%d", channelID, messageID)
		}
		fwdMsg := fwd.Messages[0]
		defer func() {
			if delErr := c.DeleteMessages(targetChatID, []int64{fwdMsg.Id}, &td.DeleteMessagesOpts{Revoke: true}); delErr != nil {
				slog.Warn("[CacheChannelFetch] Failed deleting temporary forwarded message", "chat_id", targetChatID, "message_id", fwdMsg.Id, "error", delErr)
			}
		}()

		p, dlErr := downloadTelegramMessage(&fwdMsg, c)
		if dlErr != nil {
			return "", "", dlErr
		}
		if info, statErr := os.Stat(p); statErr != nil || info.Size() == 0 {
			return "", "", fmt.Errorf("forwarded audio file empty or missing: %s", p)
		}
		return p, strings.TrimSpace(fwdMsg.RemoteFileID()), nil
	}
)

// cacheForwardTargetChatID returns the destination chat for temporary cache-read forwards.
// Always self-forward within the cache channel (followed by immediate DeleteMessages) so
// DL_BOT_TOKEN never depends on LOGGER_ID membership or spams the logger channel.
func cacheForwardTargetChatID(channelID int64) int64 {
	return channelID
}

// SetChannelFetchHooksForTest overrides TDLib file_id and ForwardMessages fetchers for unit tests.
func SetChannelFetchHooksForTest(
	byFileID func(context.Context, *td.Client, string) (string, error),
	byForward func(context.Context, *td.Client, int64, int64) (string, string, error),
) func() {
	prevFile := fetchChannelByFileIDFn
	prevFwd := fetchChannelByForwardFn
	if byFileID != nil {
		fetchChannelByFileIDFn = byFileID
	}
	if byForward != nil {
		fetchChannelByForwardFn = byForward
	}
	return func() {
		fetchChannelByFileIDFn = prevFile
		fetchChannelByForwardFn = prevFwd
	}
}

func tryFetchFromClient(ctx context.Context, c *td.Client, rec *store.CachedTrack) (string, string, error) {
	if c == nil || rec == nil {
		return "", "", fmt.Errorf("nil client or record")
	}

	var fileIDErr error
	if rec.FileID != "" {
		p, err := fetchChannelByFileIDFn(ctx, c, rec.FileID)
		if err == nil && p != "" {
			return p, "file_id", nil
		}
		fileIDErr = err
		slog.Warn("[CacheChannelFetch]", "status", "error", "method", "file_id", "channel_id", rec.ChannelID, "message_id", rec.MessageID, "error", fileIDErr)
	}

	var fwdErr error
	if rec.MessageID > 0 {
		// Telegram bots cannot call getMessage (400 BOT_METHOD_INVALID); ForwardMessages works for bots.
		p, freshFileID, err := fetchChannelByForwardFn(ctx, c, rec.ChannelID, rec.MessageID)
		if err == nil && p != "" {
			if freshFileID != "" && freshFileID != rec.FileID && store.Instance != nil {
				writeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				_ = store.Instance.UpsertCachedTrack(writeCtx, &store.CachedTrack{
					TrackKey: rec.TrackKey,
					FileID:   freshFileID,
				})
				cancel()
			}
			return p, "forward_message_id", nil
		}
		fwdErr = err
		slog.Warn("[CacheChannelFetch]", "status", "error", "method", "forward_message_id", "channel_id", rec.ChannelID, "message_id", rec.MessageID, "error", fwdErr)
	}

	if fileIDErr != nil && fwdErr != nil {
		return "", "forward_message_id", errors.Join(fmt.Errorf("file_id: %w", fileIDErr), fmt.Errorf("forward_message_id: %w", fwdErr))
	}
	if fwdErr != nil {
		return "", "forward_message_id", fwdErr
	}
	if fileIDErr != nil {
		return "", "file_id", fileIDErr
	}
	return "", "forward_message_id", fmt.Errorf("cache channel message %d/%d unavailable", rec.ChannelID, rec.MessageID)
}

func (tdChannelTransfer) DownloadFromChannel(ctx context.Context, bot *td.Client, rec *store.CachedTrack) (string, error) {
	if bot == nil || rec == nil || rec.ChannelID == 0 {
		return "", fmt.Errorf("cache channel client or record unavailable")
	}
	type result struct {
		path   string
		method string
		err    error
	}
	ch := make(chan result, 1)
	go func() {
		p, method, err := tryFetchFromClient(ctx, bot, rec)
		ch <- result{path: p, method: method, err: err}
	}()

	select {
	case <-ctx.Done():
		slog.Warn("[CacheChannelFetch]", "status", "error", "method", "timeout", "channel_id", rec.ChannelID, "message_id", rec.MessageID, "error", ctx.Err())
		return "", ctx.Err()
	case res := <-ch:
		if res.err == nil && res.path != "" {
			slog.Info("[CacheChannelFetch]", "status", "hit", "method", res.method, "channel_id", rec.ChannelID, "message_id", rec.MessageID)
		}
		return res.path, res.err
	}
}

func sanitizeTagValue(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "|", " ")
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

// FormatCacheChannelCaption builds the deterministic HTML caption with #meta_<hash> and key/title/artist tags
// so multiple bots sharing CACHE_CHANNEL_ID can parse and index each other's uploads.
func FormatCacheChannelCaption(cached *utils.PlayerCache, trackKey, fileHash string) string {
	rawTitle := strings.TrimSpace(cached.Name)
	if rawTitle == "" {
		rawTitle = "Unknown Track"
	}
	rawArtist := strings.TrimSpace(cached.Channel)
	if rawArtist == "" {
		rawArtist = "Unknown Artist"
	}
	dur := "LIVE"
	if cached.Duration > 0 {
		dur = utils.SecToMin(cached.Duration)
	}
	metaHash := store.TitleArtistHash(rawTitle, rawArtist)
	tagLine := fmt.Sprintf("#meta_%s | key:%s | title:%s | artist:%s",
		metaHash,
		strings.TrimSpace(trackKey),
		sanitizeTagValue(rawTitle),
		sanitizeTagValue(rawArtist),
	)
	return fmt.Sprintf(
		"🎵 <b>%s</b>\n"+
			"👤 <b>Artist:</b> %s\n"+
			"⏱ <b>Duration:</b> <code>%s</code>\n"+
			"🔑 <b>Key:</b> <code>%s</code>\n"+
			"🔐 <b>Hash:</b> <code>%s</code>\n"+
			"🏷 <code>%s</code>",
		html.EscapeString(rawTitle),
		html.EscapeString(rawArtist),
		dur,
		html.EscapeString(trackKey),
		html.EscapeString(fileHash),
		html.EscapeString(tagLine),
	)
}

func (tdChannelTransfer) UploadToChannel(_ context.Context, bot *td.Client, channelID int64, filePath string, cached *utils.PlayerCache, trackKey, fileHash string) (int64, string, error) {
	if bot == nil || channelID == 0 {
		return 0, "", fmt.Errorf("cache channel upload disabled")
	}
	caption := FormatCacheChannelCaption(cached, trackKey, fileHash)
	title := strings.TrimSpace(cached.Name)
	if title == "" {
		title = "Unknown Track"
	}
	performer := strings.TrimSpace(cached.Channel)
	if performer == "" {
		performer = "Unknown Artist"
	}
	durationSec := max(cached.Duration, 0)
	_ = performer
	_ = durationSec

	sent, err := bot.SendAudio(channelID, td.InputFileLocal{Path: filePath}, &td.SendAudioOpts{
		Caption:   caption,
		ParseMode: "HTML",
		Title:     title,
		Performer: performer,
		Duration:  int32(durationSec),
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
	bot          *td.Client
	cached       utils.PlayerCache
	filePath     string
	trackKey     string
	metaKey      string
	release      func()
	forceReplace bool
}

// ChannelUploader processes background cache-channel audio uploads one at a time with deduplication and FLOOD_WAIT backoff.
type ChannelUploader struct {
	mu          sync.Mutex
	started     bool
	queue       chan uploadJob
	inFlight    map[string]bool
	transfer    ChannelTransfer
	minInterval time.Duration
	sleepFn     func(time.Duration)
	inflight    sync.WaitGroup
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
	return u.enqueue(bot, cached, filePath, false)
}

func (u *ChannelUploader) enqueue(bot *td.Client, cached *utils.PlayerCache, filePath string, forceReplace bool) bool {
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
		bot:          bot,
		cached:       *cached,
		filePath:     filePath,
		trackKey:     trackKey,
		metaKey:      metaKey,
		release:      release,
		forceReplace: forceReplace,
	}

	u.inflight.Add(1)
	select {
	case u.queue <- job:
		return true
	default:
		u.inflight.Done()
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
		func() {
			defer u.inflight.Done()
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
		}()
	}
}

func canAliasTitleFallback(job uploadJob, existing *store.CachedTrack) bool {
	if existing == nil {
		return false
	}
	if !store.VersionModifiersCompatible(job.cached.Name, existing.Title) {
		return false
	}
	if job.cached.Duration > 0 && existing.DurationSec > 0 {
		diff := int(job.cached.Duration) - int(existing.DurationSec)
		if diff < 0 {
			diff = -diff
		}
		if diff > 15 {
			return false
		}
	}
	if !store.TitleMatchesForFallback(job.cached.Name, existing.Title) {
		return false
	}
	if !store.ArtistCompatibleForTitleFallback(existing.Artist, job.cached.Channel) {
		return false
	}
	return true
}

func (u *ChannelUploader) processJob(job uploadJob) {
	if store.Instance != nil && !job.forceReplace {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		existing, matchedBy, _ := store.Instance.FindCachedTrackMatch(ctx, job.cached.TrackID, job.cached.Name, job.cached.Channel)
		cancel()
		if matchedBy == "title_fallback" && existing != nil && job.cached.Duration > 0 && existing.DurationSec > 0 {
			diff := int(job.cached.Duration) - int(existing.DurationSec)
			if diff < 0 {
				diff = -diff
			}
			if diff > 20 {
				existing = nil
			}
		}
		if existing != nil && existing.ChannelID != 0 && (existing.MessageID > 0 || existing.FileID != "") && !shouldBypassCacheDuplicateSkip(job.trackKey, job.metaKey, existing.TrackKey, existing.MetaKey, fmt.Sprintf("msg:%d:%d", existing.ChannelID, existing.MessageID)) {
			slog.Info("[CacheUpload]", "action", "skipped_duplicate", "matched_by", matchedBy, "track_key", job.trackKey, "meta_key", job.metaKey, "channel_id", existing.ChannelID, "message_id", existing.MessageID)
			if existing.Artist == "" && job.cached.Channel != "" || (existing.DurationSec == 0 && job.cached.Duration > 0) {
				enrichCtx, cancelEnrich := context.WithTimeout(context.Background(), 5*time.Second)
				_ = store.Instance.UpsertCachedTrack(enrichCtx, &store.CachedTrack{
					TrackKey:    existing.TrackKey,
					Artist:      job.cached.Channel,
					DurationSec: job.cached.Duration,
				})
				cancelEnrich()
			}
			shouldAlias := existing.TrackKey != job.trackKey && (matchedBy != "title_fallback" || canAliasTitleFallback(job, existing))
			if shouldAlias {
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

	if store.Instance != nil && fileHash != "" && !job.forceReplace {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		existingByHash, _ := store.Instance.GetCachedTrackByHash(ctx, fileHash)
		cancel()
		if existingByHash != nil && existingByHash.ChannelID != 0 && (existingByHash.MessageID > 0 || existingByHash.FileID != "") && !shouldBypassCacheDuplicateSkip(job.trackKey, job.metaKey, existingByHash.TrackKey, existingByHash.MetaKey, fmt.Sprintf("msg:%d:%d", existingByHash.ChannelID, existingByHash.MessageID)) {
			slog.Info("[CacheUpload]", "action", "skipped_duplicate", "matched_by", "file_hash", "track_key", job.trackKey, "meta_key", job.metaKey, "channel_id", existingByHash.ChannelID, "message_id", existingByHash.MessageID)
			if existingByHash.TrackKey != job.trackKey {
				aliasCtx, cancelAlias := context.WithTimeout(context.Background(), 5*time.Second)
				_ = store.Instance.UpsertCachedTrack(aliasCtx, &store.CachedTrack{
					TrackKey:    job.trackKey,
					MetaKey:     job.metaKey,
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

	uploadPath := job.filePath
	if prepared, prepErr := playbackPath(job.filePath); prepErr == nil && prepared != "" {
		uploadPath = prepared
	}

	var msgID int64
	var fileID string
	for attempt := range 2 {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		msgID, fileID, err = transfer.UploadToChannel(ctx, job.bot, config.CacheChannelID, uploadPath, &job.cached, job.trackKey, fileHash)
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
		} else if job.forceReplace {
			cacheSuccess(job.trackKey)
			slog.Info("[CacheUpload]", "action", "healed", "track_key", job.trackKey, "meta_key", job.metaKey, "channel_id", config.CacheChannelID, "message_id", msgID)
		} else {
			slog.Info("[CacheUpload]", "action", "uploaded", "track_key", job.trackKey, "meta_key", job.metaKey, "channel_id", config.CacheChannelID, "message_id", msgID)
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

// TryDownloadFromCacheChannel checks the VPS file cache index and downloads from CACHE_CHANNEL_ID if available.
func TryDownloadFromCacheChannel(ctx context.Context, cached *utils.PlayerCache, bot *td.Client) (string, bool) {
	if cached == nil || (bot == nil && DlBot == nil) || config.CacheChannelID == 0 || store.Instance == nil {
		return "", false
	}
	reqKey := store.NormalizeTrackKey(cached.TrackID, cached.Name, cached.Channel)
	metaKey := store.MetaTrackKey(cached.Name, cached.Channel)
	rec, matchedBy, err := store.Instance.FindCachedTrackMatch(ctx, cached.TrackID, cached.Name, cached.Channel)
	if err != nil || rec == nil || rec.ChannelID == 0 || (rec.MessageID == 0 && rec.FileID == "") {
		slog.Info("[CacheLookup]", "track_key", reqKey, "meta_key", metaKey, "matched_by", "miss", "channel_id", config.CacheChannelID, "message_id", 0)
		return "", false
	}
	slog.Info("[CacheLookup]", "track_key", reqKey, "meta_key", metaKey, "matched_by", matchedBy, "channel_id", rec.ChannelID, "message_id", rec.MessageID, "cached_title", rec.Title, "cached_artist", rec.Artist)
	if matchedBy == "title_fallback" && cached.Duration > 0 && rec.DurationSec > 0 {
		diff := int(cached.Duration) - int(rec.DurationSec)
		if diff < 0 {
			diff = -diff
		}
		if diff > 20 {
			slog.Warn("[CacheLookup]", "track_key", reqKey, "matched_by", "title_fallback_rejected_duration", "req_duration", cached.Duration, "cached_duration", rec.DurationSec, "diff_sec", diff)
			return "", false
		}
	}

	dlCtx, cancel := context.WithTimeout(ctx, channelDownloadTimeout)
	defer cancel()

	path, ok := tryDownloadCachedRecord(dlCtx, cached, bot, rec)
	if !ok {
		return "", false
	}
	if rec.Artist == "" && cached.Channel != "" || (rec.DurationSec == 0 && cached.Duration > 0) {
		_ = store.Instance.UpsertCachedTrack(ctx, &store.CachedTrack{
			TrackKey:    rec.TrackKey,
			Artist:      cached.Channel,
			DurationSec: cached.Duration,
		})
	}
	return path, true
}

func tryDownloadCachedRecord(ctx context.Context, cached *utils.PlayerCache, bot *td.Client, rec *store.CachedTrack) (string, bool) {
	if cached == nil || rec == nil {
		return "", false
	}
	if rec.DurationSec > 0 && cached.Duration > 0 {
		diff := int(cached.Duration) - int(rec.DurationSec)
		if diff < 0 {
			diff = -diff
		}
		if diff > 20 {
			return "", false
		}
	}
	primary := DlBot
	if primary == nil {
		primary = bot
	}
	if primary == nil || rec == nil {
		return "", false
	}
	trackKey := store.NormalizeTrackKey(cached.TrackID, cached.Name, cached.Channel)
	if trackKey == "" {
		trackKey = rec.TrackKey
	}
	path, dlErr := currentChannelTransfer().DownloadFromChannel(ctx, primary, rec)
	if path == "" && dlErr == nil {
		dlErr = errors.New("cache channel returned empty path")
	}
	if (dlErr != nil || path == "") && primary != bot && bot != nil && cacheFailureIsDefinitive(dlErr) {
		path, dlErr = currentChannelTransfer().DownloadFromChannel(ctx, bot, rec)
		if path == "" && dlErr == nil {
			dlErr = errors.New("cache channel returned empty path")
		}
	}
	if dlErr != nil || path == "" {
		if dlErr == nil {
			dlErr = errors.New("cache channel returned empty path")
		}
		markCacheHealBypass(trackKey, rec.TrackKey, rec.MetaKey, fmt.Sprintf("msg:%d:%d", rec.ChannelID, rec.MessageID))
		slog.Warn("[CacheChannelFetch]", "status", "error", "method", "channel_transfer", "channel_id", rec.ChannelID, "message_id", rec.MessageID, "error", dlErr)
		cacheFailure(trackKey, dlErr)
		return "", false
	}
	clearCacheHealBypass(trackKey, rec.TrackKey, rec.MetaKey, fmt.Sprintf("msg:%d:%d", rec.ChannelID, rec.MessageID))
	cacheSuccess(trackKey)
	if (rec.Artist == "" && cached.Channel != "") || (rec.DurationSec == 0 && cached.Duration > 0) {
		if store.Instance != nil {
			writeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = store.Instance.UpsertCachedTrack(writeCtx, &store.CachedTrack{TrackKey: rec.TrackKey, Artist: cached.Channel, DurationSec: cached.Duration})
			cancel()
		}
	}
	return path, true
}

// EnqueueChannelUpload queues a non-blocking background upload to CACHE_CHANNEL_ID.
func EnqueueChannelUpload(bot *td.Client, cached *utils.PlayerCache, localPath string) bool {
	uploadBot := bot
	if DlBot != nil {
		uploadBot = DlBot
	}
	return defaultUploader.Enqueue(uploadBot, cached, localPath)
}

// ParseChannelAudioContent extracts a CachedTrack from a TDLib MessageAudio content and caption tags.
func ParseChannelAudioContent(channelID, messageID int64, content td.MessageContent, fileID string) *store.CachedTrack {
	audioMsg, ok := content.(*td.MessageAudio)
	if !ok || audioMsg == nil || audioMsg.Audio == nil {
		return nil
	}
	var captionText string
	if audioMsg.Caption != nil {
		captionText = audioMsg.Caption.Text
	}

	title := strings.TrimSpace(audioMsg.Audio.Title)
	if title == "" {
		if m := captionTitleRegex.FindStringSubmatch(captionText); len(m) == 2 {
			title = strings.TrimSpace(m[1])
		}
	}
	if title == "" {
		title = strings.TrimSpace(strings.TrimSuffix(audioMsg.Audio.FileName, filepath.Ext(audioMsg.Audio.FileName)))
	}

	artist := strings.TrimSpace(audioMsg.Audio.Performer)
	if artist == "" {
		if m := captionArtistRegex.FindStringSubmatch(captionText); len(m) == 2 {
			artist = strings.TrimSpace(m[1])
		}
	}

	if fileID == "" && audioMsg.Audio.Audio != nil && audioMsg.Audio.Audio.Remote != nil {
		fileID = strings.TrimSpace(audioMsg.Audio.Audio.Remote.Id)
	}

	var trackKey, fileHash, metaKey string
	if m := captionKeyRegex.FindStringSubmatch(captionText); len(m) == 2 {
		trackKey = strings.ToLower(strings.TrimSpace(m[1]))
	}
	if m := captionHashRegex.FindStringSubmatch(captionText); len(m) == 2 {
		fileHash = strings.ToLower(strings.TrimSpace(m[1]))
	}
	if m := captionMetaRegex.FindStringSubmatch(captionText); len(m) == 2 {
		metaKey = "meta:" + strings.ToLower(strings.TrimSpace(m[1]))
	}
	if metaKey == "" {
		metaKey = store.MetaTrackKey(title, artist)
	}
	if trackKey == "" {
		trackKey = metaKey
	}
	if trackKey == "" && fileHash != "" {
		trackKey = "hash:" + fileHash
	}
	if trackKey == "" {
		return nil
	}

	return &store.CachedTrack{
		TrackKey:    trackKey,
		MetaKey:     metaKey,
		FileHash:    fileHash,
		Title:       title,
		Artist:      artist,
		DurationSec: audioMsg.Audio.Duration,
		ChannelID:   channelID,
		MessageID:   messageID,
		FileID:      fileID,
		CreatedAt:   time.Now().UTC(),
	}
}

// ParseChannelAudioMessage extracts a CachedTrack from a TDLib Message in CACHE_CHANNEL_ID.
func ParseChannelAudioMessage(msg *td.Message, channelID int64) *store.CachedTrack {
	if msg == nil {
		return nil
	}
	if channelID == 0 {
		channelID = msg.ChatId
	}
	return ParseChannelAudioContent(channelID, msg.Id, msg.Content, msg.RemoteFileID())
}

// SyncChannelAudioMessage parses an incoming message from CACHE_CHANNEL_ID and persists it to the VPS file index.
func SyncChannelAudioMessage(ctx context.Context, msg *td.Message, channelID int64) bool {
	if msg == nil || store.Instance == nil || channelID == 0 || msg.ChatId != channelID {
		return false
	}
	rec := ParseChannelAudioMessage(msg, channelID)
	if rec == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := store.Instance.UpsertCachedTrack(ctx, rec); err != nil {
		slog.Warn("[CacheChannel] Failed syncing incoming channel audio", "chat_id", channelID, "message_id", msg.Id, "error", err)
		return false
	}
	return true
}

// SyncChannelAudioContent parses an edited/updated message content event in CACHE_CHANNEL_ID and persists it.
func SyncChannelAudioContent(ctx context.Context, chatID, messageID int64, content td.MessageContent) bool {
	if store.Instance == nil || config.CacheChannelID == 0 || chatID != config.CacheChannelID || messageID <= 0 {
		return false
	}
	rec := ParseChannelAudioContent(chatID, messageID, content, "")
	if rec == nil {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := store.Instance.UpsertCachedTrack(ctx, rec); err != nil {
		slog.Warn("[CacheChannel] Failed syncing updated channel audio", "chat_id", chatID, "message_id", messageID, "error", err)
		return false
	}
	return true
}
