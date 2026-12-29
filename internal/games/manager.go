/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"context"
	"errors"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	maxRecentCategoriesPerChat = 2
	maxRecentWordsPerChat      = 30
	maxTrackedHistoryChats     = 512
	snapshotCoalesceInterval   = 1 * time.Second
)

// GameManager coordinates active per-chat Word Grid rounds without holding a global lock during gameplay.
type GameManager struct {
	mu                sync.RWMutex
	games             map[int64]*WordGridGame
	startingGames     map[int64]bool
	lastEndedAt       map[int64]time.Time
	recentCategories  map[int64][]string
	recentWords       map[int64][]string
	roundTimeout      time.Duration
	finalClueWindow   time.Duration
	editInterval      time.Duration
	newGameCooldown   time.Duration
	onFinalClue       map[int64]func(summary *RoundSummary)
	quietInvalid      map[int64]bool
	groupCoinCooldown map[int64]time.Time
	stateStore        StateStore
	activeStore       *ActiveGameStore
	persistMu         sync.Mutex
	persistWG         sync.WaitGroup
	persistClosing    bool
	persistErr        error
	settingsStore     *ChatSettingsStore
	statsStore        *StatsStore
	telemetry         *TelemetryTracker
}

// DefaultManager is the global Word Grid game manager.
var DefaultManager = NewGameManagerWithCooldown(DefaultRoundTimeout, BoardEditInterval, DefaultNewGameCooldown)

// NewGameManager constructs a GameManager with configurable round timeout and board edit debounce interval.
func NewGameManager(roundTimeout, editInterval time.Duration) *GameManager {
	return NewGameManagerWithCooldown(roundTimeout, editInterval, 0)
}

// NewGameManagerWithCooldown constructs a GameManager with a per-chat post-round cooldown.
func NewGameManagerWithCooldown(roundTimeout, editInterval, newGameCooldown time.Duration) *GameManager {
	if roundTimeout <= 0 {
		roundTimeout = DefaultRoundTimeout
	}
	if editInterval <= 0 {
		editInterval = BoardEditInterval
	}
	if newGameCooldown < 0 {
		newGameCooldown = 0
	}
	clueWindow := FinalClueWindow
	if roundTimeout <= clueWindow {
		clueWindow = 0
	}
	return &GameManager{
		games:             make(map[int64]*WordGridGame),
		startingGames:     make(map[int64]bool),
		lastEndedAt:       make(map[int64]time.Time),
		recentCategories:  make(map[int64][]string),
		recentWords:       make(map[int64][]string),
		roundTimeout:      roundTimeout,
		finalClueWindow:   clueWindow,
		editInterval:      editInterval,
		newGameCooldown:   newGameCooldown,
		onFinalClue:       make(map[int64]func(summary *RoundSummary)),
		quietInvalid:      make(map[int64]bool),
		groupCoinCooldown: make(map[int64]time.Time),
	}
}

// AttachStateStore configures persistent state storage for restart recovery and quiet-mode settings.
func (m *GameManager) AttachStateStore(store StateStore) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.stateStore = store
	m.mu.Unlock()
}

// AttachActiveStore configures MongoDB/in-memory active round snapshot persistence.
func (m *GameManager) AttachActiveStore(store *ActiveGameStore) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.activeStore = store
	m.mu.Unlock()
}

// AttachSettingsStore configures per-group Word Grid settings storage.
func (m *GameManager) AttachSettingsStore(store *ChatSettingsStore) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.settingsStore = store
	m.mu.Unlock()
}

// SettingsStore returns the attached ChatSettingsStore (may be nil).
func (m *GameManager) SettingsStore() *ChatSettingsStore {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	s := m.settingsStore
	m.mu.RUnlock()
	return s
}

// AttachStatsStore configures player stats and last-scorecard storage.
func (m *GameManager) AttachStatsStore(store *StatsStore) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.statsStore = store
	m.mu.Unlock()
}

// StatsStore returns the attached StatsStore (may be nil).
func (m *GameManager) StatsStore() *StatsStore {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	s := m.statsStore
	m.mu.RUnlock()
	return s
}

// AttachTelemetry configures structured Word Grid telemetry tracking.
func (m *GameManager) AttachTelemetry(t *TelemetryTracker) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.telemetry = t
	m.mu.Unlock()
}

// Telemetry returns the attached TelemetryTracker (may be nil).
func (m *GameManager) Telemetry() *TelemetryTracker {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	t := m.telemetry
	m.mu.RUnlock()
	return t
}

// AcquireHint reserves one of the player's 2 per-round hints, runs debitFn outside the game mutex,
// and rolls back the hint slot if debitFn fails.
func (m *GameManager) AcquireHint(
	chatID, userID int64,
	debitFn func(gameID string, hintNum int) error,
) (PlacedWord, int, error) {
	return m.AcquireHintWithRefund(chatID, userID, debitFn, nil)
}

