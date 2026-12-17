/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"context"
	"sort"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// LeaderboardEntry represents a single ranked row in group, global, or daily leaderboards.
type LeaderboardEntry struct {
	Rank         int
	UserID       int64
	Name         string
	Points       int
	WordsFound   int
	RoundsWon    int
	BestStreak   int
	DailyStreak  int
	SolveSeconds int
}

func normalizeLeaderboardPeriod(period string) string {
	switch strings.ToLower(strings.TrimSpace(period)) {
	case "all", "alltime", "all-time", "lifetime":
		return "alltime"
	default:
		return "weekly"
	}
}

func normalizeLeaderboardLimit(limit int) int {
	if limit <= 0 {
		return 10
	}
	if limit > 50 {
		return 50
	}
	return limit
}

// GetGroupLeaderboard returns the top players in chatID for "weekly" (current ISO week) or "alltime".
func (s *StatsStore) GetGroupLeaderboard(ctx context.Context, chatID int64, period string, limit int) ([]LeaderboardEntry, error) {
	if s == nil || chatID == 0 {
		return nil, nil
	}
	normPeriod := normalizeLeaderboardPeriod(period)
	limit = normalizeLeaderboardLimit(limit)
	week := s.currentWeekKey()

	if s.db == nil || s.chatColl == nil {
		s.memMu.Lock()
		chatMap := s.memChatStats[chatID]
		entries := make([]LeaderboardEntry, 0, len(chatMap))
		for _, cs := range chatMap {
			if cs == nil {
				continue
			}
			pts := cs.TotalPoints
			if normPeriod == "weekly" {
				if cs.WeekKey != week {
					continue
				}
				pts = cs.WeeklyPoints
			}
			if pts <= 0 {
				continue
			}
			var dailyStreak int
			if g := s.memStats[cs.UserID]; g != nil {
				dailyStreak = g.DailyStreak
			}
			entries = append(entries, LeaderboardEntry{
				UserID:      cs.UserID,
				Name:        cs.Name,
				Points:      pts,
				WordsFound:  cs.TargetsFound,
				RoundsWon:   cs.RoundsWon,
				BestStreak:  cs.BestStreak,
				DailyStreak: dailyStreak,
			})
		}
		s.memMu.Unlock()

		sortLeaderboardEntries(entries)
		if len(entries) > limit {
			entries = entries[:limit]
		}
		for i := range entries {
			entries[i].Rank = i + 1
		}
		return entries, nil
	}

	filter := bson.M{"chat_id": chatID}
	sortField := "total_points"
	if normPeriod == "weekly" {
		filter["week_key"] = week
		filter["weekly_points"] = bson.M{"$gt": 0}
		sortField = "weekly_points"
	} else {
		filter["total_points"] = bson.M{"$gt": 0}
	}

	opts := options.Find().
		SetSort(bson.D{{Key: sortField, Value: -1}, {Key: "targets_found", Value: -1}, {Key: "user_id", Value: 1}}).
		SetLimit(int64(limit))
	cur, err := s.chatColl.Find(ctx, filter, opts)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)

	var docs []ChatPlayerStats
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}

	entries := make([]LeaderboardEntry, 0, len(docs))
	for i, d := range docs {
		pts := d.TotalPoints
		if normPeriod == "weekly" {
			pts = d.WeeklyPoints
		}
		entries = append(entries, LeaderboardEntry{
			Rank:       i + 1,
			UserID:     d.UserID,
			Name:       d.Name,
			Points:     pts,
			WordsFound: d.TargetsFound,
			RoundsWon:  d.RoundsWon,
			BestStreak: d.BestStreak,
		})
	}
	return entries, nil
}

