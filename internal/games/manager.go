/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"sync"
	"time"
)

// GameManager coordinates active per-chat Word Grid rounds without holding a global lock during gameplay.
type GameManager struct {
	mu           sync.RWMutex
	games        map[int64]*WordGridGame
	roundTimeout time.Duration
	editInterval time.Duration
}

// DefaultManager is the global Word Grid game manager.
var DefaultManager = NewGameManager(DefaultRoundTimeout, BoardEditInterval)

// NewGameManager constructs a GameManager with configurable round timeout and board edit debounce interval.
func NewGameManager(roundTimeout, editInterval time.Duration) *GameManager {
	if roundTimeout <= 0 {
		roundTimeout = DefaultRoundTimeout
	}
	if editInterval <= 0 {
		editInterval = BoardEditInterval
	}
	return &GameManager{
		games:        make(map[int64]*WordGridGame),
		roundTimeout: roundTimeout,
		editInterval: editInterval,
	}
}

// HasActiveGame returns true in O(1) if chatID currently has an active Word Grid round.
func (m *GameManager) HasActiveGame(chatID int64) bool {
	if m == nil || chatID == 0 {
		return false
	}
	m.mu.RLock()
	g := m.games[chatID]
	m.mu.RUnlock()
	return g != nil
}

func (m *GameManager) getGame(chatID int64) *WordGridGame {
	if m == nil || chatID == 0 {
		return nil
	}
	m.mu.RLock()
	g := m.games[chatID]
	m.mu.RUnlock()
	return g
}

// StartGame starts a new 8x8 Word Grid round for chatID if none is active.
func (m *GameManager) StartGame(chatID int64, onTimeout func(chatID int64, summary *RoundSummary)) (*WordGridGame, error) {
	if m == nil || chatID == 0 {
		return nil, ErrGameAlreadyActive
	}
	m.mu.RLock()
	existing := m.games[chatID]
	m.mu.RUnlock()
	if existing != nil {
		return nil, ErrGameAlreadyActive
	}

	game, err := NewWordGridGame(chatID, nil)
	if err != nil {
		return nil, err
	}
	game.onTimeout = onTimeout

	m.mu.Lock()
	if m.games[chatID] != nil {
		m.mu.Unlock()
		return nil, ErrGameAlreadyActive
	}
	m.games[chatID] = game
	m.mu.Unlock()

	game.mu.Lock()
	m.resetInactivityTimerLocked(game)
	game.mu.Unlock()

	return game, nil
}

// SetBoardMessageID records the Telegram message ID of the posted grid board.
func (m *GameManager) SetBoardMessageID(chatID, msgID int64) {
	g := m.getGame(chatID)
	if g == nil || msgID == 0 {
		return
	}
	g.mu.Lock()
	g.BoardMessageID = msgID
	g.mu.Unlock()
}

// GetBoardMessageID returns the recorded Telegram message ID of the active grid board.
func (m *GameManager) GetBoardMessageID(chatID int64) int64 {
	g := m.getGame(chatID)
	if g == nil {
		return 0
	}
	g.mu.Lock()
	id := g.BoardMessageID
	g.mu.Unlock()
	return id
}