// AcquireHintWithRefund reserves a hint slot, runs debitFn outside g.mu, and re-verifies post-debit
// that the round is still active and the chosen word is still unfound (invoking refundFn if raced).
func (m *GameManager) AcquireHintWithRefund(
	chatID, userID int64,
	debitFn func(gameID string, hintNum int) error,
	refundFn func(gameID string, hintNum int),
) (PlacedWord, int, error) {
	p, err := m.AcquireHintPurchase(chatID, userID, func(p HintPurchase) error {
		if debitFn != nil {
			return debitFn(p.GameID, p.Slot)
		}
		return nil
	}, func(p HintPurchase) {
		if refundFn != nil {
			refundFn(p.GameID, p.Slot)
		}
	})
	return p.Word, p.Slot, err
}

// HintPurchase identifies one attempt, independently of its reusable logical slot.
type HintPurchase struct {
	GameID    string
	AttemptID string
	Slot      int
	Word      PlacedWord
}

func (m *GameManager) AcquireHintPurchase(chatID, userID int64,
	debitFn func(HintPurchase) error, refundFn func(HintPurchase)) (HintPurchase, error) {
	return m.acquireHintPurchaseForGame(chatID, userID, "", debitFn, refundFn)
}

func (m *GameManager) AcquireHintPurchaseForGame(chatID, userID int64, gameID string,
	debitFn func(HintPurchase) error, refundFn func(HintPurchase)) (HintPurchase, error) {
	return m.acquireHintPurchaseForGame(chatID, userID, gameID, debitFn, refundFn)
}

func (m *GameManager) acquireHintPurchaseForGame(chatID, userID int64, expectedGameID string,
	debitFn func(HintPurchase) error, refundFn func(HintPurchase)) (HintPurchase, error) {
	if userID <= 0 {
		return HintPurchase{}, ErrGameAlreadyActive
	}
	g := m.getGame(chatID)
	if g == nil {
		return HintPurchase{}, ErrNoUnfoundWords
	}

	g.mu.Lock()
	if g.Ended || !g.Ready || (expectedGameID != "" && g.GameID != expectedGameID) {
		g.mu.Unlock()
		return HintPurchase{}, ErrNoUnfoundWords
	}
	if g.PlayerHints == nil {
		g.PlayerHints = make(map[int64]int)
	}
	used := g.PlayerHints[userID]
	if used >= MaxHintsPerPlayer {
		g.mu.Unlock()
		return HintPurchase{}, ErrMaxHintsReached
	}

	var chosen *PlacedWord
	for _, w := range g.TargetOrder {
		if pw := g.TargetWords[w]; pw != nil && !pw.Found {
			cp := *pw
			chosen = &cp
			break
		}
	}
	if chosen == nil {
		g.mu.Unlock()
		return HintPurchase{}, ErrNoUnfoundWords
	}

	if g.hintReservations == nil {
		g.hintReservations = make(map[int64]map[int]string)
	}
	slots := g.hintReservations[userID]
	if slots == nil {
		slots = make(map[int]string)
		for i := 1; i <= used; i++ {
			slots[i] = "restored"
		}
		g.hintReservations[userID] = slots
	}
	hintNum := 1
	for slots[hintNum] != "" {
		hintNum++
	}
	p := HintPurchase{GameID: g.GameID, AttemptID: bson.NewObjectID().Hex(), Slot: hintNum, Word: *chosen}
	slots[hintNum] = p.AttemptID
	g.PlayerHints[userID] = len(slots)
	g.mu.Unlock()

	if debitFn != nil {
		if err := debitFn(p); err != nil {
			m.RollbackHintPurchase(chatID, userID, p)
			return HintPurchase{}, err
		}

		// Re-verify under g.mu that round didn't end and word wasn't solved while debitFn was in flight.
		g.mu.Lock()
		pwNow := g.TargetWords[chosen.Word]
		stillValid := !g.Ended && g.Ready && pwNow != nil && !pwNow.Found
		if !stillValid {
			g.mu.Unlock()
			m.RollbackHintPurchase(chatID, userID, p)
			if refundFn != nil {
				refundFn(p)
			}
			return HintPurchase{}, ErrNoUnfoundWords
		}
		g.mu.Unlock()
	}
	return p, nil
}

// RollbackHintPurchase only releases the slot owned by this attempt.
func (m *GameManager) RollbackHintPurchase(chatID, userID int64, p HintPurchase) bool {
	g := m.getGame(chatID)
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Ended || g.GameID != p.GameID || p.AttemptID == "" {
		return false
	}
	slots := g.hintReservations[userID]
	if slots[p.Slot] != p.AttemptID {
		return false
	}
	delete(slots, p.Slot)
	g.PlayerHints[userID] = len(slots)
	return true
}

// GetActiveGameID returns the active GameID for chatID, if any.
func (m *GameManager) GetActiveGameID(chatID int64) string {
	g := m.getGame(chatID)
	if g == nil {
		return ""
	}
	g.mu.Lock()
	id := g.GameID
	g.mu.Unlock()
	return id
}

