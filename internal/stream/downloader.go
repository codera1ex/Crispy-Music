/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/disk"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"

	td "github.com/AshokShau/gotdbot"
	"golang.org/x/sync/singleflight"
)

var downloadFlights singleflight.Group

func DlCachedTrack(cached *utils.PlayerCache, bot *td.Client, message *td.Message) (path string, err error) {
	return dlCachedTrack(cached, bot, message, false)
}

// DlCachedTrackForVC resolves/downloads a track for Voice Chat playback, skipping the
// browser-only AAC transcode when the source file is already valid on disk so vc-bridge
// decodes it in a single pass without redundant 100%-CPU ffmpeg transcoding.
func DlCachedTrackForVC(cached *utils.PlayerCache, bot *td.Client, message *td.Message) (path string, err error) {
	return dlCachedTrack(cached, bot, message, true)
}

func dlCachedTrack(cached *utils.PlayerCache, bot *td.Client, message *td.Message, forVC bool) (path string, err error) {
	if cached.Platform != utils.Telegram && !ValidPlaybackURL(cached.Platform, cached.URL) {
		return "", fmt.Errorf("unsupported playback source")
	}

	flightKey := store.NormalizeTrackKey(cached.TrackID, cached.Name, cached.Channel)
	if flightKey == "" {
		flightKey = strings.TrimSpace(cached.URL)
	}
	if flightKey != "" {
		mode := "web"
		if forVC {
			mode = "vc"
		}
		v, flightErr, shared := downloadFlights.Do(mode+":"+flightKey, func() (any, error) {
			return dlCachedTrackOnce(cached, bot, message, forVC)
		})
		if shared {
			slog.Info("[PlaybackTiming]", "track_key", flightKey, "dedup_shared", true)
		}
		if flightErr != nil || v == nil {
			return "", flightErr
		}
		return v.(string), nil
	}
	return dlCachedTrackOnce(cached, bot, message, forVC)
}

func dlCachedTrackOnce(cached *utils.PlayerCache, bot *td.Client, message *td.Message, forVC bool) (path string, err error) {
	tStart := time.Now()
	finished := disk.Downloading()
	defer func() {
		if err == nil {
			disk.Fresh(path)
		}
		finished()
	}()

	resolveOutput := func(src string) (string, error) {
		if forVC && validFile(src) {
			return src, nil
		}
		return playbackPath(src)
	}

	if localHot := LookupLocalHotCache(cached); localHot != "" {
		cacheMs := time.Since(tStart).Milliseconds()
		slog.Info("[CacheLookup]", "track_key", store.NormalizeTrackKey(cached.TrackID, cached.Name, cached.Channel), "meta_key", store.MetaTrackKey(cached.Name, cached.Channel), "matched_by", "local_disk", "channel_id", 0, "message_id", 0)
		slog.Info("[PlaybackTiming]", "track_id", cached.TrackID, "cache_lookup_ms", cacheMs, "download_ms", 0, "source", "local_disk")
		disk.Fresh(localHot)
		return resolveOutput(localHot)
	}

	var cacheLookupMs int64
	if cached.Platform != utils.Telegram && config.CacheChannelID != 0 && bot != nil {
		tCache := time.Now()
		lookupCtx, cancelLookup := context.WithTimeout(context.Background(), 25*time.Second)
		channelPath, hit := TryDownloadFromCacheChannel(lookupCtx, cached, bot)
		cancelLookup()
		cacheLookupMs = time.Since(tCache).Milliseconds()
		if hit && channelPath != "" {
			slog.Info("[PlaybackTiming]", "track_id", cached.TrackID, "cache_lookup_ms", cacheLookupMs, "download_ms", 0, "source", "cache_channel")
			disk.Fresh(channelPath)
			return resolveOutput(channelPath)
		}
	}

	tDl := time.Now()
	freshUpstream := false
	if cached.Platform == utils.Telegram {
		if message != nil {
			path, err = downloadTelegramMessage(message, bot)
		} else {
			path, err = downloadTelegramFile(cached, bot)
		}
	} else {
		dlBot := bot
		if DlBot != nil {
			dlBot = DlBot
		}
		path, err = upstreamDownloader(cached, dlBot)
		freshUpstream = err == nil && path != "" && !strings.HasPrefix(path, "http://") && !strings.HasPrefix(path, "https://")
	}
	downloadMs := time.Since(tDl).Milliseconds()
	slog.Info("[PlaybackTiming]", "track_id", cached.TrackID, "cache_lookup_ms", cacheLookupMs, "download_ms", downloadMs, "source", "upstream")

	if err != nil || path == "" || strings.HasPrefix(path, "http://") || strings.HasPrefix(path, "https://") {
		return path, err
	}
	if cached.Platform == utils.Telegram {
		if cover := embeddedCoverURL(path); cover != "" {
			cached.Thumbnail = cover
		}
	}

	finalPath, convErr := resolveOutput(path)
	if convErr == nil && freshUpstream && finalPath != "" && config.CacheChannelID != 0 && bot != nil {
		EnqueueChannelUpload(bot, cached, finalPath)
	}
	return finalPath, convErr
}

