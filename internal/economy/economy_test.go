/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package economy

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParallelCreditRoundRewardIdempotency(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CoinsEnabled = true
	store := NewStore(nil, cfg)

	const workers = 50
	var wg sync.WaitGroup
	var creditedCount atomic.Int32
	var alreadyCount atomic.Int32
	errCh := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := store.CreditRoundReward(context.Background(), CreditRequest{
				RewardID:       "wg:-100111-1:9001",
				UserID:         9001,
				ChatID:         -100111,
				GameID:         "-100111-1",
				RequestedCoins: 10,
				Reason:         "wordgrid_round_reward",
			})
			if err != nil {
				errCh <- err
				return
			}
			if res.Credited == 10 && !res.AlreadyCredited {
				creditedCount.Add(1)
			} else if res.AlreadyCredited {
				alreadyCount.Add(1)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("CreditRoundReward failed: %v", err)
	}

	if creditedCount.Load() != 1 {
		t.Fatalf("expected exactly 1 credit across %d parallel calls, got %d", workers, creditedCount.Load())
	}
	if alreadyCount.Load() != workers-1 {
		t.Fatalf("expected %d AlreadyCredited responses, got %d", workers-1, alreadyCount.Load())
	}

	w, err := store.GetWallet(context.Background(), 9001)
	if err != nil || w.Balance != 10 {
		t.Fatalf("expected wallet balance=10, got %+v err=%v", w, err)
	}
}

func TestConcurrentDailyCapRaceAndLedgerClamping(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CoinsEnabled = true
	cfg.DailyCoinCap = 60
	store := NewStore(nil, cfg)

	ctx := context.Background()
	// Seed user to 55 / 60 daily coins across 6 rounds.
	for i := 1; i <= 5; i++ {
		if _, err := store.CreditRoundReward(ctx, CreditRequest{
			RewardID:       fmt.Sprintf("seed-%d", i),
			UserID:         777,
			ChatID:         -100222,
			GameID:         fmt.Sprintf("g-%d", i),
			RequestedCoins: 10,
		}); err != nil {
			t.Fatalf("seed #%d failed: %v", i, err)
		}
	}
	if _, err := store.CreditRoundReward(ctx, CreditRequest{
		RewardID:       "seed-6",
		UserID:         777,
		ChatID:         -100222,
		GameID:         "g-6",
		RequestedCoins: 5,
	}); err != nil {
		t.Fatalf("seed-6 failed: %v", err)
	}

	// Fire two simultaneous +10 rewards from different games when only 5 daily quota remains.
	var wg sync.WaitGroup
	results := make([]CreditResult, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = store.CreditRoundReward(ctx, CreditRequest{
				RewardID:       fmt.Sprintf("race-g-%d", idx),
				UserID:         777,
				ChatID:         -100222,
				GameID:         fmt.Sprintf("race-%d", idx),
				RequestedCoins: 10,
			})
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("race #%d failed: %v", i, err)
		}
	}

	totalNew := results[0].Credited + results[1].Credited
	if totalNew != 5 {
		t.Fatalf("expected total credited across race to clamp strictly to 5, got %d (%+v, %+v)", totalNew, results[0], results[1])
	}

	w, err := store.GetWallet(ctx, 777)
	if err != nil {
		t.Fatalf("GetWallet failed: %v", err)
	}
	if w.DailyEarned != 60 || w.Balance != 60 {
		t.Fatalf("expected DailyEarned=60 Balance=60, got daily=%d balance=%d", w.DailyEarned, w.Balance)
	}

	entries, err := store.GetLedger(ctx, 777, 10)
	if err != nil {
		t.Fatalf("GetLedger failed: %v", err)
	}
	var raceSum int64
	for _, e := range entries {
		if e.RewardID == "race-g-0" || e.RewardID == "race-g-1" {
			raceSum += e.Amount
		}
	}
	if raceSum != 5 {
		t.Fatalf("expected ledger entries for race to record clamped total 5, got %d", raceSum)
	}
}

