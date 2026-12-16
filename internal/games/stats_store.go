/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const playerStatsCollectionName = "wordgrid_player_stats"

// PlayerStats tracks per-user lifetime and weekly Word Grid statistics.
type PlayerStats struct {
	UserID        int64     `bson:"user_id" json:"user_id"`
	Name          string    `bson:"name" json:"name"`
	RoundsPlayed  int       `bson:"rounds_played" json:"rounds_played"`
	RoundsWon     int       `bson:"rounds_won" json:"rounds_won"`
	TargetsFound  int       `bson:"targets_found" json:"targets_found"`
	BonusFound    int       `bson:"bonus_found" json:"bonus_found"`
	BestStreak    int       `bson:"best_streak" json:"best_streak"`
	CurrentStreak int       `bson:"current_streak" json:"current_streak"`
	WeeklyPoints  int       `bson:"weekly_points" json:"weekly_points"`
	WeekKey       string    `bson:"week_key" json:"week_key"`
	UpdatedAt     time.Time `bson:"updated_at" json:"updated_at"`
}

// StatsStore persists per-user Word Grid stats in MongoDB (or in-memory when db == nil)
// and tracks the last completed RoundSummary per chat for /scorecard.
type StatsStore struct {
	db   *mongo.Database
	coll *mongo.Collection

	memMu      sync.Mutex
	memStats   map[int64]*PlayerStats
	scorecards map[int64]*RoundSummary
}

// NewStatsStore creates a StatsStore backed by db (or in-memory if db == nil).
func NewStatsStore(db *mongo.Database) *StatsStore {
	s := &StatsStore{
		db:         db,
		memStats:   make(map[int64]*PlayerStats),
		scorecards: make(map[int64]*RoundSummary),
	}
	if db != nil {
		s.coll = db.Collection(playerStatsCollectionName)
	}
	return s
}

// EnsureIndexes creates the unique user_id index on wordgrid_player_stats.
func (s *StatsStore) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	_, err := s.coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "user_id", Value: 1}},
		Options: options.Index().SetUnique(true),
	})
	return err
}

func currentWeekKey() string {
	y, w := time.Now().UTC().ISOWeek()
	return fmt.Sprintf("%04d-W%02d", y, w)
}

// SaveLastScorecard stores the latest completed round summary for chatID in memory.
func (s *StatsStore) SaveLastScorecard(summary *RoundSummary) {
	if s == nil || summary == nil || summary.ChatID == 0 {
		return
	}
	cp := *summary
	s.memMu.Lock()
	if len(s.scorecards) > 512 {
		for k := range s.scorecards {
			if k != summary.ChatID {
				delete(s.scorecards, k)
				break
			}
		}
	}
	s.scorecards[summary.ChatID] = &cp
	s.memMu.Unlock()
}

// GetLastScorecard returns the last completed round summary for chatID, if any.
func (s *StatsStore) GetLastScorecard(chatID int64) *RoundSummary {
	if s == nil || chatID == 0 {
		return nil
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	if sc := s.scorecards[chatID]; sc != nil {
		cp := *sc
		return &cp
	}
	return nil
}

// RecordRoundResult updates lifetime and weekly stats for all participants in summary.
func (s *StatsStore) RecordRoundResult(ctx context.Context, summary *RoundSummary) {
	if s == nil || summary == nil {
		return
	}
	s.SaveLastScorecard(summary)
	if len(summary.Leaderboard) == 0 {
		return
	}

	week := currentWeekKey()
	now := time.Now().UTC()

	for idx, ps := range summary.Leaderboard {
		if ps.UserID <= 0 {
			continue
		}
		won := 0
		if idx == 0 && ps.Points > 0 {
			won = 1
		}
		bestRoundStreak := ps.BestStreak

		if s.db == nil {
			s.memMu.Lock()
			st := s.memStats[ps.UserID]
			if st == nil {
				st = &PlayerStats{UserID: ps.UserID, WeekKey: week}
				s.memStats[ps.UserID] = st
			}
			if ps.Name != "" {
				st.Name = ps.Name
			}
			st.RoundsPlayed++
			st.RoundsWon += won
			st.TargetsFound += ps.WordsFound
			st.BonusFound += ps.BonusWordsFound
			if won == 1 {
				st.CurrentStreak++
			} else {
				st.CurrentStreak = 0
			}
			if bestRoundStreak > st.BestStreak {
				st.BestStreak = bestRoundStreak
			}
			if st.CurrentStreak > st.BestStreak {
				st.BestStreak = st.CurrentStreak
			}
			if st.WeekKey != week {
				st.WeekKey = week
				st.WeeklyPoints = 0
			}
			st.WeeklyPoints += ps.Points
			st.UpdatedAt = now
			s.memMu.Unlock()
			continue
		}

		// MongoDB update: read-modify-upsert cleanly with bounded timeout.
		cur, _ := s.GetPlayerStats(ctx, ps.UserID)
		nextWeekly := ps.Points
		if cur != nil && cur.WeekKey == week {
			nextWeekly = cur.WeeklyPoints + ps.Points
		}
		nextBest := bestRoundStreak
		nextCurWinStreak := 0
		if cur != nil {
			if cur.BestStreak > nextBest {
				nextBest = cur.BestStreak
			}
			if won == 1 {
				nextCurWinStreak = cur.CurrentStreak + 1
			}
		} else if won == 1 {
			nextCurWinStreak = 1
		}
		if nextCurWinStreak > nextBest {
			nextBest = nextCurWinStreak
		}

		update := bson.M{
			"$set": bson.M{
				"user_id":        ps.UserID,
				"name":           ps.Name,
				"best_streak":    nextBest,
				"current_streak": nextCurWinStreak,
				"weekly_points":  nextWeekly,
				"week_key":       week,
				"updated_at":     now,
			},
			"$inc": bson.M{
				"rounds_played": 1,
				"rounds_won":    won,
				"targets_found": ps.WordsFound,
				"bonus_found":   ps.BonusWordsFound,
			},
		}
		if _, err := s.coll.UpdateOne(ctx, bson.M{"user_id": ps.UserID}, update, options.UpdateOne().SetUpsert(true)); err != nil {
			slog.Warn("[WordGrid][Stats] Failed to update player stats", "user_id", ps.UserID, "error", err)
		}
	}
}

// GetPlayerStats returns lifetime and weekly stats for userID.
func (s *StatsStore) GetPlayerStats(ctx context.Context, userID int64) (*PlayerStats, error) {
	if s == nil || userID <= 0 {
		return nil, errors.New("invalid user id")
	}
	week := currentWeekKey()
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		st := s.memStats[userID]
		if st == nil {
			return &PlayerStats{UserID: userID, WeekKey: week}, nil
		}
		cp := *st
		if cp.WeekKey != week {
			cp.WeeklyPoints = 0
			cp.WeekKey = week
		}
		return &cp, nil
	}

	var st PlayerStats
	err := s.coll.FindOne(ctx, bson.M{"user_id": userID}).Decode(&st)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return &PlayerStats{UserID: userID, WeekKey: week}, nil
	}
	if err != nil {
		return nil, err
	}
	if st.WeekKey != week {
		st.WeeklyPoints = 0
		st.WeekKey = week
	}
	return &st, nil
}
