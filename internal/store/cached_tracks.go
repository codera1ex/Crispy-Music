/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// CachedTrack maps a normalized track key to an uploaded audio message in the private cache channel.
type CachedTrack struct {
	TrackKey    string    `bson:"track_key" json:"trackKey"`
	MetaKey     string    `bson:"meta_key,omitempty" json:"metaKey,omitempty"`
	FileHash    string    `bson:"file_hash" json:"fileHash"`
	Title       string    `bson:"title" json:"title"`
	Artist      string    `bson:"artist" json:"artist"`
	DurationSec int32     `bson:"duration_sec" json:"durationSec"`
	ChannelID   int64     `bson:"channel_id" json:"channelId"`
	MessageID   int64     `bson:"message_id" json:"messageId"`
	FileID      string    `bson:"file_id,omitempty" json:"fileId,omitempty"`
	Thumbnail   string    `bson:"thumbnail,omitempty" json:"thumbnail,omitempty"`
	Platform    string    `bson:"platform,omitempty" json:"platform,omitempty"`
	CreatedAt   time.Time `bson:"created_at" json:"createdAt"`
}

type fileCacheDiskPayload struct {
	Version int            `json:"version"`
	Tracks  []*CachedTrack `json:"tracks"`
}

// FileCacheIndex is a thread-safe, atomic-write JSON cache index stored on the VPS filesystem.
type FileCacheIndex struct {
	mu           sync.RWMutex
	path         string
	byKey        map[string]*CachedTrack
	byMeta       map[string][]*CachedTrack
	byHash       map[string][]*CachedTrack
	byTitleClean map[string][]*CachedTrack
}

// NewMemoryCacheIndex creates an in-memory cache index (used by unit tests without disk persistence).
func NewMemoryCacheIndex() *FileCacheIndex {
	return &FileCacheIndex{
		byKey:        make(map[string]*CachedTrack),
		byMeta:       make(map[string][]*CachedTrack),
		byHash:       make(map[string][]*CachedTrack),
		byTitleClean: make(map[string][]*CachedTrack),
	}
}

// LoadFileCacheIndex loads (or initializes) a file-backed cache index at path.
func LoadFileCacheIndex(path string) (*FileCacheIndex, error) {
	idx := NewMemoryCacheIndex()
	idx.path = strings.TrimSpace(path)
	if idx.path == "" {
		return idx, nil
	}

	raw, err := os.ReadFile(idx.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return idx, nil
		}
		return idx, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return idx, nil
	}

	var payload fileCacheDiskPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return idx, err
	}
	for _, rec := range payload.Tracks {
		if rec == nil {
			continue
		}
		norm := normalizeCachedTrackRecord(rec)
		if norm.TrackKey == "" {
			continue
		}
		idx.byKey[norm.TrackKey] = norm
	}
	idx.rebuildSecondaryLocked()
	return idx, nil
}

// InitFileCacheIndex initializes store.Instance with only the VPS file-backed cache index (no MongoDB required).
func InitFileCacheIndex(path string) (*Database, error) {
	idx, err := LoadFileCacheIndex(path)
	db := &Database{cacheIndex: idx}
	Instance = db
	return db, err
}

func normalizeCachedTrackRecord(rec *CachedTrack) *CachedTrack {
	cp := *rec
	cp.TrackKey = strings.ToLower(strings.TrimSpace(cp.TrackKey))
	cp.FileHash = strings.ToLower(strings.TrimSpace(cp.FileHash))
	cp.Title = strings.TrimSpace(cp.Title)
	cp.Artist = strings.TrimSpace(cp.Artist)
	cp.FileID = strings.TrimSpace(cp.FileID)
	if cp.MetaKey == "" && cp.Title != "" {
		cp.MetaKey = MetaTrackKey(cp.Title, cp.Artist)
	} else {
		cp.MetaKey = strings.ToLower(strings.TrimSpace(cp.MetaKey))
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	return &cp
}

func titleVariantsForIndex(title string) []string {
	t := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(title))), " ")
	if t == "" {
		return nil
	}
	var out []string
	seen := make(map[string]struct{}, 3)
	add := func(v string) {
		v = strings.TrimSpace(strings.TrimRight(v, "([{-–—,|.: "))
		v = strings.Join(strings.Fields(v), " ")
		if len(v) < 4 {
			return
		}
		if _, ok := seen[v]; !ok {
			seen[v] = struct{}{}
			out = append(out, v)
		}
	}
	add(t)
	for _, sep := range []string{" - ", " — ", " – ", " | "} {
		if idx := strings.Index(t, sep); idx > 0 {
			add(t[:idx])
		}
	}
	if idx := strings.Index(t, " ("); idx >= 4 {
		add(t[:idx])
	}
	return out
}

