/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sort"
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

func TestFileCacheIndexPrunesExpiredQueriesOnLoadAndUpsert(t *testing.T) {
	now := time.Now().UTC()
	indexPath := filepath.Join(t.TempDir(), "cache_index.json")
	payload := fileCacheDiskPayload{Version: 1, Tracks: []*CachedTrack{
		{TrackKey: "query:old search", FileID: "old-query", CreatedAt: now.Add(-31 * 24 * time.Hour)},
		{TrackKey: "query:new search", FileID: "new-query", CreatedAt: now.Add(-2 * 24 * time.Hour)},
		{TrackKey: "id:keep-id", Title: "Keep ID", Artist: "Artist", FileHash: "hash-id", CreatedAt: now.Add(-10 * 24 * time.Hour)},
		{TrackKey: "meta:keep-meta", Title: "Keep Meta", Artist: "Artist", FileHash: "hash-meta", CreatedAt: now.Add(-10 * 24 * time.Hour)},
	}}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	idx, err := LoadFileCacheIndex(indexPath)
	if err != nil {
		t.Fatalf("LoadFileCacheIndex: %v", err)
	}
	if idx.byKey["query:old search"] != nil || idx.byKey["query:new search"] == nil {
		t.Fatalf("unexpected query TTL result: keys=%v", cacheIndexKeys(idx))
	}
	if idx.byKey["id:keep-id"] == nil || idx.byKey["meta:keep-meta"] == nil {
		t.Fatal("non-expired track entries were pruned")
	}
	idx.mu.Lock()
	idx.byKey["query:expired before upsert"] = &CachedTrack{TrackKey: "query:expired before upsert", FileID: "stale", CreatedAt: now.Add(-40 * 24 * time.Hour)}
	idx.mu.Unlock()
	db := &Database{cacheIndex: idx}
	if err := db.UpsertCachedTrack(context.Background(), &CachedTrack{TrackKey: "id:new-track", Title: "New Track", Artist: "Artist"}); err != nil {
		t.Fatalf("UpsertCachedTrack: %v", err)
	}
	if got := idx.byKey["query:expired before upsert"]; got != nil {
		t.Fatal("expired query survived upsert pruning")
	}
	reloaded, err := LoadFileCacheIndex(indexPath)
	if err != nil {
		t.Fatalf("reload pruned index: %v", err)
	}
	if reloaded.byKey["query:old search"] != nil || reloaded.byKey["query:expired before upsert"] != nil || reloaded.byKey["id:new-track"] == nil {
		t.Fatalf("persisted index does not reflect pruning: keys=%v", cacheIndexKeys(reloaded))
	}
}

func TestFileCacheIndexBoundedEvictionIsDeterministicAndRebuildsIndexes(t *testing.T) {
	now := time.Now().UTC()
	idx := NewMemoryCacheIndex()
	idx.maxEntries = 3
	idx.queryTTL = 365 * 24 * time.Hour
	idx.path = filepath.Join(t.TempDir(), "cache_index.json")
	idx.byKey = map[string]*CachedTrack{
		"query:older": {TrackKey: "query:older", CreatedAt: now.Add(-time.Hour)},
		"query:newer": {TrackKey: "query:newer", CreatedAt: now.Add(-time.Minute)},
		"id:oldest":   {TrackKey: "id:oldest", MetaKey: MetaTrackKey("Oldest", "Artist"), Title: "Oldest", Artist: "Artist", FileHash: "hash-oldest", CreatedAt: now.Add(-5 * time.Hour)},
		"meta:middle": {TrackKey: "meta:middle", MetaKey: MetaTrackKey("Middle", "Artist"), Title: "Middle", Artist: "Artist", FileHash: "hash-middle", CreatedAt: now.Add(-4 * time.Hour)},
		"id:newer":    {TrackKey: "id:newer", MetaKey: MetaTrackKey("Newer", "Artist"), Title: "Newer", Artist: "Artist", FileHash: "hash-newer", CreatedAt: now.Add(-3 * time.Hour)},
	}
	idx.rebuildSecondaryLocked()
	db := &Database{cacheIndex: idx}
	if err := db.UpsertCachedTrack(context.Background(), &CachedTrack{TrackKey: "id:trigger", Title: "Trigger", Artist: "Artist", FileHash: "hash-trigger", CreatedAt: now}); err != nil {
		t.Fatalf("UpsertCachedTrack: %v", err)
	}
	for _, key := range []string{"query:older", "query:newer", "id:oldest"} {
		if idx.byKey[key] != nil {
			t.Errorf("expected deterministic eviction of %q", key)
		}
	}
	for _, key := range []string{"meta:middle", "id:newer", "id:trigger"} {
		if idx.byKey[key] == nil {
			t.Errorf("expected retained entry %q", key)
		}
	}
	if len(idx.byKey) != 3 {
		t.Fatalf("index size=%d, expected maxEntries=3", len(idx.byKey))
	}
	if len(idx.byMeta[MetaTrackKey("Middle", "Artist")]) != 1 || len(idx.byMeta[MetaTrackKey("Newer", "Artist")]) != 1 || len(idx.byMeta[MetaTrackKey("Trigger", "Artist")]) != 1 {
		t.Fatalf("byMeta inconsistent with retained primary index: %#v", idx.byMeta)
	}
	if len(idx.byHash["hash-middle"]) != 1 || len(idx.byHash["hash-newer"]) != 1 || len(idx.byHash["hash-trigger"]) != 1 || len(idx.byHash["hash-oldest"]) != 0 {
		t.Fatalf("byHash inconsistent with retained primary index: %#v", idx.byHash)
	}
	if len(idx.byTitleClean["middle"]) != 1 || len(idx.byTitleClean["newer"]) != 1 || len(idx.byTitleClean["trigger"]) != 1 || len(idx.byTitleClean["oldest"]) != 0 {
		t.Fatalf("byTitleClean inconsistent with retained primary index: %#v", idx.byTitleClean)
	}
	reloaded, err := LoadFileCacheIndex(idx.path)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !slices.Contains(cacheIndexKeys(reloaded), "id:newer") || len(reloaded.byKey) != 3 {
		t.Fatalf("persisted state missing retained/bounded records: %v", cacheIndexKeys(reloaded))
	}
}

func TestFileCacheIndexEvictionUsesTrackKeyForTimestampTies(t *testing.T) {
	when := time.Now().UTC().Add(-time.Hour)
	idx := NewMemoryCacheIndex()
	idx.maxEntries = 2
	idx.byKey = map[string]*CachedTrack{
		"id:c": {TrackKey: "id:c", CreatedAt: when},
		"id:b": {TrackKey: "id:b", CreatedAt: when},
		"id:a": {TrackKey: "id:a", CreatedAt: when},
	}
	if !idx.pruneLocked(time.Now().UTC()) {
		t.Fatal("expected pruning to report a change")
	}
	if idx.byKey["id:a"] != nil || idx.byKey["id:b"] == nil || idx.byKey["id:c"] == nil {
		t.Fatalf("timestamp tie did not evict the lexicographically first TrackKey: %v", cacheIndexKeys(idx))
	}
}

func cacheIndexKeys(idx *FileCacheIndex) []string {
	keys := make([]string, 0, len(idx.byKey))
	for key := range idx.byKey {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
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
