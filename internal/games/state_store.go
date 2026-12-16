/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// StateStore persists active Word Grid chats across restarts, quiet-mode settings, and group coin cooldowns.
type StateStore interface {
	AddActiveChat(chatID int64)
	RemoveActiveChat(chatID int64)
	PopAllActiveChats() []int64
	GetQuietInvalid(chatID int64) (bool, bool)
	SetQuietInvalid(chatID int64, quiet bool)
	GetGroupCoinCooldownAt(chatID int64) (time.Time, bool)
	SetGroupCoinCooldownAt(chatID int64, ts time.Time)
}

type persistedState struct {
	ActiveChats       []int64              `json:"activeChats"`
	QuietChats        map[int64]bool       `json:"quietChats,omitempty"`
	GroupCoinCooldown map[int64]time.Time  `json:"groupCoinCooldown,omitempty"`
}

// FileStateStore is a thread-safe, atomic-write JSON persistence store for Word Grid state.
type FileStateStore struct {
	mu    sync.Mutex
	path  string
	state persistedState
}

// NewFileStateStore loads existing persisted Word Grid state from path (if present)
// and returns a ready-to-use FileStateStore.
func NewFileStateStore(path string) *FileStateStore {
	s := &FileStateStore{
		path: path,
		state: persistedState{
			QuietChats:        make(map[int64]bool),
			GroupCoinCooldown: make(map[int64]time.Time),
		},
	}
	s.load()
	return s
}

func (s *FileStateStore) load() {
	if s == nil || s.path == "" {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if !os.IsNotExist(err) {
			slog.Warn("[WordGrid] Failed to read state store; using defaults", "path", s.path, "error", err)
		}
		return
	}
	var parsed persistedState
	if err := json.Unmarshal(data, &parsed); err != nil {
		slog.Warn("[WordGrid] Failed to parse state store; resetting", "path", s.path, "error", err)
		return
	}
	if parsed.QuietChats == nil {
		parsed.QuietChats = make(map[int64]bool)
	}
	if parsed.GroupCoinCooldown == nil {
		parsed.GroupCoinCooldown = make(map[int64]time.Time)
	}
	s.state = parsed
}

func (s *FileStateStore) saveLocked() {
	if s == nil || s.path == "" {
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		slog.Warn("[WordGrid] Failed to create state dir", "path", s.path, "error", err)
		return
	}
	data, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		slog.Warn("[WordGrid] Failed to marshal state store", "error", err)
		return
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), "wordgrid-state-*.tmp")
	if err != nil {
		slog.Warn("[WordGrid] Failed to create temp state file", "error", err)
		return
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		slog.Warn("[WordGrid] Failed to write temp state file", "error", err)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		_ = os.Remove(tmpPath)
		slog.Warn("[WordGrid] Failed to rename state file", "error", err)
	}
}

func (s *FileStateStore) AddActiveChat(chatID int64) {
	if s == nil || chatID == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.state.ActiveChats {
		if existing == chatID {
			return
		}
	}
	s.state.ActiveChats = append(s.state.ActiveChats, chatID)
	s.saveLocked()
}

func (s *FileStateStore) GetGroupCoinCooldownAt(chatID int64) (time.Time, bool) {
	if s == nil || chatID == 0 {
		return time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ts, ok := s.state.GroupCoinCooldown[chatID]
	return ts, ok
}

func (s *FileStateStore) SetGroupCoinCooldownAt(chatID int64, ts time.Time) {
	if s == nil || chatID == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.GroupCoinCooldown == nil {
		s.state.GroupCoinCooldown = make(map[int64]time.Time)
	}
	s.state.GroupCoinCooldown[chatID] = ts
	s.saveLocked()
}

func (s *FileStateStore) RemoveActiveChat(chatID int64) {
	if s == nil || chatID == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	filtered := s.state.ActiveChats[:0]
	removed := false
	for _, existing := range s.state.ActiveChats {
		if existing == chatID {
			removed = true
			continue
		}
		filtered = append(filtered, existing)
	}
	if removed {
		s.state.ActiveChats = filtered
		s.saveLocked()
	}
}

func (s *FileStateStore) PopAllActiveChats() []int64 {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.state.ActiveChats) == 0 {
		return nil
	}
	out := append([]int64(nil), s.state.ActiveChats...)
	s.state.ActiveChats = nil
	s.saveLocked()
	return out
}

func (s *FileStateStore) GetQuietInvalid(chatID int64) (bool, bool) {
	if s == nil || chatID == 0 {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	val, ok := s.state.QuietChats[chatID]
	return val, ok
}

func (s *FileStateStore) SetQuietInvalid(chatID int64, quiet bool) {
	if s == nil || chatID == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.QuietChats == nil {
		s.state.QuietChats = make(map[int64]bool)
	}
	if !quiet {
		if _, exists := s.state.QuietChats[chatID]; !exists {
			return
		}
		delete(s.state.QuietChats, chatID)
	} else {
		s.state.QuietChats[chatID] = true
	}
	s.saveLocked()
}

func (s *FileStateStore) GetGroupCoinCooldownAt(chatID int64) (time.Time, bool) {
	if s == nil || chatID == 0 {
		return time.Time{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ts, ok := s.state.GroupCoinCooldown[chatID]
	return ts, ok
}

func (s *FileStateStore) SetGroupCoinCooldownAt(chatID int64, ts time.Time) {
	if s == nil || chatID == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.GroupCoinCooldown == nil {
		s.state.GroupCoinCooldown = make(map[int64]time.Time)
	}
	s.state.GroupCoinCooldown[chatID] = ts
	s.saveLocked()
}