func TestSpendIdempotencyInsufficientBalanceAndFrozen(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CoinsEnabled = true
	store := NewStore(nil, cfg)
	ctx := context.Background()

	if _, err := store.CreditRoundReward(ctx, CreditRequest{
		RewardID:       "init-1",
		UserID:         501,
		ChatID:         -100333,
		GameID:         "g-init",
		RequestedCoins: 10,
	}); err != nil {
		t.Fatalf("CreditRoundReward failed: %v", err)
	}

	// Valid spend + idempotent repeat.
	res1, err := store.Spend(ctx, SpendRequest{
		RewardID: "spend-badge-1",
		UserID:   501,
		Amount:   6,
		Reason:   "badge_purchase",
	})
	if err != nil || res1.Debited != 6 || res1.Balance != 4 {
		t.Fatalf("expected debited=6 balance=4, got %+v err=%v", res1, err)
	}
	res2, err := store.Spend(ctx, SpendRequest{
		RewardID: "spend-badge-1",
		UserID:   501,
		Amount:   6,
		Reason:   "badge_purchase",
	})
	if err != nil || !res2.AlreadyApplied || res2.Balance != 4 {
		t.Fatalf("expected AlreadyApplied=true balance=4, got %+v err=%v", res2, err)
	}

	// Insufficient balance rejected without going negative.
	if _, err := store.Spend(ctx, SpendRequest{
		RewardID: "spend-badge-2",
		UserID:   501,
		Amount:   10,
		Reason:   "badge_purchase",
	}); !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("expected ErrInsufficientBalance, got %v", err)
	}

	// Frozen wallet blocks both Spend and CreditRoundReward.
	if err := store.FreezeWallet(ctx, 501, "abuse_check"); err != nil {
		t.Fatalf("FreezeWallet failed: %v", err)
	}
	if _, err := store.Spend(ctx, SpendRequest{
		RewardID: "spend-badge-3",
		UserID:   501,
		Amount:   1,
		Reason:   "badge_purchase",
	}); !errors.Is(err, ErrWalletFrozen) {
		t.Fatalf("expected ErrWalletFrozen on Spend, got %v", err)
	}
	creditRes, err := store.CreditRoundReward(ctx, CreditRequest{
		RewardID:       "frozen-credit",
		UserID:         501,
		ChatID:         -100333,
		GameID:         "g-frozen",
		RequestedCoins: 5,
	})
	if err != nil || !creditRes.Frozen || creditRes.Credited != 0 {
		t.Fatalf("expected Frozen=true Credited=0, got %+v err=%v", creditRes, err)
	}

	_ = time.Second // keep time imported cleanly if extended
}

func TestHintSpendIdempotencyAndInsufficientBalance(t *testing.T) {
	ctx := context.Background()
	cfg := DefaultConfig()
	cfg.CoinsEnabled = true
	cfg.HintCost = 5
	store := NewStore(nil, cfg)

	// Credit 7 coins so 1 hint (5 coins) succeeds and a 2nd distinct hint fails with ErrInsufficientBalance.
	if _, err := store.CreditRoundReward(ctx, CreditRequest{
		RewardID:       "hint-seed-credit",
		UserID:         701,
		ChatID:         -100555,
		GameID:         "g-hint-1",
		RequestedCoins: 7,
	}); err != nil {
		t.Fatalf("CreditRoundReward failed: %v", err)
	}

	res1, err := store.Spend(ctx, SpendRequest{
		RewardID: "hint:g-hint-1:701:1",
		UserID:   701,
		Amount:   cfg.HintCost,
		Reason:   "wordgrid_hint",
	})
	if err != nil || res1.AlreadyApplied || res1.Balance != 2 {
		t.Fatalf("unexpected first hint spend result: %+v err=%v", res1, err)
	}

	// Double-tap with the same deterministic key must be idempotent and not charge again.
	resDup, err := store.Spend(ctx, SpendRequest{
		RewardID: "hint:g-hint-1:701:1",
		UserID:   701,
		Amount:   cfg.HintCost,
		Reason:   "wordgrid_hint",
	})
	if err != nil || !resDup.AlreadyApplied || resDup.Balance != 2 {
		t.Fatalf("unexpected duplicate hint spend result: %+v err=%v", resDup, err)
	}

	// Second hint with only 2 coins left must fail with ErrInsufficientBalance.
	if _, err := store.Spend(ctx, SpendRequest{
		RewardID: "hint:g-hint-1:701:2",
		UserID:   701,
		Amount:   cfg.HintCost,
		Reason:   "wordgrid_hint",
	}); !errors.Is(err, ErrInsufficientBalance) {
		t.Fatalf("expected ErrInsufficientBalance, got %v", err)
	}
}

