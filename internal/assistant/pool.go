/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
)

var (
	ErrNoAssistantsConfigured  = errors.New("no assistant sessions configured")
	ErrAllAssistantsRestricted = errors.New("all assistant accounts are restricted in this group")
	ErrNoHealthyAssistant      = errors.New("no healthy assistant account is currently available")
)

// HealthStatus represents the global health state of an assistant account.
type HealthStatus string

const (
	HealthHealthy     HealthStatus = "healthy"
	HealthFloodWait   HealthStatus = "flood_wait"
	HealthUnavailable HealthStatus = "unavailable"
)

// Account holds runtime health and load metrics for a single VC assistant session.
type Account struct {
	ID            string
	Name          string
	UserID        int64
	Username      string
	SessionString string
	Health        HealthStatus
	CooldownUntil time.Time
	FailureCount  int
	LastError     string
	LastCheckedAt time.Time
	ActiveChats   map[int64]bool
}

// GroupRestriction records a verified group-specific ban/restriction with a configurable TTL.
type GroupRestriction struct {
	AssistantID  string
	ChatID       int64
	Code         string
	Reason       string
	RestrictedAt time.Time
	ExpiresAt    time.Time
}

// RecheckReport summarizes manual `/reload` or periodic auto-recheck results for a chat.
type RecheckReport struct {
	ChatID          int64
	Checked         int
	Cleared         int
	StillRestricted int
	TransientErrors int
	Available       int
}

type restrictionKey struct {
	assistantID string
	chatID      int64
}

// Pool manages multiple VC assistant sessions, group restriction TTLs, health state, and failover.
type Pool struct {
	mu             sync.Mutex
	accounts       []*Account
	byID           map[string]*Account
	restrictions   map[restrictionKey]*GroupRestriction
	restrictionTTL time.Duration
	driver         Driver
	now            func() time.Time
	rrCursor       int
}

var (
	defaultPoolMu sync.RWMutex
	defaultPool   *Pool
)

// PoolOptions configures an assistant Pool.
type PoolOptions struct {
	Sessions       []config.AssistantSessionConfig
	RestrictionTTL time.Duration
	Driver         Driver
	Clock          func() time.Time
}

// NewPool creates an assistant pool from config entries.
func NewPool(opts PoolOptions) *Pool {
	ttl := opts.RestrictionTTL
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}
	clock := opts.Clock
	if clock == nil {
		clock = time.Now
	}

	p := &Pool{
		byID:           make(map[string]*Account),
		restrictions:   make(map[restrictionKey]*GroupRestriction),
		restrictionTTL: ttl,
		driver:         opts.Driver,
		now:            clock,
	}

	for _, cfg := range opts.Sessions {
		if cfg.SessionString == "" && cfg.ID == "" {
			continue
		}
		id := cfg.ID
		if id == "" {
			id = fmt.Sprintf("assistant-%d", len(p.accounts)+1)
		}
		name := cfg.Name
		if name == "" {
			name = id
		}
		acc := &Account{
			ID:            id,
			Name:          name,
			UserID:        cfg.UserID,
			Username:      cfg.Username,
			SessionString: cfg.SessionString,
			Health:        HealthHealthy,
			ActiveChats:   make(map[int64]bool),
		}
		p.accounts = append(p.accounts, acc)
		p.byID[id] = acc
	}
	return p
}

// DefaultPool returns the process-wide assistant pool initialized from config.
func DefaultPool() *Pool {
	defaultPoolMu.RLock()
	p := defaultPool
	defaultPoolMu.RUnlock()
	if p != nil {
		return p
	}

	defaultPoolMu.Lock()
	defer defaultPoolMu.Unlock()
	if defaultPool == nil {
		var drv Driver
		if config.VCBridgeURL != "" {
			drv = NewBridgeDriver(config.VCBridgeURL, config.VCBridgeToken)
		}
		defaultPool = NewPool(PoolOptions{
			Sessions:       config.AssistantSessions,
			RestrictionTTL: config.VCRestrictionTTL,
			Driver:         drv,
		})
	}
	return defaultPool
}

// SetDefaultPool overrides the global assistant pool (for initialization or testing).
func SetDefaultPool(p *Pool) func() {
	defaultPoolMu.Lock()
	prev := defaultPool
	defaultPool = p
	defaultPoolMu.Unlock()
	return func() {
		defaultPoolMu.Lock()
		defaultPool = prev
		defaultPoolMu.Unlock()
	}
}

// HasAssistants reports whether at least one assistant session is configured.
func (p *Pool) HasAssistants() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.accounts) > 0
}

// Driver returns the active VCDriver (may be nil if unconfigured).
func (p *Pool) Driver() Driver {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.driver
}

