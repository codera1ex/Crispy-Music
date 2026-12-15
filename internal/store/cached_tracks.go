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
	if id := strings.TrimSpace(trackID); id != "" {
		keys = append(keys, "id:"+strings.ToLower(id))
	}
	if strings.TrimSpace(title) != "" {
		meta := "meta:" + TitleArtistHash(title, artist)
		if len(keys) == 0 || keys[0] != meta {
			keys = append(keys, meta)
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

// FindCachedTrack checks both ID-based and normalized title|artist keys in order.
func (db *Database) FindCachedTrack(ctx context.Context, trackID, title, artist string) (*CachedTrack, error) {
	for _, key := range AlternateTrackKeys(trackID, title, artist) {
		rec, err := db.GetCachedTrack(ctx, key)
		if err != nil {
			return nil, err
		}
		if rec != nil {
			return rec, nil
		}
	}
	return nil, nil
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

// UpsertCachedTrack inserts or updates a cached track record keyed by track_key.
func (db *Database) UpsertCachedTrack(ctx context.Context, rec *CachedTrack) error {
	if db == nil || rec == nil || strings.TrimSpace(rec.TrackKey) == "" {
		return nil
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}

	if db.cachedTracksDB == nil {
		cachedTrackMemMu.Lock()
		if db.cachedTrackMem == nil {
			db.cachedTrackMem = make(map[string]*CachedTrack)
		}
		cp := *rec
		db.cachedTrackMem[rec.TrackKey] = &cp
		cachedTrackMemMu.Unlock()
		return nil
	}

	filter := bson.M{"track_key": rec.TrackKey}
	update := bson.M{
		"$set": bson.M{
			"file_hash":    rec.FileHash,
			"title":        rec.Title,
			"artist":       rec.Artist,
			"duration_sec": rec.DurationSec,
			"channel_id":   rec.ChannelID,
			"message_id":   rec.MessageID,
			"file_id":      rec.FileID,
		},
		"$setOnInsert": bson.M{
			"track_key":  rec.TrackKey,
			"created_at": rec.CreatedAt,
		},
	}
	_, err := db.cachedTracksDB.UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
	return err
}
