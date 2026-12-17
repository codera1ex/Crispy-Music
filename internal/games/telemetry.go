/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const dailyMetricsCollectionName = "wordgrid_daily_metrics"

const (
	EventGroupAdded     = "group_added"
	EventRoundStarted   = "round_started"
	EventRoundFinished  = "round_finished"
	EventCoinsMinted    = "coins_minted"
	EventCoinsSpent     = "coins_spent"
	EventDailyCompleted = "daily_completed"
	EventDuelFinished   = "duel_finished"
)

// TelemetryTracker emits structured Word Grid event logs and persists daily counters in MongoDB.
type TelemetryTracker struct {
	db   *mongo.Database
	coll *mongo.Collection

	memMu sync.Mutex
	mem   map[string]map[string]int64 // date -> event -> count
}

// NewTelemetryTracker creates a TelemetryTracker backed by db (or in-memory if db == nil).
func NewTelemetryTracker(db *mongo.Database) *TelemetryTracker {
	t := &TelemetryTracker{
		db:  db,
		mem: make(map[string]map[string]int64),
	}
	if db != nil {
		t.coll = db.Collection(dailyMetricsCollectionName)
	}
	return t
}

// EnsureIndexes creates the unique date index on wordgrid_daily_metrics.
func (t *TelemetryTracker) EnsureIndexes(ctx context.Context) error {
	if t == nil || t.db == nil {
		return nil
	}
	_, err := t.coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "date", Value: 1}},
		Options: options.Index().SetUnique(true),
	})
	return err
}

// Emit logs a structured [WGEvent] and increments the daily counter asynchronously.
func (t *TelemetryTracker) Emit(event string, chatID, userID, amount int64) {
	if event == "" {
		return
	}
	date := time.Now().UTC().Format("2006-01-02")
	slog.Info("[WGEvent]",
		"event", event,
		"chat_id", chatID,
		"user_id", userID,
		"amount", amount,
		"date", date,
	)

	if t == nil {
		return
	}
	incVal := amount
	if incVal <= 0 {
		incVal = 1
	}

	if t.db == nil {
		t.memMu.Lock()
		if t.mem[date] == nil {
			t.mem[date] = make(map[string]int64)
		}
		t.mem[date][event] += incVal
		t.memMu.Unlock()
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err := t.coll.UpdateOne(
			ctx,
			bson.M{"date": date},
			bson.M{
				"$inc": bson.M{"events." + event: incVal},
				"$set": bson.M{"updated_at": time.Now().UTC()},
			},
			options.UpdateOne().SetUpsert(true),
		)
		if err != nil {
			slog.Warn("[WGEvent] Failed to increment daily metric", "event", event, "error", err)
		}
	}()
}

// GetDailyCount returns the in-memory or MongoDB counter for date ("YYYY-MM-DD") and event.
func (t *TelemetryTracker) GetDailyCount(ctx context.Context, date, event string) int64 {
	if t == nil {
		return 0
	}
	if t.db == nil {
		t.memMu.Lock()
		defer t.memMu.Unlock()
		if m := t.mem[date]; m != nil {
			return m[event]
		}
		return 0
	}
	var doc struct {
		Events map[string]int64 `bson:"events"`
	}
	if err := t.coll.FindOne(ctx, bson.M{"date": date}).Decode(&doc); err != nil {
		return 0
	}
	return doc.Events[event]
}
