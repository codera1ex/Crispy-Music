package games

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// RecordDailyCompletionOnce stores the event receipt with the stats mutation.
func (s *StatsStore) RecordDailyCompletionOnce(ctx context.Context, att *DailyAttempt) (int, []BadgeDefinition, error) {
	if s == nil || att == nil || att.UserID <= 0 || att.DateIST == "" {
		return 0, nil, errors.New("invalid daily completion")
	}
	key := dailyAttemptKey(att.DateIST, att.UserID)
	if s.db == nil {
		s.memMu.Lock()
		if s.dailyApplied[key] {
			st := s.memStats[att.UserID]
			n := 0
			if st != nil {
				n = st.DailyStreak
			}
			s.memMu.Unlock()
			return n, nil, nil
		}
		s.dailyApplied[key] = true
		s.memMu.Unlock()
		n, b := s.RecordDailyCompletion(ctx, att)
		return n, b, nil
	}
	if !s.dailyIndexReady.Load() {
		if err := s.EnsureIndexes(ctx); err != nil {
			return 0, nil, err
		}
		s.dailyIndexReady.Store(true)
	}
	_, err := s.coll.UpdateOne(ctx, bson.M{"user_id": att.UserID},
		bson.M{"$setOnInsert": bson.M{"user_id": att.UserID}}, options.UpdateOne().SetUpsert(true))
	if err != nil && !mongo.IsDuplicateKeyError(err) {
		return 0, nil, err
	}
	when := att.CompletedAt
	if when.IsZero() {
		when = time.Now().UTC()
	}
	week := WeekKeyAt(when)
	streak := bson.M{"$cond": bson.A{
		bson.M{"$eq": bson.A{"$last_daily_date", PreviousDailyDateIST(att.DateIST)}},
		bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$daily_streak", 0}}, 1}}, 1}}
	weekly := bson.M{"$cond": bson.A{
		bson.M{"$eq": bson.A{"$week_key", week}},
		bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$weekly_points", 0}}, att.Score}},
		bson.M{"$cond": bson.A{bson.M{"$gt": bson.A{bson.M{"$ifNull": bson.A{"$week_key", ""}}, week}},
			"$weekly_points", att.Score}},
	}}
	set := bson.M{
		"daily_streak":        bson.M{"$cond": bson.A{bson.M{"$gt": bson.A{bson.M{"$ifNull": bson.A{"$last_daily_date", ""}}, att.DateIST}}, "$daily_streak", streak}},
		"last_daily_date":     bson.M{"$max": bson.A{bson.M{"$ifNull": bson.A{"$last_daily_date", ""}}, att.DateIST}},
		"weekly_points":       weekly,
		"week_key":            bson.M{"$max": bson.A{bson.M{"$ifNull": bson.A{"$week_key", ""}}, week}},
		"rounds_played":       bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$rounds_played", 0}}, 1}},
		"rounds_won":          bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$rounds_won", 0}}, 1}},
		"targets_found":       bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$targets_found", 0}}, att.TargetsFound}},
		"bonus_found":         bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$bonus_found", 0}}, att.BonusFound}},
		"total_points":        bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$total_points", 0}}, att.Score}},
		"applied_daily_dates": bson.M{"$setUnion": bson.A{bson.M{"$ifNull": bson.A{"$applied_daily_dates", bson.A{}}}, bson.A{att.DateIST}}},
		"updated_at":          time.Now().UTC(),
	}
	if att.UserName != "" {
		set["name"] = bson.M{"$literal": att.UserName}
	}
	_, err = s.coll.UpdateOne(ctx, bson.M{"user_id": att.UserID, "applied_daily_dates": bson.M{"$ne": att.DateIST}},
		bson.A{bson.M{"$set": set}})
	if err != nil {
		return 0, nil, err
	}
	st, err := s.GetPlayerStats(ctx, att.UserID)
	if err != nil || st == nil {
		return 0, nil, err
	}
	badges := EvaluateNewBadges(st, BadgeEvalContext{RoundCompleted: true, RoundSolveSeconds: att.SolveSeconds,
		AllTargetsSolved: att.TargetsFound >= TargetWordCount})
	if len(badges) != 0 {
		ids := make([]string, 0, len(badges))
		for _, b := range badges {
			ids = append(ids, b.ID)
		}
		_, err = s.coll.UpdateOne(ctx, bson.M{"user_id": att.UserID}, bson.M{"$addToSet": bson.M{"unlocked_badges": bson.M{"$each": ids}}})
		if err != nil {
			return st.DailyStreak, nil, err
		}
	}
	return st.DailyStreak, badges, nil
}

func (m *DailyManager) PendingDailyCompletions(ctx context.Context) ([]DailyAttempt, error) {
	if m.coll == nil {
		m.mu.Lock()
		defer m.mu.Unlock()
		if m.fileStore != nil {
			return m.fileStore.PendingDailyRecords(), nil
		}
		var out []DailyAttempt
		for _, a := range m.memStore {
			if a.EffectsPending {
				out = append(out, *a)
			}
		}
		return out, nil
	}
	cur, err := m.coll.Find(ctx, bson.M{"effects_pending": true}, options.Find().SetLimit(100))
	if err != nil {
		return nil, err
	}
	var out []DailyAttempt
	err = cur.All(ctx, &out)
	return out, err
}

func (m *DailyManager) ApplyDailyStats(ctx context.Context, att *DailyAttempt) (int, []BadgeDefinition, error) {
	if m.stats == nil {
		return 0, nil, nil
	}
	return m.stats.RecordDailyCompletionOnce(ctx, att)
}

func (m *DailyManager) MarkDailyEffectsDone(ctx context.Context, att *DailyAttempt) error {
	if att == nil {
		return errors.New("nil daily attempt")
	}
	if m.coll != nil {
		_, err := m.coll.UpdateOne(ctx, bson.M{"date_ist": att.DateIST, "user_id": att.UserID}, bson.M{"$unset": bson.M{"effects_pending": ""}})
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	key := dailyAttemptKey(att.DateIST, att.UserID)
	if m.fileStore != nil {
		cp := *att
		cp.EffectsPending = false
		if err := m.fileStore.SaveDailyRecordChecked(key, cp); err != nil {
			return err
		}
	}
	if a := m.memStore[key]; a != nil {
		a.EffectsPending = false
	}
	return nil
}