func TestBypassCapsForDuelPayoutAndRefund(t *testing.T) {
	ctx := context.Background()
	cfg := DefaultConfig()
	cfg.CoinsEnabled = true
	cfg.DailyCoinCap = 10
	cfg.ChatDailyCoinCap = 10
	store := NewStore(nil, cfg)

	// Hit both personal DailyCoinCap (10) and ChatDailyCoinCap (10).
	r0, err := store.CreditRoundReward(ctx, CreditRequest{
		RewardID:       "cap-fill-801",
		UserID:         801,
		ChatID:         -100901,
		GameID:         "g-cap",
		RequestedCoins: 10,
	})
	if err != nil || r0.Credited != 10 {
		t.Fatalf("expected initial 10 coins credited, got %+v err=%v", r0, err)
	}

	// Normal round reward must be clamped to 0.
	rClamped, err := store.CreditRoundReward(ctx, CreditRequest{
		RewardID:       "clamped-801",
		UserID:         801,
		ChatID:         -100901,
		GameID:         "g-cap-2",
		RequestedCoins: 5,
	})
	if err != nil || rClamped.Credited != 0 || (!rClamped.CappedByDaily && !rClamped.CappedByChat) {
		t.Fatalf("expected normal reward clamped to 0, got %+v err=%v", rClamped, err)
	}

	// Duel payout / refund with BypassCaps=true must credit full 40 coins without clamping.
	rBypass, err := store.CreditRoundReward(ctx, CreditRequest{
		RewardID:       "duel_payout:d1:801",
		UserID:         801,
		ChatID:         -100901,
		GameID:         "d1",
		RequestedCoins: 40,
		Reason:         "duel_payout",
		BypassCaps:     true,
	})
	if err != nil || rBypass.Credited != 40 || rBypass.Balance != 50 {
		t.Fatalf("expected BypassCaps=true to credit 40 (bal=50), got %+v err=%v", rBypass, err)
	}

	// Duplicate idempotency key with BypassCaps=true must NOT double-credit.
	rDup, err := store.CreditRoundReward(ctx, CreditRequest{
		RewardID:       "duel_payout:d1:801",
		UserID:         801,
		ChatID:         -100901,
		GameID:         "d1",
		RequestedCoins: 40,
		Reason:         "duel_payout",
		BypassCaps:     true,
	})
	if err != nil || !rDup.AlreadyCredited || rDup.Credited != 0 || rDup.Balance != 50 {
		t.Fatalf("expected duplicate BypassCaps credit to be idempotent, got %+v err=%v", rDup, err)
	}
}

