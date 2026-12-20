/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
)

const (
	DuelChallengeTTL  = 60 * time.Second
	DuelRoundDuration = 60 * time.Second
	DuelMinWager      = int64(0)
	DuelMaxWager      = int64(100)

	DuelStatusPending   = "pending"
	DuelStatusAccepting = "accepting"
	DuelStatusActive    = "active"
	DuelStatusFinishing = "finishing"
	DuelStatusFinished  = "finished"
)

var (
	ErrDuelAlreadyActive = errors.New("a duel is already pending or active in this group")
	ErrDuelNotFound      = errors.New("no pending duel challenge found")
	ErrDuelExpired       = errors.New("duel challenge has expired")
	ErrDuelNotOpponent   = errors.New("only the challenged player can accept this duel")
	ErrDuelInvalidWager  = errors.New("wager must be between 0 and 100 coins")
	ErrDuelSelfChallenge = errors.New("you cannot duel yourself")
)

// DuelSession represents a pending or active 1v1 60-second Blitz Duel in a group chat.
type DuelSession struct {
	ID                   string
	ChatID               int64
	ChallengerID         int64
	ChallengerName       string
	OpponentID           int64
	OpponentName         string
	OpponentUsername     string
	Wager                int64
	EscrowID             string
	Status               string
	Game                 *WordGridGame
	FoundByUser          map[int64]map[string]bool
	ScoreByUser          map[int64]int
	TargetsByUser        map[int64]int
	StreakByUser         map[int64]int
	LastWordAt           map[int64]time.Time
	BoardMsgID           int64
	BoardIsText          bool
	CreatedAt            time.Time
	StartedAt            time.Time
	ExpiresAt            time.Time
	timer                *time.Timer
	acceptAttempt        uint64
	settlementGeneration uint64
	settlementInFlight   bool
	finishTimedOut       bool
}

// DuelSummary holds the final outcome of a completed 1v1 Blitz Duel.
type DuelSummary struct {
	DuelID            string
	EscrowID          string
	ChatID            int64
	ChallengerID      int64
	ChallengerName    string
	OpponentID        int64
	OpponentName      string
	Wager             int64
	WinnerID          int64
	WinnerName        string
	IsDraw            bool
	ScoreChallenger   int
	ScoreOpponent     int
	TargetsChallenger int
	TargetsOpponent   int
	TimedOut          bool
	BoardMsgID        int64
	BoardIsText       bool
	BoardSummary      *RoundSummary
	NewBadges         map[int64][]BadgeDefinition
}

// DuelGuessResult is returned by ProcessDuelGuess.
type DuelGuessResult struct {
	Matched      bool
	AlreadyFound bool
	IsBonus      bool
	Word         string
	Points       int
	PlayerScore  int
	TargetsFound int
	TotalTargets int
	Finished     bool
	Summary      *DuelSummary
}

// DuelManager coordinates 1v1 Blitz Duels (max 1 per group chat) safely across concurrent goroutines.
type DuelManager struct {
	mu               sync.Mutex
	duels            map[int64]*DuelSession
	challengeTTL     time.Duration
	roundDur         time.Duration
	stats            *StatsStore
	tel              *TelemetryTracker
	recordSettlement func(*DuelSummary) error
}

func (m *DuelManager) SetSettlementRecorder(fn func(*DuelSummary) error) {
	m.mu.Lock()
	m.recordSettlement = fn
	m.mu.Unlock()
}

func (m *DuelManager) OwnsEscrow(id string) bool {
	if m == nil || id == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.duels {
		if d.EscrowID == id && (d.Status == DuelStatusAccepting || d.Status == DuelStatusActive || d.Status == DuelStatusFinishing) {
			return true
		}
	}
	return false
}

