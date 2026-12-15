/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package assistant

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
)

type fakeDriver struct {
	mu           sync.Mutex
	playErrByID  map[string]error
	checkErrByID map[string]error
	playedByID   []string
	leftChats    []int64
}

func (f *fakeDriver) Play(_ context.Context, req PlayRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.playErrByID[req.AssistantID]; err != nil {
		return err
	}
	f.playedByID = append(f.playedByID, req.AssistantID)
	return nil
}

func (f *fakeDriver) Pause(context.Context, string, int64) error          { return nil }
func (f *fakeDriver) Resume(context.Context, string, int64) error         { return nil }
func (f *fakeDriver) Unmute(context.Context, string, int64) error         { return nil }
func (f *fakeDriver) Seek(context.Context, string, int64, float64) error  { return nil }
func (f *fakeDriver) Stop(context.Context, string, int64) error           { return nil }
func (f *fakeDriver) ParticipantCount(context.Context, string, int64) (int, error) {
	return 0, nil
}
func (f *fakeDriver) Leave(_ context.Context, _ string, chatID int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.leftChats = append(f.leftChats, chatID)
	return nil
}
func (f *fakeDriver) CheckGroupAccess(_ context.Context, account *Account, _ int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.checkErrByID[account.ID]
}

type timeoutNetErr struct{}

func (timeoutNetErr) Error() string   { return "i/o timeout" }
func (timeoutNetErr) Timeout() bool   { return true }
func (timeoutNetErr) Temporary() bool { return true }

var _ net.Error = timeoutNetErr{}

func TestErrorClassificationStrictness(t *testing.T) {
	// Transient errors must NEVER be treated as verified group bans.
	transientCases := []error{
		context.DeadlineExceeded,
		timeoutNetErr{},
		errors.New("FLOOD_WAIT_30"),
		&BridgeError{StatusCode: 429, Code: "TOO_MANY_REQUESTS", Message: "FloodWait 15", RetryAfterSec: 15},
		&BridgeError{StatusCode: 502, Code: "BAD_GATEWAY", Message: "upstream unavailable"},
		errors.New("rpc_call_fail: connection reset by peer"),
	}
	for _, err := range transientCases {
		ce := ClassifyError(err)
		if ce.Kind != ErrKindTransient {
			t.Fatalf("expected ErrKindTransient for %v, got %s", err, ce.Kind)
		}
	}

	// Ambiguous / generic errors must NEVER be treated as verified group bans.
	ambiguousCases := []error{
		errors.New("something went wrong"),
		errors.New("unknown failure while starting stream"),
		&BridgeError{StatusCode: 400, Code: "AMBIGUOUS", Message: "unexpected error", GroupRestricted: true},
	}
	for _, err := range ambiguousCases {
		ce := ClassifyError(err)
		if ce.Kind != ErrKindAmbiguous {
			t.Fatalf("expected ErrKindAmbiguous for %v, got %s", err, ce.Kind)
		}
	}

	// Verified group restriction errors MUST map to ErrKindVerifiedRestriction.
	verifiedCases := []error{
		errors.New("403 USER_BANNED_IN_CHAT"),
		errors.New("CHANNEL_PRIVATE"),
		errors.New("CHAT_WRITE_FORBIDDEN"),
		&BridgeError{StatusCode: 403, Code: "GROUPCALL_FORBIDDEN", Message: "assistant banned from voice chat", GroupRestricted: true},
	}
	for _, err := range verifiedCases {
		ce := ClassifyError(err)
		if ce.Kind != ErrKindVerifiedRestriction {
			t.Fatalf("expected ErrKindVerifiedRestriction for %v, got %s", err, ce.Kind)
		}
	}
}

