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
	DailySessionIdleTimeout     = 15 * time.Minute
)

var (
	istZone = time.FixedZone("IST", 5*3600+30*60)

	ErrDailyAlreadyCompleted = errors.New("daily challenge already completed today")
)

// DailyAttempt persists a user's single daily puzzle attempt per IST date.
type DailyAttempt struct {
	DateIST        string    `bson:"date_ist" json:"date_ist"`
	UserID         int64     `bson:"user_id" json:"user_id"`
	UserName       string    `bson:"user_name" json:"user_name"`
	ChatID         int64     `bson:"chat_id" json:"chat_id"`
	Score          int       `bson:"score" json:"score"`
	TargetsFound   int       `bson:"targets_found" json:"targets_found"`
	BonusFound     int       `bson:"bonus_found" json:"bonus_found"`
	SolveSeconds   int       `bson:"solve_seconds" json:"solve_seconds"`
	Completed      bool      `bson:"completed" json:"completed"`
	CompletedAt    time.Time `bson:"completed_at" json:"completed_at"`
	EffectsPending bool      `bson:"effects_pending,omitempty" json:"effects_pending,omitempty"`
}

// DailySession holds an active in-progress personal Daily Challenge puzzle.
type DailySession struct {
	AttemptID      string
	DateIST        string
	UserID         int64
	UserName       string
	ChatID         int64
	Game           *WordGridGame
	FoundWords     map[string]bool
	TargetsFound   int
	BonusFound     int
	Score          int
	StartedAt      time.Time
	LastActivityAt time.Time
	LastPhotoEdit  time.Time
	EditSeq        uint64
	BoardMsgID     int64
	Streak         int
	Completed      bool
}

// DailyBoardRenderState is an immutable snapshot used to render and edit the Daily Challenge board PNG safely.
type DailyBoardRenderState struct {
	DateIST      string
	UserID       int64
	Difficulty   string
	Category     string
	GridDim      int
	Grid         [MaxGridSize][MaxGridSize]rune
	Placements   []*PlacedWord
	FoundTargets []*PlacedWord
	FoundBonus   []*PlacedWord
	TotalTargets int
	TargetsFound int
	Score        int
	BoardMsgID   int64
	ChatID       int64
	EditSeq      uint64
	Completed    bool
}

// ToRoundSummary converts DailyBoardRenderState into a RoundSummary for RenderWordGridPNGContext.
func (s *DailyBoardRenderState) ToRoundSummary() *RoundSummary {
	if s == nil {
		return nil
	}
	return &RoundSummary{
		ChatID:         s.ChatID,
		Difficulty:     s.Difficulty,
		GridDim:        s.GridDim,
		Category:       s.Category,
		BoardMessageID: s.BoardMsgID,
		EditSeq:        s.EditSeq,
		Grid:           s.Grid,
		TargetsFound:   s.TargetsFound,
		TotalTargets:   s.TotalTargets,
		BonusFound:     len(s.FoundBonus),
		TargetWords:    s.Placements,
		FoundTargets:   s.FoundTargets,
		FoundBonus:     s.FoundBonus,
		RevealAll:      s.Completed,
		ModeLabel:      "DAILY",
	}
}

// DailyStartResult is an immutable snapshot returned when a user runs /daily.
type DailyStartResult struct {
	AttemptID        string
	AlreadyCompleted bool
	Attempt          *DailyAttempt
	Rank             int
	Countdown        time.Duration
	DateIST          string
	TargetsFound     int
	TotalTargets     int
	Score            int
	MaxHints         int
	HintsUsed        int
	BoardMsgID       int64
	ChatID           int64
	StartedAt        time.Time
	SolveSeconds     int
	Resumed          bool
	Game             *WordGridGame
}

// DailyGuessResult is returned when a user guesses a word in their active /daily session.
type DailyGuessResult struct {
	Matched          bool
	AlreadyFound     bool
	ExpiredYesterday bool
	IsBonus          bool
	Word             string
	Points           int
	TargetsFound     int
	TotalTargets     int
	Score            int
	Completed        bool
	SolveSeconds     int
	DailyStreak      int
	NewBadges        []BadgeDefinition
	Attempt          *DailyAttempt
	RenderState      *DailyBoardRenderState
	PersistError     error
}