// RollbackHintSlot decrements userID's used hint count (floored at 0) when hint delivery fails.
func (m *GameManager) RollbackHintSlot(chatID, userID int64) {
	if userID <= 0 {
		return
	}
	g := m.getGame(chatID)
	if g == nil {
		return
	}
	g.mu.Lock()
	if !g.Ended && g.PlayerHints != nil && g.PlayerHints[userID] > 0 {
		slots := g.hintReservations[userID]
		if len(slots) > 0 {
			last := 0
			for slot := range slots {
				if slot > last {
					last = slot
				}
			}
			delete(slots, last)
		}
		g.PlayerHints[userID]--
	}
	g.mu.Unlock()
}

// PopInterruptedChats returns and clears any chat IDs that had active games before a restart.
func (m *GameManager) PopInterruptedChats() []int64 {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	store := m.stateStore
	m.mu.RUnlock()
	if store == nil {
		return nil
	}
	return store.PopAllActiveChats()
}

// IsQuietInvalid returns true if invalid-guess replies are silenced for chatID.
func (m *GameManager) IsQuietInvalid(chatID int64) bool {
	if m == nil || chatID == 0 {
		return false
	}
	m.mu.RLock()
	val, cached := m.quietInvalid[chatID]
	store := m.stateStore
	settingsStore := m.settingsStore
	m.mu.RUnlock()
	if cached {
		return val
	}
	if settingsStore != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		s, err := settingsStore.GetSettingsWithError(ctx, chatID)
		cancel()
		if err == nil {
			m.mu.Lock()
			if len(m.quietInvalid) > maxTrackedHistoryChats {
				for cid := range m.quietInvalid {
					if cid != chatID {
						delete(m.quietInvalid, cid)
						break
					}
				}
			}
			m.quietInvalid[chatID] = s.QuietInvalid
			m.mu.Unlock()
			return s.QuietInvalid
		}
	}
	if store != nil {
		if persisted, ok := store.GetQuietInvalid(chatID); ok {
			m.mu.Lock()
			if len(m.quietInvalid) > maxTrackedHistoryChats {
				for cid := range m.quietInvalid {
					if cid != chatID {
						delete(m.quietInvalid, cid)
						break
					}
				}
			}
			m.quietInvalid[chatID] = persisted
			m.mu.Unlock()
			return persisted
		}
	}
	return false
}

// SetQuietInvalid updates and persists whether invalid-guess replies are silenced for chatID.
func (m *GameManager) SetQuietInvalid(chatID int64, quiet bool) {
	if m == nil || chatID == 0 {
		return
	}
	m.mu.Lock()
	m.quietInvalid[chatID] = quiet
	store := m.stateStore
	settingsStore := m.settingsStore
	m.mu.Unlock()
	if settingsStore != nil {
		rCtx, rCancel := context.WithTimeout(context.Background(), 3*time.Second)
		cur, err := settingsStore.GetSettingsWithError(rCtx, chatID)
		rCancel()
		if err == nil {
			cur.QuietInvalid = quiet
			wCtx, wCancel := context.WithTimeout(context.Background(), 3*time.Second)
			settingsStore.SaveSettings(wCtx, cur)
			wCancel()
		}
	}
	if store != nil {
		store.SetQuietInvalid(chatID, quiet)
	}
}

// SetFinalClueWindowForTest overrides the final-minute clue threshold for deterministic testing.
func (m *GameManager) SetFinalClueWindowForTest(d time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.finalClueWindow = d
	m.mu.Unlock()
}

// HasActiveGame returns true in O(1) if chatID currently has a ready, active Word Grid round.
func (m *GameManager) HasActiveGame(chatID int64) bool {
	g := m.getGame(chatID)
	if g == nil {
		return false
	}
	g.mu.Lock()
	active := !g.Ended && g.Ready
	g.mu.Unlock()
	return active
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
	return m.StartGameWithStarter(chatID, 0, onTimeout)
}

