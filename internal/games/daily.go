/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	dailyAttemptsCollectionName = "daily_attempts"
	defaultDailySeedSalt        = "crispy-wordgrid-daily-v1"
	DailyBonusCoins             = int64(15)
)

var (
	istZone = time.FixedZone("IST", 5*3600+30*60)

	ErrDailyAlreadyCompleted = errors.New("daily challenge already completed today")
)

// DailyAttempt persists a user's single daily puzzle attempt per IST date.
type DailyAttempt struct {
	DateIST      string    `bson:"date_ist" json:"date_ist"`
	UserID       int64     `bson:"user_id" json:"user_id"`
	UserName     string    `bson:"user_name" json:"user_name"`
	ChatID       int64     `bson:"chat_id" json:"chat_id"`
	Score        int       `bson:"score" json:"score"`
	TargetsFound int       `bson:"targets_found" json:"targets_found"`
	BonusFound   int       `bson:"bonus_found" json:"bonus_found"`
	SolveSeconds int       `bson:"solve_seconds" json:"solve_seconds"`
	Completed    bool      `bson:"completed" json:"completed"`
	CompletedAt  time.Time `bson:"completed_at" json:"completed_at"`
}

// DailySession holds an active in-progress personal Daily Challenge puzzle.
type DailySession struct {
	DateIST      string
	UserID       int64
	UserName     string
	ChatID       int64
	Game         *WordGridGame
	FoundWords   map[string]bool
	TargetsFound int
	BonusFound   int
	Score        int
	StartedAt    time.Time
	BoardMsgID   int64
	Completed    bool
}

// DailyStartResult is returned when a user runs /daily.
type DailyStartResult struct {
	AlreadyCompleted bool
	Attempt          *DailyAttempt
	Rank             int
	Countdown        time.Duration
	Session          *DailySession
	Game             *WordGridGame
}

// DailyGuessResult is returned when a user guesses a word in their active /daily session.
type DailyGuessResult struct {
	Matched      bool
	AlreadyFound bool
	IsBonus      bool
	Word         string
	Points       int
	TargetsFound int
	TotalTargets int
	Score        int
	Completed    bool
	SolveSeconds int
	DailyStreak  int
	NewBadges    []BadgeDefinition
	Attempt      *DailyAttempt
}

// DailyManager manages deterministic daily grids, single-attempt persistence, and active personal sessions.
type DailyManager struct {
	mu       sync.Mutex
	db       *mongo.Database
	coll     *mongo.Collection
	salt     string
	nowFn    func() time.Time
	sessions map[string]*DailySession  // key: dateIST:userID
	memStore map[string]*DailyAttempt  // fallback when db == nil, key: dateIST:userID
	stats    *StatsStore
	tel      *TelemetryTracker
}

// NewDailyManager creates a DailyManager backed by db (or in-memory when db == nil).
func NewDailyManager(db *mongo.Database, stats *StatsStore, tel *TelemetryTracker) *DailyManager {
	salt := strings.TrimSpace(os.Getenv("DAILY_SEED_SALT"))
	if salt == "" {
		salt = defaultDailySeedSalt
	}
	m := &DailyManager{
		db:       db,
		salt:     salt,
		nowFn:    time.Now,
		sessions: make(map[string]*DailySession),
		memStore: make(map[string]*DailyAttempt),
		stats:    stats,
		tel:      tel,
	}
	if db != nil {
		m.coll = db.Collection(dailyAttemptsCollectionName)
	}
	return m
}

// SetNowFuncForTest overrides the clock for deterministic unit testing.
func (m *DailyManager) SetNowFuncForTest(fn func() time.Time) {
	if m == nil || fn == nil {
		return
	}
	m.mu.Lock()
	m.nowFn = fn
	m.mu.Unlock()
}

