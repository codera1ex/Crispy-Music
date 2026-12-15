/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/stream"
	"github.com/codera1ex/crispy-music/internal/utils"

	"github.com/AshokShau/gotdbot"
)

type legacyCacheEntry struct {
	Hash        string `json:"hash"`
	Name        string `json:"name"`
	Title       string `json:"title"`
	Artist      string `json:"artist"`
	TrackID     string `json:"track_id"`
	DurationSec int32  `json:"duration_sec"`
	ChannelID   int64  `json:"channel_id"`
	MessageID   int64  `json:"message_id"`
	FileID      string `json:"file_id"`
	FilePath    string `json:"file_path"`
}

var (
	captionKeyRegex  = regexp.MustCompile(`(?i)key:\s*([a-z0-9:_-]+)`)
	captionHashRegex = regexp.MustCompile(`(?i)hash:\s*([a-f0-9]{16,64})`)
)

func main() {
	manifestPath := flag.String("file", "", "Path to JSON array or NDJSON legacy backup file")
	audioDir := flag.String("dir", "", "Optional directory containing local audio files to import/upload")
	upload := flag.Bool("upload", false, "Upload local audio files to CACHE_CHANNEL_ID when message_id is missing")
	scanChannel := flag.Bool("scan-channel", false, "Scan existing audio messages in CACHE_CHANNEL_ID and index into cached_tracks")
	scanLimit := flag.Int("scan-limit", 500, "Maximum number of messages to scan from CACHE_CHANNEL_ID")
	rate := flag.Duration("rate", 2*time.Second, "Delay between Telegram cache channel uploads")
	flag.Parse()

	if *manifestPath == "" && *audioDir == "" && !*scanChannel {
		fmt.Fprintln(os.Stderr, "usage: import-cache [-file <backup.json>] [-dir <audio_dir>] [-upload] [-scan-channel] [-rate 2s]")
		os.Exit(2)
	}

	if err := config.LoadEnv(); err != nil {
		slog.Error("Invalid config", "error", err)
		os.Exit(1)
	}
	if err := store.InitDatabase(); err != nil {
		slog.Error("Failed to initialize MongoDB", "error", err)
		os.Exit(1)
	}

	var client *gotdbot.Client
	if *upload || *scanChannel {
		if config.CacheChannelID == 0 {
			slog.Error("CACHE_CHANNEL_ID must be non-zero when -upload or -scan-channel is enabled")
			os.Exit(1)
		}
		mgr := gotdbot.NewClientManager("")
		cfg := gotdbot.DefaultClientConfig()
		cfg.DatabaseDirectory = filepath.Join(os.TempDir(), "crispy_import_td")
		c, err := mgr.RegisterClient(config.ApiId, config.ApiHash, config.Token, cfg)
		if err != nil {
			slog.Error("Failed to start TDLib client", "error", err)
			os.Exit(1)
		}
		client = c
	}

	ctx := context.Background()
	if *scanChannel && client != nil {
		scanned, indexed, scanErr := scanChannelHistory(ctx, client, store.Instance, config.CacheChannelID, *scanLimit)
		if scanErr != nil {
			slog.Warn("Channel scan ended with error", "error", scanErr)
		}
		slog.Info("Channel history scan completed", "scanned", scanned, "indexed", indexed)
	}

	if *manifestPath != "" || *audioDir != "" {
		entries, err := loadEntries(*manifestPath, *audioDir)
		if err != nil {
			slog.Error("Failed loading backup entries", "error", err)
			os.Exit(1)
		}
		imported, uploaded := importLegacyEntries(ctx, client, store.Instance, entries, *audioDir, *upload, *rate)
		slog.Info("Backup cache import completed", "imported", imported, "uploaded", uploaded)
	}
}