func (idx *FileCacheIndex) rebuildSecondaryLocked() {
	idx.byMeta = make(map[string][]*CachedTrack, len(idx.byKey))
	idx.byHash = make(map[string][]*CachedTrack, len(idx.byKey))
	idx.byTitleClean = make(map[string][]*CachedTrack, len(idx.byKey))
	for _, rec := range idx.byKey {
		if rec == nil || strings.HasPrefix(rec.TrackKey, "query:") {
			continue
		}
		if rec.MetaKey != "" {
			idx.byMeta[rec.MetaKey] = append(idx.byMeta[rec.MetaKey], rec)
		}
		if rec.FileHash != "" {
			idx.byHash[rec.FileHash] = append(idx.byHash[rec.FileHash], rec)
		}
		for _, v := range titleVariantsForIndex(rec.Title) {
			idx.byTitleClean[v] = append(idx.byTitleClean[v], rec)
		}
	}
}

func (idx *FileCacheIndex) saveLocked() error {
	if idx.path == "" {
		return nil
	}
	dir := filepath.Dir(idx.path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	tracks := make([]*CachedTrack, 0, len(idx.byKey))
	for _, rec := range idx.byKey {
		if rec != nil {
			cp := *rec
			tracks = append(tracks, &cp)
		}
	}
	sort.Slice(tracks, func(i, j int) bool {
		return tracks[i].TrackKey < tracks[j].TrackKey
	})

	data, err := json.Marshal(fileCacheDiskPayload{
		Version: 1,
		Tracks:  tracks,
	})
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".cache_index_*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, idx.path); err != nil {
		return err
	}
	cleanupTmp = false
	return nil
}

// TitleArtistHash computes a stable SHA-256 hash of normalized "title|artist".
func TitleArtistHash(title, artist string) string {
	normTitle := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(title))), " ")
	normArtist := strings.Join(strings.Fields(strings.ToLower(strings.TrimSpace(artist))), " ")
	sum := sha256.Sum256([]byte(normTitle + "|" + normArtist))
	return hex.EncodeToString(sum[:])
}

// MetaTrackKey returns the canonical "meta:<hash>" identity for normalized title and artist.
func MetaTrackKey(title, artist string) string {
	if strings.TrimSpace(title) == "" {
		return ""
	}
	return "meta:" + TitleArtistHash(title, artist)
}

// NormalizeTrackKey returns the canonical lookup key for a track (ID-based if present, else title|artist hash).
func NormalizeTrackKey(trackID, title, artist string) string {
	id := strings.TrimSpace(trackID)
	if id != "" {
		lowerID := strings.ToLower(id)
		for _, prefix := range []string{"id:", "yt:", "tg:", "sc:"} {
			if strings.HasPrefix(lowerID, prefix) {
				lowerID = strings.TrimPrefix(lowerID, prefix)
				break
			}
		}
		if lowerID != "" {
			return "id:" + lowerID
		}
	}
	if strings.TrimSpace(title) == "" {
		return ""
	}
	return "meta:" + TitleArtistHash(title, artist)
}