// EnsureIndexes creates the unique compound index {date_ist: 1, user_id: 1} on daily_attempts.
func (m *DailyManager) EnsureIndexes(ctx context.Context) error {
	if m == nil || m.coll == nil {
		return nil
	}
	_, err := m.coll.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys: bson.D{
			{Key: "date_ist", Value: 1},
			{Key: "user_id", Value: 1},
		},
		Options: options.Index().SetUnique(true),
	})
	return err
}

// DailyDateIST returns the YYYY-MM-DD calendar date in Asia/Kolkata (IST).
func DailyDateIST(t time.Time) string {
	return t.In(istZone).Format("2006-01-02")
}

// PreviousDailyDateIST returns yesterday's YYYY-MM-DD calendar date in IST.
func PreviousDailyDateIST(dateIST string) string {
	parsed, err := time.ParseInLocation("2006-01-02", dateIST, istZone)
	if err != nil {
		return ""
	}
	return parsed.AddDate(0, 0, -1).Format("2006-01-02")
}

// DailyCountdownIST returns the remaining duration until the next IST midnight reset.
func DailyCountdownIST(t time.Time) time.Duration {
	ist := t.In(istZone)
	nextMidnight := time.Date(ist.Year(), ist.Month(), ist.Day()+1, 0, 0, 0, 0, istZone)
	return nextMidnight.Sub(ist)
}

// DailySeedForDate derives a deterministic 128-bit PCG seed from dateIST and salt.
func DailySeedForDate(dateIST, salt string) (uint64, uint64) {
	if salt == "" {
		salt = defaultDailySeedSalt
	}
	sum := sha256.Sum256([]byte(dateIST + "|" + salt))
	s1 := binary.BigEndian.Uint64(sum[0:8])
	s2 := binary.BigEndian.Uint64(sum[8:16])
	if s1 == 0 && s2 == 0 {
		s1 = 1
	}
	return s1, s2
}

// DailyDifficultyForDate alternates between DifficultyNormal and DifficultyHard by day of week.
func DailyDifficultyForDate(dateIST string) string {
	parsed, err := time.ParseInLocation("2006-01-02", dateIST, istZone)
	if err != nil {
		return DifficultyNormal
	}
	switch parsed.Weekday() {
	case time.Tuesday, time.Thursday, time.Saturday, time.Sunday:
		return DifficultyHard
	default:
		return DifficultyNormal
	}
}

// NewDailyGame generates the deterministic 8x8 Word Grid for dateIST and salt.
func NewDailyGame(dateIST, salt string) (*WordGridGame, error) {
	s1, s2 := DailySeedForDate(dateIST, salt)
	rng := rand.New(rand.NewPCG(s1, s2))
	diff := DailyDifficultyForDate(dateIST)
	game, err := NewWordGridGameWithOptions(0, rng, nil, nil, RoundOptions{Difficulty: diff})
	if err != nil {
		return nil, err
	}
	game.GameID = "daily-" + dateIST
	game.Difficulty = diff
	return game, nil
}

func dailyAttemptKey(dateIST string, userID int64) string {
	return fmt.Sprintf("%s:%d", dateIST, userID)
}

func (m *DailyManager) getCompletedAttempt(ctx context.Context, dateIST string, userID int64) (*DailyAttempt, error) {
	if m.coll == nil {
		m.mu.Lock()
		att := m.memStore[dailyAttemptKey(dateIST, userID)]
		m.mu.Unlock()
		if att != nil && att.Completed {
			cp := *att
			return &cp, nil
		}
		return nil, nil
	}
	var att DailyAttempt
	err := m.coll.FindOne(ctx, bson.M{"date_ist": dateIST, "user_id": userID, "completed": true}).Decode(&att)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &att, nil
}

