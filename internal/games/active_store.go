/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"context"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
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
	db   *mongo.Database
	coll *mongo.Collection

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
	return err
}

// UpsertSnapshot saves or updates an active round snapshot.
func (s *ActiveGameStore) UpsertSnapshot(ctx context.Context, snap ActiveGameSnapshot) error {
	if s == nil || snap.ChatID == 0 {
		return nil
	}
	if s.db == nil {
		s.memMu.Lock()
		s.mem[snap.ChatID] = snap
		s.memMu.Unlock()
		return nil
	}
	_, err := s.coll.ReplaceOne(
		ctx,
		bson.M{"chat_id": snap.ChatID},
		snap,
		options.Replace().SetUpsert(true),
	)
	if err != nil {
		slog.Warn("[WordGrid][Persist] UpsertSnapshot failed", "chat_id", snap.ChatID, "error", err)
	}
	return err
}

// DeleteSnapshot removes the persisted snapshot for chatID.
func (s *ActiveGameStore) DeleteSnapshot(ctx context.Context, chatID int64) error {
	if s == nil || chatID == 0 {
		return nil
	}
	if s.db == nil {
		s.memMu.Lock()
		delete(s.mem, chatID)
		s.memMu.Unlock()
		return nil
	}
	_, err := s.coll.DeleteOne(ctx, bson.M{"chat_id": chatID})
	if err != nil {
		slog.Warn("[WordGrid][Persist] DeleteSnapshot failed", "chat_id", chatID, "error", err)
	}
	return err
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
			out = append(out, snap)
		}
		return out, nil
	}
	cur, err := s.coll.Find(ctx, bson.M{})
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)
	var out []ActiveGameSnapshot
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}