// StartGameWithStarter starts a new 8x8 Word Grid round for chatID with StartedBy set atomically.
func (m *GameManager) StartGameWithStarter(chatID, starterID int64, onTimeout func(chatID int64, summary *RoundSummary)) (*WordGridGame, error) {
	if !m.admitGamePersistenceOperation() {
		return nil, errors.New("game manager draining")
	}
	defer m.persistWG.Done()
	if m == nil || chatID == 0 {
		return nil, ErrGameAlreadyActive
	}
	m.mu.Lock()
	if m.startingGames == nil {
		m.startingGames = make(map[int64]bool)
	}
	if m.games[chatID] != nil || m.startingGames[chatID] {
		m.mu.Unlock()
		return nil, ErrGameAlreadyActive
	}
	endedAt := m.lastEndedAt[chatID]
	if m.newGameCooldown > 0 && !endedAt.IsZero() {
		if elapsed := time.Since(endedAt); elapsed < m.newGameCooldown {
			rem := m.newGameCooldown - elapsed
			m.mu.Unlock()
			return nil, &CooldownError{Remaining: rem}
		}
	}
	m.startingGames[chatID] = true
	recentCats := append([]string(nil), m.recentCategories[chatID]...)
	recentWordList := append([]string(nil), m.recentWords[chatID]...)
	settingsStore := m.settingsStore
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.startingGames, chatID)
		m.mu.Unlock()
	}()

	recentWordSet := make(map[string]struct{}, len(recentWordList))
	for _, w := range recentWordList {
		recentWordSet[w] = struct{}{}
	}

	roundOpts := RoundOptions{Difficulty: DifficultyNormal}
	roundTimeout := m.roundTimeout
	if settingsStore != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		s := settingsStore.GetSettings(ctx, chatID)
		cancel()
		roundOpts.Difficulty = s.Difficulty
		roundOpts.EnabledCategories = s.EnabledCategoryNames()
		if roundTimeout >= 5*time.Minute && s.RoundDurationMinutes >= 5 {
			roundTimeout = time.Duration(s.RoundDurationMinutes) * time.Minute
		}
	}

	game, err := NewWordGridGameWithOptions(chatID, nil, recentCats, recentWordSet, roundOpts)
	if err != nil {
		return nil, err
	}
	game.RoundTimeout = roundTimeout
	game.Deadline = time.Now().Add(roundTimeout)
	game.StartedBy = starterID
	game.onTimeout = onTimeout

	m.mu.Lock()
	if m.games[chatID] != nil {
		m.mu.Unlock()
		return nil, ErrGameAlreadyActive
	}
	if m.newGameCooldown > 0 {
		if curEnded := m.lastEndedAt[chatID]; !curEnded.IsZero() {
			if elapsed := time.Since(curEnded); elapsed < m.newGameCooldown {
				rem := m.newGameCooldown - elapsed
				m.mu.Unlock()
				return nil, &CooldownError{Remaining: rem}
			}
		}
		delete(m.lastEndedAt, chatID)
		if len(m.lastEndedAt) > 256 {
			now := time.Now()
			for cid, ts := range m.lastEndedAt {
				if now.Sub(ts) >= m.newGameCooldown {
					delete(m.lastEndedAt, cid)
				}
			}
		}
	}
	m.games[chatID] = game
	m.recordChatHistoryLocked(chatID, game)
	store := m.stateStore
	m.mu.Unlock()

	if store != nil {
		store.AddActiveChat(chatID)
	}

	game.mu.Lock()
	m.resetInactivityTimerLocked(game)
	game.mu.Unlock()

	return game, nil
}

// SetFinalClueHandler registers a callback invoked when <= 60s remain in chatID's active round.
func (m *GameManager) SetFinalClueHandler(chatID int64, cb func(summary *RoundSummary)) {
	if m == nil || chatID == 0 {
		return
	}
	m.mu.Lock()
	if cb == nil {
		delete(m.onFinalClue, chatID)
	} else {
		m.onFinalClue[chatID] = cb
	}
	m.mu.Unlock()
}

func (m *GameManager) recordChatHistoryLocked(chatID int64, g *WordGridGame) {
	if g == nil {
		return
	}
	if len(m.recentCategories) > maxTrackedHistoryChats {
		for cid := range m.recentCategories {
			if cid != chatID && m.games[cid] == nil {
				delete(m.recentCategories, cid)
				delete(m.recentWords, cid)
				break
			}
		}
	}
	cats := append(m.recentCategories[chatID], g.Category)
	if len(cats) > maxRecentCategoriesPerChat {
		cats = cats[len(cats)-maxRecentCategoriesPerChat:]
	}
	m.recentCategories[chatID] = cats

	words := append(m.recentWords[chatID], g.TargetOrder...)
	words = append(words, g.BonusOrder...)
	if len(words) > maxRecentWordsPerChat {
		words = words[len(words)-maxRecentWordsPerChat:]
	}
	m.recentWords[chatID] = words
}

// SetMemberCount records the group's member count on the active round for coin eligibility checks.
func (m *GameManager) SetMemberCount(chatID int64, count int) {
	g := m.getGame(chatID)
	if g == nil || count <= 0 {
		return
	}
	g.mu.Lock()
	if !g.Ended {
		g.MemberCount = count
	}
	g.mu.Unlock()
}

// CheckGroupCoinCooldown returns remaining cooldown if chatID is within cooldown, or (0, true) if eligible.
func (m *GameManager) CheckGroupCoinCooldown(chatID int64, cooldown time.Duration) (time.Duration, bool) {
	if m == nil || chatID == 0 || cooldown <= 0 {
		return 0, true
	}
	m.mu.RLock()
	last, ok := m.groupCoinCooldown[chatID]
	store := m.stateStore
	m.mu.RUnlock()

	if !ok && store != nil {
		if persisted, found := store.GetGroupCoinCooldownAt(chatID); found {
			last = persisted
			ok = true
			m.mu.Lock()
			m.groupCoinCooldown[chatID] = persisted
			m.mu.Unlock()
		}
	}
	if ok && !last.IsZero() {
		if elapsed := time.Since(last); elapsed < cooldown {
			return cooldown - elapsed, false
		}
	}
	return 0, true
}

