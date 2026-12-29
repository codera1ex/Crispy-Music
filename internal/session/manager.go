/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package session

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	defaultStartingTTL = 90 * time.Second
	defaultLeaseTTL    = 90 * time.Second
)

// Config tunes lease lifetimes and boot identification for a Manager.
type Config struct {
	BootID      string
	StartingTTL time.Duration
	LeaseTTL    time.Duration
	Clock       func() time.Time
}

// Manager coordinates exclusive per-group playback leases across vc_assistant and webapp.
type Manager struct {
	backend     Backend
	bootID      string
	startingTTL time.Duration
	leaseTTL    time.Duration
	now         func() time.Time
}

var (
	defaultMu  sync.RWMutex
	defaultMgr *Manager
)

func newRandomToken(prefix string) string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	return prefix + hex.EncodeToString(raw[:])
}

// NewManager creates a Manager backed by b (MongoBackend in prod, MemoryBackend in tests).
func NewManager(b Backend, cfg Config) *Manager {
	if b == nil {
		b = NewMemoryBackend()
	}
	bootID := cfg.BootID
	if bootID == "" {
		bootID = newRandomToken("boot_")
	}
	startingTTL := cfg.StartingTTL
	if startingTTL <= 0 {
		startingTTL = defaultStartingTTL
	}
	leaseTTL := cfg.LeaseTTL
	if leaseTTL <= 0 {
		leaseTTL = defaultLeaseTTL
	}
	clock := cfg.Clock
	if clock == nil {
		clock = time.Now
	}
	return &Manager{
		backend:     b,
		bootID:      bootID,
		startingTTL: startingTTL,
		leaseTTL:    leaseTTL,
		now:         clock,
	}
}

// Default returns the process-wide session manager, lazily falling back to an in-memory backend.
func Default() *Manager {
	defaultMu.RLock()
	mgr := defaultMgr
	defaultMu.RUnlock()
	if mgr != nil {
		return mgr
	}

	defaultMu.Lock()
	defer defaultMu.Unlock()
	if defaultMgr == nil {
		defaultMgr = NewManager(NewMemoryBackend(), Config{})
	}
	return defaultMgr
}

// SetDefault replaces the global session manager (typically in tests or initialization).
func SetDefault(mgr *Manager) func() {
	defaultMu.Lock()
	prev := defaultMgr
	defaultMgr = mgr
	defaultMu.Unlock()
	return func() {
		defaultMu.Lock()
		defaultMgr = prev
		defaultMu.Unlock()
	}
}

// InitMongo binds the default Manager to MongoDB and recovers stale locks left by previous boots.
func InitMongo(ctx context.Context, db *mongo.Database, cfg Config) (*Manager, int64, error) {
	mgr := NewManager(NewMongoBackend(db), cfg)
	recovered, err := mgr.RecoverStaleBootLocks(ctx)
	if err != nil {
		return nil, 0, err
	}
	SetDefault(mgr)
	return mgr, recovered, nil
}

// BootID returns the unique process boot identifier for stale-lock recovery.
func (m *Manager) BootID() string {
	return m.bootID
}

// LeaseTTL is the maximum time an active lease survives without renewal.
func (m *Manager) LeaseTTL() time.Duration { return m.leaseTTL }

// RecoverStaleBootLocks resets any active/starting locks owned by previous process boots or past expiry.
func (m *Manager) RecoverStaleBootLocks(ctx context.Context) (int64, error) {
	return m.backend.RecoverStaleBootLocks(ctx, m.bootID, m.now())
}

// TryAcquireStarting acquires an exclusive uncommitted starting lock for chatID.
// The caller MUST either call Commit after playback starts successfully or Release if starting fails.
func (m *Manager) TryAcquireStarting(ctx context.Context, req AcquireRequest) (*LeaseHandle, *SessionDoc, error) {
	if req.ChatID == 0 {
		return nil, nil, ErrInvalidChatID
	}
	if req.Engine != EngineVCAssistant && req.Engine != EngineWebApp {
		return nil, nil, ErrInvalidEngine
	}

	now := m.now()
	token := newRandomToken("lease_")
	doc, err := m.backend.AcquireStarting(ctx, acquireParams{
		ChatID:                req.ChatID,
		Engine:                req.Engine,
		BootID:                m.bootID,
		LeaseToken:            token,
		Track:                 req.Track,
		Now:                   now,
		StartingExpiresAt:     now.Add(m.startingTTL),
		LeaseExpiresAt:        now.Add(m.leaseTTL),
		PreemptStartingWebApp: req.Engine == EngineVCAssistant && req.PreemptStartingWebApp,
	})
	if err != nil {
		return nil, nil, err
	}

	handle := &LeaseHandle{
		ChatID:            req.ChatID,
		Engine:            req.Engine,
		LeaseToken:        token,
		BootID:            m.bootID,
		Version:           doc.Version,
		StartingExpiresAt: doc.StartingExpiresAt,
	}
	return handle, doc, nil
}

