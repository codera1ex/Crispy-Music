/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package session

import (
	"context"
	"sync"
	"time"
)

// Backend abstracts atomic per-chat session persistence (MongoDB in production, in-memory in tests).
type Backend interface {
	AcquireStarting(ctx context.Context, params acquireParams) (*SessionDoc, error)
	CommitLease(ctx context.Context, params commitParams) (*SessionDoc, error)
	TakeoverWebApp(ctx context.Context, params takeoverParams) (*SessionDoc, error)
	RenewLease(ctx context.Context, params renewParams) (*SessionDoc, error)
	ReleaseLease(ctx context.Context, chatID int64, leaseToken string, now time.Time) error
	ForceIdle(ctx context.Context, chatID int64, now time.Time) error
	Get(ctx context.Context, chatID int64) (*SessionDoc, error)
	ListNonIdle(ctx context.Context) ([]*SessionDoc, error)
	RecoverStaleBootLocks(ctx context.Context, currentBootID string, now time.Time) (int64, error)
}

type acquireParams struct {
	ChatID                int64
	Engine                EngineType
	BootID                string
	LeaseToken            string
	Track                 TrackSnapshot
	Now                   time.Time
	StartingExpiresAt     time.Time
	LeaseExpiresAt        time.Time
	PreemptStartingWebApp bool
}

type commitParams struct {
	ChatID          int64
	LeaseToken      string
	Engine          EngineType
	AssistantID     string
	Track           TrackSnapshot
	Now             time.Time
	LeaseExpiresAt  time.Time
}

type takeoverParams struct {
	ChatID            int64
	ExpectedVersion   int64
	ExpectedToken     string
	BootID            string
	NewLeaseToken     string
	Track             TrackSnapshot
	Now               time.Time
	StartingExpiresAt time.Time
	LeaseExpiresAt    time.Time
}

type renewParams struct {
	ChatID         int64
	LeaseToken     string
	AssistantID    string
	Track          *TrackSnapshot
	Now            time.Time
	LeaseExpiresAt time.Time
}

// MemoryBackend provides atomic FindOneAndUpdate-equivalent semantics for unit & concurrency tests.
type MemoryBackend struct {
	mu   sync.Mutex
	docs map[int64]*SessionDoc
}

// NewMemoryBackend creates an empty atomic in-memory session backend.
func NewMemoryBackend() *MemoryBackend {
	return &MemoryBackend{
		docs: make(map[int64]*SessionDoc),
	}
}

func cloneDoc(doc *SessionDoc) *SessionDoc {
	if doc == nil {
		return nil
	}
	cp := *doc
	return &cp
}

func canAcquireDoc(doc *SessionDoc, p acquireParams) bool {
	if doc == nil {
		return true
	}
	if doc.State == StateIdle || doc.Engine == EngineNone || doc.Engine == "" {
		return true
	}
	if doc.IsExpired(p.Now) {
		return true
	}
	if p.PreemptStartingWebApp && doc.State == StateStarting && (doc.PendingEngine == EngineWebApp || doc.Engine == EngineWebApp) {
		return true
	}
	return false
}

func conflictForDoc(doc *SessionDoc, requested EngineType) error {
	current := cloneDoc(doc)
	if doc != nil {
		eff := doc.EffectiveEngine(time.Time{})
		if doc.State == StateStarting && doc.PendingEngine != "" {
			eff = doc.PendingEngine
		} else if doc.Engine != "" {
			eff = doc.Engine
		}
		if eff == EngineVCAssistant {
			return &ConflictError{Sentinel: ErrVCAssistantActive, Current: current}
		}
		if eff == EngineWebApp && requested == EngineVCAssistant {
			return &ConflictError{Sentinel: ErrWebAppActive, Current: current}
		}
	}
	return &ConflictError{Sentinel: ErrEngineConflict, Current: current}
}

func (m *MemoryBackend) AcquireStarting(_ context.Context, p acquireParams) (*SessionDoc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	existing := m.docs[p.ChatID]
	if !canAcquireDoc(existing, p) {
		return nil, conflictForDoc(existing, p.Engine)
	}

	var nextVer int64 = 1
	if existing != nil {
		nextVer = existing.Version + 1
	}

	doc := &SessionDoc{
		ChatID:            p.ChatID,
		Engine:            EngineNone,
		PendingEngine:     p.Engine,
		State:             StateStarting,
		OwnerBootID:       p.BootID,
		LeaseToken:        p.LeaseToken,
		Track:             p.Track,
		LeaseExpiresAt:    p.LeaseExpiresAt,
		StartingExpiresAt: p.StartingExpiresAt,
		LastHeartbeatAt:   p.Now,
		UpdatedAt:         p.Now,
		Version:           nextVer,
	}
	m.docs[p.ChatID] = doc
	return cloneDoc(doc), nil
}