func (m *DailyManager) saveCompletedAttempt(ctx context.Context, att *DailyAttempt) error {
	if att == nil {
		return nil
	}
	if m.coll == nil {
		m.mu.Lock()
		if prev := m.memStore[dailyAttemptKey(att.DateIST, att.UserID)]; prev != nil && prev.Completed {
			m.mu.Unlock()
			return ErrDailyAlreadyCompleted
		}
		cp := *att
		m.memStore[dailyAttemptKey(att.DateIST, att.UserID)] = &cp
		m.mu.Unlock()
		return nil
	}
	_, err := m.coll.InsertOne(ctx, att)
	if mongo.IsDuplicateKeyError(err) {
		return ErrDailyAlreadyCompleted
	}
	return err
}

// StartOrResumeDaily returns today's deterministic daily puzzle for userID or their completed result.
func (m *DailyManager) StartOrResumeDaily(ctx context.Context, userID int64, userName string, chatID int64) (*DailyStartResult, error) {
	if m == nil || userID <= 0 {
		return nil, errors.New("invalid user id")
	}
	m.mu.Lock()
	now := m.nowFn()
	salt := m.salt
	m.mu.Unlock()

	dateIST := DailyDateIST(now)
	if existing, err := m.getCompletedAttempt(ctx, dateIST, userID); err == nil && existing != nil {
		rank := m.lookupDailyRank(ctx, dateIST, userID)
		return &DailyStartResult{
			AlreadyCompleted: true,
			Attempt:          existing,
			Rank:             rank,
			Countdown:        DailyCountdownIST(now),
		}, nil
	}

	key := dailyAttemptKey(dateIST, userID)
	m.mu.Lock()
	if sess := m.sessions[key]; sess != nil && !sess.Completed {
		if userName != "" {
			sess.UserName = userName
		}
		g := sess.Game
		m.mu.Unlock()
		return &DailyStartResult{
			Session:   sess,
			Game:      g,
			Countdown: DailyCountdownIST(now),
		}, nil
	}
	m.mu.Unlock()

	game, err := NewDailyGame(dateIST, salt)
	if err != nil {
		return nil, err
	}
	sess := &DailySession{
		DateIST:    dateIST,
		UserID:     userID,
		UserName:   userName,
		ChatID:     chatID,
		Game:       game,
		FoundWords: make(map[string]bool),
		StartedAt:  now,
	}

	m.mu.Lock()
	// Double-check under lock against concurrent /daily calls.
	if prev := m.sessions[key]; prev != nil && !prev.Completed {
		m.mu.Unlock()
		return &DailyStartResult{
			Session:   prev,
			Game:      prev.Game,
			Countdown: DailyCountdownIST(now),
		}, nil
	}
	// Clean up stale sessions from earlier IST dates.
	for k, v := range m.sessions {
		if v == nil || v.DateIST != dateIST || v.Completed {
			delete(m.sessions, k)
		}
	}
	m.sessions[key] = sess
	m.mu.Unlock()

	return &DailyStartResult{
		Session:   sess,
		Game:      game,
		Countdown: DailyCountdownIST(now),
	}, nil
}

// HasActiveSession returns true if userID currently has an unfinished Daily Challenge session for today.
func (m *DailyManager) HasActiveSession(userID int64) bool {
	if m == nil || userID <= 0 {
		return false
	}
	m.mu.Lock()
	dateIST := DailyDateIST(m.nowFn())
	sess := m.sessions[dailyAttemptKey(dateIST, userID)]
	active := sess != nil && !sess.Completed
	m.mu.Unlock()
	return active
}

