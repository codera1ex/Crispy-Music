/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/config"
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Database encapsulates the MongoDB connection, database, collections, and caches.
type Database struct {
	client     *mongo.Client
	DB         *mongo.Database
	chatDB     *mongo.Collection
	userDB     *mongo.Collection
	playlistDB *mongo.Collection
	authDB     *mongo.Collection
	langDB     *mongo.Collection
	cacheDB    *mongo.Collection
	cacheIndex *FileCacheIndex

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

	slog.Info("[DB] The database connection has been successfully established.")
	return nil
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
