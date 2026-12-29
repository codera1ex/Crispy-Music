/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"context"
	"fmt"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Database encapsulates the MongoDB connection, database, collections, and caches.
type Database struct {
	client             *mongo.Client
	DB                 *mongo.Database
	chatDB             *mongo.Collection
	userDB             *mongo.Collection
	playlistDB         *mongo.Collection
	authDB             *mongo.Collection
	langDB             *mongo.Collection
	cacheDB            *mongo.Collection
	auditDB            *mongo.Collection
	cacheIndex         *FileCacheIndex
	directoryBotID     atomic.Int64
	directoryUncertain sync.Map // observed event ID -> last unacknowledged event time (int32); aggregate-only

	chatCache     *room.Cache[*Chats]
	userCache     *room.Cache[*Users]
	authCache     *room.Cache[[]int64]
	langCache     *room.Cache[string]
	loggerCache   *room.Cache[bool]
	forceSubCache *room.Cache[*ForceSubSettings]
	blChatsCache  *room.Cache[[]int64]
	blUsersCache  *room.Cache[[]int64]
}

// Instance is the global singleton for the database.
var Instance *Database

// SetTestDatabase sets a test instance for testing.
func SetTestDatabase(c *room.Cache[*Chats]) func() {
	prev := Instance
	Instance = &Database{
		chatCache:  c,
		langCache:  room.NewCache[string](20 * time.Minute),
		cacheIndex: NewMemoryCacheIndex(),
	}
	return func() { Instance = prev }
}

// InitDatabase initializes the database connection and sets up the global instance.
func InitDatabase() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	opts := options.Client().ApplyURI(config.MongoUri).
		SetMinPoolSize(10).
		SetMaxConnecting(10).
		SetMaxConnIdleTime(10 * time.Minute).
		SetConnectTimeout(20 * time.Second)

	client, err := mongo.Connect(opts)
	if err != nil {
		return err
	}

	cacheIdx, idxErr := LoadFileCacheIndex(config.CacheIndexPath)
	if idxErr != nil {
		slog.Warn("[CacheIndex] Failed loading VPS file cache index; starting fresh", "path", config.CacheIndexPath, "error", idxErr)
	}

	db := client.Database(config.DbName)
	Instance = &Database{
		client:     client,
		DB:         db,
		chatDB:     db.Collection("chats"),
		userDB:     db.Collection("users"),
		playlistDB: db.Collection("playlists"),
		authDB:     db.Collection("auth"),
		langDB:     db.Collection("lang"),
		cacheDB:    db.Collection("cache"),
		auditDB:    db.Collection("admin_audit_logs"),
		cacheIndex: cacheIdx,

		chatCache:     room.NewCache[*Chats](20 * time.Minute),
		userCache:     room.NewCache[*Users](20 * time.Minute),
		authCache:     room.NewCache[[]int64](20 * time.Minute),
		langCache:     room.NewCache[string](20 * time.Minute),
		loggerCache:   room.NewCache[bool](20 * time.Minute),
		forceSubCache: room.NewCache[*ForceSubSettings](20 * time.Minute),
		blChatsCache:  room.NewCache[[]int64](20 * time.Minute),
		blUsersCache:  room.NewCache[[]int64](20 * time.Minute),
	}

	if err := client.Ping(ctx, nil); err != nil {
		return fmt.Errorf("failed to ping database: %w", err)
	}

	idxCtx, idxCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer idxCancel()
	if err := Instance.EnsureIndexes(idxCtx); err != nil {
		slog.Warn("[DB] Failed to ensure MongoDB indexes", "error", err)
	}

	slog.Info("[DB] The database connection has been successfully established.")
	return nil
}

// EnsureIndexes idempotently creates indexes needed for fast admin queries and lookups.
func (db *Database) EnsureIndexes(ctx context.Context) error {
	if db == nil {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = db.ctx()
		defer cancel()
	}

	if db.playlistDB != nil {
		if _, err := db.playlistDB.Indexes().CreateOne(ctx, mongo.IndexModel{Keys: bson.D{{Key: "user_id", Value: 1}}}); err != nil {
			return fmt.Errorf("playlist owner index: %w", err)
		}
	}
	if db.userDB != nil {
		if _, err := db.userDB.Indexes().CreateOne(ctx, mongo.IndexModel{
			Keys:    bson.D{{Key: "user_id", Value: 1}},
			Options: options.Index().SetSparse(true),
		}); err != nil {
			return fmt.Errorf("users index: %w", err)
		}
	}

	if db.chatDB != nil {
		if _, err := db.chatDB.Indexes().CreateMany(ctx, []mongo.IndexModel{
			{Keys: bson.D{{Key: "chat_enabled", Value: 1}}},
			{
				Keys:    bson.D{{Key: "webapp_chat_instance", Value: 1}},
				Options: options.Index().SetSparse(true),
			},
		}); err != nil {
			return fmt.Errorf("chats indexes: %w", err)
		}
	}

	if db.auditDB != nil {
		if _, err := db.auditDB.Indexes().CreateMany(ctx, []mongo.IndexModel{
			{Keys: bson.D{{Key: "ts", Value: -1}}},
			{Keys: bson.D{{Key: "actor_id", Value: 1}, {Key: "ts", Value: -1}}},
			{Keys: bson.D{{Key: "action", Value: 1}, {Key: "ts", Value: -1}}},
		}); err != nil {
			return fmt.Errorf("audit indexes: %w", err)
		}
	}

	return nil
}