// NewDuelManager creates a DuelManager with default 60s challenge TTL and 60s blitz duration.
func NewDuelManager(stats *StatsStore, tel *TelemetryTracker) *DuelManager {
	return &DuelManager{
		duels:        make(map[int64]*DuelSession),
		challengeTTL: DuelChallengeTTL,
		roundDur:     DuelRoundDuration,
		stats:        stats,
		tel:          tel,
	}
}

// SetDurationsForTest overrides challengeTTL and roundDur for fast deterministic tests.
func (m *DuelManager) SetDurationsForTest(challengeTTL, roundDur time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if challengeTTL > 0 {
		m.challengeTTL = challengeTTL
	}
	if roundDur > 0 {
		m.roundDur = roundDur
	}
	m.mu.Unlock()
}

func newDuelID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return hex.EncodeToString([]byte(time.Now().Format("150405")))
	}
	return hex.EncodeToString(b[:])
}

// CreateChallenge starts a pending 1v1 duel challenge in chatID.
func (m *DuelManager) CreateChallenge(
	chatID, challengerID int64,
	challengerName string,
	opponentID int64,
	opponentName, opponentUsername string,
	wager int64,
	onExpire func(d *DuelSession),
) (*DuelSession, error) {
	if m == nil || chatID == 0 || challengerID <= 0 {
		return nil, errors.New("invalid duel parameters")
	}
	if opponentID == challengerID && challengerID != 0 {
		return nil, ErrDuelSelfChallenge
	}
	if wager < DuelMinWager || wager > DuelMaxWager {
		return nil, ErrDuelInvalidWager
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if existing := m.duels[chatID]; existing != nil {
		if existing.Status == DuelStatusPending && time.Now().After(existing.ExpiresAt) {
			if existing.timer != nil {
				existing.timer.Stop()
			}
			delete(m.duels, chatID)
		} else if existing.Status != DuelStatusFinished {
			return nil, ErrDuelAlreadyActive
		}
	}

	now := time.Now()
	duelID := newDuelID()
	sess := &DuelSession{
		ID:               duelID,
		ChatID:           chatID,
		ChallengerID:     challengerID,
		ChallengerName:   challengerName,
		OpponentID:       opponentID,
		OpponentName:     opponentName,
		OpponentUsername: strings.TrimPrefix(strings.ToLower(strings.TrimSpace(opponentUsername)), "@"),
		Wager:            wager,
		Status:           DuelStatusPending,
		FoundByUser:      make(map[int64]map[string]bool),
		ScoreByUser:      make(map[int64]int),
		TargetsByUser:    make(map[int64]int),
		LastWordAt:       make(map[int64]time.Time),
		CreatedAt:        now,
		ExpiresAt:        now.Add(m.challengeTTL),
	}
	ttl := m.challengeTTL
	sess.timer = time.AfterFunc(ttl, func() {
		m.mu.Lock()
		cur := m.duels[chatID]
		if cur != sess || (cur.Status != DuelStatusPending && cur.Status != DuelStatusAccepting) {
			m.mu.Unlock()
			return
		}
		cur.Status = DuelStatusFinished
		delete(m.duels, chatID)
		m.mu.Unlock()
		if onExpire != nil {
			onExpire(sess)
		}
	})

	m.duels[chatID] = sess
	return sess, nil
}

// DeclineChallenge cancels a pending duel if called by either the challenger or the challenged opponent.
func (m *DuelManager) DeclineChallenge(chatID int64, duelID string, userID int64, username string) (*DuelSession, error) {
	if m == nil || chatID == 0 || userID <= 0 {
		return nil, ErrDuelNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	sess := m.duels[chatID]
	if sess == nil || (sess.Status != DuelStatusPending && sess.Status != DuelStatusAccepting) {
		return nil, ErrDuelNotFound
	}
	if duelID != "" && sess.ID != duelID {
		return nil, ErrDuelNotFound
	}
	normUser := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(username)), "@")
	isChallenger := sess.ChallengerID == userID
	isOpponent := (sess.OpponentID > 0 && sess.OpponentID == userID) ||
		(sess.OpponentID == 0 && sess.OpponentUsername != "" && normUser == sess.OpponentUsername && userID != sess.ChallengerID)
	if !isChallenger && !isOpponent {
		return nil, ErrDuelNotOpponent
	}
	if sess.timer != nil {
		sess.timer.Stop()
		sess.timer = nil
	}
	sess.Status = DuelStatusFinished
	delete(m.duels, chatID)
	return sess, nil
}