func TestMultiAssistantPoolFailover2hTTLAndManualReload(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	drv := &fakeDriver{
		playErrByID: map[string]error{
			"a1": errors.New("403 USER_BANNED_IN_CHAT"),
		},
		checkErrByID: map[string]error{},
	}
	pool := NewPool(PoolOptions{
		Sessions: []config.AssistantSessionConfig{
			{ID: "a1", SessionString: "sess-1"},
			{ID: "a2", SessionString: "sess-2"},
		},
		RestrictionTTL: 2 * time.Hour,
		Driver:         drv,
		Clock:          func() time.Time { return now },
	})

	chatA := int64(-100111222)
	chatB := int64(-100333444)

	// Assistant a1 hits verified ban in chatA -> fails over cleanly to a2.
	chosen, err := pool.PlayWithFailover(context.Background(), PlayRequest{ChatID: chatA, TrackID: "trk1"}, nil)
	if err != nil {
		t.Fatalf("expected failover to a2 to succeed, got err=%v", err)
	}
	if chosen.ID != "a2" {
		t.Fatalf("expected failover assistant a2, got %s", chosen.ID)
	}

	// Verify a1 is restricted ONLY in chatA, not in chatB.
	if _, restricted := pool.IsRestrictedForChat("a1", chatA); !restricted {
		t.Fatalf("expected a1 to be restricted in chatA")
	}
	if _, restricted := pool.IsRestrictedForChat("a1", chatB); restricted {
		t.Fatalf("expected a1 NOT to be restricted in chatB")
	}

	// Transient error on a2 in chatB must NOT restrict a2 for 2 hours.
	pool.RecordError("a2", chatB, errors.New("FLOOD_WAIT_10"))
	if _, restricted := pool.IsRestrictedForChat("a2", chatB); restricted {
		t.Fatalf("transient flood wait must NOT create a group restriction")
	}
	acc2, _ := pool.AccountByID("a2")
	if acc2.Health != HealthFloodWait {
		t.Fatalf("expected a2 in flood wait health, got %s", acc2.Health)
	}

	// Advance 1h59m -> a1 still restricted in chatA.
	now = now.Add(119 * time.Minute)
	if _, restricted := pool.IsRestrictedForChat("a1", chatA); !restricted {
		t.Fatalf("expected a1 still restricted before 2h TTL")
	}

	// Manual admin /reload recheck lifts restriction when driver access check passes.
	report := pool.RecheckGroup(context.Background(), chatA)
	if report.Cleared != 1 || report.StillRestricted != 0 {
		t.Fatalf("expected manual reload recheck to clear 1 restriction, got %+v", report)
	}
	if _, restricted := pool.IsRestrictedForChat("a1", chatA); restricted {
		t.Fatalf("expected a1 unrestricted after manual /reload")
	}

	// Verify 2h automatic expiry + AutoRecheckExpired.
	pool.RecordError("a1", chatA, errors.New("CHANNEL_PRIVATE"))
	now = now.Add(2*time.Hour + time.Second)
	autoRep := pool.AutoRecheckExpired(context.Background())
	if autoRep.Cleared != 1 {
		t.Fatalf("expected automatic 2h recheck to clear expired restriction, got %+v", autoRep)
	}
}

func TestEmptyVCGraceTimerCancelAndExpire(t *testing.T) {
	if DefaultEmptyVCGracePeriod < 30*time.Second || DefaultEmptyVCGracePeriod > 40*time.Second {
		t.Fatalf("default grace period must be 30-40s, got %v", DefaultEmptyVCGracePeriod)
	}

	var expired atomic.Int32
	gm := newTestGraceManager(60*time.Millisecond, func(chatID int64) {
		expired.Add(1)
	})
	chatID := int64(-100888777)

	// 1) Last listener leaves -> starts timer; rejoin cancels before firing.
	if started := gm.OnParticipantCount(chatID, 0, true); !started {
		t.Fatalf("expected grace timer to start on 0 listeners")
	}
	if !gm.IsPending(chatID) {
		t.Fatalf("expected pending timer")
	}
	if canceled := gm.OnParticipantCount(chatID, 1, true); !canceled {
		t.Fatalf("expected rejoin to cancel timer")
	}
	time.Sleep(90 * time.Millisecond)
	if expired.Load() != 0 {
		t.Fatalf("timer should not have expired after rejoin")
	}

	// 2) Last listener leaves -> new track requested cancels timer.
	gm.OnParticipantCount(chatID, 0, true)
	if canceled := gm.OnNewTrackRequested(chatID); !canceled {
		t.Fatalf("expected new track request to cancel grace timer")
	}
	time.Sleep(90 * time.Millisecond)
	if expired.Load() != 0 {
		t.Fatalf("timer should not have expired after new track request")
	}

	// 3) Last listener leaves and stays empty -> timer fires once.
	gm.OnParticipantCount(chatID, 0, true)
	time.Sleep(110 * time.Millisecond)
	if expired.Load() != 1 {
		t.Fatalf("expected grace timer to expire once when VC stayed empty, got %d", expired.Load())
	}
}

func TestClassifyVCFailureCategories(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{&BridgeError{Code: "USER_BANNED_IN_CHAT", StatusCode: 403}, "banned"},
		{&BridgeError{Code: "USER_KICKED", StatusCode: 403}, "kicked"},
		{context.DeadlineExceeded, "offline"},
		{&BridgeError{Code: "GROUPCALL_FORBIDDEN", StatusCode: 403}, "vc_unavailable"},
	}
	for _, tc := range cases {
		if got := ClassifyVCFailure(tc.err); got != tc.want {
			t.Fatalf("ClassifyVCFailure(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}
