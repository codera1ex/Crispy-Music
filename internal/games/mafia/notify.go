/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package mafia

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const notifyCollection = "mafia_notify_subs"

// NotifyStore persists per-group "Notify Me for Next Game" subscriptions.
type NotifyStore interface {
	EnsureIndexes(ctx context.Context) error
	Subscribe(ctx context.Context, chatID, userID int64) error
	Unsubscribe(ctx context.Context, chatID, userID int64) error
	PopSubscribers(ctx context.Context, chatID int64) ([]int64, error)
}

type notifySubDoc struct {
	ID         bson.ObjectID `bson:"_id"`
	ChatID     int64         `bson:"chat_id"`
	UserID     int64         `bson:"user_id"`
	Generation string        `bson:"generation"`
	CreatedAt  time.Time     `bson:"created_at"`
}

// MongoNotifyStore implements NotifyStore backed by MongoDB (with in-memory fallback when db == nil).
type MongoNotifyStore struct {
	db   *mongo.Database
	coll *mongo.Collection

	memMu sync.Mutex
	mem   map[int64]map[int64]struct{}
}

// NewNotifyStore creates a MongoNotifyStore (or in-memory store when db is nil).
func NewNotifyStore(db *mongo.Database) *MongoNotifyStore {
	s := &MongoNotifyStore{
		db:  db,
		mem: make(map[int64]map[int64]struct{}),
	}
	if db != nil {
		s.coll = db.Collection(notifyCollection)
	}
	return s
}

// EnsureIndexes creates a unique compound index on (chat_id, user_id).
func (s *MongoNotifyStore) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	idx := mongo.IndexModel{
		Keys: bson.D{
			{Key: "chat_id", Value: 1},
			{Key: "user_id", Value: 1},
		},
		Options: options.Index().SetUnique(true),
	}
	if _, err := s.coll.Indexes().CreateOne(ctx, idx); err != nil {
		return fmt.Errorf("mafia_notify_subs index: %w", err)
	}
	return nil
}

// Subscribe opts userID into a one-shot notification for the next game in chatID.
func (s *MongoNotifyStore) Subscribe(ctx context.Context, chatID, userID int64) error {
	if s == nil || chatID == 0 || userID <= 0 {
		return nil
	}
	if s.db == nil {
		s.memMu.Lock()
		if s.mem[chatID] == nil {
			s.mem[chatID] = make(map[int64]struct{})
		}
		s.mem[chatID][userID] = struct{}{}
		s.memMu.Unlock()
		return nil
	}
	_, err := s.coll.UpdateOne(
		ctx,
		bson.M{"chat_id": chatID, "user_id": userID},
		bson.M{
			"$set": bson.M{
				"created_at": time.Now().UTC(),
				"generation": bson.NewObjectID().Hex(),
			},
			"$setOnInsert": bson.M{
				"chat_id": chatID,
				"user_id": userID,
			},
		},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

// Unsubscribe removes userID's notification subscription for chatID.
func (s *MongoNotifyStore) Unsubscribe(ctx context.Context, chatID, userID int64) error {
	if s == nil || chatID == 0 || userID <= 0 {
		return nil
	}
	if s.db == nil {
		s.memMu.Lock()
		if m := s.mem[chatID]; m != nil {
			delete(m, userID)
		}
		s.memMu.Unlock()
		return nil
	}
	_, err := s.coll.DeleteOne(ctx, bson.M{"chat_id": chatID, "user_id": userID})
	return err
}

// PopSubscribers returns and clears all opted-in user IDs for chatID.
func (s *MongoNotifyStore) PopSubscribers(ctx context.Context, chatID int64) ([]int64, error) {
	if s == nil || chatID == 0 {
		return nil, nil
	}
	if s.db == nil {
		s.memMu.Lock()
		m := s.mem[chatID]
		delete(s.mem, chatID)
		s.memMu.Unlock()
		if len(m) == 0 {
			return nil, nil
		}
		out := make([]int64, 0, len(m))
		for uid := range m {
			out = append(out, uid)
		}
		return out, nil
	}

	return popNotifyDocs(ctx, chatID,
		func(ctx context.Context, chatID int64) ([]notifySubDoc, error) {
			cur, err := s.coll.Find(ctx, bson.M{"chat_id": chatID})
			if err != nil {
				return nil, err
			}
			var docs []notifySubDoc
			allErr := cur.All(ctx, &docs)
			closeErr := cur.Close(ctx)
			if allErr != nil {
				return nil, allErr
			}
			if closeErr != nil {
				return nil, closeErr
			}
			return docs, nil
		},
		func(ctx context.Context, chatID int64, docs []notifySubDoc) error {
			_, err := s.coll.DeleteMany(ctx, notifyDeleteFilter(chatID, docs))
			return err
		},
	)
}

type notifyFindFunc func(context.Context, int64) ([]notifySubDoc, error)
type notifyDeleteFunc func(context.Context, int64, []notifySubDoc) error

func popNotifyDocs(ctx context.Context, chatID int64, find notifyFindFunc, deleteRows notifyDeleteFunc) ([]int64, error) {
	docs, err := find(ctx, chatID)
	if err != nil {
		return nil, err
	}
	if len(docs) == 0 {
		return nil, nil
	}
	if err := deleteRows(ctx, chatID, docs); err != nil {
		return nil, err
	}
	out := make([]int64, 0, len(docs))
	for _, d := range docs {
		if d.UserID > 0 {
			out = append(out, d.UserID)
		}
	}
	return out, nil
}

func notifyDeleteFilter(chatID int64, docs []notifySubDoc) bson.M {
	rows := make(bson.A, 0, len(docs))
	for _, d := range docs {
		row := bson.M{"_id": d.ID}
		if d.Generation == "" {
			row["generation"] = bson.M{"$exists": false}
		} else {
			row["generation"] = d.Generation
		}
		rows = append(rows, row)
	}
	return bson.M{"chat_id": chatID, "$or": rows}
}
