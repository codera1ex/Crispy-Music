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
	seen := make(map[*CachedTrack]struct{}, len(idx.byKey))
	for _, rec := range idx.byKey {
		if rec != nil {
			if _, ok := seen[rec]; ok {
				continue
			}
			seen[rec] = struct{}{}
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

func artistCompatibleForTitleFallback(recArtist, queryArtist string) bool {
	ra := strings.ToLower(strings.TrimSpace(recArtist))
	qa := strings.ToLower(strings.TrimSpace(queryArtist))
	if ra == "" || qa == "" {
		return true
	}
	return ra == qa || strings.Contains(ra, qa) || strings.Contains(qa, ra)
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

var queryFillerTokens = map[string]struct{}{
	"song": {}, "audio": {}, "video": {}, "official": {}, "lyrics": {},
	"lyric": {}, "hd": {}, "4k": {}, "full": {}, "music": {}, "by": {},
	"the": {}, "a": {}, "an": {}, "feat": {}, "ft": {}, "mp3": {},
}

func tokenizeForMatch(raw string, dropFillers bool) []string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	fields := strings.Fields(b.String())
	if len(fields) == 0 {
		return nil
	}
	out := make([]string, 0, len(fields))
	seen := make(map[string]struct{}, len(fields))
	for _, f := range fields {
		if dropFillers {
			if _, skip := queryFillerTokens[f]; skip {
				continue
			}
		}
		if _, dup := seen[f]; dup {
			continue
		}
		seen[f] = struct{}{}
		out = append(out, f)
	}
	return out
}

// IsQueryMatchValid verifies that a resolved track's title/artist and duration
// plausibly match the user's text query so mismatched songs are never cached or played.
func IsQueryMatchValid(query, title, artist string, durationSec int32) bool {
	if durationSec <= 0 {
		return false
	}
	titleTrim := strings.TrimSpace(title)
	if titleTrim == "" {
		return false
	}
	qTokens := tokenizeForMatch(query, true)
	if len(qTokens) == 0 {
		qTokens = tokenizeForMatch(query, false)
	}
	if len(qTokens) == 0 {
		return false
	}

	candTokens := tokenizeForMatch(titleTrim+" "+strings.TrimSpace(artist), false)
	if len(candTokens) == 0 {
		return false
	}
	candSet := make(map[string]struct{}, len(candTokens))
	for _, ct := range candTokens {
		candSet[ct] = struct{}{}
	}

	matches := 0
	for _, qt := range qTokens {
		if _, ok := candSet[qt]; ok {
			matches++
		}
	}
	if matches == 0 {
		normQ := strings.Join(qTokens, " ")
		normCand := strings.Join(candTokens, " ")
		return len(normQ) >= 3 && strings.Contains(normCand, normQ)
	}
	required := (len(qTokens) + 1) / 2
	return matches >= required
}

// ValidateCachedTrackRecord checks title/artist and duration sanity for a cached index hit.
func ValidateCachedTrackRecord(rec *CachedTrack, expectedTitle, expectedArtist string, expectedDuration int32) bool {
	if rec == nil {
		return false
	}
	if expectedTitle != "" && rec.Title != "" {
		dur := rec.DurationSec
		if dur <= 0 {
			dur = 1
		}
		if !IsQueryMatchValid(expectedTitle, rec.Title, rec.Artist, dur) {
			return false
		}
	}
	if expectedDuration > 0 && rec.DurationSec > 0 {
		diff := expectedDuration - rec.DurationSec
		if diff < 0 {
			diff = -diff
		}
		tol := expectedDuration / 4
		if tol < 30 {
			tol = 30
		}
		if diff > tol {
			return false
		}
	}
	return true
}

// GetQueryTrackMapping retrieves a previously resolved track mapping for a normalized search query,
// validating title and duration sanity before treating it as a hit.
func (db *Database) GetQueryTrackMapping(_ context.Context, query string) (*CachedTrack, error) {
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
	if !IsQueryMatchValid(query, rec.Title, rec.Artist, rec.DurationSec) {
		return nil, nil
	}
	cp := *rec
	return &cp, nil
}

// SaveQueryTrackMapping persists a normalized search query -> videoID/metadata mapping on disk
// only when the track metadata passes query match & duration sanity checks.
func (db *Database) SaveQueryTrackMapping(_ context.Context, query, videoID, title, artist string, durationSec int32, thumbnail, platform string) error {
	key := NormalizeSearchQueryKey(query)
	vid := strings.TrimSpace(videoID)
	if db == nil || key == "" || vid == "" {
		return nil
	}
	if !IsQueryMatchValid(query, title, artist, durationSec) {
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
			if isActiveCachedTrack(rec) && artistCompatibleForTitleFallback(rec.Artist, artist) {
				return rec, "title_fallback", nil
			}
			if rec != nil && fallback == nil && artistCompatibleForTitleFallback(rec.Artist, artist) {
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
					if cand != nil && artistCompatibleForTitleFallback(cand.Artist, artist) {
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