// TryAcquireMediaRefresh returns a RoundSummary snapshot if chatID has an active game and
// the per-chat media refresh cooldown has elapsed. Otherwise it returns the remaining wait.
func (m *GameManager) TryAcquireMediaRefresh(chatID int64, cooldown time.Duration) (*RoundSummary, time.Duration, bool) {
	g := m.getGame(chatID)
	if g == nil {
		return nil, 0, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Ended {
		return nil, 0, false
	}
	if cooldown > 0 && !g.lastMediaRefresh.IsZero() {
		elapsed := time.Since(g.lastMediaRefresh)
		if elapsed < cooldown {
			return nil, cooldown - elapsed, false
		}
	}
	g.lastMediaRefresh = time.Now()
	return g.SummaryLocked(false), 0, true
}

// EndGame terminates an active round early and returns its final RoundSummary.
func (m *GameManager) EndGame(chatID int64) (*RoundSummary, bool) {
	m.mu.Lock()
	g := m.games[chatID]
	if g != nil {
		delete(m.games, chatID)
	}
	m.mu.Unlock()

	if g == nil {
		return nil, false
	}

	g.mu.Lock()
	if g.Ended {
		g.mu.Unlock()
		return nil, false
	}
	g.Ended = true
	stopTimersLocked(g)
	summary := g.SummaryLocked(false)
	g.mu.Unlock()
	return summary, true
}

// ProcessGuess validates a guess under the per-game mutex, coalesces board edits to avoid FloodWait,
// and auto-completes the round when all 10 target words are found.
func (m *GameManager) ProcessGuess(
	chatID int64,
	word string,
	playerName string,
	playerID int64,
	onBoardEdit func(summary *RoundSummary),
) (GuessOutcome, *RoundSummary) {
	g := m.getGame(chatID)
	if g == nil {
		return GuessOutcome{Result: GuessInvalid}, nil
	}

	g.mu.Lock()
	if g.Ended {
		g.mu.Unlock()
		return GuessOutcome{Result: GuessInvalid}, nil
	}

	outcome := ValidatePlacedWord(g, word, playerName, playerID)
	if outcome.Result != GuessTargetHit && outcome.Result != GuessBonusHit {
		g.mu.Unlock()
		return outcome, nil
	}

	m.resetInactivityTimerLocked(g)

	if outcome.Completed {
		g.Ended = true
		stopTimersLocked(g)
		summary := g.SummaryLocked(false)
		g.mu.Unlock()

		m.mu.Lock()
		if m.games[chatID] == g {
			delete(m.games, chatID)
		}
		m.mu.Unlock()
		return outcome, summary
	}

	g.dirtyBoard = true
	m.scheduleBoardEditLocked(g, onBoardEdit)
	g.mu.Unlock()
	return outcome, nil
}

func stopTimersLocked(g *WordGridGame) {
	if g.boardEditTimer != nil {
		g.boardEditTimer.Stop()
		g.boardEditTimer = nil
	}
	if g.inactivityTimer != nil {
		g.inactivityTimer.Stop()
		g.inactivityTimer = nil
	}
	g.dirtyBoard = false
}

func (m *GameManager) resetInactivityTimerLocked(g *WordGridGame) {
	if g.inactivityTimer != nil {
		g.inactivityTimer.Stop()
	}
	chatID := g.ChatID
	g.inactivityTimer = time.AfterFunc(m.roundTimeout, func() {
		m.expireGame(chatID, g)
	})
}

func (m *GameManager) expireGame(chatID int64, target *WordGridGame) {
	m.mu.Lock()
	cur := m.games[chatID]
	if cur != target {
		m.mu.Unlock()
		return
	}
	delete(m.games, chatID)
	m.mu.Unlock()

	target.mu.Lock()
	if target.Ended {
		target.mu.Unlock()
		return
	}
	target.Ended = true
	stopTimersLocked(target)
	summary := target.SummaryLocked(true)
	cb := target.onTimeout
	target.mu.Unlock()

	if cb != nil {
		cb(chatID, summary)
	}
}

func (m *GameManager) scheduleBoardEditLocked(g *WordGridGame, onBoardEdit func(summary *RoundSummary)) {
	if onBoardEdit == nil || g.boardEditTimer != nil {
		return
	}
	delay := m.editInterval
	if g.lastBoardEdit.IsZero() || time.Since(g.lastBoardEdit) >= m.editInterval {
		// Wait a short coalescing window or flush cleanly at most once per editInterval.
		delay = m.editInterval
	}
	g.boardEditTimer = time.AfterFunc(delay, func() {
		g.mu.Lock()
		g.boardEditTimer = nil
		if g.Ended || !g.dirtyBoard {
			g.mu.Unlock()
			return
		}
		g.dirtyBoard = false
		g.lastBoardEdit = time.Now()
		summary := g.SummaryLocked(false)
		g.mu.Unlock()

		onBoardEdit(summary)
	})
}
