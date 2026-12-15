/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"context"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/room"
)

func TestCachedTracksStoreAndNormalization(t *testing.T) {
	cleanup := SetTestDatabase(room.NewCache[*Chats](5 * time.Minute))
	defer cleanup()

	ctx := context.Background()
	k1 := NormalizeTrackKey("dQw4w9WgXcQ", "Never Gonna Give You Up", "Rick Astley")
	if k1 != "id:dqw4w9wgxcq" {
		t.Fatalf("unexpected normalized ID key: %q", k1)
	}
	kMeta := NormalizeTrackKey("", "  Midnight   City ", " M83 ")
	if kMeta != "meta:"+TitleArtistHash("midnight city", "m83") {
		t.Fatalf("expected deterministic normalized meta key, got %q", kMeta)
	}

	rec := &CachedTrack{
		TrackKey:    k1,
		FileHash:    "abc123hash",
		Title:       "Never Gonna Give You Up",
		Artist:      "Rick Astley",
		DurationSec: 213,
		ChannelID:   -100999888,
		MessageID:   42,
		FileID:      "CQACAgIAAxkBAA",
	}
	if err := Instance.UpsertCachedTrack(ctx, rec); err != nil {
		t.Fatalf("upsert failed: %v", err)
	}

	got, err := Instance.FindCachedTrack(ctx, "dQw4w9WgXcQ", "Never Gonna Give You Up", "Rick Astley")
	if err != nil || got == nil {
		t.Fatalf("expected cached track hit, got rec=%+v err=%v", got, err)
	}
	if got.MessageID != 42 || got.ChannelID != -100999888 || got.FileID != "CQACAgIAAxkBAA" {
		t.Fatalf("unexpected cached track fields: %+v", got)
	}

	byHash, err := Instance.GetCachedTrackByHash(ctx, "abc123hash")
	if err != nil || byHash == nil || byHash.TrackKey != k1 {
		t.Fatalf("expected hash lookup hit, got %+v err=%v", byHash, err)
	}
}
