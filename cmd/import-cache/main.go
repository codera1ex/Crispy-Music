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

func main() {
	manifestPath := flag.String("file", "", "Path to JSON array or NDJSON legacy backup file")
	audioDir := flag.String("dir", "", "Optional directory containing local audio files to import/upload")
	upload := flag.Bool("upload", false, "Upload local audio files to CACHE_CHANNEL_ID when message_id is missing")
	rate := flag.Duration("rate", 2*time.Second, "Delay between Telegram cache channel uploads")
	flag.Parse()

	if *manifestPath == "" && *audioDir == "" {
		fmt.Fprintln(os.Stderr, "usage: import-cache -file <backup.json> [-dir <audio_dir>] [-upload] [-rate 2s]")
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
	if *upload {
		if config.CacheChannelID == 0 {
			slog.Error("CACHE_CHANNEL_ID must be non-zero when -upload is enabled")
			os.Exit(1)
		}
		mgr := gotdbot.NewClientManager("")
		cfg := gotdbot.DefaultClientConfig()
		cfg.DatabaseDirectory = filepath.Join(os.TempDir(), "crispy_import_td")
		c, err := mgr.RegisterClient(config.ApiId, config.ApiHash, config.Token, cfg)
		if err != nil {
			slog.Error("Failed to start TDLib client for upload", "error", err)
			os.Exit(1)
		}
		client = c
	}

	entries, err := loadEntries(*manifestPath, *audioDir)
	if err != nil {
		slog.Error("Failed loading backup entries", "error", err)
		os.Exit(1)
	}

	ctx := context.Background()
	var imported, uploaded int
	for _, entry := range entries {
		title := strings.TrimSpace(entry.Title)
		if title == "" {
			title = strings.TrimSpace(entry.Name)
		}
		trackKey := store.NormalizeTrackKey(entry.TrackID, title, entry.Artist)
		if trackKey == "" {
			continue
		}

		channelID := entry.ChannelID
		if channelID == 0 {
			channelID = config.CacheChannelID
		}
		messageID := entry.MessageID
		fileID := strings.TrimSpace(entry.FileID)
		fileHash := strings.TrimSpace(entry.Hash)

		localPath := resolveLocalAudio(entry.FilePath, *audioDir, title, entry.TrackID)
		if fileHash == "" && localPath != "" {
			if h, hashErr := stream.FileSHA256(localPath); hashErr == nil {
				fileHash = h
			}
		}

		if *upload && client != nil && messageID == 0 && localPath != "" {
			sent, sendErr := client.SendAudio(config.CacheChannelID, gotdbot.InputFileLocal{Path: localPath}, &gotdbot.SendAudioOpts{
				Caption:   fmt.Sprintf("🎵 <b>%s</b>", title),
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
			time.Sleep(*rate)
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
		if err := store.Instance.UpsertCachedTrack(ctx, rec); err != nil {
			slog.Warn("Failed upserting entry", "track_key", trackKey, "error", err)
			continue
		}
		imported++
	}

	slog.Info("Backup cache import completed", "imported", imported, "uploaded", uploaded)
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
