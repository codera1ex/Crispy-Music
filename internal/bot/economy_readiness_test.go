package bot

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/economy"
)

func TestEconomyReadinessRequiresVerifiedIndexes(t *testing.T) {
	ecoMu.Lock()
	previous := ecoStore
	ecoMu.Unlock()
	t.Cleanup(func() {
		ecoMu.Lock()
		ecoStore = previous
		ecoMu.Unlock()
	})
	candidate := economy.NewStore(nil, economy.DefaultConfig())
	indexErr := errors.New("index creation failed")
	err := initializeEconomyStore(context.Background(), candidate, func(ctx context.Context) error {
		if s, _ := getEconomyStoreAndCfg(); s != nil {
			t.Fatal("store published before verification")
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 5*time.Second {
			t.Fatal("index verification must be bounded")
		}
		return indexErr
	})
	if !errors.Is(err, indexErr) {
		t.Fatalf("expected index error, got %v", err)
	}
	if s, _ := getEconomyStoreAndCfg(); s != nil {
		t.Fatal("store published after verification failed")
	}
	if err := initializeEconomyStore(context.Background(), candidate, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if s, _ := getEconomyStoreAndCfg(); s != candidate {
		t.Fatal("verified store not published")
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := initializeEconomyStore(cancelled, candidate, func(context.Context) error { return nil }); err == nil {
		t.Fatal("cancelled verification unexpectedly succeeded")
	}
	if s, _ := getEconomyStoreAndCfg(); s != nil {
		t.Fatal("store published after cancellation")
	}
}
