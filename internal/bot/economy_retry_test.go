package bot

import (
	"context"
	"testing"

	"github.com/codera1ex/crispy-music/internal/economy"
)

func TestFrozenEconomyRetryRemainsPending(t *testing.T) {
	ctx := context.Background()
	s := economy.NewStore(nil, economy.DefaultConfig())
	if err := s.FreezeWallet(ctx, 42, "review"); err != nil {
		t.Fatal(err)
	}
	req := economy.CreditRequest{RewardID: "frozen-retry", UserID: 42, RequestedCoins: 5}
	if settlePendingEconomyReq(s, req) {
		t.Fatal("frozen reward reported as settled")
	}
	if err := s.UnfreezeWallet(ctx, 42); err != nil {
		t.Fatal(err)
	}
	if !settlePendingEconomyReq(s, req) {
		t.Fatal("unfrozen reward did not settle")
	}
	w, err := s.GetWallet(ctx, 42)
	if err != nil || w.Balance != 5 {
		t.Fatalf("wallet: %+v %v", w, err)
	}
}