func (m *MemoryBackend) CommitLease(_ context.Context, p commitParams) (*SessionDoc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	existing := m.docs[p.ChatID]
	if existing == nil || existing.LeaseToken != p.LeaseToken || existing.State == StateIdle {
		return nil, ErrLeaseLost
	}
	if existing.IsExpired(p.Now) {
		return nil, ErrLeaseLost
	}

	existing.Engine = p.Engine
	existing.PendingEngine = ""
	existing.State = StateActive
	existing.AssistantID = p.AssistantID
	existing.Track = p.Track
	existing.LeaseExpiresAt = p.LeaseExpiresAt
	existing.StartingExpiresAt = time.Time{}
	existing.LastHeartbeatAt = p.Now
	existing.UpdatedAt = p.Now
	existing.Version++
	return cloneDoc(existing), nil
}

func (m *MemoryBackend) TakeoverWebApp(_ context.Context, p takeoverParams) (*SessionDoc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	existing := m.docs[p.ChatID]
	if existing == nil {
		return nil, ErrLeaseLost
	}
	if existing.Engine != EngineWebApp && existing.PendingEngine != EngineWebApp {
		return nil, conflictForDoc(existing, EngineVCAssistant)
	}
	if p.ExpectedVersion > 0 && existing.Version != p.ExpectedVersion {
		return nil, ErrLeaseLost
	}
	if p.ExpectedToken != "" && existing.LeaseToken != p.ExpectedToken {
		return nil, ErrLeaseLost
	}

	doc := &SessionDoc{
		ChatID:            p.ChatID,
		Engine:            EngineNone,
		PendingEngine:     EngineVCAssistant,
		State:             StateStarting,
		OwnerBootID:       p.BootID,
		LeaseToken:        p.NewLeaseToken,
		Track:             p.Track,
		LeaseExpiresAt:    p.LeaseExpiresAt,
		StartingExpiresAt: p.StartingExpiresAt,
		LastHeartbeatAt:   p.Now,
		UpdatedAt:         p.Now,
		Version:           existing.Version + 1,
	}
	m.docs[p.ChatID] = doc
	return cloneDoc(doc), nil
}

func (m *MemoryBackend) RenewLease(_ context.Context, p renewParams) (*SessionDoc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	existing := m.docs[p.ChatID]
	if existing == nil || existing.LeaseToken != p.LeaseToken || existing.State != StateActive {
		return nil, ErrLeaseLost
	}
	if existing.IsExpired(p.Now) {
		return nil, ErrLeaseLost
	}
	if p.AssistantID != "" {
		existing.AssistantID = p.AssistantID
	}
	if p.Track != nil {
		existing.Track = *p.Track
	}
	existing.LeaseExpiresAt = p.LeaseExpiresAt
	existing.LastHeartbeatAt = p.Now
	existing.UpdatedAt = p.Now
	existing.Version++
	return cloneDoc(existing), nil
}

func (m *MemoryBackend) ReleaseLease(_ context.Context, chatID int64, leaseToken string, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	existing := m.docs[chatID]
	if existing == nil || existing.LeaseToken != leaseToken {
		return ErrLeaseLost
	}
	existing.Engine = EngineNone
	existing.PendingEngine = ""
	existing.State = StateIdle
	existing.LeaseToken = ""
	existing.AssistantID = ""
	existing.Track = TrackSnapshot{}
	existing.LeaseExpiresAt = time.Time{}
	existing.StartingExpiresAt = time.Time{}
	existing.UpdatedAt = now
	existing.Version++
	return nil
}

func (m *MemoryBackend) ForceIdle(_ context.Context, chatID int64, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	existing := m.docs[chatID]
	if existing == nil {
		return nil
	}
	existing.Engine = EngineNone
	existing.PendingEngine = ""
	existing.State = StateIdle
	existing.LeaseToken = ""
	existing.AssistantID = ""
	existing.Track = TrackSnapshot{}
	existing.LeaseExpiresAt = time.Time{}
	existing.StartingExpiresAt = time.Time{}
	existing.UpdatedAt = now
	existing.Version++
	return nil
}

func (m *MemoryBackend) Get(_ context.Context, chatID int64) (*SessionDoc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneDoc(m.docs[chatID]), nil
}

func (m *MemoryBackend) ListNonIdle(_ context.Context) ([]*SessionDoc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	out := make([]*SessionDoc, 0, len(m.docs))
	for _, doc := range m.docs {
		if doc != nil && doc.State != StateIdle && doc.Engine != EngineNone {
			out = append(out, cloneDoc(doc))
		}
	}
	return out, nil
}

func (m *MemoryBackend) RecoverStaleBootLocks(_ context.Context, currentBootID string, now time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	var recovered int64
	for _, doc := range m.docs {
		if doc == nil || doc.State == StateIdle {
			continue
		}
		staleBoot := doc.OwnerBootID != "" && doc.OwnerBootID != currentBootID
		if staleBoot || doc.IsExpired(now) {
			doc.Engine = EngineNone
			doc.PendingEngine = ""
			doc.State = StateIdle
			doc.LeaseToken = ""
			doc.AssistantID = ""
			doc.Track = TrackSnapshot{}
			doc.LeaseExpiresAt = time.Time{}
			doc.StartingExpiresAt = time.Time{}
			doc.UpdatedAt = now
			doc.Version++
			recovered++
		}
	}
	return recovered, nil
}
