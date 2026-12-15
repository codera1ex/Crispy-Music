/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package main

import (
	"context"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/stream"

	"github.com/AshokShau/gotdbot"
)

func TestImportHashAndNameEntriesWithoutClobberingExisting(t *testing.T) {
	cleanup := store.SetTestDatabase(room.NewCache[*store.Chats](5 * time.Minute))
	defer cleanup()

	ctx := context.Background()

	// Pre-existing uploaded entry in MongoDB with same hash.
	hash64 := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	_ = store.Instance.UpsertCachedTrack(ctx, &store.CachedTrack{
		TrackKey:  store.NormalizeTrackKey("", "Existing Song", ""),
		FileHash:  hash64,
		Title:     "Existing Song",
		ChannelID: -100111222,
		MessageID: 55,
		FileID:    "file-55",
	})

	entries := []legacyCacheEntry{
		{Hash: hash64, Name: "Existing Song"},
		{Hash: "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210", Name: "Fresh Legacy Song"},
	}

	imported, uploaded := importLegacyEntries(ctx, nil, store.Instance, entries, "", false, 0)
	if imported != 2 || uploaded != 0 {
		t.Fatalf("expected imported=2 uploaded=0, got imported=%d uploaded=%d", imported, uploaded)
	}

	// Existing message_id must be preserved.
	existing, err := store.Instance.FindCachedTrack(ctx, "yt-unknown", "Existing Song", "Some Artist")
	if err != nil || existing == nil || existing.MessageID != 55 || existing.FileID != "file-55" {
		t.Fatalf("expected existing message_id=55 preserved & matched by title-only fallback, got %+v err=%v", existing, err)
	}

	// Fresh hash+name stub must be stored cleanly with normalized track_key and file_hash.
	fresh, err := store.Instance.FindCachedTrack(ctx, "", "Fresh Legacy Song", "")
	if err != nil || fresh == nil || fresh.FileHash != "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210" {
		t.Fatalf("expected fresh hash+name entry stored cleanly, got %+v err=%v", fresh, err)
	}
}

func TestParseChannelAudioMessage(t *testing.T) {
	msg := &gotdbot.Message{
		Id: 808,
		Content: &gotdbot.MessageAudio{
			Audio: &gotdbot.Audio{
				Title:     "After Hours",
				Performer: "The Weeknd",
				Duration:  361,
			},
			Caption: &gotdbot.FormattedText{
				Text: "🎵 After Hours\n🔑 Key: id:yt-afterhours\n🔐 Hash: aabbccddeeff00112233445566778899",
			},
		},
	}

	rec := stream.ParseChannelAudioMessage(msg, -100999111)
	if rec == nil {
		t.Fatal("expected parsed CachedTrack")
	}
	if rec.TrackKey != "id:yt-afterhours" || rec.FileHash != "aabbccddeeff00112233445566778899" || rec.MessageID != 808 || rec.ChannelID != -100999111 {
		t.Fatalf("unexpected parsed record: %+v", rec)
	}
}