// DailyManager manages deterministic daily grids, single-attempt persistence, and active personal sessions.
type DailyManager struct {
	mu              sync.Mutex
	db              *mongo.Database
	coll            *mongo.Collection
	salt            string
	nowFn           func() time.Time
	sessions        map[string]*DailySession // key: dateIST:userID
	completedToday  map[string]DailyAttempt  // key: dateIST:userID
	firstStartedAt  map[string]time.Time     // key: dateIST:userID
	memStore        map[string]*DailyAttempt // fallback when db == nil, key: dateIST:userID
	stats           *StatsStore
	tel             *TelemetryTracker
	fileStore       *FileStateStore
	indexReady      bool
	saveAttemptHook func(*DailyAttempt) error
}

// AttachStateStore configures FileStateStore persistence for offline /daily attempts and streaks.
func (m *DailyManager) AttachStateStore(fs *FileStateStore) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.fileStore = fs
	m.mu.Unlock()
}

// NewDailyManager creates a DailyManager backed by db (or in-memory when db == nil).
func NewDailyManager(db *mongo.Database, stats *StatsStore, tel *TelemetryTracker) *DailyManager {
	salt := strings.TrimSpace(os.Getenv("DAILY_SEED_SALT"))
	if salt == "" {
		salt = defaultDailySeedSalt
	}
	m := &DailyManager{
		db:             db,
		salt:           salt,
		nowFn:          time.Now,
		sessions:       make(map[string]*DailySession),
		completedToday: make(map[string]DailyAttempt),
		firstStartedAt: make(map[string]time.Time),
		memStore:       make(map[string]*DailyAttempt),
		stats:          stats,
		tel:            tel,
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
	if err == nil {
		_, err = m.coll.Indexes().CreateOne(ctx, mongo.IndexModel{
			Keys:    bson.D{{Key: "effects_pending", Value: 1}},
			Options: options.Index().SetPartialFilterExpression(bson.M{"effects_pending": true}),
		})
	}
	if err == nil {
		m.mu.Lock()
		m.indexReady = true
		m.mu.Unlock()
	}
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
		key := dailyAttemptKey(dateIST, userID)
		m.mu.Lock()
		att := m.memStore[key]
		fs := m.fileStore
		m.mu.Unlock()
		if att != nil && att.Completed {
			cp := *att
			return &cp, nil
		}
		if fs != nil {
			if persisted, ok := fs.GetDailyRecord(key); ok && persisted.Completed {
				cp := persisted
				return &cp, nil
			}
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
	if m.saveAttemptHook != nil {
		if err := m.saveAttemptHook(att); err != nil {
			return err
		}
	}
	if m.coll != nil {
		m.mu.Lock()
		ready := m.indexReady
		m.mu.Unlock()
		if !ready {
			if err := m.EnsureIndexes(ctx); err != nil {
				return fmt.Errorf("daily completion index not ready: %w", err)
			}
		}
	}
	if m.coll == nil {
		key := dailyAttemptKey(att.DateIST, att.UserID)
		m.mu.Lock()
		fs := m.fileStore
		if prev := m.memStore[key]; prev != nil && prev.Completed {
			m.mu.Unlock()
			return ErrDailyAlreadyCompleted
		}
		if fs != nil {
			if persisted, ok := fs.GetDailyRecord(key); ok && persisted.Completed {
				m.mu.Unlock()
				return ErrDailyAlreadyCompleted
			}
			if err := fs.SaveDailyRecordChecked(key, *att); err != nil {
				m.mu.Unlock()
				return err
			}
		}
		cp := *att
		m.memStore[key] = &cp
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
	key := dailyAttemptKey(dateIST, userID)

	m.mu.Lock()
	m.pruneStaleDatesLocked(dateIST)
	cachedAtt, alreadyDone := m.completedToday[key]
	m.mu.Unlock()

	if existing, err := m.getCompletedAttempt(ctx, dateIST, userID); err == nil && existing != nil {
		m.mu.Lock()
		m.completedToday[key] = *existing
		m.mu.Unlock()
		rank := m.lookupDailyRank(ctx, dateIST, userID)
		return &DailyStartResult{
			AlreadyCompleted: true,
			Attempt:          existing,
			Rank:             rank,
			Countdown:        DailyCountdownIST(now),
			DateIST:          dateIST,
			Score:            existing.Score,
			SolveSeconds:     existing.SolveSeconds,
		}, nil
	} else if alreadyDone {
		cp := cachedAtt
		rank := m.lookupDailyRank(ctx, dateIST, userID)
		return &DailyStartResult{
			AlreadyCompleted: true,
			Attempt:          &cp,
			Rank:             rank,
			Countdown:        DailyCountdownIST(now),
			DateIST:          dateIST,
			Score:            cp.Score,
			SolveSeconds:     cp.SolveSeconds,
		}, nil
	}

	m.mu.Lock()
	if sess := m.sessions[key]; sess != nil && sess.Completed {
		m.mu.Unlock()
		return nil, errors.New("daily completion is being saved")
	}
	if sess := m.sessions[key]; sess != nil && !sess.Completed {
		last := sess.LastActivityAt
		if last.IsZero() {
			last = sess.StartedAt
		}
		if !last.IsZero() && now.Sub(last) >= DailySessionIdleTimeout {
			// Evict expired zombie session so a fresh session starts cleanly using preserved firstStartedAt.
			delete(m.sessions, key)
		} else {
			if userName != "" {
				sess.UserName = userName
			}
			sess.ChatID = chatID
			sess.LastActivityAt = now
			res := buildDailyStartResultLocked(sess, now, true)
			m.mu.Unlock()
			return res, nil
		}
	}
	m.mu.Unlock()

	game, err := NewDailyGame(dateIST, salt)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	m.pruneStaleDatesLocked(dateIST)
	if cached, done := m.completedToday[key]; done {
		m.mu.Unlock()
		cp := cached
		return &DailyStartResult{
			AlreadyCompleted: true,
			Attempt:          &cp,
			Countdown:        DailyCountdownIST(now),
			DateIST:          dateIST,
			Score:            cp.Score,
			SolveSeconds:     cp.SolveSeconds,
		}, nil
	}
	// Double-check under lock against concurrent /daily calls.
	if prev := m.sessions[key]; prev != nil && !prev.Completed {
		prev.ChatID = chatID
		prev.LastActivityAt = now
		res := buildDailyStartResultLocked(prev, now, true)
		m.mu.Unlock()
		return res, nil
	}

	firstStart, hasFirst := m.firstStartedAt[key]
	if !hasFirst || firstStart.IsZero() {
		firstStart = now
		m.firstStartedAt[key] = firstStart
	}
	sess := &DailySession{
		AttemptID:      bson.NewObjectID().Hex(),
		DateIST:        dateIST,
		UserID:         userID,
		UserName:       userName,
		ChatID:         chatID,
		Game:           game,
		FoundWords:     make(map[string]bool),
		StartedAt:      firstStart,
		LastActivityAt: now,
	}
	m.sessions[key] = sess
	res := buildDailyStartResultLocked(sess, now, false)
	m.mu.Unlock()

	return res, nil
}

func buildDailyStartResultLocked(sess *DailySession, now time.Time, resumed bool) *DailyStartResult {
	totalTargets := TargetWordCount
	if sess.Game != nil && len(sess.Game.TargetOrder) > 0 {
		totalTargets = len(sess.Game.TargetOrder)
	}
	return &DailyStartResult{
		AttemptID:    sess.AttemptID,
		Countdown:    DailyCountdownIST(now),
		DateIST:      sess.DateIST,
		TargetsFound: sess.TargetsFound,
		TotalTargets: totalTargets,
		Score:        sess.Score,
		BoardMsgID:   sess.BoardMsgID,
		ChatID:       sess.ChatID,
		StartedAt:    sess.StartedAt,
		Resumed:      resumed,
		Game:         sess.Game,
	}
}

func (m *DailyManager) pruneStaleDatesLocked(dateIST string) {
	prefix := dateIST + ":"
	for k, v := range m.sessions {
		if v == nil || v.DateIST != dateIST || v.Completed {
			delete(m.sessions, k)
		}
	}
	for k := range m.completedToday {
		if !strings.HasPrefix(k, prefix) {
			delete(m.completedToday, k)
		}
	}
	for k := range m.firstStartedAt {
		if !strings.HasPrefix(k, prefix) {
			delete(m.firstStartedAt, k)
		}
	}
}

// BuildDailyBoardRenderState returns an immutable snapshot of userID's Daily Challenge board for PNG rendering.
func (m *DailyManager) BuildDailyBoardRenderState(userID int64, dateIST string) (*DailyBoardRenderState, bool) {
	if m == nil || userID <= 0 {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if dateIST == "" {
		dateIST = DailyDateIST(m.nowFn())
	}
	key := dailyAttemptKey(dateIST, userID)
	sess := m.sessions[key]
	if sess == nil || sess.Game == nil {
		return nil, false
	}
	return buildDailyRenderStateLocked(sess), true
}

func buildDailyRenderStateLocked(sess *DailySession) *DailyBoardRenderState {
	if sess == nil || sess.Game == nil {
		return nil
	}
	g := sess.Game
	placements := make([]*PlacedWord, 0, len(g.TargetOrder))
	foundTargets := make([]*PlacedWord, 0, sess.TargetsFound)
	for idx, w := range g.TargetOrder {
		if pw := g.TargetWords[w]; pw != nil {
			cp := *pw
			if sess.FoundWords[w] {
				cp.Found = true
				cp.FoundOrder = idx + 1
				foundTargets = append(foundTargets, &cp)
			}
			placements = append(placements, &cp)
		}
	}
	foundBonus := make([]*PlacedWord, 0, sess.BonusFound)
	for idx, w := range g.BonusOrder {
		if pw := g.BonusWords[w]; pw != nil && sess.FoundWords[w] {
			cp := *pw
			cp.Found = true
			cp.FoundOrder = len(g.TargetOrder) + idx + 1
			foundBonus = append(foundBonus, &cp)
		}
	}
	return &DailyBoardRenderState{
		DateIST:      sess.DateIST,
		UserID:       sess.UserID,
		Difficulty:   g.Difficulty,
		GridDim:      g.GridDim,
		Category:     g.Category,
		Grid:         g.Grid,
		Placements:   placements,
		FoundTargets: foundTargets,
		FoundBonus:   foundBonus,
		TotalTargets: len(g.TargetWords),
		TargetsFound: sess.TargetsFound,
		Score:        sess.Score,
		BoardMsgID:   sess.BoardMsgID,
		ChatID:       sess.ChatID,
		EditSeq:      sess.EditSeq,
		Completed:    sess.Completed,
	}
}

// SetBoardMessageID records the latest board message ID for userID's active Daily Challenge.
func (m *DailyManager) SetBoardMessageID(userID int64, dateIST, attemptID string, msgID int64) int64 {
	prev, _ := m.SetBoardMessageIDWithSnapshot(userID, dateIST, attemptID, msgID)
	return prev
}

// SetBoardMessageIDWithSnapshot records msgID on userID's active Daily Challenge and returns
// the previous board message ID alongside an immutable render snapshot.
func (m *DailyManager) SetBoardMessageIDWithSnapshot(userID int64, dateIST, attemptID string, msgID int64) (int64, *DailyBoardRenderState) {
	if m == nil || userID <= 0 || dateIST == "" || attemptID == "" || msgID == 0 {
		return 0, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if sess := m.sessions[dailyAttemptKey(dateIST, userID)]; sess != nil && sess.AttemptID == attemptID {
		prev := sess.BoardMsgID
		sess.BoardMsgID = msgID
		return prev, buildDailyRenderStateLocked(sess)
	}
	return 0, nil
}

// IsDailyBoardEditCurrent returns true if editSeq is at least the latest board edit sequence for userID.
func (m *DailyManager) IsDailyBoardEditCurrent(userID int64, dateIST string, editSeq uint64) bool {
	if m == nil || userID <= 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if dateIST == "" {
		dateIST = DailyDateIST(m.nowFn())
	}
	sess := m.sessions[dailyAttemptKey(dateIST, userID)]
	if sess == nil {
		return false
	}
	return editSeq >= sess.EditSeq
}

// HasActiveSession returns true if userID currently has an unfinished, non-expired Daily Challenge session for today.
func (m *DailyManager) HasActiveSession(userID int64) bool {
	if m == nil || userID <= 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.nowFn()
	dateIST := DailyDateIST(now)
	key := dailyAttemptKey(dateIST, userID)
	sess := m.sessions[key]
	if sess == nil || sess.Completed {
		return false
	}
	last := sess.LastActivityAt
	if last.IsZero() {
		last = sess.StartedAt
	}
	if !last.IsZero() && now.Sub(last) >= DailySessionIdleTimeout {
		delete(m.sessions, key)
		return false
	}
	return true
}

// HasActiveSessionInChat returns true only when userID has an active, uncompleted Daily Challenge
// session bound to chatID and idle for less than DailySessionIdleTimeout (15 minutes).
func (m *DailyManager) HasActiveSessionInChat(userID, chatID int64, now time.Time) bool {
	if m == nil || userID <= 0 || chatID == 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if now.IsZero() {
		now = m.nowFn()
	}
	dateIST := DailyDateIST(now)
	key := dailyAttemptKey(dateIST, userID)
	sess := m.sessions[key]
	if sess == nil || sess.Completed || sess.ChatID != chatID {
		return false
	}
	last := sess.LastActivityAt
	if last.IsZero() {
		last = sess.StartedAt
	}
	if !last.IsZero() && now.Sub(last) >= DailySessionIdleTimeout {
		delete(m.sessions, key)
		return false
	}
	return true
}

// CancelSession removes userID's active uncompleted Daily Challenge session without completing today's attempt.
func (m *DailyManager) CancelSession(userID int64) bool {
	return m.CancelSessionInChat(userID, 0)
}

// CancelSessionInChat removes userID's active uncompleted Daily Challenge session (if chatID != 0, only when bound to chatID).
func (m *DailyManager) CancelSessionInChat(userID, chatID int64) bool {
	return m.CancelSessionInChatIfBoard(userID, chatID, 0)
}

// CancelSessionInChatIfBoard removes userID's active uncompleted Daily Challenge session when bound to chatID
// and (if msgID > 0 and sess.BoardMsgID > 0) matching msgID.
func (m *DailyManager) CancelSessionInChatIfBoard(userID, chatID, msgID int64) bool {
	if m == nil || userID <= 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	dateIST := DailyDateIST(m.nowFn())
	key := dailyAttemptKey(dateIST, userID)
	sess := m.sessions[key]
	if sess == nil || sess.Completed {
		return false
	}
	if chatID != 0 && sess.ChatID != chatID {
		return false
	}
	if msgID > 0 && sess.BoardMsgID > 0 && sess.BoardMsgID != msgID {
		return false
	}
	delete(m.sessions, key)
	return true
}

// ProcessDailyGuess checks word against userID's active Daily Challenge session.
// The second return value is false if userID does not have an active Daily session today.
func (m *DailyManager) ProcessDailyGuess(ctx context.Context, userID int64, userName, word string) (DailyGuessResult, bool) {
	if m == nil || userID <= 0 {
		return DailyGuessResult{}, false
	}
	norm := strings.ToUpper(strings.TrimSpace(word))
	if !IsQuickWordCandidate(norm) {
		return DailyGuessResult{}, false
	}

	m.mu.Lock()
	now := m.nowFn()
	dateIST := DailyDateIST(now)
	key := dailyAttemptKey(dateIST, userID)
	sess := m.sessions[key]
	if sess == nil || sess.Completed || sess.Game == nil {
		// Check if user had an active session from yesterday that crossed IST midnight.
		prevKey := dailyAttemptKey(PreviousDailyDateIST(dateIST), userID)
		if prevSess := m.sessions[prevKey]; prevSess != nil && !prevSess.Completed {
			m.pruneStaleDatesLocked(dateIST)
			m.mu.Unlock()
			return DailyGuessResult{ExpiredYesterday: true, Word: norm}, true
		}
		m.pruneStaleDatesLocked(dateIST)
		m.mu.Unlock()
		return DailyGuessResult{}, false
	}
	if userName != "" {
		sess.UserName = userName
	}
	sess.LastActivityAt = now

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
		sess.Streak = 0
		m.mu.Unlock()
		return DailyGuessResult{
			Matched:      false,
			Word:         norm,
			TargetsFound: sess.TargetsFound,
			TotalTargets: len(sess.Game.TargetWords),
			Score:        sess.Score,
		}, true
	}

	oldScore, oldStreak, oldTargets, oldBonus := sess.Score, sess.Streak, sess.TargetsFound, sess.BonusFound
	sess.FoundWords[norm] = true
	isBonus := pwBonus != nil
	sess.Streak++
	pts := ScoreWordMatch(norm, isBonus, sess.Streak)
	if isBonus {
		sess.BonusFound++
	} else {
		sess.TargetsFound++
	}
	sess.Score += pts
	sess.EditSeq++
	sess.LastPhotoEdit = now
	renderSnap := buildDailyRenderStateLocked(sess)

	totalTargets := len(sess.Game.TargetWords)
	completed := sess.TargetsFound >= totalTargets
	solveSec := int(now.Sub(sess.StartedAt).Seconds())
	if solveSec < 1 {
		solveSec = 1
	}

	var att *DailyAttempt
	if completed {
		sess.Completed = true
		att = &DailyAttempt{
			DateIST:        dateIST,
			UserID:         userID,
			UserName:       sess.UserName,
			ChatID:         sess.ChatID,
			Score:          sess.Score,
			TargetsFound:   sess.TargetsFound,
			BonusFound:     sess.BonusFound,
			SolveSeconds:   solveSec,
			Completed:      true,
			CompletedAt:    now.UTC(),
			EffectsPending: true,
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
		RenderState:  renderSnap,
	}

	if completed && att != nil {
		if ctx == nil {
			ctx = context.Background()
		}
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		err := m.saveCompletedAttempt(saveCtx, att)
		cancel()
		if errors.Is(err, ErrDailyAlreadyCompleted) {
			readCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			existing, readErr := m.getCompletedAttempt(readCtx, dateIST, userID)
			cancel()
			if readErr == nil && existing != nil {
				att = existing
				res.Attempt = existing
				err = nil
			}
		}
		if err != nil {
			m.mu.Lock()
			delete(sess.FoundWords, norm)
			sess.Score, sess.Streak, sess.TargetsFound, sess.BonusFound = oldScore, oldStreak, oldTargets, oldBonus
			sess.Completed = false
			m.mu.Unlock()
			return DailyGuessResult{PersistError: err}, true
		}
		m.mu.Lock()
		delete(m.sessions, key)
		m.completedToday[key] = *att
		m.mu.Unlock()
		if m.stats != nil {
			streak, badges, statsErr := m.stats.RecordDailyCompletionOnce(ctx, att)
			if statsErr != nil {
				slog.Warn("[Daily] Stats deferred", "error", statsErr)
			}
			res.DailyStreak = streak
			res.NewBadges = badges
		}
		m.mu.Lock()
		fs := m.fileStore
		m.mu.Unlock()
		if fs != nil {
			fsStreak := fs.UpdateDailyStreak(att.UserID, att.DateIST, PreviousDailyDateIST(att.DateIST))
			if fsStreak > res.DailyStreak {
				res.DailyStreak = fsStreak
			}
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
