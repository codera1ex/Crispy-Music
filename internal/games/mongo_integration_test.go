package games_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/codera1ex/crispy-music/internal/economy"
	"github.com/codera1ex/crispy-music/internal/games"
	"github.com/codera1ex/crispy-music/internal/games/mafia"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func openIntegrationMongoDB(t *testing.T) *mongo.Database {
	t.Helper()
	uri := os.Getenv("MONGODB_TEST_URI")
	if uri == "" {
		t.Skip("MONGODB_TEST_URI not set; skipping standalone MongoDB integration suite")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatalf("mongo.Connect: %v", err)
	}
	if err := client.Ping(ctx, nil); err != nil {
		_ = client.Disconnect(context.Background())
		t.Fatalf("mongo.Ping: %v", err)
	}

	dbName := fmt.Sprintf("crispy_test_%d", time.Now().UnixNano())
	db := client.Database(dbName)
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer dropCancel()
		_ = db.Drop(dropCtx)
		_ = client.Disconnect(dropCtx)
	})
	return db
}

type uncertainBuffStore struct {
	mafia.BuffStore
	failFirst bool
}

func (u *uncertainBuffStore) ApplyBuffPurchase(ctx context.Context, userID int64, buff mafia.BuffType, purchaseID string, apply bool) (mafia.Inventory, bool, error) {
	inv, granted, err := u.BuffStore.ApplyBuffPurchase(ctx, userID, buff, purchaseID, apply)
	if u.failFirst && apply {
		u.failFirst = false
		return mafia.Inventory{}, false, errors.New("simulated network timeout after write")
	}
	return inv, granted, err
}

