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
	"sync/atomic"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	playerStatsCollectionName = "wordgrid_player_stats"
	chatStatsCollectionName   = "wordgrid_chat_stats"
)

// PlayerStats tracks per-user lifetime and weekly Word Grid statistics.
type PlayerStats struct {
	UserID         int64     `bson:"user_id" json:"user_id"`
	Name           string    `bson:"name" json:"name"`
	RoundsPlayed   int       `bson:"rounds_played" json:"rounds_played"`
	RoundsWon      int       `bson:"rounds_won" json:"rounds_won"`
	TargetsFound   int       `bson:"targets_found" json:"targets_found"`
	BonusFound     int       `bson:"bonus_found" json:"bonus_found"`
	TotalPoints    int       `bson:"total_points" json:"total_points"`
	BestStreak     int       `bson:"best_streak" json:"best_streak"`
	CurrentStreak  int       `bson:"current_streak" json:"current_streak"`
	WeeklyPoints   int       `bson:"weekly_points" json:"weekly_points"`
	WeekKey        string    `bson:"week_key" json:"week_key"`
	DailyStreak    int       `bson:"daily_streak" json:"daily_streak"`
	LastDailyDate  string    `bson:"last_daily_date,omitempty" json:"last_daily_date,omitempty"`
	DuelWins       int       `bson:"duel_wins" json:"duel_wins"`
	DuelPlayed     int       `bson:"duel_played" json:"duel_played"`
	UnlockedBadges []string  `bson:"unlocked_badges,omitempty" json:"unlocked_badges,omitempty"`
	UpdatedAt      time.Time `bson:"updated_at" json:"updated_at"`
}

// ChatPlayerStats tracks per-group lifetime and weekly Word Grid statistics.
type ChatPlayerStats struct {
	ChatID       int64     `bson:"chat_id" json:"chat_id"`
	UserID       int64     `bson:"user_id" json:"user_id"`
	Name         string    `bson:"name" json:"name"`
	RoundsPlayed int       `bson:"rounds_played" json:"rounds_played"`
	RoundsWon    int       `bson:"rounds_won" json:"rounds_won"`
	TargetsFound int       `bson:"targets_found" json:"targets_found"`
	BonusFound   int       `bson:"bonus_found" json:"bonus_found"`
	TotalPoints  int       `bson:"total_points" json:"total_points"`
	BestStreak   int       `bson:"best_streak" json:"best_streak"`
	WeeklyPoints int       `bson:"weekly_points" json:"weekly_points"`
	WeekKey      string    `bson:"week_key" json:"week_key"`
	UpdatedAt    time.Time `bson:"updated_at" json:"updated_at"`
}

// StatsStore persists per-user Word Grid stats in MongoDB (or in-memory when db == nil)
// and tracks the last completed RoundSummary per chat for /scorecard.
type StatsStore struct {
	db       *mongo.Database
	coll     *mongo.Collection
	chatColl *mongo.Collection

	nowFn           func() time.Time
	memMu           sync.Mutex
	memStats        map[int64]*PlayerStats
	memChatStats    map[int64]map[int64]*ChatPlayerStats
	scorecards      map[int64]*RoundSummary
	dailyApplied    map[string]bool
	dailyIndexReady atomic.Bool
}

// NewStatsStore creates a StatsStore backed by db (or in-memory if db == nil).
func NewStatsStore(db *mongo.Database) *StatsStore {
	s := &StatsStore{
		db:           db,
		nowFn:        time.Now,
		memStats:     make(map[int64]*PlayerStats),
		memChatStats: make(map[int64]map[int64]*ChatPlayerStats),
		scorecards:   make(map[int64]*RoundSummary),
		dailyApplied: make(map[string]bool),
	}
	if db != nil {
		s.coll = db.Collection(playerStatsCollectionName)
		s.chatColl = db.Collection(chatStatsCollectionName)
	}
	return s
}

// SetNowFuncForTest overrides the clock for deterministic weekly rollover tests.
func (s *StatsStore) SetNowFuncForTest(fn func() time.Time) {
	if s == nil || fn == nil {
		return
	}
	s.memMu.Lock()
	s.nowFn = fn
	s.memMu.Unlock()
}