func TestV01ContextExpiryMidCreditRetryAndDailyCap(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CoinsEnabled = true
	cfg.DailyCoinCap = 12
	store := NewStore(nil, cfg)

	expCtx, cancel := context.WithCancel(context.Background())
	store.beforeWalletApplyHook = func(_ context.Context) error {
		cancel()
		return expCtx.Err()
	}

	_, err := store.CreditRoundReward(expCtx, CreditRequest{
		RewardID:       "v01-exp-1",
		UserID:         9101,
		ChatID:         -1009101,
		GameID:         "g-exp",
		RequestedCoins: 10,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on mid-credit expiry, got %v", err)
	}
	store.beforeWalletApplyHook = nil

	// Ledger entry must remain pending, and wallet balance must still be 0.
	entries, _ := store.GetLedger(context.Background(), 9101, 5)
	if len(entries) != 1 || entries[0].Status != LedgerStatusPending {
		t.Fatalf("expected 1 pending ledger entry, got %+v", entries)
	}
	w0, _ := store.GetWallet(context.Background(), 9101)
	if w0.Balance != 0 {
		t.Fatalf("expected balance=0 before retry, got %d", w0.Balance)
	}

	// Retry with fresh context must credit exactly once and mark applied.
	r1, err := store.CreditRoundReward(context.Background(), CreditRequest{
		RewardID:       "v01-exp-1",
		UserID:         9101,
		ChatID:         -1009101,
		GameID:         "g-exp",
		RequestedCoins: 10,
	})
	if err != nil || r1.Credited != 10 || r1.AlreadyCredited {
		t.Fatalf("expected retry to credit 10 once, got %+v err=%v", r1, err)
	}

	// Second retry must return AlreadyCredited=true without exceeding daily cap.
	r2, err := store.CreditRoundReward(context.Background(), CreditRequest{
		RewardID:       "v01-exp-1",
		UserID:         9101,
		ChatID:         -1009101,
		GameID:         "g-exp",
		RequestedCoins: 10,
	})
	if err != nil || !r2.AlreadyCredited || r2.Credited != 0 {
		t.Fatalf("expected AlreadyCredited=true on second retry, got %+v err=%v", r2, err)
	}

	// Next distinct reward must be clamped by DailyCoinCap=12 (only +2 allowed).
	r3, err := store.CreditRoundReward(context.Background(), CreditRequest{
		RewardID:       "v01-exp-2",
		UserID:         9101,
		ChatID:         -1009101,
		GameID:         "g-exp-2",
		RequestedCoins: 10,
	})
	if err != nil || r3.Credited != 2 || r3.Balance != 12 || !r3.CappedByDaily {
		t.Fatalf("expected daily cap clamp to +2 (bal=12), got %+v err=%v", r3, err)
	}
}

func TestV01CrashBetweenLedgerAndWalletRecoversViaReconcile(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CoinsEnabled = true
	store := NewStore(nil, cfg)

	oldTime := time.Now().UTC().Add(-2 * time.Minute)
	store.memMu.Lock()
	// 1. Legacy entry missing status: must be treated as applied and NEVER re-credited.
	store.memLedgerIdx["legacy-9102"] = len(store.memLedger)
	store.memLedger = append(store.memLedger, LedgerEntry{
		RewardID:  "legacy-9102",
		UserID:    9102,
		ChatID:    -1009102,
		Type:      "credit",
		Amount:    10,
		Reason:    "wordgrid_round_reward",
		Status:    "",
		CreatedAt: oldTime,
	})
	// 2. Crash-orphaned pending entry older than 1 minute: must reconcile and credit once.
	store.memLedgerIdx["pending-9102"] = len(store.memLedger)
	store.memLedger = append(store.memLedger, LedgerEntry{
		RewardID:  "pending-9102",
		UserID:    9102,
		ChatID:    -1009102,
		Type:      "credit",
		Amount:    7,
		Reason:    "wordgrid_round_reward",
		Status:    LedgerStatusPending,
		CreatedAt: oldTime,
	})
	store.memMu.Unlock()

	rep, err := store.ReconcilePendingCredits(context.Background(), time.Minute)
	if err != nil {
		t.Fatalf("ReconcilePendingCredits failed: %v", err)
	}
	if rep.Scanned != 1 || rep.Reconciled != 1 || rep.Failed != 0 {
		t.Fatalf("expected scanned=1 reconciled=1 failed=0, got %+v", rep)
	}

	w, err := store.GetWallet(context.Background(), 9102)
	if err != nil || w.Balance != 7 {
		t.Fatalf("expected balance=7 (only pending entry credited, legacy skipped), got %+v err=%v", w, err)
	}

	// Second reconcile sweep must find 0 pending entries.
	rep2, err := store.ReconcilePendingCredits(context.Background(), time.Minute)
	if err != nil || rep2.Scanned != 0 {
		t.Fatalf("expected 0 pending entries on second reconcile, got %+v err=%v", rep2, err)
	}
}

func TestV01FiftyParallelPendingCreditsOnce(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CoinsEnabled = true
	store := NewStore(nil, cfg)

	// Seed a pending ledger entry as if a previous attempt crashed before wallet update.
	store.memMu.Lock()
	store.memLedgerIdx["race-pending-9103"] = len(store.memLedger)
	store.memLedger = append(store.memLedger, LedgerEntry{
		RewardID:  "race-pending-9103",
		UserID:    9103,
		ChatID:    -1009103,
		Type:      "credit",
		Amount:    8,
		Reason:    "wordgrid_round_reward",
		Status:    LedgerStatusPending,
		CreatedAt: time.Now().UTC(),
	})
	store.memMu.Unlock()

	const workers = 50
	var wg sync.WaitGroup
	var creditedCount atomic.Int32
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := store.CreditRoundReward(context.Background(), CreditRequest{
				RewardID:       "race-pending-9103",
				UserID:         9103,
				ChatID:         -1009103,
				RequestedCoins: 8,
			})
			if err != nil {
				t.Errorf("CreditRoundReward failed: %v", err)
				return
			}
			if res.Credited == 8 && !res.AlreadyCredited {
				creditedCount.Add(1)
			}
		}()
	}
	wg.Wait()

	if creditedCount.Load() != 1 {
		t.Fatalf("expected exactly 1 credit across %d parallel pending retries, got %d", workers, creditedCount.Load())
	}
	w, _ := store.GetWallet(context.Background(), 9103)
	if w.Balance != 8 {
		t.Fatalf("expected balance=8, got %d", w.Balance)
	}
}

