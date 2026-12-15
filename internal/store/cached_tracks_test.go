/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"context"
	"path/filepath"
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

	// Same song queried with a different TrackID and messy title/artist casing/spacing
	// must still hit via normalized MetaKey.
	byMeta, err := Instance.FindCachedTrack(ctx, "different-source-id", "  never   gonna give you up ", " rick astley ")
	if err != nil || byMeta == nil || byMeta.MessageID != 42 {
		t.Fatalf("expected meta_key hit for different TrackID, got rec=%+v err=%v", byMeta, err)
	}
}

func TestFileCacheIndexPersistenceAndActivePreference(t *testing.T) {
	indexPath := filepath.Join(t.TempDir(), "nested", "cache_index.json")
	prev := Instance
	defer func() { Instance = prev }()

	if _, err := InitFileCacheIndex(indexPath); err != nil {
		t.Fatalf("InitFileCacheIndex failed: %v", err)
	}

	ctx := context.Background()
	// Insert a stub entry without MessageID/FileID first, then an active channel-backed entry for the same song.
	_ = Instance.UpsertCachedTrack(ctx, &CachedTrack{
		TrackKey: "id:stub-source",
		Title:    "Blinding Lights",
		Artist:   "The Weeknd",
		FileHash: "hash-stub",
	})
	_ = Instance.UpsertCachedTrack(ctx, &CachedTrack{
		TrackKey:    "id:active-source",
		Title:       "Blinding Lights",
		Artist:      "The Weeknd",
		FileHash:    "hash-active",
		ChannelID:   -100999777,
		MessageID:   321,
		FileID:      "file-321",
		DurationSec: 200,
	})

	// Reload from disk to verify atomic JSON persistence without MongoDB.
	reloaded, err := LoadFileCacheIndex(indexPath)
	if err != nil {
		t.Fatalf("LoadFileCacheIndex reload failed: %v", err)
	}
	Instance = &Database{cacheIndex: reloaded}

	// Even when querying the stub TrackID, FindCachedTrack prefers the active channel-backed record via MetaKey.
	got, err := Instance.FindCachedTrack(ctx, "stub-source", "Blinding Lights", "The Weeknd")
	if err != nil || got == nil || got.MessageID != 321 || got.FileID != "file-321" {
		t.Fatalf("expected active channel-backed record preferred on reload, got %+v err=%v", got, err)
	}
}