// Playback URLs must belong to a supported media service, including when
// their platform came from a client or a saved playlist.
func ValidPlaybackURL(platform, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return false
	}
	if platform == utils.YouTube {
		for _, pattern := range youtubePatterns {
			if pattern.MatchString(raw) {
				return true
			}
		}
		return false
	}
	pattern, ok := apiPatterns[platform]
	return ok && pattern.MatchString(raw)
}

var upstreamDownloader = downloadViaWrapper

// SetUpstreamDownloaderForTest swaps the upstream extractor/downloader for unit tests.
func SetUpstreamDownloaderForTest(fn func(*utils.PlayerCache, *td.Client) (string, error)) func() {
	prev := upstreamDownloader
	if fn == nil {
		upstreamDownloader = downloadViaWrapper
	} else {
		upstreamDownloader = fn
	}
	return func() { upstreamDownloader = prev }
}

func downloadViaWrapper(cached *utils.PlayerCache, dlBot *td.Client) (string, error) {
	wrapper := NewDlWrapper(cached.URL)
	if !wrapper.IsValid() {
		return "", fmt.Errorf("invalid cached URL: %s", cached.URL)
	}

	track, err := wrapper.GetTrack()
	if err != nil {
		return "", fmt.Errorf("get track info: %w", err)
	}

	path, err := wrapper.DownloadTrack(track, cached.IsVideo)
	if err != nil {
		return "", err
	}

	if utils.TelegramMessageRegex.MatchString(path) {
		return downloadFromTelegramMessage(dlBot, path)
	}

	return path, nil
}

var telegramDownloadTimeout = 45 * time.Second

var tgDownloadSem = make(chan struct{}, 8)

var (
	tgGetRemoteFile = func(bot *td.Client, fileID string) (*td.File, error) { return bot.GetRemoteFile(fileID, nil) }
	tgStartDownload = func(bot *td.Client, fileID int32) (*td.File, error) {
		return bot.DownloadFile(fileID, 1, &td.DownloadFileOpts{Synchronous: false})
	}
	tgGetFile        = func(bot *td.Client, fileID int32) (*td.File, error) { return bot.GetFile(fileID) }
	tgCancelDownload = func(bot *td.Client, fileID int32) error { return bot.CancelDownloadFile(fileID, nil) }
)

func downloadTelegramFile(cached *utils.PlayerCache, bot *td.Client) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), telegramDownloadTimeout)
	defer cancel()
	return downloadTelegramFileContext(ctx, cached, bot)
}