// TryClaimGroupCoinCooldown atomically checks and claims the per-group coin cooldown.
func (m *GameManager) TryClaimGroupCoinCooldown(chatID int64, cooldown time.Duration) (time.Duration, bool) {
	if m == nil || chatID == 0 || cooldown <= 0 {
		return 0, true
	}
	m.mu.Lock()
	last, ok := m.groupCoinCooldown[chatID]
	store := m.stateStore
	if !ok && store != nil {
		if persisted, found := store.GetGroupCoinCooldownAt(chatID); found {
			last = persisted
			ok = true
		}
	}
	if ok && !last.IsZero() {
		if elapsed := time.Since(last); elapsed < cooldown {
			rem := cooldown - elapsed
			m.mu.Unlock()
			return rem, false
		}
	}
	now := time.Now()
	if len(m.groupCoinCooldown) > maxTrackedHistoryChats {
		for cid, ts := range m.groupCoinCooldown {
			if now.Sub(ts) >= cooldown {
				delete(m.groupCoinCooldown, cid)
			}
		}
	}
	m.groupCoinCooldown[chatID] = now
	m.mu.Unlock()
	if store != nil {
		store.SetGroupCoinCooldownAt(chatID, now)
	}
	return 0, true
}

// SetStarter records the Telegram user ID who started the active round.
func (m *GameManager) SetStarter(chatID, userID int64) {
	g := m.getGame(chatID)
	if g == nil || userID == 0 {
		return
	}
	g.mu.Lock()
	if !g.Ended {
		g.StartedBy = userID
	}
	g.mu.Unlock()
}

// IsStarter returns true if userID started the active round in chatID.
func (m *GameManager) IsStarter(chatID, userID int64) bool {
	if userID == 0 {
		return false
	}
	g := m.getGame(chatID)
	if g == nil {
		return false
	}
	g.mu.Lock()
	ok := g.StartedBy == userID
	g.mu.Unlock()
	return ok
}

// SwapFeedbackMessageID atomically replaces LastFeedbackMsgID for chatID and returns the previous ID.
func (m *GameManager) SwapFeedbackMessageID(chatID, newMsgID int64) int64 {
	g := m.getGame(chatID)
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Ended {
		return 0
	}
	prev := g.LastFeedbackMsgID
	g.LastFeedbackMsgID = newMsgID
	return prev
}

// SetBoardMessageID records the Telegram message ID of the posted photo grid board and marks the game ready.
func (m *GameManager) SetBoardMessageID(chatID int64, gameID string, msgID int64) bool {
	return m.SetBoardMessage(chatID, gameID, msgID, false)
}

// SetBoardMessage records the Telegram message ID and type (photo vs text fallback) and marks the game ready.
// gameID is the identity captured before the Telegram send began.
func (m *GameManager) SetBoardMessage(chatID int64, gameID string, msgID int64, isText bool) bool {
	g := m.getGame(chatID)
	if g == nil || gameID == "" {
		return false
	}
	g.mu.Lock()
	if !g.Ended && g.GameID == gameID {
		if msgID != 0 {
			g.BoardMessageID = msgID
		}
		g.BoardIsText = isText
		g.Ready = true
		timeout := g.RoundTimeout
		if timeout <= 0 {
			timeout = m.roundTimeout
		}
		g.Deadline = time.Now().Add(timeout)
		m.scheduleSnapshotPersistLocked(g)
		g.mu.Unlock()
		return true
	}
	g.mu.Unlock()
	return false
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
	if cooldown > 0 && !g.lastPhotoEdit.IsZero() {
		elapsed := time.Since(g.lastPhotoEdit)
		if elapsed < cooldown {
			return nil, cooldown - elapsed, false
		}
	}
	g.lastMediaRefresh = g.lastPhotoEdit
	g.lastPhotoEdit = time.Now()
	g.editSeq++
	return g.SummaryLocked(false), 0, true
}

// RefundMediaRefresh restores the previous photo-edit timestamp when a manual refresh fails.
func (m *GameManager) RefundMediaRefresh(chatID int64) {
	g := m.getGame(chatID)
	if g == nil {
		return
	}
	g.mu.Lock()
	if !g.Ended {
		g.lastPhotoEdit = g.lastMediaRefresh
	}
	g.mu.Unlock()
}

// TryAcquireGridCommand returns a RoundSummary, old BoardMessageID, and acquisition timestamp for /grid reposting,
// guarded by a dedicated per-chat cooldown without mutating editSeq or lastPhotoEdit.
func (m *GameManager) TryAcquireGridCommand(chatID int64, cooldown time.Duration) (*RoundSummary, int64, time.Time, time.Duration, bool) {
	return m.tryAcquireGridCommand(chatID, "", cooldown)
}

func (m *GameManager) TryAcquireGridCommandForGame(chatID int64, gameID string, cooldown time.Duration) (*RoundSummary, int64, time.Time, time.Duration, bool) {
	return m.tryAcquireGridCommand(chatID, gameID, cooldown)
}

