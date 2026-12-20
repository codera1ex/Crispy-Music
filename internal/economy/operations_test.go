package economy

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestOperationIdentityRejectsDifferentRequests(t *testing.T) {
	ctx := context.Background()
	s := NewStore(nil, DefaultConfig())
	req := CreditRequest{RewardID: "identity", UserID: 1, ChatID: -10, GameID: "game", RequestedCoins: 10}
	if _, err := s.CreditRoundReward(ctx, req); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*CreditRequest){
		func(r *CreditRequest) { r.UserID = 2 },
		func(r *CreditRequest) { r.RequestedCoins = 11 },
		func(r *CreditRequest) { r.ChatID = -11 },
		func(r *CreditRequest) { r.GameID = "other" },
		func(r *CreditRequest) { r.BypassCaps = true },
	} {
		other := req
		mutate(&other)
		if _, err := s.CreditRoundReward(ctx, other); !errors.Is(err, ErrOperationMismatch) {
			t.Fatalf("expected mismatch for %+v, got %v", other, err)
		}
	}
	if _, err := s.Spend(ctx, SpendRequest{RewardID: req.RewardID, UserID: 1, Amount: 10}); !errors.Is(err, ErrOperationMismatch) {
		t.Fatalf("cross-type reuse: %v", err)
	}
	w, _ := s.GetWallet(ctx, 1)
	if w.Balance != 10 {
		t.Fatalf("balance changed: %d", w.Balance)
	}
}

func TestReceiptCompletionUsesActualAmount(t *testing.T) {
	status, update := receiptCompletion(walletReceipt{Amount: 2, Outcome: outcomeApplied})
	set := update["$set"].(bson.M)
	if status != LedgerStatusApplied || set["amount"] != int64(2) || set["cleanup_pending"] != true {
		t.Fatalf("incorrect receipt completion: %+v", update)
	}
	if receiptKey("id", 0) == receiptKey("id", 1) {
		t.Fatal("rejected retry must use a distinct receipt")
	}
}

func TestLedgerPaginationIncludesTimestampTies(t *testing.T) {
	at := time.Date(2026, 1, 1, 12, 0, 0, 123000000, time.UTC)
	id := bson.NewObjectID()
	filter := ledgerPageFilter(at.Add(time.Minute), &ledgerCursor{created: at, id: id})
	clauses := filter["$and"].(bson.A)[0].(bson.M)["$or"].(bson.A)
	next := clauses[1].(bson.M)
	if next["created_at"] != at || next["_id"].(bson.M)["$gt"] != id {
		t.Fatalf("missing timestamp tie continuation: %+v", filter)
	}
	if clauses[0].(bson.M)["created_at"].(bson.M)["$gt"] != at {
		t.Fatalf("missing later timestamp continuation: %+v", filter)
	}
}

func TestAdminAdjustmentStableID(t *testing.T) {
	ctx := context.Background()
	s := NewStore(nil, DefaultConfig())
	for i := 0; i < 2; i++ {
		balance, err := s.AdminAdjustWithID(ctx, "admin:1", 42, 15, "test")
		if err != nil || balance != 15 {
			t.Fatalf("adjust: %d %v", balance, err)
		}
	}
	if _, err := s.AdminAdjustWithID(ctx, "admin:1", 42, -15, "test"); !errors.Is(err, ErrOperationMismatch) {
		t.Fatalf("changed adjustment accepted: %v", err)
	}
	entries, _ := s.GetLedger(ctx, 42, 10)
	if len(entries) != 1 || entries[0].Amount != 15 {
		t.Fatalf("ledger: %+v", entries)
	}
}

func TestEmptyReasonMatchesReconciliation(t *testing.T) {
	op := creditOperation(CreditRequest{
		RewardID:       "daily_reward:2026-12-20:7",
		UserID:         7,
		ChatID:         -100,
		GameID:         "daily-2026-12-20",
		RequestedCoins: 10,
	})
	entry := op.entry()
	reconciled := operationFromEntry(entry)
	if !reconciled.matches(entry) {
		t.Fatalf("reconciled operation %+v did not match entry %+v", reconciled, entry)
	}
	if op.reason != "wordgrid_round_reward" {
		t.Fatalf("expected default reason wordgrid_round_reward, got %q", op.reason)
	}

	// Pre-existing v1 pending ledger row written with empty reason before Batch 3D.
	legacyV1 := entry
	legacyV1.Reason = ""
	legacyV1.ProtocolVersion = operationProtocol
	reconciledLegacy := operationFromEntry(legacyV1)
	if !reconciledLegacy.matches(legacyV1) {
		t.Fatalf("reconciled operation %+v did not match pre-existing empty-reason v1 entry %+v", reconciledLegacy, legacyV1)
	}
}