// GetGlobalLeaderboard returns the top players across all chats for "weekly" or "alltime".
func (s *StatsStore) GetGlobalLeaderboard(ctx context.Context, period string, limit int) ([]LeaderboardEntry, error) {
	if s == nil {
		return nil, nil
	}
	normPeriod := normalizeLeaderboardPeriod(period)
	limit = normalizeLeaderboardLimit(limit)
	week := s.currentWeekKey()

	if s.db == nil || s.coll == nil {
		s.memMu.Lock()
		entries := make([]LeaderboardEntry, 0, len(s.memStats))
		for _, st := range s.memStats {
			if st == nil {
				continue
			}
			pts := st.TotalPoints
			if normPeriod == "weekly" {
				if st.WeekKey != week {
					continue
				}
				pts = st.WeeklyPoints
			}
			if pts <= 0 {
				continue
			}
			entries = append(entries, LeaderboardEntry{
				UserID:      st.UserID,
				Name:        st.Name,
				Points:      pts,
				WordsFound:  st.TargetsFound,
				RoundsWon:   st.RoundsWon,
				BestStreak:  st.BestStreak,
				DailyStreak: st.DailyStreak,
			})
		}
		s.memMu.Unlock()

		sortLeaderboardEntries(entries)
		if len(entries) > limit {
			entries = entries[:limit]
		}
		for i := range entries {
			entries[i].Rank = i + 1
		}
		return entries, nil
	}

	filter := bson.M{}
	sortField := "total_points"
	if normPeriod == "weekly" {
		filter["week_key"] = week
		filter["weekly_points"] = bson.M{"$gt": 0}
		sortField = "weekly_points"
	} else {
		filter["total_points"] = bson.M{"$gt": 0}
	}

	opts := options.Find().
		SetSort(bson.D{{Key: sortField, Value: -1}, {Key: "targets_found", Value: -1}, {Key: "user_id", Value: 1}}).
		SetLimit(int64(limit))
	cur, err := s.coll.Find(ctx, filter, opts)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)

	var docs []PlayerStats
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}

	entries := make([]LeaderboardEntry, 0, len(docs))
	for i, d := range docs {
		pts := d.TotalPoints
		if normPeriod == "weekly" {
			pts = d.WeeklyPoints
		}
		entries = append(entries, LeaderboardEntry{
			Rank:        i + 1,
			UserID:      d.UserID,
			Name:        d.Name,
			Points:      pts,
			WordsFound:  d.TargetsFound,
			RoundsWon:   d.RoundsWon,
			BestStreak:  d.BestStreak,
			DailyStreak: d.DailyStreak,
		})
	}
	return entries, nil
}

// GetDailyLeaderboard returns the top players for dateIST ranked by score DESC, solve_seconds ASC.
func (m *DailyManager) GetDailyLeaderboard(ctx context.Context, dateIST string, limit int) ([]LeaderboardEntry, error) {
	if m == nil {
		return nil, nil
	}
	if strings.TrimSpace(dateIST) == "" {
		m.mu.Lock()
		dateIST = DailyDateIST(m.nowFn())
		m.mu.Unlock()
	}
	limit = normalizeLeaderboardLimit(limit)

	if m.coll == nil {
		m.mu.Lock()
		byUser := make(map[int64]*DailyAttempt)
		if m.fileStore != nil {
			for _, att := range m.fileStore.ListDailyRecordsByDate(dateIST) {
				cp := att
				byUser[cp.UserID] = &cp
			}
		}
		for _, att := range m.memStore {
			if att != nil && att.Completed && att.DateIST == dateIST {
				cp := *att
				byUser[cp.UserID] = &cp
			}
		}
		m.mu.Unlock()

		list := make([]*DailyAttempt, 0, len(byUser))
		for _, att := range byUser {
			list = append(list, att)
		}

		sort.Slice(list, func(i, j int) bool {
			if list[i].Score != list[j].Score {
				return list[i].Score > list[j].Score
			}
			if list[i].SolveSeconds != list[j].SolveSeconds {
				return list[i].SolveSeconds < list[j].SolveSeconds
			}
			return list[i].UserID < list[j].UserID
		})
		if len(list) > limit {
			list = list[:limit]
		}
		entries := make([]LeaderboardEntry, 0, len(list))
		for i, att := range list {
			entries = append(entries, LeaderboardEntry{
				Rank:         i + 1,
				UserID:       att.UserID,
				Name:         att.UserName,
				Points:       att.Score,
				WordsFound:   att.TargetsFound,
				SolveSeconds: att.SolveSeconds,
			})
		}
		return entries, nil
	}

	opts := options.Find().
		SetSort(bson.D{{Key: "score", Value: -1}, {Key: "solve_seconds", Value: 1}, {Key: "user_id", Value: 1}}).
		SetLimit(int64(limit))
	cur, err := m.coll.Find(ctx, bson.M{"date_ist": dateIST, "completed": true}, opts)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)

	var docs []DailyAttempt
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	entries := make([]LeaderboardEntry, 0, len(docs))
	for i, d := range docs {
		entries = append(entries, LeaderboardEntry{
			Rank:         i + 1,
			UserID:       d.UserID,
			Name:         d.UserName,
			Points:       d.Score,
			WordsFound:   d.TargetsFound,
			SolveSeconds: d.SolveSeconds,
		})
	}
	return entries, nil
}

func sortLeaderboardEntries(entries []LeaderboardEntry) {
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Points != entries[j].Points {
			return entries[i].Points > entries[j].Points
		}
		if entries[i].WordsFound != entries[j].WordsFound {
			return entries[i].WordsFound > entries[j].WordsFound
		}
		return entries[i].UserID < entries[j].UserID
	})
}
