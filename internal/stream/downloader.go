/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"context"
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

func downloadTelegramFile(cached *utils.PlayerCache, bot *td.Client) (string, error) {
	file, err := bot.GetRemoteFile(cached.TrackID, nil)
	if err != nil {
		return "", err
	}
	if file == nil {
		return "", fmt.Errorf("Telegram file was not found")
	}

	d, err := file.Download(bot, 1, &td.DownloadFileOpts{Synchronous: true})
	if err != nil {
		return "", err
	}
	if d == nil || d.Local == nil || d.Local.Path == "" {
		return "", fmt.Errorf("Telegram download returned no local file")
	}

	return d.Local.Path, nil
}

func downloadFromTelegramMessage(bot *td.Client, msgURL string) (string, error) {
	msg, err := utils.GetMessage(bot, msgURL)
	if err != nil {
		return "", fmt.Errorf("get telegram message: %w", err)
	}
	return downloadTelegramMessage(msg, bot)
}

func downloadTelegramMessage(msg *td.Message, bot *td.Client) (string, error) {
	if msg == nil {
		return "", fmt.Errorf("Telegram message was not found")
	}
	file, err := msg.Download(bot, 1, &td.DownloadFileOpts{Synchronous: true})
	if err != nil {
		return "", err
	}

	if file == nil || file.Local == nil || file.Local.Path == "" {
		return "", fmt.Errorf("failed to download file from Telegram message")
	}

	return file.Local.Path, nil
}
