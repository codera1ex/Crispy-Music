/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package mafia

import (
	"sync"
)

// Manager coordinates per-chat Mafia GameRooms and user-to-chat DM routing.
type Manager struct {
	mu         sync.RWMutex
	rooms      map[int64]*GameRoom
	userToChat map[int64]int64
	cfg        Config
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

// CreateRoom opens a new Mafia game in registration phase for chatID.
func (m *Manager) CreateRoom(chatID, starterID int64, botUsername string, dispatcher Dispatcher) (*GameRoom, error) {
	m.mu.Lock()
	if existing, ok := m.rooms[chatID]; ok {
		if existing.Snapshot().Phase != PhaseEnded {
			m.mu.Unlock()
			return nil, ErrGameAlreadyActive
		}
		delete(m.rooms, chatID)
	}

	wrapped := &managerDispatcher{mgr: m, inner: dispatcher}
	room := NewGameRoom(chatID, starterID, botUsername, m.cfg, wrapped)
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
	room, ok := m.GetRoom(chatID)
	if !ok {
		return nil, 0, ErrNoActiveGame
	}
	count, err := room.Join(userID, name, username)
	if err != nil {
		return nil, 0, err
	}
	m.mu.Lock()
	m.userToChat[userID] = chatID
	m.mu.Unlock()
	return room, count, nil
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