// AlternateTrackKeys returns candidate lookup keys ordered from most specific (ID) to metadata hash.
func AlternateTrackKeys(trackID, title, artist string) []string {
	var keys []string
	seen := make(map[string]struct{}, 8)
	add := func(k string) {
		if k == "" {
			return
		}
		if _, ok := seen[k]; !ok {
			seen[k] = struct{}{}
			keys = append(keys, k)
		}
	}

	if id := strings.TrimSpace(trackID); id != "" {
		lowerID := strings.ToLower(id)
		add(lowerID)
		add("id:" + lowerID)
		bareID := lowerID
		for _, prefix := range []string{"id:", "yt:", "tg:", "sc:"} {
			if strings.HasPrefix(bareID, prefix) {
				bareID = strings.TrimPrefix(bareID, prefix)
				break
			}
		}
		if bareID != "" {
			add("id:" + bareID)
			add("yt:" + bareID)
			add(bareID)
			if len(bareID) == 64 {
				add("hash:" + bareID)
			}
		}
	}
	if strings.TrimSpace(title) != "" {
		add("meta:" + TitleArtistHash(title, artist))
		if strings.TrimSpace(artist) != "" {
			add("meta:" + TitleArtistHash(title, ""))
		}
	}
	return keys
}

func isActiveCachedTrack(rec *CachedTrack) bool {
	return rec != nil && rec.ChannelID != 0 && (rec.MessageID > 0 || rec.FileID != "")
}

func pickPreferredTrack(list []*CachedTrack) *CachedTrack {
	var fallback *CachedTrack
	for _, rec := range list {
		if rec == nil {
			continue
		}
		if isActiveCachedTrack(rec) {
			cp := *rec
			return &cp
		}
		if fallback == nil {
			cp := *rec
			fallback = &cp
		}
	}
	return fallback
}

func tokenizeAlnum(s string) []string {
	lower := strings.ToLower(strings.TrimSpace(s))
	if lower == "" {
		return nil
	}
	lower = strings.ReplaceAll(lower, "lo-fi", "lofi")
	var tokens []string
	var cur strings.Builder
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			cur.WriteRune(r)
		} else if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	if cur.Len() > 0 {
		tokens = append(tokens, cur.String())
	}
	return tokens
}

var versionModifierTokens = map[string]struct{}{
	"remix":        {},
	"slowed":       {},
	"reverb":       {},
	"sped":         {},
	"lofi":         {},
	"8d":           {},
	"karaoke":      {},
	"instrumental": {},
	"cover":        {},
	"live":         {},
	"unplugged":    {},
	"mashup":       {},
	"dj":           {},
}

func extractVersionModifiers(s string) map[string]struct{} {
	mods := make(map[string]struct{})
	for _, tok := range tokenizeAlnum(s) {
		if _, ok := versionModifierTokens[tok]; ok {
			mods[tok] = struct{}{}
		}
	}
	return mods
}

// VersionModifiersCompatible returns true iff requested and candidate carry the exact same version modifiers.
func VersionModifiersCompatible(requested, candidate string) bool {
	reqMods := extractVersionModifiers(requested)
	candMods := extractVersionModifiers(candidate)
	if len(reqMods) != len(candMods) {
		return false
	}
	for k := range reqMods {
		if _, ok := candMods[k]; !ok {
			return false
		}
	}
	return true
}

// ArtistCompatibleForTitleFallback checks normalized alphanumeric token overlap when both artists are non-empty.
func ArtistCompatibleForTitleFallback(recArtist, queryArtist string) bool {
	ra := tokenizeAlnum(recArtist)
	qa := tokenizeAlnum(queryArtist)
	if len(ra) == 0 || len(qa) == 0 {
		return true
	}
	rSet := make(map[string]bool, len(ra))
	for _, tok := range ra {
		rSet[tok] = true
	}
	for _, tok := range qa {
		if rSet[tok] {
			return true
		}
	}
	return false
}

func artistCompatibleForTitleFallback(recArtist, queryArtist string) bool {
	return ArtistCompatibleForTitleFallback(recArtist, queryArtist)
}

// EnsureCachedTracksIndexes is retained as a no-op now that cached tracks live in the VPS file index.
func (db *Database) EnsureCachedTracksIndexes(_ context.Context) error {
	return nil
}

func (db *Database) ensureCacheIndex() *FileCacheIndex {
	if db == nil {
		return nil
	}
	if db.cacheIndex == nil {
		db.cacheIndex = NewMemoryCacheIndex()
	}
	return db.cacheIndex
}

// NormalizeSearchQueryKey returns a canonical "query:<normalized>" key for persistent search indexing.
func NormalizeSearchQueryKey(query string) string {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(fields) == 0 {
		return ""
	}
	return "query:" + strings.Join(fields, " ")
}