// Commit marks a previously acquired starting lock as an active lease (commit-only-after-start).
func (m *Manager) Commit(ctx context.Context, handle *LeaseHandle, assistantID string, track TrackSnapshot, generation ...uint64) (*SessionDoc, error) {
	if handle == nil || handle.ChatID == 0 || handle.LeaseToken == "" {
		return nil, ErrLeaseLost
	}
	var gen uint64
	if handle.Engine == EngineVCAssistant {
		if len(generation) != 1 || generation[0] == 0 || assistantID == "" {
			return nil, ErrLeaseLost
		}
		gen = generation[0]
	}
	now := m.now()
	doc, err := m.backend.CommitLease(ctx, commitParams{
		AcquisitionVersion: handle.Version, Generation: gen,
		ChatID:         handle.ChatID,
		LeaseToken:     handle.LeaseToken,
		Engine:         handle.Engine,
		AssistantID:    assistantID,
		Track:          track,
		Now:            now,
		LeaseExpiresAt: now.Add(m.leaseTTL),
	})
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// TakeoverFromWebApp atomically replaces an active/starting WebApp lease with a VCAssistant starting lock.
func (m *Manager) TakeoverFromWebApp(ctx context.Context, chatID int64, current *SessionDoc, track TrackSnapshot) (*LeaseHandle, *SessionDoc, error) {
	if chatID == 0 {
		return nil, nil, ErrInvalidChatID
	}
	now := m.now()
	token := newRandomToken("lease_")
	var expectedVersion int64
	var expectedToken string
	if current != nil {
		expectedVersion = current.Version
		expectedToken = current.LeaseToken
	}

	doc, err := m.backend.TakeoverWebApp(ctx, takeoverParams{
		ChatID:            chatID,
		ExpectedVersion:   expectedVersion,
		ExpectedToken:     expectedToken,
		BootID:            m.bootID,
		NewLeaseToken:     token,
		Track:             track,
		Now:               now,
		StartingExpiresAt: now.Add(m.startingTTL),
		LeaseExpiresAt:    now.Add(m.leaseTTL),
	})
	if err != nil {
		return nil, nil, err
	}
	return &LeaseHandle{
		ChatID:            chatID,
		Engine:            EngineVCAssistant,
		LeaseToken:        token,
		BootID:            m.bootID,
		Version:           doc.Version,
		StartingExpiresAt: doc.StartingExpiresAt,
	}, doc, nil
}

// RenewHeartbeat extends lease_expires_at for an active lease holder and optionally refreshes track/assistant info.
func (m *Manager) RenewHeartbeat(ctx context.Context, handle *LeaseHandle, assistantID string, track *TrackSnapshot) (*SessionDoc, error) {
	if handle == nil || handle.ChatID == 0 || handle.LeaseToken == "" {
		return nil, ErrLeaseLost
	}
	now := m.now()
	doc, err := m.backend.RenewLease(ctx, renewParams{
		ChatID:         handle.ChatID,
		LeaseToken:     handle.LeaseToken,
		AssistantID:    assistantID,
		Track:          track,
		Now:            now,
		LeaseExpiresAt: now.Add(m.leaseTTL),
	})
	if err != nil {
		return nil, err
	}
	return doc, nil
}

// Release frees an uncommitted or active lease only if handle's lease token still owns it.
func (m *Manager) Release(ctx context.Context, handle *LeaseHandle) error {
	if handle == nil || handle.ChatID == 0 || handle.LeaseToken == "" {
		return nil
	}
	return m.backend.ReleaseLease(ctx, handle.ChatID, handle.LeaseToken, m.now())
}

// ForceStop clears any session lease on chatID regardless of current owner token.
func (m *Manager) ForceStop(ctx context.Context, chatID int64) error {
	if chatID == 0 {
		return nil
	}
	return m.backend.ForceIdle(ctx, chatID, m.now())
}

// Current returns the session state for chatID; expired leases are treated as idle EngineNone.
func (m *Manager) Current(ctx context.Context, chatID int64) (*SessionDoc, EngineType, error) {
	if chatID == 0 {
		return nil, EngineNone, ErrInvalidChatID
	}
	doc, err := m.backend.Get(ctx, chatID)
	if err != nil || doc == nil {
		return nil, EngineNone, err
	}
	now := m.now()
	eff := doc.EffectiveEngine(now)
	if eff == EngineNone {
		return doc, EngineNone, nil
	}
	return doc, eff, nil
}

// ListActive returns all non-expired, non-idle session documents.
func (m *Manager) ListActive(ctx context.Context) ([]*SessionDoc, error) {
	docs, err := m.backend.ListNonIdle(ctx)
	if err != nil {
		return nil, err
	}
	now := m.now()
	active := make([]*SessionDoc, 0, len(docs))
	for _, doc := range docs {
		if doc != nil && doc.EffectiveEngine(now) != EngineNone {
			active = append(active, doc)
		}
	}
	return active, nil
}

func (m *Manager) BeginVCAttempt(ctx context.Context, h *LeaseHandle, assistantID string, generation uint64) error {
	if h == nil || h.Engine != EngineVCAssistant || h.LeaseToken == "" || generation == 0 || assistantID == "" {
		return ErrLeaseLost
	}
	return m.backend.BeginVCAttempt(ctx, h.ChatID, h.LeaseToken, assistantID, h.Version, generation, m.now())
}
func (m *Manager) ClearVCAttempt(ctx context.Context, h *LeaseHandle, generation uint64) error {
	if h == nil || h.LeaseToken == "" {
		return ErrLeaseLost
	}
	return m.backend.ClearVCAttempt(ctx, h.ChatID, h.LeaseToken, h.Version, generation)
}

func (m *Manager) ConfirmVCActive(ctx context.Context, h *LeaseHandle, aid string, gen uint64) error {
	if h == nil || h.Engine != EngineVCAssistant || h.LeaseToken == "" || aid == "" || gen == 0 {
		return ErrLeaseLost
	}
	return m.backend.ConfirmVCActive(ctx, h.ChatID, h.LeaseToken, aid, h.Version, gen)
}
func (m *Manager) PrepareVCStop(ctx context.Context, h *LeaseHandle, aid string, gen uint64) error {
	if h == nil || h.Engine != EngineVCAssistant || h.LeaseToken == "" || aid == "" || gen == 0 {
		return ErrLeaseLost
	}
	return m.backend.PrepareVCStop(ctx, h.ChatID, h.LeaseToken, aid, h.Version, gen)
}