// SetDriver updates the pool's VCDriver.
func (p *Pool) SetDriver(d Driver) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.driver = d
}

// AccountByID returns a snapshot copy of an assistant account.
func (p *Pool) AccountByID(id string) (*Account, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	acc, ok := p.byID[id]
	if !ok || acc == nil {
		return nil, false
	}
	return cloneAccount(acc), true
}

// AccountByUserID returns a snapshot copy of the configured assistant matching userID.
func (p *Pool) AccountByUserID(userID int64) (*Account, bool) {
	if p == nil || userID <= 0 {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, acc := range p.accounts {
		if acc != nil && acc.UserID == userID {
			return cloneAccount(acc), true
		}
	}
	return nil, false
}

// ClearRestriction removes any recorded group restriction for (assistantID, chatID).
func (p *Pool) ClearRestriction(assistantID string, chatID int64) {
	if p == nil || assistantID == "" || chatID == 0 {
		return
	}
	p.mu.Lock()
	delete(p.restrictions, restrictionKey{assistantID: assistantID, chatID: chatID})
	p.mu.Unlock()
}

// ActiveRestrictions returns a snapshot of all currently unexpired group restrictions.
func (p *Pool) ActiveRestrictions() []GroupRestriction {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	var out []GroupRestriction
	for k, r := range p.restrictions {
		if r == nil {
			continue
		}
		if !r.ExpiresAt.IsZero() && now.After(r.ExpiresAt) {
			delete(p.restrictions, k)
			continue
		}
		out = append(out, *r)
	}
	return out
}

// Accounts returns snapshot copies of all configured assistant accounts.
func (p *Pool) Accounts() []*Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*Account, 0, len(p.accounts))
	for _, acc := range p.accounts {
		out = append(out, cloneAccount(acc))
	}
	return out
}

func cloneAccount(acc *Account) *Account {
	cp := *acc
	cp.ActiveChats = make(map[int64]bool, len(acc.ActiveChats))
	for k, v := range acc.ActiveChats {
		cp.ActiveChats[k] = v
	}
	return &cp
}

// SelectCandidates returns healthy, non-restricted assistants ordered for chatID (prefers already-assigned, then least loaded).
// Any restriction whose TTL has elapsed is cleared automatically so automatic recheck can proceed.
func (p *Pool) SelectCandidates(chatID int64) ([]*Account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(p.accounts) == 0 {
		return nil, ErrNoAssistantsConfigured
	}

	now := p.now()
	var restrictedCount int
	var candidates []*Account

	n := len(p.accounts)
	start := p.rrCursor % n
	for i := 0; i < n; i++ {
		acc := p.accounts[(start+i)%n]
		if acc.Health == HealthFloodWait && !acc.CooldownUntil.IsZero() && !now.Before(acc.CooldownUntil) {
			acc.Health = HealthHealthy
			acc.CooldownUntil = time.Time{}
		}
		if r, restricted := p.restrictions[restrictionKey{assistantID: acc.ID, chatID: chatID}]; restricted {
			if !now.Before(r.ExpiresAt) {
				// 2h TTL expired -> automatically allow recheck/reuse.
				delete(p.restrictions, restrictionKey{assistantID: acc.ID, chatID: chatID})
			} else {
				restrictedCount++
				continue
			}
		}
		if acc.Health != HealthHealthy && !acc.CooldownUntil.IsZero() && now.Before(acc.CooldownUntil) {
			continue
		}
		if acc.Health == HealthUnavailable {
			continue
		}
		candidates = append(candidates, acc)
	}

	if len(candidates) == 0 {
		if restrictedCount == n {
			return nil, ErrAllAssistantsRestricted
		}
		return nil, ErrNoHealthyAssistant
	}

	slices.SortStableFunc(candidates, func(a, b *Account) int {
		aInChat := a.ActiveChats[chatID]
		bInChat := b.ActiveChats[chatID]
		if aInChat != bInChat {
			if aInChat {
				return -1
			}
			return 1
		}
		return len(a.ActiveChats) - len(b.ActiveChats)
	})

	p.rrCursor = (p.rrCursor + 1) % n
	out := make([]*Account, len(candidates))
	for i, acc := range candidates {
		out[i] = cloneAccount(acc)
	}
	return out, nil
}

// MarkActive marks assistantID as actively serving chatID.
func (p *Pool) MarkActive(assistantID string, chatID int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if acc, ok := p.byID[assistantID]; ok && acc != nil {
		acc.ActiveChats[chatID] = true
		acc.Health = HealthHealthy
		acc.LastError = ""
		acc.LastCheckedAt = p.now()
	}
}

