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
	BeginVCAttempt(ctx context.Context, chatID int64, token, assistantID string, version int64, generation uint64, now time.Time) error
	ClearVCAttempt(ctx context.Context, chatID int64, token string, version int64, generation uint64) error
	ConfirmVCActive(ctx context.Context, chatID int64, token, assistantID string, version int64, generation uint64) error
	PrepareVCStop(ctx context.Context, chatID int64, token, assistantID string, version int64, generation uint64) error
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
	AcquisitionVersion int64
	Generation         uint64
	ChatID             int64
	LeaseToken         string
	Engine             EngineType
	AssistantID        string
	Track              TrackSnapshot
	Now                time.Time
	LeaseExpiresAt     time.Time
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
	if doc.HasUnresolvedVC() {
		return false
	}
	if doc.State == StateIdle {
		return true
	}
	if doc.IsExpired(p.Now) {
		return true
	}
	if p.PreemptStartingWebApp && doc.State == StateStarting && doc.PendingEngine == EngineWebApp {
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
		VCTransportState:  VCReserved,
	}
	m.docs[p.ChatID] = doc
	return cloneDoc(doc), nil
}

func (m *MemoryBackend) CommitLease(_ context.Context, p commitParams) (*SessionDoc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	existing := m.docs[p.ChatID]
	if existing == nil || existing.LeaseToken != p.LeaseToken || existing.State != StateStarting || existing.PendingEngine != p.Engine {
		return nil, ErrLeaseLost
	}
	if existing.IsExpired(p.Now) {
		return nil, ErrLeaseLost
	}

	if p.Engine == EngineVCAssistant {
		if existing.VCTransportState != VCPreparing || !existing.HasExactVC() || existing.AttemptAssistant != p.AssistantID || existing.AttemptVersion != p.AcquisitionVersion || existing.AttemptGeneration != p.Generation {
			return nil, ErrLeaseLost
		}
		existing.VCTransportState = VCActive
		existing.VCAttemptPending = false
	} else if existing.HasUnresolvedVC() {
		return nil, ErrVCCleanupPending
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
	if existing.HasUnresolvedVC() || (existing.Engine != EngineWebApp && existing.PendingEngine != EngineWebApp) {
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
		VCTransportState:  VCReserved,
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
	if existing.Engine == EngineVCAssistant && (existing.VCTransportState == VCStopping || (p.AssistantID != "" && existing.AttemptAssistant != "" && p.AssistantID != existing.AttemptAssistant)) {
		return nil, ErrVCCleanupPending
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
	if existing.HasUnresolvedVC() {
		return ErrVCCleanupPending
	}
	existing.VCTransportState = ""
	existing.AttemptAssistant = ""
	existing.AttemptVersion = 0
	existing.AttemptGeneration = 0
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
	if existing.HasUnresolvedVC() {
		return ErrVCCleanupPending
	}
	existing.VCTransportState = ""
	existing.AttemptAssistant = ""
	existing.AttemptVersion = 0
	existing.AttemptGeneration = 0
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
		if doc != nil && doc.State != StateIdle {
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
		// A different process may still be live during a rolling restart.
		if !doc.HasUnresolvedVC() && doc.IsExpired(now) {
			doc.VCTransportState = ""
			doc.AttemptAssistant = ""
			doc.AttemptVersion = 0
			doc.AttemptGeneration = 0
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

func exactVC(d *SessionDoc, token, aid string, version int64, gen uint64) bool {
	return d != nil && token != "" && version > 0 && gen > 0 && d.LeaseToken == token && d.AttemptVersion == version && d.AttemptGeneration == gen && d.AttemptAssistant != "" && (aid == "" || aid == d.AttemptAssistant)
}
func (m *MemoryBackend) BeginVCAttempt(_ context.Context, id int64, token, aid string, version int64, gen uint64, now time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.docs[id]
	if d == nil || d.LeaseToken != token || d.State == StateIdle || d.IsExpired(now) || (d.Engine != EngineVCAssistant && d.PendingEngine != EngineVCAssistant) || aid == "" || version <= 0 || gen == 0 {
		return ErrLeaseLost
	}
	if exactVC(d, token, aid, version, gen) && (d.VCTransportState == VCPreparing || d.VCTransportState == VCActive) {
		return nil
	}
	if d.HasUnresolvedVC() || (d.VCTransportState == VCReserved && (d.State != StateStarting || d.Version != version)) || (d.VCTransportState != VCReserved && d.VCTransportState != VCReleased) || (d.VCTransportState == VCReleased && (d.AttemptVersion != version || gen <= d.AttemptGeneration)) {
		return ErrVCCleanupPending
	}
	d.VCTransportState = VCPreparing
	d.VCAttemptPending = true
	d.AttemptAssistant = aid
	d.AttemptVersion = version
	d.AttemptGeneration = gen
	return nil
}
func (m *MemoryBackend) ConfirmVCActive(_ context.Context, id int64, token, aid string, version int64, gen uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.docs[id]
	if !exactVC(d, token, aid, version, gen) || (d.VCTransportState != VCPreparing && d.VCTransportState != VCActive) {
		return ErrLeaseLost
	}
	d.VCTransportState = VCActive
	d.VCAttemptPending = false
	return nil
}
func (m *MemoryBackend) PrepareVCStop(_ context.Context, id int64, token, aid string, version int64, gen uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.docs[id]
	if !exactVC(d, token, aid, version, gen) || !d.HasExactVC() {
		return ErrLeaseLost
	}
	d.VCTransportState = VCStopping
	d.VCAttemptPending = true
	return nil
}
func (m *MemoryBackend) ClearVCAttempt(_ context.Context, id int64, token string, version int64, gen uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.docs[id]
	if !exactVC(d, token, "", version, gen) || (d.VCTransportState != VCStopping && d.VCTransportState != VCReleased) {
		return ErrLeaseLost
	}
	d.VCTransportState = VCReleased
	d.VCAttemptPending = false
	return nil
}
