package games

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDailyFilePersistenceAndRecovery(t *testing.T) {
	dir := t.TempDir()
	blocked := filepath.Join(dir, "file")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	att := DailyAttempt{DateIST: "2026-12-17", UserID: 42, Completed: true, EffectsPending: true}
	key := dailyAttemptKey(att.DateIST, att.UserID)
	bad := NewFileStateStore(filepath.Join(blocked, "state.json"))
	if err := bad.SaveDailyRecordChecked(key, att); err == nil {
		t.Fatal("expected disk write failure")
	}
	if _, ok := bad.GetDailyRecord(key); ok {
		t.Fatal("failed write retained in memory")
	}
	path := filepath.Join(dir, "state.json")
	if err := NewFileStateStore(path).SaveDailyRecordChecked(key, att); err != nil {
		t.Fatal(err)
	}
	dm := NewDailyManager(nil, nil, nil)
	dm.AttachStateStore(NewFileStateStore(path))
	jobs, err := dm.PendingDailyCompletions(context.Background())
	if err != nil || len(jobs) != 1 {
		t.Fatalf("pending recovery: %v %v", jobs, err)
	}
	if err := dm.MarkDailyEffectsDone(context.Background(), &jobs[0]); err != nil {
		t.Fatal(err)
	}
	if len(NewFileStateStore(path).PendingDailyRecords()) != 0 {
		t.Fatal("completion still pending after restart")
	}
}

func TestHintPurchaseFencesGameAndReusedSlot(t *testing.T) {
	m := NewGameManager(time.Minute, 0)
	g, err := m.StartGame(-123, nil)
	if err != nil {
		t.Fatal(err)
	}
	m.SetBoardMessageID(-123, g.GameID, 123456)
	defer m.AbortGame(-123)
	first, err := m.AcquireHintPurchase(-123, 42, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	wrong := first
	wrong.GameID = "other"
	if m.RollbackHintPurchase(-123, 42, wrong) {
		t.Fatal("wrong game released slot")
	}
	if !m.RollbackHintPurchase(-123, 42, first) {
		t.Fatal("original slot not released")
	}
	next, err := m.AcquireHintPurchase(-123, 42, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if next.Slot != first.Slot || next.AttemptID == first.AttemptID {
		t.Fatalf("attempts: %+v %+v", first, next)
	}
	if m.RollbackHintPurchase(-123, 42, first) {
		t.Fatal("stale attempt released new slot")
	}
	if next.GameID != g.GameID {
		t.Fatal("wrong game identity")
	}
}

func TestDailyPersistenceFailureDoesNotCompleteOrAwardStats(t *testing.T) {
	ctx := context.Background()
	stats := NewStatsStore(nil)
	dm := NewDailyManager(nil, stats, nil)
	start, err := dm.StartOrResumeDaily(ctx, 42, "A", -123)
	if err != nil {
		t.Fatal(err)
	}
	words := start.Game.TargetOrder
	fail := errors.New("write failed")
	dm.saveAttemptHook = func(*DailyAttempt) error { return fail }
	for _, word := range words[:len(words)-1] {
		if r, _ := dm.ProcessDailyGuess(ctx, 42, "A", word); !r.Matched {
			t.Fatal("guess rejected")
		}
	}
	r, _ := dm.ProcessDailyGuess(ctx, 42, "A", words[len(words)-1])
	if !errors.Is(r.PersistError, fail) || r.Completed {
		t.Fatalf("failed save: %+v", r)
	}
	st, _ := stats.GetPlayerStats(ctx, 42)
	if st != nil && st.RoundsPlayed != 0 {
		t.Fatal("stats changed before persistence")
	}
	dm.saveAttemptHook = nil
	r, _ = dm.ProcessDailyGuess(ctx, 42, "A", words[len(words)-1])
	if !r.Completed || r.Attempt == nil || !r.Attempt.EffectsPending {
		t.Fatalf("retry: %+v", r)
	}
	if _, _, err := dm.ApplyDailyStats(ctx, r.Attempt); err != nil {
		t.Fatal(err)
	}
	st, _ = stats.GetPlayerStats(ctx, 42)
	if st.RoundsPlayed != 1 {
		t.Fatalf("duplicate stats: %+v", st)
	}
}

func TestDuelPersistsIntentBeforeRemoval(t *testing.T) {
	dm := NewDuelManager(nil, nil)
	s, err := dm.CreateChallenge(-123, 1, "A", 2, "B", "", 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = dm.AcceptChallenge(-123, s.ID, 2, "B", "", func(*DuelSession) error { return nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	dm.SetSettlementRecorder(func(summary *DuelSummary) error {
		calls++
		if summary.EscrowID == "" {
			t.Fatal("missing escrow identity")
		}
		if calls == 1 {
			return errors.New("database unavailable")
		}
		return nil
	})
	if _, ok := dm.FinishDuel(-123, s.ID, true); ok {
		t.Fatal("removed before saving intent")
	}
	if !dm.OwnsEscrow(s.EscrowID) {
		t.Fatal("lost pending settlement")
	}
	if summary, ok := dm.FinishDuel(-123, s.ID, true); !ok || summary.EscrowID != s.EscrowID {
		t.Fatal("retry failed")
	}
	if dm.OwnsEscrow(s.EscrowID) {
		t.Fatal("duel not removed")
	}
}