func (m *GameManager) tryAcquireGridCommand(chatID int64, expectedGameID string, cooldown time.Duration) (*RoundSummary, int64, time.Time, time.Duration, bool) {
	g := m.getGame(chatID)
	if g == nil {
		return nil, 0, time.Time{}, 0, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Ended || (expectedGameID != "" && g.GameID != expectedGameID) {
		return nil, 0, time.Time{}, 0, false
	}
	if cooldown > 0 && !g.lastGridCmd.IsZero() {
		elapsed := time.Since(g.lastGridCmd)
		if elapsed < cooldown {
			return nil, 0, time.Time{}, cooldown - elapsed, false
		}
	}
	now := time.Now()
	g.prevGridCmd = g.lastGridCmd
	g.lastGridCmd = now
	return g.SummaryLocked(false), g.BoardMessageID, now, 0, true
}

// RefundGridCommand restores the previous /grid cooldown timestamp only if lastGridCmd still matches acquiredAt (CAS).
func (m *GameManager) RefundGridCommand(chatID int64, acquiredAt time.Time) {
	g := m.getGame(chatID)
	if g == nil {
		return
	}
	g.mu.Lock()
	if !g.Ended && !acquiredAt.IsZero() && g.lastGridCmd.Equal(acquiredAt) {
		g.lastGridCmd = g.prevGridCmd
	}
	g.mu.Unlock()
}

// IsBoardEditCurrent returns true if chatID still has an active, unended round at editSeq.
func (m *GameManager) IsBoardEditCurrent(chatID int64, editSeq uint64) bool {
	g := m.getGame(chatID)
	if g == nil {
		return false
	}
	g.mu.Lock()
	ok := !g.Ended && g.Ready && g.editSeq == editSeq
	g.mu.Unlock()
	return ok
}

// AbortGame removes an unposted/failed game without triggering the post-round cooldown.
func (m *GameManager) AbortGame(chatID int64) {
	if !m.admitGamePersistenceOperation() {
		return
	}
	defer m.persistWG.Done()
	m.mu.Lock()
	g := m.games[chatID]
	if g != nil {
		delete(m.games, chatID)
	}
	delete(m.onFinalClue, chatID)
	store := m.stateStore
	m.mu.Unlock()

	if store != nil {
		store.RemoveActiveChat(chatID)
	}

	if g == nil {
		return
	}
	g.mu.Lock()
	g.Ended = true
	g.editSeq++
	stopTimersLocked(g)
	g.mu.Unlock()
	m.deleteSnapshotAsync(g)
}

// EndGame terminates an active round early and returns its final RoundSummary.
func (m *GameManager) EndGame(chatID int64) (*RoundSummary, bool) {
	return m.endGame(chatID, "")
}

func (m *GameManager) EndGameForGame(chatID int64, gameID string) (*RoundSummary, bool) {
	return m.endGame(chatID, gameID)
}

func (m *GameManager) endGame(chatID int64, expectedGameID string) (*RoundSummary, bool) {
	if !m.admitGamePersistenceOperation() {
		return nil, false
	}
	defer m.persistWG.Done()
	m.mu.Lock()
	g := m.games[chatID]
	if g != nil && expectedGameID != "" && g.GameID != expectedGameID {
		m.mu.Unlock()
		return nil, false
	}
	if g != nil {
		delete(m.games, chatID)
		m.lastEndedAt[chatID] = time.Now()
	}
	delete(m.onFinalClue, chatID)
	store := m.stateStore
	m.mu.Unlock()

	if store != nil {
		store.RemoveActiveChat(chatID)
	}

	if g == nil {
		return nil, false
	}

	g.mu.Lock()
	if g.Ended {
		g.mu.Unlock()
		return nil, false
	}
	g.Ended = true
	g.editSeq++
	stopTimersLocked(g)
	summary := g.SummaryLocked(false)
	g.mu.Unlock()
	m.deleteSnapshotAsync(g)
	m.onRoundFinished(summary)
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
	if !m.admitGamePersistenceOperation() {
		return GuessOutcome{Result: GuessInvalid}, nil
	}
	defer m.persistWG.Done()
	g := m.getGame(chatID)
	if g == nil {
		return GuessOutcome{Result: GuessInvalid}, nil
	}

	g.mu.Lock()
	if g.Ended || !g.Ready {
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
		g.editSeq++
		stopTimersLocked(g)
		summary := g.SummaryLocked(false)
		g.mu.Unlock()

		m.mu.Lock()
		if m.games[chatID] == g {
			delete(m.games, chatID)
			m.lastEndedAt[chatID] = time.Now()
		}
		delete(m.onFinalClue, chatID)
		store := m.stateStore
		m.mu.Unlock()
		if store != nil {
			store.RemoveActiveChat(chatID)
		}
		m.deleteSnapshotAsync(g)
		m.onRoundFinished(summary)
		return outcome, summary
	}

	g.dirtyBoard = true
	m.scheduleBoardEditLocked(g, onBoardEdit)
	m.scheduleSnapshotPersistLocked(g)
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
	if g.finalClueTimer != nil {
		g.finalClueTimer.Stop()
		g.finalClueTimer = nil
	}
	if g.snapshotTimer != nil {
		g.snapshotTimer.Stop()
		g.snapshotTimer = nil
	}
	g.dirtyBoard = false
	g.snapshotDirty = false
}

func (m *GameManager) resetInactivityTimerLocked(g *WordGridGame) {
	if g.inactivityTimer != nil {
		g.inactivityTimer.Stop()
	}
	if g.finalClueTimer != nil {
		g.finalClueTimer.Stop()
		g.finalClueTimer = nil
	}

	timeout := g.RoundTimeout
	if timeout <= 0 {
		timeout = m.roundTimeout
	}
	g.Deadline = time.Now().Add(timeout)

	chatID := g.ChatID
	g.inactivityTimer = time.AfterFunc(timeout, func() {
		m.expireGame(chatID, g)
	})

	if m.finalClueWindow > 0 && timeout > m.finalClueWindow && !g.FinalMinuteClue {
		clueDelay := timeout - m.finalClueWindow
		g.finalClueTimer = time.AfterFunc(clueDelay, func() {
			m.triggerFinalClue(chatID, g)
		})
	}
}

func (m *GameManager) triggerFinalClue(chatID int64, target *WordGridGame) {
	m.mu.RLock()
	cur := m.games[chatID]
	cb := m.onFinalClue[chatID]
	m.mu.RUnlock()
	if cur != target || target == nil {
		return
	}

	target.mu.Lock()
	if target.Ended || target.FinalMinuteClue {
		target.mu.Unlock()
		return
	}
	target.FinalMinuteClue = true
	target.editSeq++
	summary := target.SummaryLocked(false)
	target.mu.Unlock()

	if cb != nil {
		cb(summary)
	}
}

func (m *GameManager) expireGame(chatID int64, target *WordGridGame) {
	if !m.admitGamePersistenceOperation() {
		return
	}
	defer m.persistWG.Done()
	m.mu.Lock()
	cur := m.games[chatID]
	if cur != target {
		m.mu.Unlock()
		return
	}
	delete(m.games, chatID)
	delete(m.onFinalClue, chatID)
	m.lastEndedAt[chatID] = time.Now()
	store := m.stateStore
	m.mu.Unlock()

	if store != nil {
		store.RemoveActiveChat(chatID)
	}
	target.mu.Lock()
	if target.Ended {
		target.mu.Unlock()
		return
	}
	target.Ended = true
	target.editSeq++
	stopTimersLocked(target)
	summary := target.SummaryLocked(true)
	cb := target.onTimeout
	target.mu.Unlock()
	m.deleteSnapshotAsync(target)

	m.onRoundFinished(summary)
	if cb != nil {
		cb(chatID, summary)
	}
}

func (m *GameManager) onRoundFinished(summary *RoundSummary) {
	if m == nil || summary == nil {
		return
	}
	m.mu.RLock()
	ss := m.statsStore
	tel := m.telemetry
	m.mu.RUnlock()
	if tel != nil {
		tel.Emit(EventRoundFinished, summary.ChatID, 0, int64(summary.TargetsFound))
	}
	if ss != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		summary.NewBadges = ss.RecordRoundSummary(ctx, summary)
		cancel()
	}
}