// EnsureIndexes creates the unique user_id index on wordgrid_player_stats and {chat_id, user_id} on wordgrid_chat_stats.
func (s *StatsStore) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	if _, err := s.coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "user_id", Value: 1}},
		Options: options.Index().SetUnique(true),
	}); err != nil {
		return err
	}
	if s.chatColl != nil {
		if _, err := s.chatColl.Indexes().CreateOne(ctx, mongo.IndexModel{
			Keys:    bson.D{{Key: "chat_id", Value: 1}, {Key: "user_id", Value: 1}},
			Options: options.Index().SetUnique(true),
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *StatsStore) currentWeekKey() string {
	now := time.Now()
	if s != nil {
		s.memMu.Lock()
		if s.nowFn != nil {
			now = s.nowFn()
		}
		s.memMu.Unlock()
	}
	y, w := now.UTC().ISOWeek()
	return fmt.Sprintf("%04d-W%02d", y, w)
}

func WeekKeyAt(t time.Time) string {
	y, w := t.UTC().ISOWeek()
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
	_ = s.RecordRoundSummary(ctx, summary)
}

// RecordRoundSummary updates global + per-chat stats, checks badges, and returns newly unlocked badges per user.
func (s *StatsStore) RecordRoundSummary(ctx context.Context, summary *RoundSummary) map[int64][]BadgeDefinition {
	if s == nil || summary == nil {
		return nil
	}
	s.SaveLastScorecard(summary)
	if len(summary.Leaderboard) == 0 {
		return nil
	}

	week := s.currentWeekKey()
	now := time.Now().UTC()
	unlockedByUser := make(map[int64][]BadgeDefinition)
	allSolved := summary.TotalTargets > 0 && summary.TargetsFound >= summary.TotalTargets
	roundFinishedNaturally := allSolved || summary.TimedOut
	solveSec := int(summary.RoundDuration.Seconds())

	for idx, ps := range summary.Leaderboard {
		if ps.UserID <= 0 {
			continue
		}
		won := 0
		if roundFinishedNaturally && idx == 0 && ps.Points > 0 {
			won = 1
		}
		playedInc := 0
		if roundFinishedNaturally {
			playedInc = 1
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
			st.RoundsPlayed += playedInc
			st.RoundsWon += won
			st.TargetsFound += ps.WordsFound
			st.BonusFound += ps.BonusWordsFound
			st.TotalPoints += ps.Points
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

			newBadges := EvaluateNewBadges(st, BadgeEvalContext{
				RoundCompleted:    roundFinishedNaturally,
				RoundBestStreak:   bestRoundStreak,
				RoundSolveSeconds: solveSec,
				AllTargetsSolved:  allSolved && (idx == 0 || len(summary.Leaderboard) == 1),
			})
			for _, b := range newBadges {
				st.UnlockedBadges = append(st.UnlockedBadges, b.ID)
			}

			if summary.ChatID != 0 {
				chatMap := s.memChatStats[summary.ChatID]
				if chatMap == nil {
					chatMap = make(map[int64]*ChatPlayerStats)
					s.memChatStats[summary.ChatID] = chatMap
				}
				cs := chatMap[ps.UserID]
				if cs == nil {
					cs = &ChatPlayerStats{ChatID: summary.ChatID, UserID: ps.UserID, WeekKey: week}
					chatMap[ps.UserID] = cs
				}
				if ps.Name != "" {
					cs.Name = ps.Name
				}
				cs.RoundsPlayed += playedInc
				cs.RoundsWon += won
				cs.TargetsFound += ps.WordsFound
				cs.BonusFound += ps.BonusWordsFound
				cs.TotalPoints += ps.Points
				if bestRoundStreak > cs.BestStreak {
					cs.BestStreak = bestRoundStreak
				}
				if cs.WeekKey != week {
					cs.WeekKey = week
					cs.WeeklyPoints = 0
				}
				cs.WeeklyPoints += ps.Points
				cs.UpdatedAt = now
			}
			s.memMu.Unlock()

			if len(newBadges) > 0 {
				unlockedByUser[ps.UserID] = newBadges
			}
			continue
		}

		// Atomic MongoDB aggregation-pipeline update for global player stats (no read-modify-write race).
		cur, _ := s.GetPlayerStats(ctx, ps.UserID)
		nextCurWinStreak := 0
		if cur != nil && won == 1 {
			nextCurWinStreak = cur.CurrentStreak + 1
		} else if won == 1 {
			nextCurWinStreak = 1
		}
		candidateBest := max(bestRoundStreak, nextCurWinStreak)

		sim := &PlayerStats{
			UserID:       ps.UserID,
			RoundsPlayed: playedInc,
			RoundsWon:    won,
			TargetsFound: ps.WordsFound,
			BonusFound:   ps.BonusWordsFound,
			TotalPoints:  ps.Points,
			BestStreak:   candidateBest,
		}
		if cur != nil {
			sim.RoundsPlayed += cur.RoundsPlayed
			sim.RoundsWon += cur.RoundsWon
			sim.TargetsFound += cur.TargetsFound
			sim.BonusFound += cur.BonusFound
			sim.TotalPoints += cur.TotalPoints
			sim.DailyStreak = cur.DailyStreak
			sim.DuelWins = cur.DuelWins
			sim.UnlockedBadges = append([]string(nil), cur.UnlockedBadges...)
			if cur.BestStreak > sim.BestStreak {
				sim.BestStreak = cur.BestStreak
			}
		}

		newBadges := EvaluateNewBadges(sim, BadgeEvalContext{
			RoundCompleted:    roundFinishedNaturally,
			RoundBestStreak:   bestRoundStreak,
			RoundSolveSeconds: solveSec,
			AllTargetsSolved:  allSolved && (idx == 0 || len(summary.Leaderboard) == 1),
		})
		badgeIDs := make([]string, 0, len(newBadges))
		for _, b := range newBadges {
			badgeIDs = append(badgeIDs, b.ID)
		}

		currentWeeklyExpr := bson.M{
			"$cond": bson.A{
				bson.M{"$eq": bson.A{"$week_key", week}},
				bson.M{"$ifNull": bson.A{"$weekly_points", 0}},
				0,
			},
		}
		setStage := bson.M{
			"user_id":        ps.UserID,
			"name":           ps.Name,
			"best_streak":    bson.M{"$max": bson.A{bson.M{"$ifNull": bson.A{"$best_streak", 0}}, candidateBest}},
			"current_streak": nextCurWinStreak,
			"weekly_points":  bson.M{"$add": bson.A{currentWeeklyExpr, ps.Points}},
			"week_key":       week,
			"rounds_played":  bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$rounds_played", 0}}, playedInc}},
			"rounds_won":     bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$rounds_won", 0}}, won}},
			"targets_found":  bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$targets_found", 0}}, ps.WordsFound}},
			"bonus_found":    bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$bonus_found", 0}}, ps.BonusWordsFound}},
			"total_points":   bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$total_points", 0}}, ps.Points}},
			"updated_at":     now,
		}
		if len(badgeIDs) > 0 {
			setStage["unlocked_badges"] = bson.M{
				"$setUnion": bson.A{
					bson.M{"$ifNull": bson.A{"$unlocked_badges", bson.A{}}},
					badgeIDs,
				},
			}
		}
		if _, err := s.coll.UpdateOne(ctx, bson.M{"user_id": ps.UserID}, bson.A{bson.M{"$set": setStage}}, options.UpdateOne().SetUpsert(true)); err != nil {
			slog.Warn("[WordGrid][Stats] Failed to update player stats", "user_id", ps.UserID, "error", err)
		} else if len(newBadges) > 0 {
			unlockedByUser[ps.UserID] = newBadges
		}

		if summary.ChatID != 0 && s.chatColl != nil {
			s.upsertChatStatsMongo(ctx, summary.ChatID, ps, won, week, now)
		}
	}
	return unlockedByUser
}

func (s *StatsStore) upsertChatStatsMongo(ctx context.Context, chatID int64, ps PlayerScore, won int, week string, now time.Time) {
	var cur ChatPlayerStats
	err := s.chatColl.FindOne(ctx, bson.M{"chat_id": chatID, "user_id": ps.UserID}).Decode(&cur)
	nextWeekly := ps.Points
	nextBest := ps.BestStreak
	if err == nil {
		if cur.WeekKey == week {
			nextWeekly = cur.WeeklyPoints + ps.Points
		}
		if cur.BestStreak > nextBest {
			nextBest = cur.BestStreak
		}
	}
	update := bson.M{
		"$set": bson.M{
			"chat_id":       chatID,
			"user_id":       ps.UserID,
			"name":          ps.Name,
			"best_streak":   nextBest,
			"weekly_points": nextWeekly,
			"week_key":      week,
			"updated_at":    now,
		},
		"$inc": bson.M{
			"rounds_played": 1,
			"rounds_won":    won,
			"targets_found": ps.WordsFound,
			"bonus_found":   ps.BonusWordsFound,
			"total_points":  ps.Points,
		},
	}
	if _, err := s.chatColl.UpdateOne(ctx, bson.M{"chat_id": chatID, "user_id": ps.UserID}, update, options.UpdateOne().SetUpsert(true)); err != nil {
		slog.Warn("[WordGrid][Stats] Failed to update chat player stats", "chat_id", chatID, "user_id", ps.UserID, "error", err)
	}
}

// RecordDailyCompletion updates daily_streak, lifetime/weekly points, and evaluates badges for a completed /daily puzzle.
func (s *StatsStore) RecordDailyCompletion(ctx context.Context, att *DailyAttempt) (int, []BadgeDefinition) {
	if s == nil || att == nil || att.UserID <= 0 {
		return 0, nil
	}
	week := s.currentWeekKey()
	prevDate := PreviousDailyDateIST(att.DateIST)
	now := time.Now().UTC()

	if s.db == nil {
		s.memMu.Lock()
		st := s.memStats[att.UserID]
		if st == nil {
			st = &PlayerStats{UserID: att.UserID, WeekKey: week}
			s.memStats[att.UserID] = st
		}
		if att.UserName != "" {
			st.Name = att.UserName
		}
		if st.LastDailyDate != att.DateIST {
			if st.LastDailyDate != "" && st.LastDailyDate == prevDate {
				st.DailyStreak++
			} else {
				st.DailyStreak = 1
			}
			st.LastDailyDate = att.DateIST
		}
		st.RoundsPlayed++
		st.RoundsWon++
		st.TargetsFound += att.TargetsFound
		st.BonusFound += att.BonusFound
		st.TotalPoints += att.Score
		if st.WeekKey != week {
			st.WeekKey = week
			st.WeeklyPoints = 0
		}
		st.WeeklyPoints += att.Score
		st.UpdatedAt = now

		newBadges := EvaluateNewBadges(st, BadgeEvalContext{
			RoundCompleted:    true,
			RoundSolveSeconds: att.SolveSeconds,
			AllTargetsSolved:  att.TargetsFound >= TargetWordCount,
		})
		for _, b := range newBadges {
			st.UnlockedBadges = append(st.UnlockedBadges, b.ID)
		}
		streak := st.DailyStreak
		s.memMu.Unlock()
		return streak, newBadges
	}

	cur, _ := s.GetPlayerStats(ctx, att.UserID)
	nextStreak := 1
	nextWeekly := att.Score
	sim := &PlayerStats{
		UserID:       att.UserID,
		RoundsPlayed: 1,
		RoundsWon:    1,
		TargetsFound: att.TargetsFound,
		BonusFound:   att.BonusFound,
		TotalPoints:  att.Score,
	}
	if cur != nil {
		if cur.LastDailyDate == att.DateIST {
			nextStreak = cur.DailyStreak
		} else if cur.LastDailyDate != "" && cur.LastDailyDate == prevDate {
			nextStreak = cur.DailyStreak + 1
		}
		if cur.WeekKey == week {
			nextWeekly = cur.WeeklyPoints + att.Score
		}
		sim.RoundsPlayed += cur.RoundsPlayed
		sim.RoundsWon += cur.RoundsWon
		sim.TargetsFound += cur.TargetsFound
		sim.BonusFound += cur.BonusFound
		sim.TotalPoints += cur.TotalPoints
		sim.BestStreak = cur.BestStreak
		sim.DuelWins = cur.DuelWins
		sim.UnlockedBadges = append([]string(nil), cur.UnlockedBadges...)
	}
	sim.DailyStreak = nextStreak

	newBadges := EvaluateNewBadges(sim, BadgeEvalContext{
		RoundCompleted:    true,
		RoundSolveSeconds: att.SolveSeconds,
		AllTargetsSolved:  att.TargetsFound >= TargetWordCount,
	})
	badgeIDs := make([]string, 0, len(newBadges))
	for _, b := range newBadges {
		badgeIDs = append(badgeIDs, b.ID)
	}

	update := bson.M{
		"$set": bson.M{
			"user_id":         att.UserID,
			"name":            att.UserName,
			"daily_streak":    nextStreak,
			"last_daily_date": att.DateIST,
			"weekly_points":   nextWeekly,
			"week_key":        week,
			"updated_at":      now,
		},
		"$inc": bson.M{
			"rounds_played": 1,
			"rounds_won":    1,
			"targets_found": att.TargetsFound,
			"bonus_found":   att.BonusFound,
			"total_points":  att.Score,
		},
	}
	if len(badgeIDs) > 0 {
		update["$addToSet"] = bson.M{
			"unlocked_badges": bson.M{"$each": badgeIDs},
		}
	}
	if _, err := s.coll.UpdateOne(ctx, bson.M{"user_id": att.UserID}, update, options.UpdateOne().SetUpsert(true)); err != nil {
		slog.Warn("[WordGrid][Stats] Failed to update daily stats", "user_id", att.UserID, "error", err)
	}
	return nextStreak, newBadges
}

// RecordDuelResult updates duel wins/played/targets/points and evaluates duel badges for both participants.
func (s *StatsStore) RecordDuelResult(ctx context.Context, summary *DuelSummary) map[int64][]BadgeDefinition {
	if s == nil || summary == nil {
		return nil
	}
	week := s.currentWeekKey()
	now := time.Now().UTC()
	unlockedByUser := make(map[int64][]BadgeDefinition)

	participants := []struct {
		uid     int64
		name    string
		score   int
		targets int
		won     int
	}{
		{
			uid:     summary.ChallengerID,
			name:    summary.ChallengerName,
			score:   summary.ScoreChallenger,
			targets: summary.TargetsChallenger,
			won:     boolToInt(!summary.IsDraw && summary.WinnerID == summary.ChallengerID),
		},
		{
			uid:     summary.OpponentID,
			name:    summary.OpponentName,
			score:   summary.ScoreOpponent,
			targets: summary.TargetsOpponent,
			won:     boolToInt(!summary.IsDraw && summary.WinnerID == summary.OpponentID),
		},
	}

	for _, p := range participants {
		if p.uid <= 0 {
			continue
		}
		if s.db == nil {
			s.memMu.Lock()
			st := s.memStats[p.uid]
			if st == nil {
				st = &PlayerStats{UserID: p.uid, WeekKey: week}
				s.memStats[p.uid] = st
			}
			if p.name != "" {
				st.Name = p.name
			}
			st.DuelPlayed++
			st.DuelWins += p.won
			st.TargetsFound += p.targets
			st.TotalPoints += p.score
			if st.WeekKey != week {
				st.WeekKey = week
				st.WeeklyPoints = 0
			}
			st.WeeklyPoints += p.score
			st.UpdatedAt = now
			newBadges := EvaluateNewBadges(st, BadgeEvalContext{})
			for _, b := range newBadges {
				st.UnlockedBadges = append(st.UnlockedBadges, b.ID)
			}
			s.memMu.Unlock()
			if len(newBadges) > 0 {
				unlockedByUser[p.uid] = newBadges
			}
			continue
		}

		cur, _ := s.GetPlayerStats(ctx, p.uid)
		nextWeekly := p.score
		sim := &PlayerStats{
			UserID:       p.uid,
			DuelPlayed:   1,
			DuelWins:     p.won,
			TargetsFound: p.targets,
			TotalPoints:  p.score,
		}
		if cur != nil {
			if cur.WeekKey == week {
				nextWeekly = cur.WeeklyPoints + p.score
			}
			sim.RoundsPlayed = cur.RoundsPlayed
			sim.RoundsWon = cur.RoundsWon
			sim.BestStreak = cur.BestStreak
			sim.DailyStreak = cur.DailyStreak
			sim.DuelPlayed += cur.DuelPlayed
			sim.DuelWins += cur.DuelWins
			sim.TargetsFound += cur.TargetsFound
			sim.TotalPoints += cur.TotalPoints
			sim.UnlockedBadges = append([]string(nil), cur.UnlockedBadges...)
		}
		newBadges := EvaluateNewBadges(sim, BadgeEvalContext{})
		badgeIDs := make([]string, 0, len(newBadges))
		for _, b := range newBadges {
			badgeIDs = append(badgeIDs, b.ID)
		}

		update := bson.M{
			"$set": bson.M{
				"user_id":       p.uid,
				"name":          p.name,
				"weekly_points": nextWeekly,
				"week_key":      week,
				"updated_at":    now,
			},
			"$inc": bson.M{
				"duel_played":   1,
				"duel_wins":     p.won,
				"targets_found": p.targets,
				"total_points":  p.score,
			},
		}
		if len(badgeIDs) > 0 {
			update["$addToSet"] = bson.M{
				"unlocked_badges": bson.M{"$each": badgeIDs},
			}
		}
		if _, err := s.coll.UpdateOne(ctx, bson.M{"user_id": p.uid}, update, options.UpdateOne().SetUpsert(true)); err != nil {
			slog.Warn("[WordGrid][Stats] Failed to update duel stats", "user_id", p.uid, "error", err)
		} else if len(newBadges) > 0 {
			unlockedByUser[p.uid] = newBadges
		}
	}
	return unlockedByUser
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// GetPlayerStats returns lifetime and weekly stats for userID.
func (s *StatsStore) GetPlayerStats(ctx context.Context, userID int64) (*PlayerStats, error) {
	if s == nil || userID <= 0 {
		return nil, errors.New("invalid user id")
	}
	week := s.currentWeekKey()
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		st := s.memStats[userID]
		if st == nil {
			return &PlayerStats{UserID: userID, WeekKey: week}, nil
		}
		cp := *st
		cp.UnlockedBadges = append([]string(nil), st.UnlockedBadges...)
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