// AcceptChallenge transitions a pending duel into an active 60s Blitz round after running escrowFn.
func (m *DuelManager) AcceptChallenge(
	chatID int64,
	duelID string,
	accepterID int64,
	accepterName, accepterUsername string,
	escrowFn func(d *DuelSession) error,
	onTimeout func(summary *DuelSummary),
) (*DuelSession, error) {
	return m.AcceptChallengeWithRollback(chatID, duelID, accepterID, accepterName, accepterUsername, escrowFn, nil, onTimeout)
}

// AcceptChallengeWithRollback transitions a pending duel into an active 60s Blitz round after running escrowFn,
// invoking rollbackFn if post-escrow validation or game generation fails.
func (m *DuelManager) AcceptChallengeWithRollback(
	chatID int64,
	duelID string,
	accepterID int64,
	accepterName, accepterUsername string,
	escrowFn func(d *DuelSession) error,
	rollbackFn func(d *DuelSession),
	onTimeout func(summary *DuelSummary),
) (*DuelSession, error) {
	if m == nil || chatID == 0 || accepterID <= 0 {
		return nil, ErrDuelNotFound
	}

	m.mu.Lock()
	sess := m.duels[chatID]
	if sess == nil || sess.Status != DuelStatusPending {
		m.mu.Unlock()
		return nil, ErrDuelNotFound
	}
	if time.Now().After(sess.ExpiresAt) {
		if sess.timer != nil {
			sess.timer.Stop()
		}
		sess.Status = DuelStatusFinished
		delete(m.duels, chatID)
		m.mu.Unlock()
		return nil, ErrDuelExpired
	}
	if duelID != "" && sess.ID != duelID {
		m.mu.Unlock()
		return nil, ErrDuelNotFound
	}

	normAccepterUser := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(accepterUsername)), "@")
	isTarget := (sess.OpponentID > 0 && sess.OpponentID == accepterID) ||
		(sess.OpponentID == 0 && sess.OpponentUsername != "" && normAccepterUser == sess.OpponentUsername && accepterID != sess.ChallengerID)
	if !isTarget {
		m.mu.Unlock()
		return nil, ErrDuelNotOpponent
	}

	// Reserve the challenge before releasing the lock for external escrow I/O.
	// Each attempt has its own payment IDs, including after a failed attempt.
	sess.Status = DuelStatusAccepting
	sess.acceptAttempt++
	sessCopy := *sess
	sessCopy.EscrowID = fmt.Sprintf("%s:%d", sess.ID, sess.acceptAttempt)
	sess.EscrowID = sessCopy.EscrowID
	sessCopy.OpponentID = accepterID
	if accepterName != "" {
		sessCopy.OpponentName = accepterName
	}
	m.mu.Unlock()

	escrowed := false
	if escrowFn != nil {
		if err := escrowFn(&sessCopy); err != nil {
			m.restoreDuelAfterAcceptFailure(chatID, sess)
			return nil, err
		}
		escrowed = sessCopy.Wager > 0
	}

	game, err := NewWordGridGame(chatID, nil)
	if err != nil {
		if escrowed && rollbackFn != nil {
			rollbackFn(&sessCopy)
		}
		m.restoreDuelAfterAcceptFailure(chatID, sess)
		return nil, err
	}

	m.mu.Lock()
	cur := m.duels[chatID]
	if cur != sess || cur.Status != DuelStatusAccepting || time.Now().After(cur.ExpiresAt) {
		m.mu.Unlock()
		if escrowed && rollbackFn != nil {
			rollbackFn(&sessCopy)
		}
		return nil, ErrDuelExpired
	}
	if cur.timer != nil {
		cur.timer.Stop()
	}
	cur.OpponentID = accepterID
	cur.EscrowID = sessCopy.EscrowID
	if accepterName != "" {
		cur.OpponentName = accepterName
	}
	cur.Status = DuelStatusActive
	cur.Game = game
	cur.FoundByUser[cur.ChallengerID] = make(map[string]bool)
	cur.FoundByUser[cur.OpponentID] = make(map[string]bool)
	cur.StreakByUser = make(map[int64]int)
	cur.StartedAt = time.Now()
	cur.ExpiresAt = cur.StartedAt.Add(m.roundDur)

	dur := m.roundDur
	curID := cur.ID
	cur.timer = time.AfterFunc(dur, func() {
		summary, ok := m.FinishDuel(chatID, curID, true)
		if ok && onTimeout != nil {
			onTimeout(summary)
		}
	})
	m.mu.Unlock()

	return cur, nil
}