// RestoreGame re-registers a persisted ActiveGameSnapshot with its remaining duration.
func (m *GameManager) RestoreGame(
	snap ActiveGameSnapshot,
	remaining time.Duration,
	onTimeout func(chatID int64, summary *RoundSummary),
) *WordGridGame {
	if m == nil || snap.ChatID == 0 || remaining <= 0 {
		return nil
	}
	g := GameFromSnapshot(snap)
	configuredTimeout := m.roundTimeout
	if m.settingsStore != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		s := m.settingsStore.GetSettings(ctx, snap.ChatID)
		cancel()
		if s.RoundDurationMinutes >= 5 {
			configuredTimeout = time.Duration(s.RoundDurationMinutes) * time.Minute
		}
	}
	if configuredTimeout <= 0 {
		configuredTimeout = remaining
	}
	g.RoundTimeout = configuredTimeout
	g.Deadline = time.Now().Add(remaining)
	g.onTimeout = onTimeout
	if m.finalClueWindow > 0 && remaining <= m.finalClueWindow {
		g.FinalMinuteClue = true
	}

	m.mu.Lock()
	if m.games[snap.ChatID] != nil {
		m.mu.Unlock()
		return nil
	}
	m.games[snap.ChatID] = g
	store := m.stateStore
	m.mu.Unlock()

	if store != nil {
		store.AddActiveChat(snap.ChatID)
	}

	g.mu.Lock()
	g.inactivityTimer = time.AfterFunc(remaining, func() {
		m.expireGame(snap.ChatID, g)
	})
	if m.finalClueWindow > 0 && remaining > m.finalClueWindow && !g.FinalMinuteClue {
		clueDelay := remaining - m.finalClueWindow
		g.finalClueTimer = time.AfterFunc(clueDelay, func() {
			m.triggerFinalClue(snap.ChatID, g)
		})
	}
	g.mu.Unlock()

	return g
}