func TestStandaloneMongoEconomyAndGameSuite(t *testing.T) {
	db := openIntegrationMongoDB(t)
	ctx := context.Background()

	cfg := economy.DefaultConfig()
	cfg.CoinsEnabled = true
	eco := economy.NewStore(db, cfg)
	if err := eco.EnsureIndexes(ctx); err != nil {
		t.Fatalf("eco.EnsureIndexes: %v", err)
	}

	stats := games.NewStatsStore(db)
	if err := stats.EnsureIndexes(ctx); err != nil {
		t.Fatalf("stats.EnsureIndexes: %v", err)
	}
	daily := games.NewDailyManager(db, stats, nil)
	if err := daily.EnsureIndexes(ctx); err != nil {
		t.Fatalf("daily.EnsureIndexes: %v", err)
	}
	mafiaStore := mafia.NewBuffStore(db)
	if err := mafiaStore.EnsureIndexes(ctx); err != nil {
		t.Fatalf("mafiaStore.EnsureIndexes: %v", err)
	}

	t.Run("P0-02_UniqueIndexAndDuplicateReceiptRejection", func(t *testing.T) {
		const uid = int64(1001)
		req := economy.CreditRequest{
			RewardID:       "wg:mongo-round-1:1001",
			UserID:         uid,
			ChatID:         -1001,
			GameID:         "mongo-round-1",
			RequestedCoins: 10,
		}
		res1, err := eco.CreditRoundReward(ctx, req)
		if err != nil || res1.Credited != 10 {
			t.Fatalf("first credit failed: %+v err=%v", res1, err)
		}
		res2, err := eco.CreditRoundReward(ctx, req)
		if err != nil || !res2.AlreadyCredited || res2.Balance != 10 {
			t.Fatalf("expected duplicate rejection, got %+v err=%v", res2, err)
		}
	})

	t.Run("P0-01_ConcurrentDuelEscrowAntiDuplication", func(t *testing.T) {
		for _, uid := range []int64{2001, 2002} {
			if _, err := eco.CreditRoundReward(ctx, economy.CreditRequest{
				RewardID:       fmt.Sprintf("seed:%d", uid),
				UserID:         uid,
				RequestedCoins: 50,
				BypassCaps:     true,
			}); err != nil {
				t.Fatal(err)
			}
		}

		const escrowID = "duel-escrow-concurrent"
		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = eco.CreateWorkflow(ctx, "duel_escrow:"+escrowID, "duel_escrow", "escrow", bson.M{"escrow_id": escrowID})
				_, _ = eco.Spend(ctx, economy.SpendRequest{
					RewardID: "duel_wager:" + escrowID + ":2001",
					UserID:   2001,
					ChatID:   -2001,
					Amount:   15,
					Reason:   "duel_wager",
				})
			}()
		}
		wg.Wait()

		w, err := eco.GetWallet(ctx, 2001)
		if err != nil || w.Balance != 35 {
			t.Fatalf("expected single 15-coin debit (balance 35), got %d err=%v", w.Balance, err)
		}
	})

	t.Run("P1-10_MafiaBuffUncertainGrantRecovery", func(t *testing.T) {
		const uid = int64(3001)
		if _, err := eco.CreditRoundReward(ctx, economy.CreditRequest{
			RewardID:       "seed:3001",
			UserID:         uid,
			RequestedCoins: 100,
			BypassCaps:     true,
		}); err != nil {
			t.Fatal(err)
		}

		price, ok := mafia.BuffPrice(mafia.BuffProtection)
		if !ok {
			t.Fatal("missing protection price")
		}
		wrapper := &uncertainBuffStore{BuffStore: mafiaStore, failFirst: true}
		if _, err := mafia.PurchaseBuff(ctx, eco, wrapper, uid, mafia.BuffProtection, "mafia-buy-uncertain-1"); err == nil {
			t.Fatal("expected first PurchaseBuff to surface simulated ambiguous error")
		}

		res, err := mafia.ResumeBuffPurchase(ctx, eco, mafiaStore, "mafia-buy-uncertain-1")
		if err != nil {
			t.Fatalf("ResumeBuffPurchase failed: %v", err)
		}
		if res.Inventory.Protection != 1 || res.Balance != 100-price {
			t.Fatalf("expected 1 protection buff and balance %d, got inv=%+v bal=%d", 100-price, res.Inventory, res.Balance)
		}
	})

	t.Run("P1-11_DuelEscrowRefundAndPayoutWorkflow", func(t *testing.T) {
		const wfID = "duel_escrow:duel-refund-1"
		if _, err := eco.CreateWorkflow(ctx, wfID, "duel_escrow", "escrow", bson.M{"escrow_id": "duel-refund-1"}); err != nil {
			t.Fatal(err)
		}
		if _, err := eco.Spend(ctx, economy.SpendRequest{
			RewardID: "duel_wager:duel-refund-1:2002",
			UserID:   2002,
			ChatID:   -2002,
			Amount:   20,
			Reason:   "duel_wager",
		}); err != nil {
			t.Fatal(err)
		}
		ok, err := eco.TransitionWorkflow(ctx, wfID, "escrow", "refund", false, nil)
		if err != nil || !ok {
			t.Fatalf("TransitionWorkflow to refund failed: ok=%v err=%v", ok, err)
		}
		if _, err := eco.CreditRoundReward(ctx, economy.CreditRequest{
			RewardID:       "duel_escrow_rollback:duel-refund-1:2002",
			UserID:         2002,
			ChatID:         -2002,
			GameID:         "duel-refund-1",
			RequestedCoins: 20,
			Reason:         "duel_escrow_rollback",
			BypassCaps:     true,
		}); err != nil {
			t.Fatal(err)
		}
		w, _ := eco.GetWallet(ctx, 2002)
		if w.Balance != 50 {
			t.Fatalf("expected refunded balance 50, got %d", w.Balance)
		}
	})

	t.Run("P1-12_P1-13_HintRollbackFencingAndSlotReuse", func(t *testing.T) {
		const uid = int64(4001)
		const chatID = int64(-4001)
		if _, err := eco.CreditRoundReward(ctx, economy.CreditRequest{
			RewardID:       "seed:4001",
			UserID:         uid,
			RequestedCoins: 20,
			BypassCaps:     true,
		}); err != nil {
			t.Fatal(err)
		}
		gm := games.NewGameManager(0, 0)
		game, err := gm.StartGame(chatID, nil)
		if err != nil {
			t.Fatal(err)
		}
		gm.SetBoardMessage(chatID, game.GameID, 1, false)

		p1, err := gm.AcquireHintPurchase(chatID, uid, func(p games.HintPurchase) error {
			_, spendErr := eco.Spend(ctx, economy.SpendRequest{
				RewardID: "hint:" + p.AttemptID,
				UserID:   uid,
				ChatID:   chatID,
				Amount:   5,
				Reason:   "wordgrid_hint",
			})
			return spendErr
		}, nil)
		if err != nil {
			t.Fatalf("AcquireHintPurchase: %v", err)
		}
		if !gm.RollbackHintPurchase(chatID, uid, p1) {
			t.Fatal("expected first RollbackHintPurchase to succeed")
		}
		if gm.RollbackHintPurchase(chatID, uid, p1) {
			t.Fatal("expected second RollbackHintPurchase to be fenced")
		}
		if _, err := eco.CreditRoundReward(ctx, economy.CreditRequest{
			RewardID:       "hint_refund:" + p1.AttemptID,
			UserID:         uid,
			ChatID:         chatID,
			GameID:         p1.GameID,
			RequestedCoins: 5,
			Reason:         "wordgrid_hint_refund",
			BypassCaps:     true,
		}); err != nil {
			t.Fatal(err)
		}
		p2, err := gm.AcquireHintPurchase(chatID, uid, func(p games.HintPurchase) error {
			_, spendErr := eco.Spend(ctx, economy.SpendRequest{
				RewardID: "hint:" + p.AttemptID,
				UserID:   uid,
				ChatID:   chatID,
				Amount:   5,
				Reason:   "wordgrid_hint",
			})
			return spendErr
		}, nil)
		if err != nil {
			t.Fatalf("second AcquireHintPurchase after rollback: %v", err)
		}
		if p2.AttemptID == p1.AttemptID {
			t.Fatal("expected new AttemptID after rollback")
		}
		w, _ := eco.GetWallet(ctx, uid)
		if w.Balance != 15 {
			t.Fatalf("expected balance 15 after debit+refund+debit, got %d", w.Balance)
		}
	})

	t.Run("P1-14_And_Batch3D_DailyPersistenceAndEmptyReasonReconcile", func(t *testing.T) {
		const uid = int64(5001)
		dateIST := "2026-12-20"
		att := &games.DailyAttempt{
			DateIST:        dateIST,
			UserID:         uid,
			UserName:       "Tester",
			ChatID:         -5001,
			TargetsFound:   games.TargetWordCount,
			Score:          42,
			SolveSeconds:   90,
			Completed:      true,
			EffectsPending: true,
			CompletedAt:    time.Now().UTC(),
		}
		if _, err := db.Collection("daily_attempts").InsertOne(ctx, att); err != nil {
			t.Fatalf("insert pending daily attempt: %v", err)
		}
		pending, err := daily.PendingDailyCompletions(ctx)
		if err != nil || len(pending) != 1 {
			t.Fatalf("expected 1 pending daily completion, got %d err=%v", len(pending), err)
		}
		streak, _, err := daily.ApplyDailyStats(ctx, &pending[0])
		if err != nil || streak != 1 {
			t.Fatalf("ApplyDailyStats: streak=%d err=%v", streak, err)
		}
		// Batch 3D: empty Reason credit must match operationFromEntry during ReconcilePendingCredits.
		if _, err := eco.CreditRoundReward(ctx, economy.CreditRequest{
			RewardID:       fmt.Sprintf("daily_reward:%s:%d", dateIST, uid),
			UserID:         uid,
			ChatID:         att.ChatID,
			GameID:         "daily-" + dateIST,
			RequestedCoins: games.DailyBonusCoins,
		}); err != nil {
			t.Fatalf("daily CreditRoundReward: %v", err)
		}
		if err := daily.MarkDailyEffectsDone(ctx, &pending[0]); err != nil {
			t.Fatalf("MarkDailyEffectsDone: %v", err)
		}
		remaining, err := daily.PendingDailyCompletions(ctx)
		if err != nil || len(remaining) != 0 {
			t.Fatalf("expected 0 pending daily completions after mark done, got %d err=%v", len(remaining), err)
		}
	})
}
