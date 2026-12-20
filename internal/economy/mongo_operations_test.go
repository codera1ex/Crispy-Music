package economy

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

// Opt in with a standalone MongoDB URI. The test uses a new, unique database.
func TestMongoReceiptRecoveryAndConcurrentQuota(t *testing.T) {
	uri := os.Getenv("ECONOMY_TEST_MONGO_URI")
	if uri == "" {
		t.Skip("ECONOMY_TEST_MONGO_URI not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	defer client.Disconnect(context.Background())
	if err := client.Ping(ctx, readpref.Primary()); err != nil {
		t.Fatal(err)
	}
	db := client.Database("economy_test_" + bson.NewObjectID().Hex())
	defer db.Drop(context.Background())
	cfg := DefaultConfig()
	cfg.DailyCoinCap, cfg.ChatDailyCoinCap = 2, 10
	s := NewStore(db, cfg)
	if err := s.EnsureIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	req := CreditRequest{RewardID: "recover", UserID: 1, ChatID: -10, RequestedCoins: 10,
		Reason: "wordgrid_round_reward"}
	op := creditOperation(req)
	if err := s.ensureMongoWallet(ctx, 1, time.Now().UTC(), todayIST()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ledger.InsertOne(ctx, op.entry()); err != nil {
		t.Fatal(err)
	}
	key := receiptKey(op.id, 0)
	r, err := s.reserveChat(ctx, op, key)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.GetWallet(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	receipt, _, err := s.applyWalletReceipt(ctx, op, key, *w, r.Amount)
	if err != nil || receipt.Amount != 2 {
		t.Fatalf("wallet receipt: %+v %v", receipt, err)
	}
	// Simulate a crash after the wallet write, then race recovery workers.
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, err := s.CreditRoundReward(ctx, req); errs <- err }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	e, err := s.loadLedger(ctx, req.RewardID)
	if err != nil || e.Amount != 2 || e.RequestedAmount != 10 || e.Status != LedgerStatusApplied {
		t.Fatalf("recovered ledger: %+v %v", e, err)
	}
	w, err = s.GetWallet(ctx, 1)
	if err != nil || w.Balance != 2 {
		t.Fatalf("wallet: %+v %v", w, err)
	}
	var chat ChatDaily
	if err := s.chatDaily.FindOne(ctx, bson.M{"chat_id": int64(-10)}).Decode(&chat); err != nil {
		t.Fatal(err)
	}
	if chat.DailyEarned != 2 {
		t.Fatalf("chat quota: %+v", chat)
	}
}