func collapseRepeatedChars(s string) string {
	if len(s) < 2 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	var prev rune
	for i, r := range s {
		if i == 0 || r != prev {
			b.WriteRune(r)
			prev = r
		}
	}
	return b.String()
}

func editDistanceAtMostOne(a, b string) bool {
	la, lb := len(a), len(b)
	if la-lb > 1 || lb-la > 1 {
		return false
	}
	i, j, diffs := 0, 0, 0
	for i < la && j < lb {
		if a[i] == b[j] {
			i++
			j++
			continue
		}
		diffs++
		if diffs > 1 {
			return false
		}
		if la > lb {
			i++
		} else if lb > la {
			j++
		} else {
			i++
			j++
		}
	}
	if i < la || j < lb {
		diffs++
	}
	return diffs <= 1
}

func tokenMatchesList(qt string, tokens []string, set map[string]bool) bool {
	if set[qt] {
		return true
	}
	if len(qt) < 4 {
		return false
	}
	qtFold := collapseRepeatedChars(qt)
	for _, tok := range tokens {
		if len(tok) < 4 {
			continue
		}
		if strings.Contains(tok, qt) || strings.Contains(qt, tok) {
			return true
		}
		tokFold := collapseRepeatedChars(tok)
		if qtFold == tokFold || editDistanceAtMostOne(qtFold, tokFold) {
			return true
		}
	}
	return false
}

// ScoreSearchCandidate hard-rejects incompatible version modifiers and scores a search candidate title-first.
func ScoreSearchCandidate(query, title, artist string) (int, bool) {
	if !VersionModifiersCompatible(query, title) {
		return 0, false
	}
	qTokens := tokenizeAlnum(query)
	tTokens := tokenizeAlnum(title)
	aTokens := tokenizeAlnum(artist)
	if len(qTokens) == 0 || len(tTokens) == 0 {
		return 0, false
	}

	tSet := make(map[string]bool, len(tTokens))
	for _, tok := range tTokens {
		tSet[tok] = true
	}
	aSet := make(map[string]bool, len(aTokens))
	for _, tok := range aTokens {
		aSet[tok] = true
	}

	score := 0
	if strings.Join(qTokens, " ") == strings.Join(tTokens, " ") {
		score += 120
	}
	titleMatched := 0
	for _, qt := range qTokens {
		if tokenMatchesList(qt, tTokens, tSet) {
			titleMatched++
			score += 100
			if len(qt) >= 4 {
				score += 20
			}
		} else if tokenMatchesList(qt, aTokens, aSet) {
			score += 25
		}
	}
	if titleMatched == len(qTokens) {
		score += 200
	}
	if extra := len(tTokens) - titleMatched; extra > 0 {
		if extra > 4 {
			extra = 4
		}
		score -= extra * 5
	}
	return score, true
}

// TitleMatchesForFallback checks strong normalized title compatibility and version-modifier parity.
func TitleMatchesForFallback(requestedTitle, candidateTitle string) bool {
	if !VersionModifiersCompatible(requestedTitle, candidateTitle) {
		return false
	}
	rTokens := tokenizeAlnum(requestedTitle)
	cTokens := tokenizeAlnum(candidateTitle)
	if len(rTokens) == 0 || len(cTokens) == 0 {
		return false
	}
	cSet := make(map[string]bool, len(cTokens))
	for _, tok := range cTokens {
		cSet[tok] = true
	}
	matched := 0
	for _, rt := range rTokens {
		if tokenMatchesList(rt, cTokens, cSet) {
			matched++
		}
	}
	if len(rTokens) <= 2 {
		return matched == len(rTokens)
	}
	return matched*4 >= len(rTokens)*3 && matched >= 2
}