func downloadTelegramFileContext(ctx context.Context, cached *utils.PlayerCache, bot *td.Client) (string, error) {
	if bot == nil {
		return "", fmt.Errorf("telegram client is nil")
	}
	if cached == nil || strings.TrimSpace(cached.TrackID) == "" {
		return "", fmt.Errorf("telegram track id is empty")
	}
	select {
	case tgDownloadSem <- struct{}{}:
	case <-ctx.Done():
		slog.Warn("[TelegramDL] Download concurrency limit reached", "track_id", cached.TrackID, "timeout", telegramDownloadTimeout)
		return "", fmt.Errorf("telegram file download timed out waiting for slot: %w", ctx.Err())
	}
	remoteResult := make(chan struct {
		file *td.File
		err  error
	}, 1)
	startedID := make(chan int32, 1)
	getRemote := tgGetRemoteFile
	startDL := tgStartDownload
	go func() {
		defer func() { <-tgDownloadSem }()
		file, err := getRemote(bot, cached.TrackID)
		if err != nil {
			remoteResult <- struct {
				file *td.File
				err  error
			}{err: err}
			return
		}
		if file == nil {
			remoteResult <- struct {
				file *td.File
				err  error
			}{err: fmt.Errorf("Telegram file was not found")}
			return
		}
		if ctx.Err() != nil {
			remoteResult <- struct {
				file *td.File
				err  error
			}{err: ctx.Err()}
			return
		}
		started, err := startDL(bot, file.Id)
		if err != nil {
			remoteResult <- struct {
				file *td.File
				err  error
			}{err: err}
			return
		}
		if started == nil {
			remoteResult <- struct {
				file *td.File
				err  error
			}{err: fmt.Errorf("Telegram download returned no file state")}
			return
		}
		startedID <- started.Id
		file = started
		for {
			if file.Local != nil && file.Local.IsDownloadingCompleted {
				remoteResult <- struct {
					file *td.File
					err  error
				}{file: file}
				return
			}
			select {
			case <-ctx.Done():
				if cancelErr := tgCancelDownload(bot, started.Id); cancelErr != nil {
					slog.Warn("[TelegramDL] CancelDownloadFile failed", "track_id", cached.TrackID, "error", cancelErr)
				}
				remoteResult <- struct {
					file *td.File
					err  error
				}{file: file, err: ctx.Err()}
				return
			case <-time.After(200 * time.Millisecond):
			}
			file, err = tgGetFile(bot, started.Id)
			if err != nil {
				if cancelErr := tgCancelDownload(bot, started.Id); cancelErr != nil {
					slog.Warn("[TelegramDL] CancelDownloadFile failed after GetFile error", "track_id", cached.TrackID, "error", cancelErr)
				}
				remoteResult <- struct {
					file *td.File
					err  error
				}{err: err}
				return
			}
		}
	}()

	select {
	case res := <-remoteResult:
		if res.err != nil {
			if errors.Is(res.err, context.DeadlineExceeded) || errors.Is(res.err, context.Canceled) {
				if res.file != nil {
					if cancelErr := tgCancelDownload(bot, res.file.Id); cancelErr != nil {
						slog.Warn("[TelegramDL] CancelDownloadFile failed", "track_id", cached.TrackID, "error", cancelErr)
					}
				}
			}
			slog.Warn("[TelegramDL] DownloadFile failed", "track_id", cached.TrackID, "error", res.err)
			return "", res.err
		}
		if res.file == nil || res.file.Local == nil || res.file.Local.Path == "" {
			return "", fmt.Errorf("Telegram download returned no local file")
		}
		return res.file.Local.Path, nil
	case <-ctx.Done():
		slog.Warn("[TelegramDL] file.Download timed out", "track_id", cached.TrackID, "timeout", telegramDownloadTimeout)
		select {
		case fileID := <-startedID:
			if cancelErr := tgCancelDownload(bot, fileID); cancelErr != nil {
				slog.Warn("[TelegramDL] CancelDownloadFile failed", "track_id", cached.TrackID, "error", cancelErr)
			}
		default:
		}
		return "", fmt.Errorf("telegram file download timed out after %s: %w", telegramDownloadTimeout, ctx.Err())
	}
}

func downloadFromTelegramMessage(bot *td.Client, msgURL string) (string, error) {
	msg, err := utils.GetMessage(bot, msgURL)
	if err != nil {
		return "", fmt.Errorf("get telegram message: %w", err)
	}
	return downloadTelegramMessage(msg, bot)
}

func downloadTelegramMessage(msg *td.Message, bot *td.Client) (string, error) {
	if bot == nil {
		return "", fmt.Errorf("telegram client is nil")
	}
	if msg == nil {
		return "", fmt.Errorf("Telegram message was not found")
	}
	timer := time.NewTimer(telegramDownloadTimeout)
	defer timer.Stop()

	select {
	case tgDownloadSem <- struct{}{}:
	case <-timer.C:
		slog.Warn("[TelegramDL] Download concurrency limit reached", "message_id", msg.Id, "timeout", telegramDownloadTimeout)
		return "", fmt.Errorf("telegram message download timed out waiting for slot")
	}

	type dlRes struct {
		file *td.File
		err  error
	}
	ch := make(chan dlRes, 1)
	go func() {
		defer func() { <-tgDownloadSem }()
		f, dlErr := msg.Download(bot, 1, &td.DownloadFileOpts{Synchronous: true})
		ch <- dlRes{file: f, err: dlErr}
	}()

	select {
	case res := <-ch:
		if res.err != nil {
			slog.Warn("[TelegramDL] msg.Download failed", "message_id", msg.Id, "error", res.err)
			return "", res.err
		}
		if res.file == nil || res.file.Local == nil || res.file.Local.Path == "" {
			return "", fmt.Errorf("failed to download file from Telegram message")
		}
		return res.file.Local.Path, nil
	case <-timer.C:
		slog.Warn("[TelegramDL] msg.Download timed out", "message_id", msg.Id, "timeout", telegramDownloadTimeout)
		return "", fmt.Errorf("telegram message download timed out after %s", telegramDownloadTimeout)
	}
}