// Restore only the reservation owned by this acceptance. Expiry or a decline
// may have removed it while escrow was running.
func (m *DuelManager) restoreDuelAfterAcceptFailure(chatID int64, sess *DuelSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.duels[chatID] == sess && sess.Status == DuelStatusAccepting {
		sess.Status = DuelStatusPending
		sess.EscrowID = ""
	}
}

// HasActiveDuelInChat returns true if chatID currently has a pending (unexpired) or active duel.
func (m *DuelManager) HasActiveDuelInChat(chatID int64) bool {
	if m == nil || chatID == 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.duels[chatID]
	if d == nil || d.Status == DuelStatusFinished {
		return false
	}
	if d.Status == DuelStatusPending && time.Now().After(d.ExpiresAt) {
		if d.timer != nil {
			d.timer.Stop()
		}
		d.Status = DuelStatusFinished
		delete(m.duels, chatID)
		return false
	}
	return true
}

// HasActiveParticipant returns true if userID is currently playing in an active duel in chatID.
func (m *DuelManager) HasActiveParticipant(chatID, userID int64) bool {
	if m == nil || chatID == 0 || userID <= 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.duels[chatID]
	if d == nil || (d.Status != DuelStatusActive && d.Status != DuelStatusFinishing) {
		return false
	}
	return d.ChallengerID == userID || d.OpponentID == userID
}

// SetDuelBoardMessageID records the Telegram board message ID for an active duel.
func (m *DuelManager) SetDuelBoardMessageID(chatID int64, msgID int64) {
	m.SetDuelBoardMessage(chatID, msgID, false)
}

// SetDuelBoardMessage records the Telegram board message ID and text-fallback flag for an active duel.
func (m *DuelManager) SetDuelBoardMessage(chatID, msgID int64, boardIsText bool) {
	if m == nil || chatID == 0 || msgID == 0 {
		return
	}
	m.mu.Lock()
	if d := m.duels[chatID]; d != nil {
		d.BoardMsgID = msgID
		d.BoardIsText = boardIsText
	}
	m.mu.Unlock()
}

