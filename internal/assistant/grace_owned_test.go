package assistant

import (
	"testing"
	"time"
)

func TestOwnedGraceRejectsCanceledTicket(t *testing.T) {
	g := newTestGraceManager(time.Hour, nil)
	var ticket uint64
	g.OnParticipantCountOwned(42, 0, true, func(gen uint64) {
		ticket = gen
		g.Cancel(42)
	})
	g.mu.Lock()
	gen := g.entries[42].generation
	g.mu.Unlock()
	g.fire(42, gen)
	if ticket != gen || g.ClaimExpired(42, ticket) {
		t.Fatal("canceled grace ticket was accepted")
	}
	g.OnParticipantCountOwned(42, 0, true, func(gen uint64) {
		if !g.ClaimExpired(42, gen) {
			t.Error("current ticket rejected")
		}
	})
	g.mu.Lock()
	gen = g.entries[42].generation
	g.mu.Unlock()
	g.fire(42, gen)
	g.Cancel(42)
}
