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

func TestQueryTrackMappingRejectsMismatchedOrShortQueries(t *testing.T) {
	ctx := context.Background()
	prev := Instance
	defer func() { Instance = prev }()

	if _, err := InitFileCacheIndex(filepath.Join(t.TempDir(), "cache_index.json")); err != nil {
		t.Fatalf("InitFileCacheIndex: %v", err)
	}

	// Poisoned entry: query "zara zara" -> unrelated title "Omkar Singh"
	_ = Instance.SaveQueryTrackMapping(ctx, "zara zara", "badVid1", "Omkar Singh", "Unknown", 200, "", "YouTube")
	if got, err := Instance.GetQueryTrackMapping(ctx, "zara zara"); err != nil || got != nil {
		t.Fatalf("expected mismatched query_index entry rejected, got %+v err=%v", got, err)
	}

	// Short query (< 3 chars) must bypass query_index even if saved.
	_ = Instance.SaveQueryTrackMapping(ctx, "hi", "short1", "Hi Song", "Artist", 120, "", "YouTube")
	if got, err := Instance.GetQueryTrackMapping(ctx, "hi"); err != nil || got != nil {
		t.Fatalf("expected short query (<3 chars) to bypass query_index, got %+v err=%v", got, err)
	}

	// Valid matching entry hits cleanly.
	_ = Instance.SaveQueryTrackMapping(ctx, "kesariya brahmastra", "kes1", "Kesariya - Brahmastra", "Arijit Singh", 268, "", "YouTube")
	if got, err := Instance.GetQueryTrackMapping(ctx, "kesariya brahmastra"); err != nil || got == nil || got.FileID != "kes1" {
		t.Fatalf("expected matching query_index entry to hit, got %+v err=%v", got, err)
	}
}

func TestVersionModifiersAndTitleFirstMatching(t *testing.T) {
	ctx := context.Background()
	prev := Instance
	defer func() { Instance = prev }()
	if _, err := InitFileCacheIndex(filepath.Join(t.TempDir(), "cache_index.json")); err != nil {
		t.Fatalf("InitFileCacheIndex: %v", err)
	}

	// 1) Original query rejects Remix/Slowed/Cover.
	for _, badTitle := range []string{"Tum Hi Ho (Remix)", "Tum Hi Ho Slowed + Reverb", "Tum Hi Ho Cover"} {
		if QueryMatchesTitle("tum hi ho", badTitle, "Arijit Singh") {
			t.Fatalf("expected original query to reject %q", badTitle)
		}
	}

	// 2) Explicit remix query matches Remix and rejects Original.
	if !QueryMatchesTitle("tum hi ho remix", "Tum Hi Ho (Remix)", "DJ") {
		t.Fatal("expected remix query to match Remix title")
	}
	if QueryMatchesTitle("tum hi ho remix", "Tum Hi Ho", "Arijit Singh") {
		t.Fatal("expected remix query to reject Original title")
	}

	// 3) Artist-only match must NOT validate unrelated title.
	if QueryMatchesTitle("arijit singh tum hi ho", "Kesariya - Arijit Singh", "Arijit Singh") {
		t.Fatal("expected artist-only overlap to be rejected")
	}

	// 4) Legitimate Hindi/English queries & punctuation variations pass cleanly.
	if !QueryMatchesTitle("KK | Zara Sa", "Zara Sa", "KK") {
		t.Fatal("expected 'KK | Zara Sa' to match title='Zara Sa', artist='KK'")
	}
	if !QueryMatchesTitle("Kesariya - Brahmastra", "Kesariya - Brahmastra", "Arijit Singh") {
		t.Fatal("expected 'Kesariya - Brahmastra' to match cleanly")
	}
	if !QueryMatchesTitle("Tum Hi Ho Arijit Singh", "Tum Hi Ho", "Arijit Singh") {
		t.Fatal("expected 'Tum Hi Ho Arijit Singh' to match title='Tum Hi Ho', artist='Arijit Singh'")
	}

	// 5) SaveQueryTrackMapping refuses to persist mismatched or <3 char queries.
	_ = Instance.SaveQueryTrackMapping(ctx, "zara zara", "badVid", "Omkar Singh", "Unknown", 200, "", "YouTube")
	_ = Instance.SaveQueryTrackMapping(ctx, "ok", "shortVid", "Ok Track", "Artist", 120, "", "YouTube")
	idx := Instance.ensureCacheIndex()
	idx.mu.RLock()
	_, savedBad := idx.byKey[NormalizeSearchQueryKey("zara zara")]
	_, savedShort := idx.byKey[NormalizeSearchQueryKey("ok")]
	idx.mu.RUnlock()
	if savedBad || savedShort {
		t.Fatalf("expected SaveQueryTrackMapping to refuse mismatched/short entries (savedBad=%v savedShort=%v)", savedBad, savedShort)
	}

	// 6) title_fallback rejects Remix when Original requested & rejects non-overlapping artist.
	_ = Instance.UpsertCachedTrack(ctx, &CachedTrack{
		TrackKey:  "id:remix-1",
		Title:     "Zara Sa (Remix)",
		Artist:    "KK",
		ChannelID: -1001,
		MessageID: 10,
		FileID:    "f10",
	})
	if rec, reason, _ := Instance.FindCachedTrackMatch(ctx, "other-id", "Zara Sa", "KK"); rec != nil {
		t.Fatalf("expected title_fallback to reject Remix for original title, got rec=%+v reason=%q", rec, reason)
	}
}