// QueryMatchesTitle checks whether a cached track's title/artist matches the query with title-first priority.
func QueryMatchesTitle(query, title, artist string) bool {
	trimmed := strings.TrimSpace(query)
	if len(trimmed) < 3 {
		return false
	}
	if !VersionModifiersCompatible(trimmed, title) {
		return false
	}
	qTokens := tokenizeAlnum(trimmed)
	tTokens := tokenizeAlnum(title)
	aTokens := tokenizeAlnum(artist)
	if len(qTokens) == 0 || len(tTokens) == 0 {
		return false
	}

	tSet := make(map[string]bool, len(tTokens))
	for _, tok := range tTokens {
		tSet[tok] = true
	}
	aSet := make(map[string]bool, len(aTokens))
	for _, tok := range aTokens {
		aSet[tok] = true
	}

	titleMatched := 0
	overallMatched := 0
	hasLongTitleMatch := false
	hasLongQueryTok := false
	for _, qt := range qTokens {
		if len(qt) >= 3 {
			hasLongQueryTok = true
		}
		inTitle := tokenMatchesList(qt, tTokens, tSet)
		inArtist := tokenMatchesList(qt, aTokens, aSet)
		if inTitle {
			titleMatched++
			if len(qt) >= 3 {
				hasLongTitleMatch = true
			}
		}
		if inTitle || inArtist {
			overallMatched++
		}
	}

	if titleMatched == 0 {
		return false
	}
	if hasLongQueryTok && !hasLongTitleMatch {
		return false
	}
	if len(qTokens) <= 2 {
		return titleMatched == len(qTokens)
	}
	// 3+ word queries: >=75% overall coverage AND meaningful title overlap (not artist-only).
	if overallMatched*4 < len(qTokens)*3 || overallMatched < 2 {
		return false
	}
	return titleMatched >= 2 || (titleMatched >= 1 && titleMatched*2 >= len(tTokens))
}

// GetQueryTrackMapping retrieves a previously resolved track mapping for a normalized search query.
func (db *Database) GetQueryTrackMapping(_ context.Context, query string) (*CachedTrack, error) {
	if len(strings.TrimSpace(query)) < 3 {
		return nil, nil
	}
	key := NormalizeSearchQueryKey(query)
	if db == nil || key == "" {
		return nil, nil
	}
	idx := db.ensureCacheIndex()
	idx.mu.RLock()
	rec := idx.byKey[key]
	idx.mu.RUnlock()
	if rec == nil || strings.TrimSpace(rec.FileID) == "" {
		return nil, nil
	}
	if !QueryMatchesTitle(query, rec.Title, rec.Artist) {
		return nil, nil
	}
	cp := *rec
	return &cp, nil
}

// SaveQueryTrackMapping persists a normalized search query -> videoID/metadata mapping on disk.
func (db *Database) SaveQueryTrackMapping(_ context.Context, query, videoID, title, artist string, durationSec int32, thumbnail, platform string) error {
	if len(strings.TrimSpace(query)) < 3 {
		return nil
	}
	if !QueryMatchesTitle(query, title, artist) {
		return nil
	}
	key := NormalizeSearchQueryKey(query)
	vid := strings.TrimSpace(videoID)
	if db == nil || key == "" || vid == "" {
		return nil
	}
	idx := db.ensureCacheIndex()
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.byKey[key] = &CachedTrack{
		TrackKey:    key,
		FileID:      vid,
		Title:       strings.TrimSpace(title),
		Artist:      strings.TrimSpace(artist),
		DurationSec: durationSec,
		Thumbnail:   strings.TrimSpace(thumbnail),
		Platform:    strings.TrimSpace(platform),
		CreatedAt:   time.Now().UTC(),
	}
	return idx.saveLocked()
}

// GetCachedTrack retrieves a cached track entry by exact normalized track_key.
func (db *Database) GetCachedTrack(_ context.Context, trackKey string) (*CachedTrack, error) {
	key := strings.ToLower(strings.TrimSpace(trackKey))
	if db == nil || key == "" {
		return nil, nil
	}
	idx := db.ensureCacheIndex()
	idx.mu.RLock()
	rec := idx.byKey[key]
	idx.mu.RUnlock()
	if rec == nil {
		return nil, nil
	}
	cp := *rec
	return &cp, nil
}