// ProcessDailyGuess checks word against userID's active Daily Challenge session.
// The second return value is false if userID does not have an active Daily session today.
func (m *DailyManager) ProcessDailyGuess(ctx context.Context, userID int64, userName, word string) (DailyGuessResult, bool) {
	if m == nil || userID <= 0 {
		return DailyGuessResult{}, false
	}
	norm := strings.ToUpper(strings.TrimSpace(word))
	if norm == "" {
		return DailyGuessResult{}, false
	}

	m.mu.Lock()
	now := m.nowFn()
	dateIST := DailyDateIST(now)
	key := dailyAttemptKey(dateIST, userID)
	sess := m.sessions[key]
	if sess == nil || sess.Completed || sess.Game == nil {
		m.mu.Unlock()
		return DailyGuessResult{}, false
	}
	if userName != "" {
		sess.UserName = userName
	}

	if sess.FoundWords[norm] {
		res := DailyGuessResult{
			AlreadyFound: true,
			Word:         norm,
			TargetsFound: sess.TargetsFound,
			TotalTargets: len(sess.Game.TargetWords),
			Score:        sess.Score,
		}
		m.mu.Unlock()
		return res, true
	}

	pwTarget := sess.Game.TargetWords[norm]
	pwBonus := sess.Game.BonusWords[norm]
	if pwTarget == nil && pwBonus == nil {
		m.mu.Unlock()
		return DailyGuessResult{
			Matched:      false,
			Word:         norm,
			TargetsFound: sess.TargetsFound,
			TotalTargets: len(sess.Game.TargetWords),
			Score:        sess.Score,
		}, true
	}

	sess.FoundWords[norm] = true
	isBonus := pwBonus != nil
	pts := len(norm)
	if isBonus {
		sess.BonusFound++
		pts += 2
	} else {
		sess.TargetsFound++
	}
	sess.Score += pts

	totalTargets := len(sess.Game.TargetWords)
	completed := sess.TargetsFound >= totalTargets
	solveSec := int(now.Sub(sess.StartedAt).Seconds())
	if solveSec < 1 {
		solveSec = 1
	}

	var att *DailyAttempt
	if completed {
		sess.Completed = true
		delete(m.sessions, key)
		att = &DailyAttempt{
			DateIST:      dateIST,
			UserID:       userID,
			UserName:     sess.UserName,
			ChatID:       sess.ChatID,
			Score:        sess.Score,
			TargetsFound: sess.TargetsFound,
			BonusFound:   sess.BonusFound,
			SolveSeconds: solveSec,
			Completed:    true,
			CompletedAt:  now.UTC(),
		}
	}
	m.mu.Unlock()

	res := DailyGuessResult{
		Matched:      true,
		IsBonus:      isBonus,
		Word:         norm,
		Points:       pts,
		TargetsFound: sess.TargetsFound,
		TotalTargets: totalTargets,
		Score:        sess.Score,
		Completed:    completed,
		SolveSeconds: solveSec,
		Attempt:      att,
	}

	if completed && att != nil {
		if err := m.saveCompletedAttempt(ctx, att); err != nil {
			if errors.Is(err, ErrDailyAlreadyCompleted) {
				slog.Warn("[WordGrid][Daily] Duplicate daily completion prevented", "user_id", userID, "date_ist", dateIST)
			} else {
				slog.Warn("[WordGrid][Daily] Failed to save daily attempt", "user_id", userID, "date_ist", dateIST, "error", err)
			}
		}
		if m.stats != nil {
			streak, badges := m.stats.RecordDailyCompletion(ctx, att)
			res.DailyStreak = streak
			res.NewBadges = badges
		}
		if m.tel != nil {
			m.tel.Emit(EventDailyCompleted, att.ChatID, att.UserID, int64(att.Score))
		}
		slog.Info("[WGEvent]",
			"event", EventDailyCompleted,
			"date_ist", dateIST,
			"user_id", userID,
			"chat_id", att.ChatID,
			"score", att.Score,
			"solve_seconds", att.SolveSeconds,
			"daily_streak", res.DailyStreak,
		)
	}

	return res, true
}

func (m *DailyManager) lookupDailyRank(ctx context.Context, dateIST string, userID int64) int {
	entries, err := m.GetDailyLeaderboard(ctx, dateIST, 100)
	if err != nil {
		return 0
	}
	for _, e := range entries {
		if e.UserID == userID {
			return e.Rank
		}
	}
	return 0
}
