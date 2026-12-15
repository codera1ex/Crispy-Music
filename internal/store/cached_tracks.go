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
	"errors"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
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

var cachedTrackMemMu sync.RWMutex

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

// EnsureCachedTracksIndexes creates the unique track_key index and file_hash index on cached_tracks.
func (db *Database) EnsureCachedTracksIndexes(ctx context.Context) error {
	if db == nil || db.cachedTracksDB == nil {
		return nil
	}
	models := []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "track_key", Value: 1}},
			Options: options.Index().SetUnique(true),
		},
		{
			Keys: bson.D{{Key: "file_hash", Value: 1}},
		},
		{
			Keys: bson.D{{Key: "meta_key", Value: 1}},
		},
	}
	_, err := db.cachedTracksDB.Indexes().CreateMany(ctx, models)
	return err
}

// GetCachedTrack retrieves a cached track entry by exact normalized track_key.
func (db *Database) GetCachedTrack(ctx context.Context, trackKey string) (*CachedTrack, error) {
	if db == nil || strings.TrimSpace(trackKey) == "" {
		return nil, nil
	}
	if db.cachedTracksDB == nil {
		cachedTrackMemMu.RLock()
		rec := db.cachedTrackMem[trackKey]
		cachedTrackMemMu.RUnlock()
		if rec == nil {
			return nil, nil
		}
		cp := *rec
		return &cp, nil
	}

	var rec CachedTrack
	err := db.cachedTracksDB.FindOne(ctx, bson.M{"track_key": trackKey}).Decode(&rec)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

func isActiveCachedTrack(rec *CachedTrack) bool {
	return rec != nil && rec.ChannelID != 0 && (rec.MessageID > 0 || rec.FileID != "")
}

// GetCachedTrackByMetaKey retrieves a cached track matching a normalized "meta:<hash>" identity.
func (db *Database) GetCachedTrackByMetaKey(ctx context.Context, metaKey string) (*CachedTrack, error) {
	if db == nil || strings.TrimSpace(metaKey) == "" {
		return nil, nil
	}
	if db.cachedTracksDB == nil {
		cachedTrackMemMu.RLock()
		defer cachedTrackMemMu.RUnlock()
		var fallback *CachedTrack
		for _, rec := range db.cachedTrackMem {
			if rec == nil {
				continue
			}
			recMeta := rec.MetaKey
			if recMeta == "" && rec.Title != "" {
				recMeta = MetaTrackKey(rec.Title, rec.Artist)
			}
			if rec.TrackKey == metaKey || recMeta == metaKey {
				if isActiveCachedTrack(rec) {
					cp := *rec
					return &cp, nil
				}
				if fallback == nil {
					cp := *rec
					fallback = &cp
				}
			}
		}
		return fallback, nil
	}

	var rec CachedTrack
	filter := bson.M{"$or": []bson.M{{"track_key": metaKey}, {"meta_key": metaKey}}}
	opts := options.FindOne().SetSort(bson.D{{Key: "message_id", Value: -1}})
	err := db.cachedTracksDB.FindOne(ctx, filter, opts).Decode(&rec)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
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
func (db *Database) GetCachedTrackByHash(ctx context.Context, fileHash string) (*CachedTrack, error) {
	if db == nil || strings.TrimSpace(fileHash) == "" {
		return nil, nil
	}
	if db.cachedTracksDB == nil {
		cachedTrackMemMu.RLock()
		defer cachedTrackMemMu.RUnlock()
		for _, rec := range db.cachedTrackMem {
			if rec != nil && rec.FileHash == fileHash {
				cp := *rec
				return &cp, nil
			}
		}
		return nil, nil
	}

	var rec CachedTrack
	err := db.cachedTracksDB.FindOne(ctx, bson.M{"file_hash": fileHash}).Decode(&rec)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &rec, nil
}

// UpsertCachedTrack inserts or updates a cached track record keyed by track_key,
// preserving existing message_id/file_id/channel_id if the incoming record omits them.
func (db *Database) UpsertCachedTrack(ctx context.Context, rec *CachedTrack) error {
	if db == nil || rec == nil || strings.TrimSpace(rec.TrackKey) == "" {
		return nil
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	if rec.MetaKey == "" && rec.Title != "" {
		rec.MetaKey = MetaTrackKey(rec.Title, rec.Artist)
	}

	if db.cachedTracksDB == nil {
		cachedTrackMemMu.Lock()
		if db.cachedTrackMem == nil {
			db.cachedTrackMem = make(map[string]*CachedTrack)
		}
		cp := *rec
		if existing := db.cachedTrackMem[rec.TrackKey]; existing != nil {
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
		}
		db.cachedTrackMem[rec.TrackKey] = &cp
		cachedTrackMemMu.Unlock()
		return nil
	}

	setFields := bson.M{}
	if rec.MetaKey != "" {
		setFields["meta_key"] = rec.MetaKey
	}
	if rec.FileHash != "" {
		setFields["file_hash"] = rec.FileHash
	}
	if rec.Title != "" {
		setFields["title"] = rec.Title
	}
	if rec.Artist != "" {
		setFields["artist"] = rec.Artist
	}
	if rec.DurationSec > 0 {
		setFields["duration_sec"] = rec.DurationSec
	}
	if rec.ChannelID != 0 {
		setFields["channel_id"] = rec.ChannelID
	}
	if rec.MessageID > 0 {
		setFields["message_id"] = rec.MessageID
	}
	if rec.FileID != "" {
		setFields["file_id"] = rec.FileID
	}

	filter := bson.M{"track_key": rec.TrackKey}
	update := bson.M{
		"$setOnInsert": bson.M{
			"track_key":  rec.TrackKey,
			"created_at": rec.CreatedAt,
		},
	}
	if len(setFields) > 0 {
		update["$set"] = setFields
	}
	_, err := db.cachedTracksDB.UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
	return err
}