func TestV01StaleWindowAndIdempotentChatQuotaAndFrozenReconcile(t *testing.T) {
	ctx := context.Background()
	cfg := DefaultConfig()
	cfg.CoinsEnabled = true
	cfg.DailyCoinCap = 500
	cfg.ChatDailyCoinCap = 20
	store := NewStore(nil, cfg)

	today := todayIST()
	oldTime := time.Now().UTC().Add(-2 * time.Minute)

	// 1. Seed a pending entry that already reserved 10 chat quota today; reconcile must NOT double-consume chat quota.
	store.memMu.Lock()
	store.memChatDaily[-1009500] = &ChatDaily{ChatID: -1009500, DailyEarned: 10, DailyDate: today}
	store.memLedgerIdx["chat-res-1"] = len(store.memLedger)
	store.memLedger = append(store.memLedger, LedgerEntry{
		RewardID:         "chat-res-1",
		UserID:           9501,
		ChatID:           -1009500,
		Type:             "credit",
		Amount:           10,
		Reason:           "wordgrid_round_reward",
		Status:           LedgerStatusPending,
		ChatReserved:     10,
		ChatReservedDate: today,
		CreatedAt:        oldTime,
	})
	// 2. Seed a malformed entry and a frozen-wallet entry.
	store.memLedger = append(store.memLedger, LedgerEntry{
		RewardID:  "",
		UserID:    0,
		Type:      "credit",
		Amount:    5,
		Status:    LedgerStatusPending,
		CreatedAt: oldTime,
	})
	store.memWallets[9502] = &Wallet{UserID: 9502, Frozen: true, DailyDate: today}
	store.memLedgerIdx["frozen-9502"] = len(store.memLedger)
	store.memLedger = append(store.memLedger, LedgerEntry{
		RewardID:  "frozen-9502",
		UserID:    9502,
		ChatID:    -1009500,
		Type:      "credit",
		Amount:    5,
		Status:    LedgerStatusPending,
		CreatedAt: oldTime,
	})
	store.memMu.Unlock()

	rep, err := store.ReconcilePendingCredits(ctx, time.Minute)
	if err != nil {
		t.Fatalf("ReconcilePendingCredits failed: %v", err)
	}
	if rep.Reconciled != 1 || rep.Failed != 2 {
		t.Fatalf("expected reconciled=1 failed=2 (malformed+frozen), got %+v", rep)
	}
	store.memMu.Lock()
	chatUsed := store.memChatDaily[-1009500].DailyEarned
	store.memMu.Unlock()
	if chatUsed != 10 {
		t.Fatalf("expected chat daily quota to remain 10 (not double-consumed), got %d", chatUsed)
	}

	// 3. Pending entry outliving 50-entry AppliedRewardIDs window must be marked stale_manual_check, never double-credited.
	store2 := NewStore(nil, cfg)
	store2.memMu.Lock()
	store2.memLedgerIdx["stale-9503"] = len(store2.memLedger)
	store2.memLedger = append(store2.memLedger, LedgerEntry{
		RewardID:  "stale-9503",
		UserID:    9503,
		ChatID:    -1009503,
		Type:      "credit",
		Amount:    5,
		Status:    LedgerStatusPending,
		CreatedAt: oldTime,
	})
	for i := 0; i < maxAppliedRewardIDs; i++ {
		rid := fmt.Sprintf("newer-%d", i)
		store2.memLedgerIdx[rid] = len(store2.memLedger)
		store2.memLedger = append(store2.memLedger, LedgerEntry{
			RewardID:  rid,
			UserID:    9503,
			ChatID:    -1009503,
			Type:      "credit",
			Amount:    1,
			Status:    LedgerStatusApplied,
			CreatedAt: oldTime.Add(time.Second),
		})
	}
	store2.memMu.Unlock()

	rep2, err := store2.ReconcilePendingCredits(ctx, time.Minute)
	if err != nil {
		t.Fatalf("ReconcilePendingCredits(store2) failed: %v", err)
	}
	if rep2.Failed != 1 || rep2.Reconciled != 0 {
		t.Fatalf("expected stale pending entry to fail safely without re-credit, got %+v", rep2)
	}
}