func (m *GameManager) scheduleSnapshotPersistLocked(g *WordGridGame) {
	if m == nil || g == nil || g.Ended || !g.Ready {
		return
	}
	m.mu.RLock()
	activeStore := m.activeStore
	m.mu.RUnlock()
	if activeStore == nil {
		return
	}

	g.snapshotDirty = true
	if g.lastSnapshotAt.IsZero() || time.Since(g.lastSnapshotAt) >= snapshotCoalesceInterval {
		if g.snapshotTimer != nil {
			g.snapshotTimer.Stop()
			g.snapshotTimer = nil
		}
		g.snapshotDirty = false
		g.lastSnapshotAt = time.Now()
		snap := g.SnapshotLocked()
		m.queueSnapshot(activeStore, snap)
		return
	}
	if g.snapshotTimer != nil {
		return
	}
	delay := snapshotCoalesceInterval - time.Since(g.lastSnapshotAt)
	if delay <= 0 {
		delay = snapshotCoalesceInterval
	}
	g.snapshotTimer = time.AfterFunc(delay, func() {
		g.mu.Lock()
		g.snapshotTimer = nil
		if g.Ended || !g.snapshotDirty {
			g.mu.Unlock()
			return
		}
		g.snapshotDirty = false
		g.lastSnapshotAt = time.Now()
		snap := g.SnapshotLocked()
		m.queueSnapshot(activeStore, snap)
		g.mu.Unlock()
	})
}

func (m *GameManager) queueSnapshot(store *ActiveGameStore, snap ActiveGameSnapshot) {
	m.persistMu.Lock()
	if m.persistClosing {
		m.persistMu.Unlock()
		return
	}
	m.persistWG.Add(1)
	m.persistMu.Unlock()
	go func() {
		defer m.persistWG.Done()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var err error
		if snap.Terminal {
			err = store.DeleteSnapshot(ctx, snap)
		} else {
			err = store.UpsertSnapshot(ctx, snap)
		}
		if err != nil {
			m.persistMu.Lock()
			m.persistErr = errors.Join(m.persistErr, err)
			m.persistMu.Unlock()
		}
	}()
}
func (m *GameManager) admitGamePersistenceOperation() bool {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()
	if m.persistClosing {
		return false
	}
	m.persistWG.Add(1)
	return true
}

// End callbacks are already admitted to the drain before removing a round.
func (m *GameManager) deleteSnapshotAsync(g *WordGridGame) {
	if m == nil || g == nil {
		return
	}
	m.mu.RLock()
	store := m.activeStore
	m.mu.RUnlock()
	if store == nil {
		return
	}
	g.mu.Lock()
	snap := g.SnapshotLocked()
	snap.Terminal = true
	g.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := store.DeleteSnapshot(ctx, snap); err != nil {
		m.persistMu.Lock()
		m.persistErr = errors.Join(m.persistErr, err)
		m.persistMu.Unlock()
	}
}

// FlushSnapshots synchronously persists all active rounds to ActiveGameStore on graceful shutdown.
func (m *GameManager) FlushSnapshots(ctx context.Context) error {
	if m == nil {
		return nil
	}
	m.persistMu.Lock()
	m.persistClosing = true
	m.persistMu.Unlock()
	done := make(chan struct{})
	go func() { m.persistWG.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	m.persistMu.Lock()
	failure := m.persistErr
	m.persistMu.Unlock()

	m.mu.RLock()
	activeStore := m.activeStore
	activeGames := make([]*WordGridGame, 0, len(m.games))
	for _, g := range m.games {
		if g != nil {
			activeGames = append(activeGames, g)
		}
	}
	m.mu.RUnlock()
	if activeStore == nil || len(activeGames) == 0 {
		return failure
	}

	for _, g := range activeGames {
		g.mu.Lock()
		if g.Ended || !g.Ready {
			g.mu.Unlock()
			continue
		}
		stopTimersLocked(g)
		snap := g.SnapshotLocked()
		g.mu.Unlock()
		failure = errors.Join(failure, activeStore.UpsertSnapshot(ctx, snap))
	}
	return failure
}

func (m *GameManager) scheduleBoardEditLocked(g *WordGridGame, onBoardEdit func(summary *RoundSummary)) {
	if onBoardEdit == nil {
		return
	}
	if g.lastPhotoEdit.IsZero() || time.Since(g.lastPhotoEdit) >= m.editInterval {
		if g.boardEditTimer != nil {
			g.boardEditTimer.Stop()
			g.boardEditTimer = nil
		}
		g.dirtyBoard = false
		g.lastPhotoEdit = time.Now()
		g.editSeq++
		summary := g.SummaryLocked(false)
		go onBoardEdit(summary)
		return
	}
	if g.boardEditTimer != nil {
		return
	}
	delay := m.editInterval - time.Since(g.lastPhotoEdit)
	if delay <= 0 {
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
		g.lastPhotoEdit = time.Now()
		g.editSeq++
		summary := g.SummaryLocked(false)
		g.mu.Unlock()

		onBoardEdit(summary)
	})
}
