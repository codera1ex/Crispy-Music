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

func TestImportedVariantsPrefixAndTitleFallbackMerge(t *testing.T) {
	cleanup := SetTestDatabase(room.NewCache[*Chats](5 * time.Minute))
	defer cleanup()
	ctx := context.Background()

	// 1) Imported entry with "id:<vid>" must match "yt:<vid>" and raw "<vid>".
	_ = Instance.UpsertCachedTrack(ctx, &CachedTrack{
		TrackKey:  "id:abc123vid",
		Title:     "Kesariya",
		Artist:    "Arijit Singh",
		ChannelID: -1005686199439,
		MessageID: 101,
		FileID:    "file-101",
	})
	for _, queryID := range []string{"yt:abc123vid", "abc123vid", "id:abc123vid"} {
		got, reason, err := Instance.FindCachedTrackMatch(ctx, queryID, "Kesariya", "Arijit Singh")
		if err != nil || got == nil || got.MessageID != 101 || reason != "track_key" {
			t.Fatalf("expected track_key hit for %q, got rec=%+v reason=%q err=%v", queryID, got, reason, err)
		}
	}

	// 2) Imported violetmusic.db entries with artist=="" and "Title - Artist" / truncated "("
	_ = Instance.UpsertCachedTrack(ctx, &CachedTrack{
		TrackKey:  "yt:tu_bhi_royega_1",
		Title:     "Tu Bhi Royega - Bhavin, S",
		Artist:    "",
		ChannelID: -1005686199439,
		MessageID: 202,
		FileID:    "file-202",
	})
	_ = Instance.UpsertCachedTrack(ctx, &CachedTrack{
		TrackKey:  "yt:hua_hain_1",
		Title:     "Hua Hain Aaj Pehli Baar (",
		Artist:    "",
		ChannelID: -1005686199439,
		MessageID: 203,
		FileID:    "file-203",
	})

	gotSplit, reason, err := Instance.FindCachedTrackMatch(ctx, "different-id", "Tu Bhi Royega", "Bhavin, Shaan")
	if err != nil || gotSplit == nil || gotSplit.MessageID != 202 || reason != "title_fallback" {
		t.Fatalf("expected title_fallback hit for split title, got rec=%+v reason=%q err=%v", gotSplit, reason, err)
	}

	gotTrunc, reason, err := Instance.FindCachedTrackMatch(ctx, "another-id", "Hua Hain Aaj Pehli Baar", "Armaan Malik")
	if err != nil || gotTrunc == nil || gotTrunc.MessageID != 203 || reason != "title_fallback" {
		t.Fatalf("expected title_fallback hit for truncated title, got rec=%+v reason=%q err=%v", gotTrunc, reason, err)
	}

	// 3) UpsertCachedTrack merges artist/duration/hash into existing record without clobbering channel/message.
	_ = Instance.UpsertCachedTrack(ctx, &CachedTrack{
		TrackKey:    "id:hua_hain_1",
		Artist:      "Armaan Malik",
		DurationSec: 309,
		FileHash:    "hash203",
	})
	merged, _ := Instance.GetCachedTrack(ctx, "id:hua_hain_1")
	if merged == nil || merged.MessageID != 203 || merged.Artist != "Armaan Malik" || merged.DurationSec != 309 || merged.FileHash != "hash203" {
		t.Fatalf("expected merged metadata with preserved message_id=203, got %+v", merged)
	}
}

func TestQueryMappingRejectsCorruptAndMismatchedCache(t *testing.T) {
	cleanup := SetTestDatabase(room.NewCache[*Chats](5 * time.Minute))
	defer cleanup()

	ctx := context.Background()
	if err := Instance.SaveQueryTrackMapping(ctx, "tum hi ho", "vidTumHiHo", "Tum Hi Ho", "Arijit Singh", 262, "", "youtube"); err != nil {
		t.Fatalf("SaveQueryTrackMapping failed: %v", err)
	}
	hit, err := Instance.GetQueryTrackMapping(ctx, "tum hi ho")
	if err != nil || hit == nil || hit.FileID != "vidTumHiHo" {
		t.Fatalf("expected valid query mapping hit, got rec=%+v err=%v", hit, err)
	}

	idx := Instance.ensureCacheIndex()
	idx.mu.Lock()
	idx.byKey["query:kesariya"] = &CachedTrack{
		TrackKey:    "query:kesariya",
		FileID:      "vidWrong",
		Title:       "Completely Unrelated Podcast Episode",
		Artist:      "Someone Else",
		DurationSec: 300,
	}
	idx.byKey["query:zero dur"] = &CachedTrack{
		TrackKey:    "query:zero dur",
		FileID:      "vidZero",
		Title:       "Zero Dur Song",
		DurationSec: 0,
	}
	idx.mu.Unlock()

	if bad, _ := Instance.GetQueryTrackMapping(ctx, "kesariya"); bad != nil {
		t.Fatalf("expected mismatched cache entry to be ignored, got %+v", bad)
	}
	if zero, _ := Instance.GetQueryTrackMapping(ctx, "zero dur"); zero != nil {
		t.Fatalf("expected zero-duration cache entry to be ignored, got %+v", zero)
	}

	if ValidateCachedTrackRecord(&CachedTrack{Title: "Tum Hi Ho", DurationSec: 25}, "Tum Hi Ho", "Arijit Singh", 262) {
		t.Fatal("expected ValidateCachedTrackRecord to reject >25% duration mismatch")
	}
}

func TestSaveQueryTrackMappingRejectsBadSearchMatch(t *testing.T) {
	cleanup := SetTestDatabase(room.NewCache[*Chats](5 * time.Minute))
	defer cleanup()

	ctx := context.Background()
	if err := Instance.SaveQueryTrackMapping(ctx, "tum hi ho", "vidBad1", "Random Remix 2025", "DJ Unknown", 180, "", "youtube"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rec, _ := Instance.GetQueryTrackMapping(ctx, "tum hi ho"); rec != nil {
		t.Fatalf("expected mismatched search result not to be cached, got %+v", rec)
	}
}