func importLegacyEntries(
	ctx context.Context,
	client *gotdbot.Client,
	db *store.Database,
	entries []legacyCacheEntry,
	audioDir string,
	upload bool,
	rate time.Duration,
) (imported int, uploaded int) {
	for _, entry := range entries {
		title := strings.TrimSpace(entry.Title)
		if title == "" {
			title = strings.TrimSpace(entry.Name)
		}
		trackKey := store.NormalizeTrackKey(entry.TrackID, title, entry.Artist)
		if trackKey == "" && strings.TrimSpace(entry.Hash) != "" {
			trackKey = "hash:" + strings.ToLower(strings.TrimSpace(entry.Hash))
		}
		if trackKey == "" {
			continue
		}

		channelID := entry.ChannelID
		if channelID == 0 {
			channelID = config.CacheChannelID
		}
		messageID := entry.MessageID
		fileID := strings.TrimSpace(entry.FileID)
		fileHash := strings.ToLower(strings.TrimSpace(entry.Hash))

		// Prevent duplicate upload/overwrite when hash or key already exists in MongoDB with a message ID.
		if existing, _ := db.FindCachedTrack(ctx, entry.TrackID, title, entry.Artist); existing != nil && existing.MessageID > 0 {
			if messageID == 0 {
				messageID = existing.MessageID
				channelID = existing.ChannelID
			}
			if fileID == "" {
				fileID = existing.FileID
			}
		} else if fileHash != "" {
			if byHash, _ := db.GetCachedTrackByHash(ctx, fileHash); byHash != nil && byHash.MessageID > 0 {
				if messageID == 0 {
					messageID = byHash.MessageID
					channelID = byHash.ChannelID
				}
				if fileID == "" {
					fileID = byHash.FileID
				}
			}
		}

		localPath := resolveLocalAudio(entry.FilePath, audioDir, title, entry.TrackID)
		if fileHash == "" && localPath != "" {
			if h, hashErr := stream.FileSHA256(localPath); hashErr == nil {
				fileHash = h
			}
		}

		if upload && client != nil && messageID == 0 && localPath != "" {
			sent, sendErr := client.SendAudio(config.CacheChannelID, gotdbot.InputFileLocal{Path: localPath}, &gotdbot.SendAudioOpts{
				Caption:   fmt.Sprintf("🎵 <b>%s</b>\n🔑 <b>Key:</b> <code>%s</code>\n🔐 <b>Hash:</b> <code>%s</code>", title, trackKey, fileHash),
				ParseMode: "HTML",
				Title:     title,
			})
			if sendErr != nil {
				slog.Warn("Upload failed; skipping", "track_key", trackKey, "path", localPath, "error", sendErr)
			} else if sent != nil {
				channelID = config.CacheChannelID
				messageID = sent.Id
				fileID = sent.RemoteFileID()
				uploaded++
			}
			time.Sleep(rate)
		}

		dur := entry.DurationSec
		if dur == 0 && localPath != "" {
			dur = utils.GetMediaDuration(localPath)
		}

		rec := &store.CachedTrack{
			TrackKey:    trackKey,
			FileHash:    fileHash,
			Title:       title,
			Artist:      entry.Artist,
			DurationSec: dur,
			ChannelID:   channelID,
			MessageID:   messageID,
			FileID:      fileID,
			CreatedAt:   time.Now().UTC(),
		}
		if err := db.UpsertCachedTrack(ctx, rec); err != nil {
			slog.Warn("Failed upserting entry", "track_key", trackKey, "error", err)
			continue
		}
		imported++
	}
	return imported, uploaded
}

func scanChannelHistory(ctx context.Context, client *gotdbot.Client, db *store.Database, channelID int64, maxMessages int) (scanned int, indexed int, err error) {
	if client == nil || db == nil || channelID == 0 {
		return 0, 0, nil
	}
	var fromMsgID int64
	for scanned < maxMessages {
		prevFromMsgID := fromMsgID
		batch := min(100, maxMessages-scanned)
		res, histErr := client.GetChatHistory(channelID, int32(batch), &gotdbot.GetChatHistoryOpts{
			FromMessageId: fromMsgID,
			Offset:        0,
		})
		if histErr != nil {
			return scanned, indexed, histErr
		}
		if res == nil || len(res.Messages) == 0 {
			break
		}
		for _, msg := range res.Messages {
			scanned++
			fromMsgID = msg.Id
			if rec := parseChannelAudioMessage(&msg, channelID); rec != nil {
				if err := db.UpsertCachedTrack(ctx, rec); err == nil {
					indexed++
				}
			}
		}
		if fromMsgID == 0 || fromMsgID == prevFromMsgID {
			break
		}
	}
	return scanned, indexed, nil
}

