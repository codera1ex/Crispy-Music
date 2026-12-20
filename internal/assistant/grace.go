/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package assistant

import (
	"sync"
	"time"
)

const (
	DefaultEmptyVCGracePeriod = 35 * time.Second
	MinEmptyVCGracePeriod     = 30 * time.Second
	MaxEmptyVCGracePeriod     = 40 * time.Second
)

// GraceExpireFunc is invoked when a chat's VC has remained empty for the full grace period.
type GraceExpireFunc func(chatID int64)

type graceEntry struct {
	timer         *time.Timer
	generation    uint64
	startedAt     time.Time
	onOwnedExpire func(uint64)
	fired         bool
}

// GraceManager manages per-chat empty Voice Chat grace timers (default 35s).
// Timers cancel immediately if any listener rejoins or if a new track is requested.
type GraceManager struct {
	mu       sync.Mutex
	duration time.Duration
	entries  map[int64]*graceEntry
	onExpire GraceExpireFunc
	afterFn  func(d time.Duration, f func()) *time.Timer
	nextGen  uint64
}

// NewGraceManager creates a GraceManager clamped cleanly within 30s-40s unless zero (defaults to 35s).
func NewGraceManager(duration time.Duration, onExpire GraceExpireFunc) *GraceManager {
	if duration <= 0 {
		duration = DefaultEmptyVCGracePeriod
	}
	if duration < MinEmptyVCGracePeriod {
		duration = MinEmptyVCGracePeriod
	} else if duration > MaxEmptyVCGracePeriod {
		duration = MaxEmptyVCGracePeriod
	}
	return &GraceManager{
		duration: duration,
		entries:  make(map[int64]*graceEntry),
		onExpire: onExpire,
		afterFn:  time.AfterFunc,
	}
}

// newTestGraceManager creates a GraceManager without clamping so unit tests can use millisecond timers.
func newTestGraceManager(duration time.Duration, onExpire GraceExpireFunc) *GraceManager {
	if duration <= 0 {
		duration = DefaultEmptyVCGracePeriod
	}
	return &GraceManager{
		duration: duration,
		entries:  make(map[int64]*graceEntry),
		onExpire: onExpire,
		afterFn:  time.AfterFunc,
	}
}

// Duration returns the configured empty-VC grace period.
func (g *GraceManager) Duration() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.duration
}

// SetOnExpire sets or updates the callback invoked upon grace expiration.
func (g *GraceManager) SetOnExpire(fn GraceExpireFunc) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.onExpire = fn
}

// IsPending reports whether chatID currently has an active empty-VC countdown.
func (g *GraceManager) IsPending(chatID int64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, ok := g.entries[chatID]
	return ok
}

// OnParticipantCount updates the empty-VC grace timer based on current listener count and VC state.
// If vcActive is true and listenerCount == 0, starts the 35s countdown (if not already running).
// If listenerCount > 0 or !vcActive, immediately cancels any running grace timer.
func (g *GraceManager) OnParticipantCount(chatID int64, listenerCount int, vcActive bool) bool {
	return g.OnParticipantCountOwned(chatID, listenerCount, vcActive, nil)
}

// OnParticipantCountOwned retains the timer ticket until the owner claims it.
func (g *GraceManager) OnParticipantCountOwned(chatID int64, listenerCount int, vcActive bool, onExpire func(uint64)) bool {
	if !vcActive || listenerCount > 0 {
		return g.Cancel(chatID)
	}

	g.mu.Lock()
	if _, exists := g.entries[chatID]; exists {
		g.mu.Unlock()
		return false
	}

	g.nextGen++
	gen := g.nextGen
	entry := &graceEntry{
		generation:    gen,
		startedAt:     time.Now(),
		onOwnedExpire: onExpire,
	}
	g.entries[chatID] = entry
	d := g.duration
	after := g.afterFn
	g.mu.Unlock()

	timer := after(d, func() {
		g.fire(chatID, gen)
	})

	g.mu.Lock()
	if cur, ok := g.entries[chatID]; ok && cur.generation == gen {
		cur.timer = timer
	} else {
		timer.Stop()
	}
	g.mu.Unlock()
	return true
}

// ClaimExpired rejects tickets canceled or replaced while the callback was running.
func (g *GraceManager) ClaimExpired(chatID int64, gen uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	entry, ok := g.entries[chatID]
	if !ok || entry.generation != gen || !entry.fired {
		return false
	}
	if entry.timer != nil {
		entry.timer.Stop()
	}
	delete(g.entries, chatID)
	return true
}

// OnNewTrackRequested cancels any pending empty-VC grace timer when a new track is requested.
func (g *GraceManager) OnNewTrackRequested(chatID int64) bool {
	return g.Cancel(chatID)
}

// Cancel stops and removes any pending grace timer for chatID.
func (g *GraceManager) Cancel(chatID int64) bool {
	g.mu.Lock()
	entry, ok := g.entries[chatID]
	if ok {
		delete(g.entries, chatID)
		if entry.timer != nil {
			entry.timer.Stop()
		}
	}
	g.mu.Unlock()
	return ok
}

func (g *GraceManager) fire(chatID int64, gen uint64) {
	g.mu.Lock()
	entry, ok := g.entries[chatID]
	if !ok || entry.generation != gen {
		g.mu.Unlock()
		return
	}
	if entry.onOwnedExpire != nil {
		entry.fired = true
		fn := entry.onOwnedExpire
		g.mu.Unlock()
		fn(gen)
		return
	}
	delete(g.entries, chatID)
	fn := g.onExpire
	g.mu.Unlock()

	if fn != nil {
		fn(chatID)
	}
}
