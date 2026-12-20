package bot

import (
	"context"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/economy"
	"github.com/codera1ex/crispy-music/internal/games/mafia"
)

func TestRefundWordGridHintCoinsGuardsAndRetry(t *testing.T) {
	ctx := context.Background()
	cfg := economy.DefaultConfig()
	cfg.CoinsEnabled = true
	s := economy.NewStore(nil, cfg)

	ecoMu.Lock()
	oldStore, oldCfg := ecoStore, ecoCfg
	ecoStore, ecoCfg = s, cfg
	ecoMu.Unlock()
	t.Cleanup(func() {
		ecoMu.Lock()
		ecoStore, ecoCfg = oldStore, oldCfg
		ecoMu.Unlock()
		for len(ecoRetryQueue) > 0 {
			<-ecoRetryQueue
		}
	})

	const uid = int64(701)
	// 1) Missing debit -> must NOT mint refund coins.
	refundWordGridHintCoins(-100, uid, "g1", "missing-attempt", 1, 5)
	if w, _ := s.GetWallet(ctx, uid); w.Balance != 0 {
		t.Fatalf("expected 0 balance when debit missing, got %d", w.Balance)
	}

	// 2) Failed/rejected debit -> must NOT mint refund coins.
	if _, err := s.Spend(ctx, economy.SpendRequest{
		RewardID: "hint:rejected-attempt",
		UserID:   uid,
		ChatID:   -100,
		Amount:   5,
		Reason:   "wordgrid_hint",
	}); err == nil {
		t.Fatal("expected Spend with 0 balance to fail")
	}
	refundWordGridHintCoins(-100, uid, "g1", "rejected-attempt", 1, 5)
	if w, _ := s.GetWallet(ctx, uid); w.Balance != 0 {
		t.Fatalf("expected 0 balance after rejected debit, got %d", w.Balance)
	}

	// 3) Applied debit -> refunds once, idempotently.
	if _, err := s.CreditRoundReward(ctx, economy.CreditRequest{
		RewardID:       "seed:701",
		UserID:         uid,
		RequestedCoins: 10,
		BypassCaps:     true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Spend(ctx, economy.SpendRequest{
		RewardID: "hint:ok-attempt",
		UserID:   uid,
		ChatID:   -100,
		Amount:   5,
		Reason:   "wordgrid_hint",
	}); err != nil {
		t.Fatal(err)
	}
	refundWordGridHintCoins(-100, uid, "g1", "ok-attempt", 1, 5)
	refundWordGridHintCoins(-100, uid, "g1", "ok-attempt", 1, 5)
	if w, _ := s.GetWallet(ctx, uid); w.Balance != 10 {
		t.Fatalf("expected balance 10 after idempotent refund, got %d", w.Balance)
	}

	// 4) Frozen wallet during refund -> enqueues retry.
	if err := s.FreezeWallet(ctx, uid, "test_freeze"); err != nil {
		t.Fatal(err)
	}
	refundWordGridHintCoins(-100, uid, "g1", "ok-attempt-frozen", 1, 5)
	// Missing debit doesn't enqueue; test with an applied debit before freeze:
	if err := s.UnfreezeWallet(ctx, uid); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Spend(ctx, economy.SpendRequest{
		RewardID: "hint:frozen-attempt",
		UserID:   uid,
		ChatID:   -100,
		Amount:   5,
		Reason:   "wordgrid_hint",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.FreezeWallet(ctx, uid, "test_freeze"); err != nil {
		t.Fatal(err)
	}
	refundWordGridHintCoins(-100, uid, "g1", "frozen-attempt", 1, 5)
	select {
	case req := <-ecoRetryQueue:
		if req.RewardID != "hint_refund:frozen-attempt" {
			t.Fatalf("unexpected retry reward_id: %q", req.RewardID)
		}
	case <-time.After(time.Second):
		t.Fatal("expected frozen hint refund to enqueue retry")
	}
}

func TestAwardMafiaWinnersFrozenEnqueuesRetry(t *testing.T) {
	ctx := context.Background()
	cfg := economy.DefaultConfig()
	cfg.CoinsEnabled = true
	s := economy.NewStore(nil, cfg)

	ecoMu.Lock()
	oldStore, oldCfg := ecoStore, ecoCfg
	ecoStore, ecoCfg = s, cfg
	ecoMu.Unlock()
	t.Cleanup(func() {
		ecoMu.Lock()
		ecoStore, ecoCfg = oldStore, oldCfg
		ecoMu.Unlock()
		for len(ecoRetryQueue) > 0 {
			<-ecoRetryQueue
		}
	})

	const uid = int64(801)
	if err := s.FreezeWallet(ctx, uid, "test_freeze"); err != nil {
		t.Fatal(err)
	}
	awardMafiaWinners(mafia.GameResult{
		ChatID:      -100,
		GameID:      "mafia-frozen-1",
		WinnerTeam:  mafia.TeamCivilian,
		WinnerIDs:   []int64{uid},
		PlayerCount: 4,
	})
	select {
	case req := <-ecoRetryQueue:
		if req.RewardID != "mafia:-100:mafia-frozen-1:801" {
			t.Fatalf("unexpected mafia retry reward_id: %q", req.RewardID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected frozen mafia winner credit to enqueue retry")
	}
}