func parseChannelAudioMessage(msg *gotdbot.Message, channelID int64) *store.CachedTrack {
	if msg == nil {
		return nil
	}
	audioMsg, ok := msg.Content.(*gotdbot.MessageAudio)
	if !ok || audioMsg == nil || audioMsg.Audio == nil {
		return nil
	}
	title := strings.TrimSpace(audioMsg.Audio.Title)
	if title == "" {
		title = strings.TrimSpace(strings.TrimSuffix(audioMsg.Audio.FileName, filepath.Ext(audioMsg.Audio.FileName)))
	}
	artist := strings.TrimSpace(audioMsg.Audio.Performer)
	var captionText string
	if audioMsg.Caption != nil {
		captionText = audioMsg.Caption.Text
	}

	var trackKey, fileHash string
	if m := captionKeyRegex.FindStringSubmatch(captionText); len(m) == 2 {
		trackKey = strings.ToLower(strings.TrimSpace(m[1]))
	}
	if m := captionHashRegex.FindStringSubmatch(captionText); len(m) == 2 {
		fileHash = strings.ToLower(strings.TrimSpace(m[1]))
	}
	if trackKey == "" {
		trackKey = store.NormalizeTrackKey("", title, artist)
	}
	if trackKey == "" {
		return nil
	}

	return &store.CachedTrack{
		TrackKey:    trackKey,
		FileHash:    fileHash,
		Title:       title,
		Artist:      artist,
		DurationSec: audioMsg.Audio.Duration,
		ChannelID:   channelID,
		MessageID:   msg.Id,
		FileID:      msg.RemoteFileID(),
		CreatedAt:   time.Now().UTC(),
	}
}

func loadEntries(manifestPath, audioDir string) ([]legacyCacheEntry, error) {
	var out []legacyCacheEntry
	if manifestPath != "" {
		raw, err := os.ReadFile(manifestPath)
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimSpace(string(raw))
		if strings.HasPrefix(trimmed, "[") {
			if err := json.Unmarshal([]byte(trimmed), &out); err != nil {
				return nil, err
			}
		} else {
			scanner := bufio.NewScanner(strings.NewReader(trimmed))
			for scanner.Scan() {
				line := strings.TrimSpace(scanner.Text())
				if line == "" {
					continue
				}
				var item legacyCacheEntry
				if err := json.Unmarshal([]byte(line), &item); err != nil {
					return nil, err
				}
				out = append(out, item)
			}
		}
		return out, nil
	}

	err := filepath.WalkDir(audioDir, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".m4a" && ext != ".mp3" && ext != ".opus" && ext != ".ogg" {
			return nil
		}
		base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		out = append(out, legacyCacheEntry{
			Name:     base,
			TrackID:  base,
			FilePath: path,
		})
		return nil
	})
	return out, err
}

func resolveLocalAudio(explicitPath, audioDir, title, trackID string) string {
	if explicitPath != "" {
		if _, err := os.Stat(explicitPath); err == nil {
			return explicitPath
		}
	}
	if audioDir == "" {
		return ""
	}
	for _, base := range []string{trackID, title} {
		if base == "" {
			continue
		}
		for _, ext := range []string{".m4a", ".mp3", ".opus", ".ogg"} {
			p := filepath.Join(audioDir, base+ext)
			if _, err := os.Stat(p); err == nil {
				return p
			}
		}
	}
	return ""
}