// ProcessDuelGuess validates a guess for a participant in an active duel in chatID.
// Returns (_, false) if userID is not in an active duel in chatID.
func (m *DuelManager) ProcessDuelGuess(chatID, userID int64, userName, word string) (DuelGuessResult, bool) {
	if m == nil || chatID == 0 || userID <= 0 {
		return DuelGuessResult{}, false
	}
	norm := strings.ToUpper(strings.TrimSpace(word))
	if !IsQuickWordCandidate(norm) {
		return DuelGuessResult{}, false
	}

	m.mu.Lock()
	d := m.duels[chatID]
	if d == nil || d.Status != DuelStatusActive || d.Game == nil {
		m.mu.Unlock()
		return DuelGuessResult{}, false
	}
	if d.ChallengerID != userID && d.OpponentID != userID {
		m.mu.Unlock()
		return DuelGuessResult{}, false
	}
	if userName != "" {
		if userID == d.ChallengerID {
			d.ChallengerName = userName
		} else {
			d.OpponentName = userName
		}
	}

	foundSet := d.FoundByUser[userID]
	if foundSet == nil {
		foundSet = make(map[string]bool)
		d.FoundByUser[userID] = foundSet
	}
	if foundSet[norm] {
		res := DuelGuessResult{
			AlreadyFound: true,
			Word:         norm,
			PlayerScore:  d.ScoreByUser[userID],
			TargetsFound: d.TargetsByUser[userID],
			TotalTargets: len(d.Game.TargetWords),
		}
		m.mu.Unlock()
		return res, true
	}

	pwTarget := d.Game.TargetWords[norm]
	pwBonus := d.Game.BonusWords[norm]
	if pwTarget == nil && pwBonus == nil {
		if d.StreakByUser != nil {
			d.StreakByUser[userID] = 0
		}
		res := DuelGuessResult{
			Matched:      false,
			Word:         norm,
			PlayerScore:  d.ScoreByUser[userID],
			TargetsFound: d.TargetsByUser[userID],
			TotalTargets: len(d.Game.TargetWords),
		}
		m.mu.Unlock()
		return res, true
	}

	foundSet[norm] = true
	isBonus := pwBonus != nil
	if d.StreakByUser == nil {
		d.StreakByUser = make(map[int64]int)
	}
	d.StreakByUser[userID]++
	pts := ScoreWordMatch(norm, isBonus, d.StreakByUser[userID])
	if !isBonus {
		d.TargetsByUser[userID]++
	}
	d.ScoreByUser[userID] += pts
	d.LastWordAt[userID] = time.Now()

	playerScore := d.ScoreByUser[userID]
	targetsFound := d.TargetsByUser[userID]
	totalTargets := len(d.Game.TargetWords)
	earlyFinish := targetsFound >= totalTargets
	duelID := d.ID
	m.mu.Unlock()

	res := DuelGuessResult{
		Matched:      true,
		IsBonus:      isBonus,
		Word:         norm,
		Points:       pts,
		PlayerScore:  playerScore,
		TargetsFound: targetsFound,
		TotalTargets: totalTargets,
	}
	if earlyFinish {
		if summary, ok := m.FinishDuel(chatID, duelID, false); ok {
			res.Finished = true
			res.Summary = summary
		}
	}
	return res, true
}

