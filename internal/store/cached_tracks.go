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
	CreatedAt   time.Time `bson:"created_at" json:"createdAt"`
}

type fileCacheDiskPayload struct {
	Version int            `json:"version"`
	Tracks  []*CachedTrack `json:"tracks"`
}

// FileCacheIndex is a thread-safe, atomic-write JSON cache index stored on the VPS filesystem.
type FileCacheIndex struct {
	mu     sync.RWMutex
	path   string
	byKey  map[string]*CachedTrack
	byMeta map[string][]*CachedTrack
	byHash map[string][]*CachedTrack
}

// NewMemoryCacheIndex creates an in-memory cache index (used by unit tests without disk persistence).
func NewMemoryCacheIndex() *FileCacheIndex {
	return &FileCacheIndex{
		byKey:  make(map[string]*CachedTrack),
		byMeta: make(map[string][]*CachedTrack),
		byHash: make(map[string][]*CachedTrack),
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

func (idx *FileCacheIndex) rebuildSecondaryLocked() {
	idx.byMeta = make(map[string][]*CachedTrack, len(idx.byKey))
	idx.byHash = make(map[string][]*CachedTrack, len(idx.byKey))
	for _, rec := range idx.byKey {
		if rec == nil {
			continue
		}
		if rec.MetaKey != "" {
			idx.byMeta[rec.MetaKey] = append(idx.byMeta[rec.MetaKey], rec)
		}
		if rec.FileHash != "" {
			idx.byHash[rec.FileHash] = append(idx.byHash[rec.FileHash], rec)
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
		return "id:" + strings.ToLower(id)
	}
	if strings.TrimSpace(title) == "" {
		return ""
	}
	return "meta:" + TitleArtistHash(title, artist)
}

// AlternateTrackKeys returns candidate lookup keys ordered from most specific (ID) to metadata hash.
func AlternateTrackKeys(trackID, title, artist string) []string {
	var keys []string
	seen := make(map[string]struct{}, 4)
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
		add("id:" + lowerID)
		if len(lowerID) == 64 {
			add("hash:" + lowerID)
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

// FindCachedTrack checks ID-based, metadata title|artist, and hash keys in order,
// preferring active channel-backed records over stub entries.
func (db *Database) FindCachedTrack(ctx context.Context, trackID, title, artist string) (*CachedTrack, error) {
	var fallback *CachedTrack
	for _, key := range AlternateTrackKeys(trackID, title, artist) {
		rec, err := db.GetCachedTrack(ctx, key)
		if err != nil {
			return nil, err
		}
		if isActiveCachedTrack(rec) {
			return rec, nil
		}
		if rec != nil && fallback == nil {
			fallback = rec
		}
	}
	if metaKey := MetaTrackKey(title, artist); metaKey != "" {
		rec, err := db.GetCachedTrackByMetaKey(ctx, metaKey)
		if err != nil {
			return nil, err
		}
		if isActiveCachedTrack(rec) {
			return rec, nil
		}
		if rec != nil && fallback == nil {
			fallback = rec
		}
	}
	if id := strings.TrimSpace(trackID); len(id) == 64 {
		rec, err := db.GetCachedTrackByHash(ctx, strings.ToLower(id))
		if err != nil {
			return nil, err
		}
		if isActiveCachedTrack(rec) {
			return rec, nil
		}
		if rec != nil && fallback == nil {
			fallback = rec
		}
	}
	return fallback, nil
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
// preserving existing message_id/file_id/channel_id if the incoming record omits them.
func (db *Database) UpsertCachedTrack(_ context.Context, rec *CachedTrack) error {
	if db == nil || rec == nil || strings.TrimSpace(rec.TrackKey) == "" {
		return nil
	}
	idx := db.ensureCacheIndex()
	cp := normalizeCachedTrackRecord(rec)

	idx.mu.Lock()
	defer idx.mu.Unlock()

	if existing := idx.byKey[cp.TrackKey]; existing != nil {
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
	}

	idx.byKey[cp.TrackKey] = cp
	idx.rebuildSecondaryLocked()
	return idx.saveLocked()
}