// MarkInactive clears chatID from assistantID's active chat map.
func (p *Pool) MarkInactive(assistantID string, chatID int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if assistantID == "" {
		for _, acc := range p.accounts {
			delete(acc.ActiveChats, chatID)
		}
		return
	}
	if acc, ok := p.byID[assistantID]; ok && acc != nil {
		delete(acc.ActiveChats, chatID)
	}
}

// ActiveAssistantForChat returns the assistant ID currently marked active in chatID, if any.
func (p *Pool) ActiveAssistantForChat(chatID int64) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, acc := range p.accounts {
		if acc.ActiveChats[chatID] {
			return acc.ID
		}
	}
	return ""
}

// RecordError classifies err and updates assistant health or group-specific restriction state strictly.
// Transient and ambiguous errors NEVER mark an assistant banned/restricted in a group.
func (p *Pool) RecordError(assistantID string, chatID int64, err error) ClassifiedError {
	ce := ClassifyError(err)
	if ce.Kind == ErrKindNone {
		return ce
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.now()
	if acc, ok := p.byID[assistantID]; ok && acc != nil {
		acc.FailureCount++
		acc.LastError = ce.Reason
		acc.LastCheckedAt = now
		if ce.Kind == ErrKindTransient && ce.RetryAfter > 0 {
			acc.Health = HealthFloodWait
			acc.CooldownUntil = now.Add(ce.RetryAfter)
		}
	}

	if ce.Kind == ErrKindVerifiedRestriction && chatID != 0 {
		p.restrictions[restrictionKey{assistantID: assistantID, chatID: chatID}] = &GroupRestriction{
			AssistantID:  assistantID,
			ChatID:       chatID,
			Code:         ce.Code,
			Reason:       ce.Reason,
			RestrictedAt: now,
			ExpiresAt:    now.Add(p.restrictionTTL),
		}
		if acc, ok := p.byID[assistantID]; ok && acc != nil {
			delete(acc.ActiveChats, chatID)
		}
	}

	return ce
}

// IsRestrictedForChat reports whether assistantID is currently under an unexpired verified restriction for chatID.
func (p *Pool) IsRestrictedForChat(assistantID string, chatID int64) (*GroupRestriction, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	r, ok := p.restrictions[restrictionKey{assistantID: assistantID, chatID: chatID}]
	if !ok || r == nil {
		return nil, false
	}
	if !p.now().Before(r.ExpiresAt) {
		delete(p.restrictions, restrictionKey{assistantID: assistantID, chatID: chatID})
		return nil, false
	}
	cp := *r
	return &cp, true
}

// PrepareChat warms up the top candidate assistant session and group membership in parallel with download.
func (p *Pool) PrepareChat(ctx context.Context, chatID int64, inviteLink string) error {
	if p == nil || p.driver == nil {
		return ErrBridgeNotConfigured
	}
	prep, ok := p.driver.(Preparer)
	if !ok {
		return nil
	}
	candidates, err := p.SelectCandidates(chatID)
	if err != nil || len(candidates) == 0 {
		return err
	}
	acc := candidates[0]
	return prep.Prepare(ctx, PrepareRequest{
		ChatID:        chatID,
		AssistantID:   acc.ID,
		SessionString: acc.SessionString,
		InviteLink:    inviteLink,
	})
}

// PlayWithFailover tries healthy candidates in order, failing over cleanly and never banning on transient/ambiguous errors.
func (p *Pool) PlayWithFailover(ctx context.Context, req PlayRequest, makeReq func(acc *Account) PlayRequest, guard ...func(*Account) error) (*Account, error) {
	if p.driver == nil {
		return nil, ErrBridgeNotConfigured
	}
	candidates, err := p.SelectCandidates(req.ChatID)
	if err != nil {
		return nil, err
	}

	var lastErr error
	for _, acc := range candidates {
		playReq := req
		if makeReq != nil {
			playReq = makeReq(acc)
		} else {
			playReq.AssistantID = acc.ID
			playReq.SessionString = acc.SessionString
		}

		if len(guard) > 0 && guard[0] != nil {
			if err := guard[0](acc); err != nil {
				return nil, err
			}
		}
		if err := p.driver.Play(ctx, playReq); err != nil {
			if failure := ClassifyError(err); failure.Code == "STALE_PLAYBACK" {
				// A room-level fence is not an assistant outage or a reason to try another account.
				return acc, &failure
			}
			ce := p.RecordError(acc.ID, req.ChatID, err)
			lastErr = &ce
			if len(guard) > 0 || ce.Kind != ErrKindVerifiedRestriction {
				return acc, lastErr
			}
			continue
		}
		p.MarkActive(acc.ID, req.ChatID)
		return acc, nil
	}

	if lastErr == nil {
		return nil, ErrNoHealthyAssistant
	}
	return nil, lastErr
}

// AutoRecheckExpired probes any group restrictions whose TTL has elapsed and clears or renews them cleanly.
func (p *Pool) AutoRecheckExpired(ctx context.Context) RecheckReport {
	p.mu.Lock()
	now := p.now()
	var due []GroupRestriction
	for _, r := range p.restrictions {
		if r != nil && !now.Before(r.ExpiresAt) {
			due = append(due, *r)
		}
	}
	drv := p.driver
	p.mu.Unlock()

	var report RecheckReport
	for _, r := range due {
		report.Checked++
		acc, ok := p.AccountByID(r.AssistantID)
		if !ok || drv == nil {
			p.mu.Lock()
			delete(p.restrictions, restrictionKey{assistantID: r.AssistantID, chatID: r.ChatID})
			p.mu.Unlock()
			report.Cleared++
			continue
		}
		err := drv.CheckGroupAccess(ctx, acc, r.ChatID)
		if err == nil {
			p.mu.Lock()
			delete(p.restrictions, restrictionKey{assistantID: r.AssistantID, chatID: r.ChatID})
			p.mu.Unlock()
			report.Cleared++
			continue
		}
		ce := p.RecordError(r.AssistantID, r.ChatID, err)
		switch ce.Kind {
		case ErrKindVerifiedRestriction:
			report.StillRestricted++
		case ErrKindTransient, ErrKindAmbiguous:
			// Do NOT keep an expired restriction if probe only hit a transient timeout/flood wait.
			p.mu.Lock()
			delete(p.restrictions, restrictionKey{assistantID: r.AssistantID, chatID: r.ChatID})
			p.mu.Unlock()
			report.TransientErrors++
		}
	}
	return report
}

// RecheckGroup performs an immediate manual admin recheck (triggered by `/reload`) for all restricted
// assistants in chatID. Restrictions are lifted unless re-probing returns a verified restriction error.
func (p *Pool) RecheckGroup(ctx context.Context, chatID int64) RecheckReport {
	p.mu.Lock()
	var restrictedIDs []string
	for k, r := range p.restrictions {
		if k.chatID == chatID && r != nil {
			restrictedIDs = append(restrictedIDs, k.assistantID)
		}
	}
	// Clear prior group restrictions optimistically so transient probes don't lock the assistant back out.
	for _, aid := range restrictedIDs {
		delete(p.restrictions, restrictionKey{assistantID: aid, chatID: chatID})
	}
	drv := p.driver
	accs := make([]*Account, 0, len(p.accounts))
	for _, acc := range p.accounts {
		accs = append(accs, cloneAccount(acc))
	}
	p.mu.Unlock()

	report := RecheckReport{ChatID: chatID}
	if drv == nil {
		report.Cleared = len(restrictedIDs)
		report.Available = len(accs)
		return report
	}

	restrictedSet := make(map[string]bool, len(restrictedIDs))
	for _, aid := range restrictedIDs {
		restrictedSet[aid] = true
	}

	for _, acc := range accs {
		if !restrictedSet[acc.ID] {
			report.Available++
			continue
		}
		report.Checked++
		err := drv.CheckGroupAccess(ctx, acc, chatID)
		if err == nil {
			report.Cleared++
			report.Available++
			continue
		}
		ce := p.RecordError(acc.ID, chatID, err)
		if ce.Kind == ErrKindVerifiedRestriction {
			report.StillRestricted++
		} else {
			report.TransientErrors++
			report.Available++
		}
	}
	return report
}

// SyncAccountProfile updates missing runtime profile fields (UserID, Username, Name) on an assistant account.
func (p *Pool) SyncAccountProfile(id string, userID int64, username, name string) {
	if p == nil || id == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	acc, ok := p.byID[id]
	if !ok || acc == nil {
		return
	}
	if acc.UserID == 0 && userID > 0 {
		acc.UserID = userID
	}
	if acc.Username == "" && username != "" {
		acc.Username = username
	}
	if (acc.Name == "" || acc.Name == acc.ID) && name != "" {
		acc.Name = name
	}
}

// SyncProfilesFromBridge fetches assistant Telegram profiles from BridgeDriver and populates missing UserID/Username/Name.
func (p *Pool) SyncProfilesFromBridge(ctx context.Context) {
	if p == nil {
		return
	}
	bd, ok := p.Driver().(*BridgeDriver)
	if !ok || bd == nil {
		return
	}
	sessions, err := bd.FetchSessionProfiles(ctx)
	if err != nil {
		return
	}
	for _, s := range sessions {
		p.SyncAccountProfile(s.ID, s.UserID, s.Username, s.Name)
	}
}