// GetCachedTrackByMetaKey retrieves a cached track matching a normalized "meta:<hash>" identity.
func (db *Database) GetCachedTrackByMetaKey(_ context.Context, metaKey string) (*CachedTrack, error) {
	key := strings.ToLower(strings.TrimSpace(metaKey))
	if db == nil || key == "" {
		return nil, nil
	}
	idx := db.ensureCacheIndex()
	idx.mu.RLock()
	defer idx.mu.RUnlock()

	if direct := idx.byKey[key]; isActiveCachedTrack(direct) {
		cp := *direct
		return &cp, nil
	}
	if best := pickPreferredTrack(idx.byMeta[key]); best != nil {
		return best, nil
	}
	if direct := idx.byKey[key]; direct != nil {
		cp := *direct
		return &cp, nil
	}
	return nil, nil
}

// FindCachedTrack checks ID-based, metadata title|artist, title-only fallback, and hash keys in order,
// preferring active channel-backed records over stub entries.
func (db *Database) FindCachedTrack(ctx context.Context, trackID, title, artist string) (*CachedTrack, error) {
	rec, _, err := db.FindCachedTrackMatch(ctx, trackID, title, artist)
	return rec, err
}

// FindCachedTrackMatch returns the matched CachedTrack along with how it matched
// ("track_key", "meta_key", "title_fallback", "file_hash", or "miss").
func (db *Database) FindCachedTrackMatch(ctx context.Context, trackID, title, artist string) (*CachedTrack, string, error) {
	var fallback *CachedTrack
	var fallbackReason string

	for _, key := range AlternateTrackKeys(trackID, title, artist) {
		rec, err := db.GetCachedTrack(ctx, key)
		if err != nil {
			return nil, "miss", err
		}
		reason := "track_key"
		if strings.HasPrefix(key, "meta:") {
			reason = "meta_key"
		}
		if isActiveCachedTrack(rec) {
			return rec, reason, nil
		}
		if rec != nil && fallback == nil {
			fallback = rec
			fallbackReason = reason
		}
	}

	if metaKey := MetaTrackKey(title, artist); metaKey != "" {
		rec, err := db.GetCachedTrackByMetaKey(ctx, metaKey)
		if err != nil {
			return nil, "miss", err
		}
		if isActiveCachedTrack(rec) {
			return rec, "meta_key", nil
		}
		if rec != nil && fallback == nil {
			fallback = rec
			fallbackReason = "meta_key"
		}
	}

	if strings.TrimSpace(title) != "" {
		if titleOnlyKey := MetaTrackKey(title, ""); titleOnlyKey != "" {
			rec, err := db.GetCachedTrackByMetaKey(ctx, titleOnlyKey)
			if err != nil {
				return nil, "miss", err
			}
			if isActiveCachedTrack(rec) && VersionModifiersCompatible(title, rec.Title) && artistCompatibleForTitleFallback(rec.Artist, artist) {
				return rec, "title_fallback", nil
			}
			if rec != nil && fallback == nil && VersionModifiersCompatible(title, rec.Title) && artistCompatibleForTitleFallback(rec.Artist, artist) {
				fallback = rec
				fallbackReason = "title_fallback"
			}
		}

		idx := db.ensureCacheIndex()
		if idx != nil {
			idx.mu.RLock()
			var titleMatches []*CachedTrack
			for _, v := range titleVariantsForIndex(title) {
				for _, cand := range idx.byTitleClean[v] {
					if cand != nil && VersionModifiersCompatible(title, cand.Title) && artistCompatibleForTitleFallback(cand.Artist, artist) {
						titleMatches = append(titleMatches, cand)
					}
				}
			}
			idx.mu.RUnlock()
			if best := pickPreferredTrack(titleMatches); best != nil {
				if isActiveCachedTrack(best) {
					return best, "title_fallback", nil
				}
				if fallback == nil {
					fallback = best
					fallbackReason = "title_fallback"
				}
			}
		}
	}

	if id := strings.TrimSpace(trackID); len(id) == 64 {
		rec, err := db.GetCachedTrackByHash(ctx, strings.ToLower(id))
		if err != nil {
			return nil, "miss", err
		}
		if isActiveCachedTrack(rec) {
			return rec, "file_hash", nil
		}
		if rec != nil && fallback == nil {
			fallback = rec
			fallbackReason = "file_hash"
		}
	}
	if fallback != nil {
		return fallback, fallbackReason, nil
	}
	return nil, "miss", nil
}

