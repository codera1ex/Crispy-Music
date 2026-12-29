/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const activeGamesCollectionName = "wordgrid_active_games"

// IsPersistEnabled returns whether active round snapshot persistence is enabled (default true).
func IsPersistEnabled() bool {
	raw := strings.TrimSpace(os.Getenv("WORDGRID_PERSIST_ENABLED"))
	if raw == "" {
		return true
	}
	b, err := strconv.ParseBool(raw)
	if err != nil {
		return true
	}
	return b
}

// ActiveGameSnapshot is the persisted MongoDB document for an in-progress Word Grid round.
type ActiveGameSnapshot struct {
	RoundEpoch        int64         `bson:"round_epoch"`
	Revision          uint64        `bson:"revision"`
	Terminal          bool          `bson:"terminal"`
	GameID            string        `bson:"game_id"`
	ChatID            int64         `bson:"chat_id"`
	BoardMessageID    int64         `bson:"board_message_id"`
	BoardIsText       bool          `bson:"board_is_text"`
	StartedBy         int64         `bson:"started_by"`
	MemberCount       int           `bson:"member_count"`
	Difficulty        string        `bson:"difficulty"`
	GridDim           int           `bson:"grid_dim,omitempty"`
	Grid              []string      `bson:"grid"`
	TargetWords       []PlacedWord  `bson:"target_words"`
	TargetOrder       []string      `bson:"target_order"`
	BonusWords        []PlacedWord  `bson:"bonus_words"`
	BonusOrder        []string      `bson:"bonus_order"`
	TargetsFoundCount int           `bson:"targets_found_count"`
	BonusFoundCount   int           `bson:"bonus_found_count"`
	LastScorerID      int64         `bson:"last_scorer_id"`
	CurrentStreak     int           `bson:"current_streak"`
	FinalMinuteClue   bool          `bson:"final_minute_clue"`
	Scores            []PlayerScore `bson:"scores"`
	PlayerHints       map[int64]int `bson:"player_hints,omitempty"`
	EditSeq           uint64        `bson:"edit_seq"`
	Category          string        `bson:"category"`
	StartedAt         time.Time     `bson:"started_at"`
	Deadline          time.Time     `bson:"deadline"`
	ExpiresAt         time.Time     `bson:"expires_at"`
}

// ActiveGameStore persists active Word Grid rounds in MongoDB (or in-memory when db == nil).
type ActiveGameStore struct {
	db    *mongo.Database
	coll  *mongo.Collection
	ready atomic.Bool

	memMu sync.Mutex
	mem   map[int64]ActiveGameSnapshot
}

// NewActiveGameStore constructs an ActiveGameStore backed by db (or in-memory if db == nil).
func NewActiveGameStore(db *mongo.Database) *ActiveGameStore {
	s := &ActiveGameStore{
		db:  db,
		mem: make(map[int64]ActiveGameSnapshot),
	}
	if db != nil {
		s.coll = db.Collection(activeGamesCollectionName)
	}
	return s
}

// EnsureIndexes creates the unique chat_id index and TTL index on expires_at.
func (s *ActiveGameStore) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.coll.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{
			Keys:    bson.D{{Key: "chat_id", Value: 1}},
			Options: options.Index().SetUnique(true),
		},
		{
			Keys:    bson.D{{Key: "expires_at", Value: 1}},
			Options: options.Index().SetExpireAfterSeconds(0),
		},
	})
	if err == nil {
		s.ready.Store(true)
	}
	return err
}

// normalizeLegacySnapshot retains original start identity when restoring old records.
func normalizeLegacySnapshot(snap ActiveGameSnapshot) ActiveGameSnapshot {
	if snap.RoundEpoch == 0 {
		snap.RoundEpoch = snap.StartedAt.UnixNano()
	}
	return snap
}
func newerSnapshot(next, old ActiveGameSnapshot) bool {
	old = normalizeLegacySnapshot(old)
	next = normalizeLegacySnapshot(next)
	if next.GameID == old.GameID {
		return !old.Terminal && (next.Terminal || next.Revision > old.Revision)
	}
	return next.RoundEpoch > old.RoundEpoch
}

// UpsertSnapshot atomically orders per-chat writes; a terminal tombstone
// blocks late callbacks for a completed round. Stale writes are no-ops.
func (s *ActiveGameStore) UpsertSnapshot(ctx context.Context, snap ActiveGameSnapshot) error {
	if s == nil || snap.ChatID == 0 {
		return nil
	}
	if snap.GameID == "" {
		return errors.New("round identity missing")
	}
	snap = normalizeLegacySnapshot(snap)
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		old, ok := s.mem[snap.ChatID]
		if !ok || newerSnapshot(snap, old) {
			s.mem[snap.ChatID] = snap
		}
		return nil
	}
	if !s.ready.Load() {
		return errors.New("snapshot unique index not verified")
	}
	// Query always binds the chat. An existing newer row cannot be overwritten:
	// the unique chat_id index rejects that stale upsert.
	same := bson.M{"game_id": snap.GameID, "terminal": bson.M{"$ne": true}}
	if !snap.Terminal {
		same["$or"] = bson.A{bson.M{"revision": bson.M{"$lt": snap.Revision}}, bson.M{"revision": bson.M{"$exists": false}}}
	}
	newer := bson.M{"game_id": bson.M{"$ne": snap.GameID}, "round_epoch": bson.M{"$lt": snap.RoundEpoch}}
	legacy := bson.M{"game_id": bson.M{"$ne": snap.GameID}, "round_epoch": bson.M{"$exists": false}, "started_at": bson.M{"$lt": snap.StartedAt}}
	filter := bson.M{"chat_id": snap.ChatID, "$or": bson.A{same, newer, legacy}}
	_, err := s.coll.ReplaceOne(ctx, filter, snap, options.Replace().SetUpsert(true))
	if mongo.IsDuplicateKeyError(err) {
		res, updateErr := s.coll.ReplaceOne(ctx, filter, snap)
		if updateErr != nil {
			return updateErr
		}
		if res.MatchedCount == 1 {
			return nil
		}
		var old ActiveGameSnapshot
		if getErr := s.coll.FindOne(ctx, bson.M{"chat_id": snap.ChatID}).Decode(&old); getErr != nil {
			return getErr
		}
		if newerSnapshot(snap, old) {
			return errors.New("snapshot write conflict not confirmed")
		}
		return nil
	}
	if err != nil {
		slog.Warn("[WordGrid][Persist] UpsertSnapshot failed", "chat_id", snap.ChatID, "error", err)
	}
	return err
}

// DeleteSnapshot is an identity-bound terminal record, not a chat-wide delete.
func (s *ActiveGameStore) DeleteSnapshot(ctx context.Context, snap ActiveGameSnapshot) error {
	snap.Terminal = true
	snap.ExpiresAt = time.Now().Add(24 * time.Hour)
	return s.UpsertSnapshot(ctx, snap)
}

// LoadAllSnapshots returns all persisted active round snapshots.
func (s *ActiveGameStore) LoadAllSnapshots(ctx context.Context) ([]ActiveGameSnapshot, error) {
	if s == nil {
		return nil, nil
	}
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		out := make([]ActiveGameSnapshot, 0, len(s.mem))
		for _, snap := range s.mem {
			if !snap.Terminal {
				out = append(out, normalizeLegacySnapshot(snap))
			}
		}
		return out, nil
	}
	cur, err := s.coll.Find(ctx, bson.M{"terminal": bson.M{"$ne": true}})
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var out []ActiveGameSnapshot
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	for i := range out {
		out[i] = normalizeLegacySnapshot(out[i])
	}
	return out, nil
}