type DirectoryCounts struct {
	RawUsers, RawGroups, ValidUsers, ValidGroups int64
	ActiveUsers, InactiveUsers, UnknownUsers     int64
	ActiveGroups, InactiveGroups, UnknownGroups  int64
}

// Counts raw documents and normalized unique IDs separately. Presence does not imply consent.
func (db *Database) CountDirectory(ctx context.Context) (DirectoryCounts, error) {
	var out DirectoryCounts
	if db == nil || db.userDB == nil || db.chatDB == nil {
		return out, fmt.Errorf("directory unavailable")
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = db.ctx()
		defer cancel()
	}
	var err error
	if out.RawUsers, err = db.userDB.CountDocuments(ctx, bson.M{}); err != nil {
		return out, err
	}
	if out.RawGroups, err = db.chatDB.CountDocuments(ctx, bson.M{}); err != nil {
		return out, err
	}
	u, err := db.directoryUsers(ctx, false)
	if err != nil {
		return out, err
	}
	g, err := db.directoryChats(ctx, false)
	if err != nil {
		return out, err
	}
	out.ValidUsers = int64(len(u))
	out.ValidGroups = int64(len(g))
	records, err := db.membershipStates(ctx)
	if err != nil {
		return out, err
	}
	states := db.membershipCountStates(records)
	applyMembershipCounts(&out, u, g, states)
	return out, nil
}
func (db *Database) CountUsersAndGroups(ctx context.Context) (int64, int64, error) {
	d, err := db.CountDirectory(ctx)
	return d.ValidUsers, d.ValidGroups, err
}

// ListChatsPaginated returns a paginated slice of group chats from MongoDB with optional ID search.
func (db *Database) ListChatsPaginated(ctx context.Context, page, limit int64, query string) ([]Chats, int64, error) {
	if db == nil || db.chatDB == nil {
		return nil, 0, nil
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = db.ctx()
		defer cancel()
	}

	filter := bson.M{"_id": bson.M{"$lt": 0}}
	if q := strings.TrimSpace(query); q != "" {
		if id, parseErr := strconv.ParseInt(q, 10, 64); parseErr == nil {
			filter["_id"] = id
		} else {
			// Match stringified _id prefix/substring using $expr + $toString when query is non-numeric or partial
			filter["$expr"] = bson.M{
				"$regexMatch": bson.M{
					"input": bson.M{"$toString": "$_id"},
					"regex": q,
				},
			}
		}
	}

	total, err := db.chatDB.CountDocuments(ctx, filter)
	if err != nil {
		return nil, 0, err
	}

	skip := (page - 1) * limit
	findOpts := options.Find().
		SetSort(bson.D{{Key: "_id", Value: -1}}).
		SetSkip(skip).
		SetLimit(limit)

	cursor, err := db.chatDB.Find(ctx, filter, findOpts)
	if err != nil {
		return nil, 0, err
	}
	defer func(c *mongo.Cursor, parent context.Context) {
		cCtx, cCancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
		defer cCancel()
		if closeErr := c.Close(cCtx); closeErr != nil {
			slog.Warn("[DB] Failed closing paginated chats cursor", "error", closeErr)
		}
	}(cursor, ctx)

	var items []Chats
	if err := cursor.All(ctx, &items); err != nil {
		return nil, 0, err
	}
	return items, total, nil
}

func toKey(id int64) string {
	return strconv.FormatInt(id, 10)
}

// Close gracefully closes the database connection.
func (db *Database) Close() error {
	ctx, cancel := db.ctx()
	defer cancel()

	slog.Info("[DB] Closing the database connection...")
	return db.client.Disconnect(ctx)
}

func (db *Database) ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}
