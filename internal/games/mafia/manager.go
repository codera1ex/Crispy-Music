/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package mafia

import (
	"context"
	"sync"
	"time"
)

// Manager coordinates per-chat Mafia GameRooms and user-to-chat DM routing.
type Manager struct {
	mu            sync.RWMutex
	rooms         map[int64]*GameRoom
	userToChat    map[int64]int64
	cfg           Config
	onGameEnded   func(GameResult)
	buffStore     BuffStore
	settingsStore GroupSettingsStore
}

// Stats holds a thread-safe snapshot of active Mafia rooms and players.
type Stats struct {
	ActiveRooms   int
	ActivePlayers int
}

// NewManager creates a Mafia room manager with the given configuration.
func NewManager(cfg Config) *Manager {
	return &Manager{
		rooms:      make(map[int64]*GameRoom),
		userToChat: make(map[int64]int64),
		cfg:        cfg,
	}
}

// DefaultManager is the package-level Mafia manager used by bot handlers.
var DefaultManager = NewManager(DefaultConfig())

type managerDispatcher struct {
	mgr   *Manager
	inner Dispatcher
}

func (d *managerDispatcher) SendGroupMessage(chatID int64, htmlText string, keyboard *InlineKeyboard) {
	if d.inner != nil {
		d.inner.SendGroupMessage(chatID, htmlText, keyboard)
	}
}

func (d *managerDispatcher) SendDM(userID int64, htmlText string, keyboard *InlineKeyboard) error {
	if d.inner != nil {
		return d.inner.SendDM(userID, htmlText, keyboard)
	}
	return nil
}

func (d *managerDispatcher) OnGameEnded(chatID int64, playerIDs []int64) {
	d.mgr.removeRoom(chatID, playerIDs)
	if d.inner != nil {
		d.inner.OnGameEnded(chatID, playerIDs)
	}
}

// SetOnGameEnded registers a callback invoked once whenever any managed room ends.
func (m *Manager) SetOnGameEnded(fn func(GameResult)) {
	m.mu.Lock()
	m.onGameEnded = fn
	m.mu.Unlock()
}

// SetBuffStore registers the persistent buff/stats store for newly created rooms.
func (m *Manager) SetBuffStore(store BuffStore) {
	m.mu.Lock()
	m.buffStore = store
	m.mu.Unlock()
}

// SetGroupSettingsStore registers the per-group settings store for newly created rooms.
func (m *Manager) SetGroupSettingsStore(store GroupSettingsStore) {
	m.mu.Lock()
	m.settingsStore = store
	m.mu.Unlock()
}

// CreateRoom opens a new Mafia game in registration phase for chatID.
func (m *Manager) CreateRoom(chatID, starterID int64, botUsername string, dispatcher Dispatcher) (*GameRoom, error) {
	m.mu.RLock()
	ss := m.settingsStore
	baseCfg := m.cfg
	m.mu.RUnlock()

	if ss != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if gs, err := ss.GetGroupSettings(ctx, chatID); err == nil {
			baseCfg = gs.ApplyToConfig(baseCfg)
		}
		cancel()
	}

	m.mu.Lock()
	if existing, ok := m.rooms[chatID]; ok {
		if existing.Snapshot().Phase != PhaseEnded {
			m.mu.Unlock()
			return nil, ErrGameAlreadyActive
		}
		delete(m.rooms, chatID)
	}

	wrapped := &managerDispatcher{mgr: m, inner: dispatcher}
	room := NewGameRoom(chatID, starterID, botUsername, baseCfg, wrapped)
	if m.onGameEnded != nil {
		room.SetOnGameEnded(m.onGameEnded)
	}
	if m.buffStore != nil {
		room.SetBuffStore(m.buffStore)
	}
	m.rooms[chatID] = room
	m.mu.Unlock()

	room.BeginRegistration()
	return room, nil
}

// GetRoom returns the active GameRoom for chatID, if any.
func (m *Manager) GetRoom(chatID int64) (*GameRoom, bool) {
	m.mu.RLock()
	room, ok := m.rooms[chatID]
	m.mu.RUnlock()
	if !ok || room == nil {
		return nil, false
	}
	if room.Snapshot().Phase == PhaseEnded {
		return nil, false
	}
	return room, true
}

// JoinRoom adds a player to chatID's room and records their DM routing mapping.
func (m *Manager) JoinRoom(chatID, userID int64, name, username string) (*GameRoom, int, error) {
	if m == nil || chatID == 0 || userID <= 0 {
		return nil, 0, ErrNoActiveGame
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	room := m.rooms[chatID]
	if room == nil || room.Snapshot().Phase == PhaseEnded {
		return nil, 0, ErrNoActiveGame
	}
	if currentChat, exists := m.userToChat[userID]; exists && currentChat != chatID {
		if currentRoom := m.rooms[currentChat]; currentRoom != nil && currentRoom.Snapshot().Phase != PhaseEnded {
			return nil, 0, ErrAlreadyInRoom
		}
		delete(m.userToChat, userID)
	}
	count, err := room.Join(userID, name, username)
	if err != nil {
		return nil, 0, err
	}
	m.userToChat[userID] = chatID
	return room, count, nil
}

// LeaveRoom removes userID from chatID's room and clears their DM routing entry.
func (m *Manager) LeaveRoom(chatID, userID int64) (string, error) {
	room, ok := m.GetRoom(chatID)
	if !ok {
		return "", ErrNoActiveGame
	}
	msg, err := room.Leave(userID)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	if m.userToChat[userID] == chatID {
		delete(m.userToChat, userID)
	}
	m.mu.Unlock()
	return msg, nil
}

// GetRoomForUser returns the active GameRoom a user is currently participating in (for DM night actions).
func (m *Manager) GetRoomForUser(userID int64) (*GameRoom, bool) {
	m.mu.RLock()
	chatID, ok := m.userToChat[userID]
	m.mu.RUnlock()
	if !ok {
		return nil, false
	}
	return m.GetRoom(chatID)
}

func (m *Manager) removeRoom(chatID int64, playerIDs []int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.rooms, chatID)
	for _, uid := range playerIDs {
		if m.userToChat[uid] == chatID {
			delete(m.userToChat, uid)
		}
	}
}

// ActiveStats returns a read-only snapshot of active Mafia rooms and total players.
func (m *Manager) ActiveStats() Stats {
	m.mu.RLock()
	rooms := make([]*GameRoom, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.RUnlock()

	var stats Stats
	for _, r := range rooms {
		if r == nil {
			continue
		}
		snap := r.Snapshot()
		if snap.Phase != PhaseEnded {
			stats.ActiveRooms++
			stats.ActivePlayers += len(snap.Players)
		}
	}
	return stats
}

// ShutdownAll cancels all active rooms cleanly.
func (m *Manager) ShutdownAll() {
	m.mu.RLock()
	rooms := make([]*GameRoom, 0, len(m.rooms))
	for _, r := range m.rooms {
		rooms = append(rooms, r)
	}
	m.mu.RUnlock()

	for _, r := range rooms {
		r.Shutdown()
	}
}
