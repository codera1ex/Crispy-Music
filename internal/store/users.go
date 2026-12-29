/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Users represents a user document in the database.
type Users struct {
	ID int64 `bson:"_id"`
}

// AddUser adds a new user to the database if they do not already exist.
func (db *Database) AddUser(userID int64) error {
	if db == nil || db.userDB == nil || userID <= 0 {
		return fmt.Errorf("user directory unavailable or invalid ID")
	}
	key := toKey(userID)
	if db.userCache != nil {
		if _, ok := db.userCache.Get(key); ok {
			return nil
		}
	}

	ctx, cancel := db.ctx()
	defer cancel()

	_, err := db.userDB.UpdateOne(ctx,
		bson.M{"_id": userID},
		bson.M{"$setOnInsert": bson.M{}},
		options.UpdateOne().SetUpsert(true),
	)
	if err != nil {
		return err
	}

	if db.userCache != nil {
		db.userCache.Set(key, &Users{ID: userID})
	}
	return nil
}

// RemoveUser removes a user from the database and cache.
func (db *Database) RemoveUser(userID int64) error {
	ctx, cancel := db.ctx()
	defer cancel()

	_, err := db.userDB.DeleteOne(ctx, bson.M{"_id": userID})
	if err != nil {
		return err
	}

	db.userCache.Delete(toKey(userID))
	return nil
}

// IsUserExist checks if a user exists in the database.
func (db *Database) IsUserExist(userID int64) (bool, error) {
	key := toKey(userID)
	if _, ok := db.userCache.Get(key); ok {
		return true, nil
	}

	ctx, cancel := db.ctx()
	defer cancel()

	var user Users
	err := db.userDB.FindOne(ctx, bson.M{"_id": userID}).Decode(&user)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	} else if err != nil {
		return false, err
	}

	db.userCache.Set(key, &user)
	return true, nil
}

// DirectoryAvailable distinguishes an unavailable store from a legitimately empty list.
func (db *Database) DirectoryAvailable() bool {
	return db != nil && db.chatDB != nil && db.userDB != nil
}

// GetAllUsers retrieves a deduplicated list of all valid positive user IDs from the database.
func (db *Database) GetAllUsers() ([]int64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return db.directoryUsers(ctx, true)
}
func (db *Database) directoryUsers(ctx context.Context, refresh bool) ([]int64, error) {
	if db == nil || db.userDB == nil {
		return nil, nil
	}

	cursor, err := db.userDB.Find(ctx, bson.M{})
	if err != nil {
		return nil, err
	}
	defer func(cursor *mongo.Cursor, parent context.Context) {
		cCtx, cCancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
		defer cCancel()
		if err := cursor.Close(cCtx); err != nil {
			slog.Warn("[DB] Failed closing users cursor", "error", err)
		}
	}(cursor, ctx)

	seen := make(map[int64]struct{})
	var users []int64
	for cursor.Next(ctx) {
		var raw struct {
			RawID        any   `bson:"_id"`
			LegacyUserID int64 `bson:"user_id"`
		}
		if err := cursor.Decode(&raw); err != nil {
			return nil, fmt.Errorf("invalid user directory record: %w", err)
		}
		userID := extractEntityID(raw.RawID, raw.LegacyUserID)
		if userID <= 0 {
			continue
		}
		if _, dup := seen[userID]; dup {
			continue
		}
		seen[userID] = struct{}{}
		users = append(users, userID)
		if refresh && db.userCache != nil {
			db.userCache.Set(toKey(userID), &Users{ID: userID})
		}
	}
	if err := cursor.Err(); err != nil {
		return nil, err
	}
	slices.Sort(users)
	return users, nil
}
