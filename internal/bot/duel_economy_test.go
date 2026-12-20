package bot

import (
	"context"
	"fmt"
	"testing"

	"github.com/codera1ex/crispy-music/internal/economy"
	"github.com/codera1ex/crispy-music/internal/games"
)

func TestDuelEscrowRecoveryAndPayoutIntent(t *testing.T) {
	ctx := context.Background()
	cfg := economy.DefaultConfig()
	cfg.CoinsEnabled = true
	s := economy.NewStore(nil, cfg)
	ecoMu.Lock()
	old, oldCfg := ecoStore, ecoCfg
	ecoStore, ecoCfg = s, cfg
	ecoMu.Unlock()
	t.Cleanup(func() { ecoMu.Lock(); ecoStore, ecoCfg = old, oldCfg; ecoMu.Unlock() })
	for _, uid := range []int64{1, 2} {
		if _, err := s.CreditRoundReward(ctx, economy.CreditRequest{RewardID: fmt.Sprint("seed", uid), UserID: uid, RequestedCoins: 50, BypassCaps: true}); err != nil {
			t.Fatal(err)
		}
	}
	d := &games.DuelSession{ID: "duel", EscrowID: "duel:1", ChatID: -1, ChallengerID: 1, OpponentID: 2, Wager: 10}
	if err := beginDuelEscrow(d); err != nil {
		t.Fatal(err)
	}
	if err := requestDuelRefund(d); err != nil {
		t.Fatal(err)
	}
	if err := requestDuelRefund(d); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []int64{1, 2} {
		w, _ := s.GetWallet(ctx, uid)
		if w.Balance != 50 {
			t.Fatalf("refund wallet %d: %d", uid, w.Balance)
		}
	}
	d.EscrowID = "duel:2"
	if err := beginDuelEscrow(d); err != nil {
		t.Fatal(err)
	}
	summary := &games.DuelSummary{DuelID: d.ID, EscrowID: d.EscrowID, ChatID: -1, ChallengerID: 1, OpponentID: 2, Wager: 10, WinnerID: 1}
	if err := recordDuelSettlement(summary); err != nil {
		t.Fatal(err)
	}
	if err := settleRecordedDuel(summary); err != nil {
		t.Fatal(err)
	}
	if err := settleRecordedDuel(summary); err != nil {
		t.Fatal(err)
	}
	w, _ := s.GetWallet(ctx, 1)
	if w.Balance != 60 {
		t.Fatalf("payout balance %d", w.Balance)
	}
}