// GetCachedTrackByHash retrieves a cached track entry by file_hash.
func (db *Database) GetCachedTrackByHash(_ context.Context, fileHash string) (*CachedTrack, error) {
	hash := strings.ToLower(strings.TrimSpace(fileHash))
	if db == nil || hash == "" {
		return nil, nil
	}
	idx := db.ensureCacheIndex()
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return pickPreferredTrack(idx.byHash[hash]), nil
}

// UpsertCachedTrack inserts or updates a cached track record in the VPS file-backed index,
// preserving existing message_id/file_id/channel_id and enriching missing metadata fields.
func (db *Database) UpsertCachedTrack(_ context.Context, rec *CachedTrack) error {
	if db == nil || rec == nil || strings.TrimSpace(rec.TrackKey) == "" {
		return nil
	}
	idx := db.ensureCacheIndex()
	cp := normalizeCachedTrackRecord(rec)

	idx.mu.Lock()
	defer idx.mu.Unlock()

	existing := idx.byKey[cp.TrackKey]
	if existing == nil {
		var fallback *CachedTrack
		for _, altKey := range AlternateTrackKeys(cp.TrackKey, cp.Title, cp.Artist) {
			if cand := idx.byKey[altKey]; cand != nil {
				if isActiveCachedTrack(cand) {
					existing = cand
					break
				}
				if fallback == nil {
					fallback = cand
				}
			}
		}
		if existing == nil && cp.MetaKey != "" {
			if cand := pickPreferredTrack(idx.byMeta[cp.MetaKey]); isActiveCachedTrack(cand) {
				existing = idx.byKey[cand.TrackKey]
			} else if fallback == nil && cand != nil {
				fallback = idx.byKey[cand.TrackKey]
			}
		}
		if existing == nil && cp.FileHash != "" {
			if cand := pickPreferredTrack(idx.byHash[cp.FileHash]); isActiveCachedTrack(cand) {
				existing = idx.byKey[cand.TrackKey]
			} else if fallback == nil && cand != nil {
				fallback = idx.byKey[cand.TrackKey]
			}
		}
		if existing == nil {
			existing = fallback
		}
	}

	if existing != nil {
		if cp.MetaKey == "" {
			cp.MetaKey = existing.MetaKey
		}
		if cp.FileHash == "" {
			cp.FileHash = existing.FileHash
		}
		if cp.Title == "" {
			cp.Title = existing.Title
		}
		if cp.Artist == "" {
			cp.Artist = existing.Artist
		}
		if cp.DurationSec == 0 {
			cp.DurationSec = existing.DurationSec
		}
		if cp.ChannelID == 0 {
			cp.ChannelID = existing.ChannelID
		}
		if cp.MessageID == 0 {
			cp.MessageID = existing.MessageID
		}
		if cp.FileID == "" {
			cp.FileID = existing.FileID
		}
		if !existing.CreatedAt.IsZero() {
			cp.CreatedAt = existing.CreatedAt
		}
		if cp.Title != "" {
			cp.MetaKey = MetaTrackKey(cp.Title, cp.Artist)
		}
		// Enrich the original record in place if it was stored under an alternate key.
		if existing.TrackKey != cp.TrackKey {
			if existing.FileHash == "" {
				existing.FileHash = cp.FileHash
			}
			if existing.Title == "" {
				existing.Title = cp.Title
			}
			if existing.Artist == "" {
				existing.Artist = cp.Artist
			}
			if existing.DurationSec == 0 {
				existing.DurationSec = cp.DurationSec
			}
			if existing.ChannelID == 0 {
				existing.ChannelID = cp.ChannelID
			}
			if existing.MessageID == 0 {
				existing.MessageID = cp.MessageID
			}
			if existing.FileID == "" {
				existing.FileID = cp.FileID
			}
			if existing.Title != "" {
				existing.MetaKey = MetaTrackKey(existing.Title, existing.Artist)
			}
		}
	}

	idx.byKey[cp.TrackKey] = cp
	idx.rebuildSecondaryLocked()
	return idx.saveLocked()
}
