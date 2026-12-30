package web

import (
	"github.com/codera1ex/crispy-music/internal/session"
	"testing"
	"time"
)

func TestExpiredVCQueueGuard(t *testing.T) {
	now := time.Now()
	base := session.SessionDoc{Engine: session.EngineVCAssistant, State: session.StateActive, OwnerBootID: "boot", VCTransportState: session.VCActive, VCAttemptPending: true, LeaseToken: "fixture", AttemptAssistant: "fixture", AttemptVersion: 1, AttemptGeneration: 1, LeaseExpiresAt: now.Add(time.Minute)}
	cases := []struct {
		name   string
		change func(*session.SessionDoc)
		want   bool
	}{
		{"confirmed active", func(*session.SessionDoc) {}, false},
		{"expired", func(d *session.SessionDoc) { d.LeaseExpiresAt = now.Add(-time.Second) }, true},
		{"stopping", func(d *session.SessionDoc) { d.VCTransportState = session.VCStopping }, true},
		{"old boot", func(d *session.SessionDoc) { d.OwnerBootID = "prior" }, true},
		{"legacy uncertain", func(d *session.SessionDoc) { d.AttemptAssistant = "" }, true},
		{"released", func(d *session.SessionDoc) { d.VCTransportState = session.VCReleased; d.VCAttemptPending = false }, false},
	}
	for _, x := range cases {
		t.Run(x.name, func(t *testing.T) {
			d := base
			x.change(&d)
			if got := blockedVCQueue(&d, "boot", now); got != x.want {
				t.Fatalf("got %t want %t", got, x.want)
			}
		})
	}
	if blockedVCQueue(nil, "boot", now) {
		t.Fatal("empty room blocked")
	}
}