// FinishDuel completes the active duel in chatID idempotently and returns its DuelSummary.
func (m *DuelManager) FinishDuel(chatID int64, duelID string, timedOut bool) (*DuelSummary, bool) {
	if m == nil || chatID == 0 {
		return nil, false
	}

	m.mu.Lock()
	d := m.duels[chatID]
	if d == nil || (d.Status != DuelStatusActive && d.Status != DuelStatusFinishing) {
		m.mu.Unlock()
		return nil, false
	}
	if d.Status == DuelStatusFinishing && d.settlementInFlight {
		m.mu.Unlock()
		return nil, false
	}
	if d.Status == DuelStatusFinishing {
		timedOut = d.finishTimedOut
	} else {
		d.finishTimedOut = timedOut
	}
	if duelID != "" && d.ID != duelID {
		m.mu.Unlock()
		return nil, false
	}
	sc := d.ScoreByUser[d.ChallengerID]
	so := d.ScoreByUser[d.OpponentID]
	tc := d.TargetsByUser[d.ChallengerID]
	to := d.TargetsByUser[d.OpponentID]
	lc := d.LastWordAt[d.ChallengerID]
	lo := d.LastWordAt[d.OpponentID]

	var winnerID int64
	var winnerName string
	isDraw := false
	if sc > so {
		winnerID = d.ChallengerID
		winnerName = d.ChallengerName
	} else if so > sc {
		winnerID = d.OpponentID
		winnerName = d.OpponentName
	} else {
		// Tie-breaker: earlier last-word timestamp if both scored > 0.
		if sc > 0 && !lc.IsZero() && !lo.IsZero() && !lc.Equal(lo) {
			if lc.Before(lo) {
				winnerID = d.ChallengerID
				winnerName = d.ChallengerName
			} else {
				winnerID = d.OpponentID
				winnerName = d.OpponentName
			}
		} else {
			isDraw = true
		}
	}

	var boardSummary *RoundSummary
	if d.Game != nil && d.BoardMsgID > 0 {
		d.Game.mu.Lock()
		for w, pw := range d.Game.TargetWords {
			if pw != nil && (d.FoundByUser[d.ChallengerID][w] || d.FoundByUser[d.OpponentID][w]) {
				pw.Found = true
			}
		}
		for w, pw := range d.Game.BonusWords {
			if pw != nil && (d.FoundByUser[d.ChallengerID][w] || d.FoundByUser[d.OpponentID][w]) {
				pw.Found = true
			}
		}
		boardSummary = d.Game.SummaryLocked(timedOut)
		d.Game.mu.Unlock()
		if boardSummary != nil {
			boardSummary.ChatID = chatID
			boardSummary.BoardMessageID = d.BoardMsgID
			boardSummary.BoardIsText = d.BoardIsText
			boardSummary.ModeLabel = "1v1 DUEL"
			boardSummary.RevealAll = true
		}
	}

	summary := &DuelSummary{
		DuelID:            d.ID,
		EscrowID:          d.EscrowID,
		ChatID:            chatID,
		ChallengerID:      d.ChallengerID,
		ChallengerName:    d.ChallengerName,
		OpponentID:        d.OpponentID,
		OpponentName:      d.OpponentName,
		Wager:             d.Wager,
		WinnerID:          winnerID,
		WinnerName:        winnerName,
		IsDraw:            isDraw,
		ScoreChallenger:   sc,
		ScoreOpponent:     so,
		TargetsChallenger: tc,
		TargetsOpponent:   to,
		TimedOut:          timedOut,
		BoardMsgID:        d.BoardMsgID,
		BoardIsText:       d.BoardIsText,
		BoardSummary:      boardSummary,
	}
	if d.Wager > 0 && m.recordSettlement != nil {
		d.Status = DuelStatusFinishing
		d.settlementInFlight = true
		d.settlementGeneration++
		generation := d.settlementGeneration
		recordSettlement := m.recordSettlement
		m.mu.Unlock()
		err := recordSettlement(summary)
		m.mu.Lock()
		if m.duels[chatID] != d || d.ID != summary.DuelID || d.Status != DuelStatusFinishing || d.settlementGeneration != generation {
			m.mu.Unlock()
			return nil, false
		}
		d.settlementInFlight = false
		if err != nil {
			slog.Error("[Duel] Settlement intent not saved; retrying", "duel_id", d.ID, "error", err)
			if d.timer != nil {
				d.timer.Reset(3 * time.Second)
			}
			m.mu.Unlock()
			return nil, false
		}
	}
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.Status = DuelStatusFinished
	delete(m.duels, chatID)
	stats := m.stats
	tel := m.tel
	m.mu.Unlock()

	if stats != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		summary.NewBadges = stats.RecordDuelResult(ctx, summary)
		cancel()
	}
	if tel != nil {
		tel.Emit(EventDuelFinished, chatID, winnerID, d.Wager)
	}
	slog.Info("[WGEvent]",
		"event", EventDuelFinished,
		"duel_id", summary.DuelID,
		"chat_id", chatID,
		"winner_id", winnerID,
		"is_draw", isDraw,
		"wager", summary.Wager,
	)
	return summary, true
}
