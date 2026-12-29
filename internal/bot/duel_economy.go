package bot

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/economy"
	"github.com/codera1ex/crispy-music/internal/games"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

type duelEscrowData struct {
	DuelID       string `bson:"duel_id"`
	EscrowID     string `bson:"escrow_id"`
	ChatID       int64  `bson:"chat_id"`
	ChallengerID int64  `bson:"challenger_id"`
	OpponentID   int64  `bson:"opponent_id"`
	Wager        int64  `bson:"wager"`
}

type duelPayoutIntent struct {
	WinnerID int64 `bson:"winner_id"`
	Draw     bool  `bson:"draw"`
}

func duelWorkflowID(id string) string { return "duel_escrow:" + id }

var duelWorkflowLocks [64]sync.Mutex

func duelWorkflowLock(id string) *sync.Mutex {
	h := sha256.Sum256([]byte(id))
	return &duelWorkflowLocks[int(h[0])%len(duelWorkflowLocks)]
}

func beginDuelEscrow(d *games.DuelSession) error {
	if d == nil || d.Wager <= 0 {
		return nil
	}
	s, cfg := getEconomyStoreAndCfg()
	if s == nil || !cfg.CoinsEnabled {
		return economy.ErrCoinsDisabled
	}
	if d.EscrowID == "" {
		return errors.New("missing escrow identity")
	}
	lock := duelWorkflowLock(d.EscrowID)
	lock.Lock()
	defer lock.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	data := duelEscrowData{d.ID, d.EscrowID, d.ChatID, d.ChallengerID, d.OpponentID, d.Wager}
	id := duelWorkflowID(d.EscrowID)
	w, err := s.CreateWorkflow(ctx, id, "duel_escrow", "escrow", data)
	if err != nil {
		return err
	}
	if w.State != "escrow" {
		return errors.New("duel escrow is not available")
	}
	for _, uid := range []int64{d.ChallengerID, d.OpponentID} {
		_, err = s.Spend(ctx, economy.SpendRequest{RewardID: fmt.Sprintf("duel_wager:%s:%d", d.EscrowID, uid),
			UserID: uid, ChatID: d.ChatID, Amount: d.Wager, Reason: "duel_wager"})
		if err != nil {
			_ = requestDuelRefundLocked(d)
			return err
		}
	}
	ok, err := s.TransitionWorkflow(ctx, id, "escrow", "active", false, nil)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("duel escrow state changed")
	}
	return nil
}

func recordDuelSettlement(summary *games.DuelSummary) error {
	if summary == nil || summary.Wager <= 0 {
		return nil
	}
	s, _ := getEconomyStoreAndCfg()
	if s == nil || summary.EscrowID == "" {
		return errors.New("duel escrow unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	id := duelWorkflowID(summary.EscrowID)
	intent := duelPayoutIntent{WinnerID: summary.WinnerID, Draw: summary.IsDraw}
	ok, err := s.TransitionWorkflow(ctx, id, "active", "payout", false, intent)
	if err != nil || ok {
		return err
	}
	w, err := s.GetWorkflow(ctx, id)
	if err != nil {
		return err
	}
	if w.State != "payout" && w.State != "done" {
		return errors.New("duel escrow state changed")
	}
	var previous duelPayoutIntent
	if err := bson.Unmarshal(w.Result, &previous); err != nil {
		return err
	}
	if previous != intent {
		return economy.ErrOperationMismatch
	}
	return nil
}

func requestDuelRefund(d *games.DuelSession) error {
	if d == nil || d.Wager <= 0 || d.EscrowID == "" {
		return nil
	}
	lock := duelWorkflowLock(d.EscrowID)
	lock.Lock()
	defer lock.Unlock()
	return requestDuelRefundLocked(d)
}

func requestDuelRefundLocked(d *games.DuelSession) error {
	s, _ := getEconomyStoreAndCfg()
	if s == nil {
		return economy.ErrCoinsDisabled
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id := duelWorkflowID(d.EscrowID)
	for _, from := range []string{"escrow", "active"} {
		if _, err := s.TransitionWorkflow(ctx, id, from, "refund", false, nil); err != nil {
			return err
		}
	}
	w, err := s.GetWorkflow(ctx, id)
	if err != nil {
		return err
	}
	if w.State != "refund" {
		return nil
	}
	return finishDuelRefund(ctx, s, w)
}

func finishDuelRefund(ctx context.Context, s *economy.Store, w economy.Workflow) error {
	var d duelEscrowData
	if err := bson.Unmarshal(w.Data, &d); err != nil {
		return err
	}
	for _, uid := range []int64{d.ChallengerID, d.OpponentID} {
		id := fmt.Sprintf("duel_wager:%s:%d", d.EscrowID, uid)
		entry, err := s.LedgerOperation(ctx, id)
		if errors.Is(err, mongo.ErrNoDocuments) {
			continue
		}
		if err != nil {
			return err
		}
		if entry.Status == economy.LedgerStatusPending {
			_, err = s.Spend(ctx, economy.SpendRequest{RewardID: id, UserID: uid, ChatID: d.ChatID, Amount: d.Wager, Reason: "duel_wager"})
			if errors.Is(err, economy.ErrInsufficientBalance) || errors.Is(err, economy.ErrWalletFrozen) {
				continue
			}
			if err != nil {
				return err
			}
		} else if entry.Status != "" && entry.Status != economy.LedgerStatusApplied {
			continue
		}
		res, err := s.CreditRoundReward(ctx, economy.CreditRequest{
			RewardID: fmt.Sprintf("duel_escrow_rollback:%s:%d", d.EscrowID, uid), UserID: uid,
			ChatID: d.ChatID, GameID: d.DuelID, RequestedCoins: d.Wager, Reason: "duel_escrow_rollback", BypassCaps: true})
		if err != nil {
			return err
		}
		if res.Frozen {
			return economy.ErrWalletFrozen
		}
	}
	_, err := s.TransitionWorkflow(ctx, w.ID, "refund", "done", true, duelPayoutIntent{})
	return err
}

func finishDuelPayout(w economy.Workflow, s *economy.Store) error {
	return finishDuelPayoutCtx(context.Background(), w, s)
}
func finishDuelPayoutCtx(parent context.Context, w economy.Workflow, s *economy.Store) error {
	var d duelEscrowData
	var p duelPayoutIntent
	if err := bson.Unmarshal(w.Data, &d); err != nil {
		return err
	}
	if err := bson.Unmarshal(w.Result, &p); err != nil {
		return err
	}
	summary := &games.DuelSummary{DuelID: d.DuelID, EscrowID: d.EscrowID, ChatID: d.ChatID,
		ChallengerID: d.ChallengerID, OpponentID: d.OpponentID, Wager: d.Wager, WinnerID: p.WinnerID, IsDraw: p.Draw}
	if err := settleDuelPayoutCtx(parent, summary); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	_, err := s.TransitionWorkflow(ctx, w.ID, "payout", "done", true, nil)
	return err
}

func recoverDuelWorkflows(ctx context.Context, s *economy.Store) {
	jobs, err := s.OpenWorkflows(ctx, "duel_escrow")
	if err != nil {
		slog.Warn("[Duel] Recovery scan failed", "error", err)
		return
	}
	for _, w := range jobs {
		if ctx.Err() != nil {
			return
		}
		var d duelEscrowData
		if err := bson.Unmarshal(w.Data, &d); err != nil {
			continue
		}
		lock := duelWorkflowLock(d.EscrowID)
		if !lock.TryLock() {
			continue
		}
		w, err = s.GetWorkflow(ctx, w.ID)
		if err != nil {
			lock.Unlock()
			continue
		}
		if w.State == "escrow" || w.State == "active" {
			if getDuelManager().OwnsEscrow(d.EscrowID) {
				lock.Unlock()
				continue
			}
			for _, from := range []string{"escrow", "active"} {
				if _, err := s.TransitionWorkflow(ctx, w.ID, from, "refund", false, nil); err != nil {
					lock.Unlock()
					return
				}
			}
			w, err = s.GetWorkflow(ctx, w.ID)
			if err != nil {
				lock.Unlock()
				continue
			}
		}
		switch w.State {
		case "refund":
			err = finishDuelRefund(ctx, s, w)
		case "payout":
			err = finishDuelPayoutCtx(ctx, w, s)
		default:
			lock.Unlock()
			continue
		}
		lock.Unlock()
		if err != nil {
			slog.Warn("[Duel] Recovery deferred", "id", w.ID, "error", err)
		}
	}
}

func settleRecordedDuel(summary *games.DuelSummary) error {
	if summary == nil || summary.Wager <= 0 {
		return nil
	}
	s, _ := getEconomyStoreAndCfg()
	if s == nil {
		return economy.ErrCoinsDisabled
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	w, err := s.GetWorkflow(ctx, duelWorkflowID(summary.EscrowID))
	if err != nil {
		return err
	}
	if w.State == "done" {
		return nil
	}
	if w.State != "payout" {
		return errors.New("duel payout intent missing")
	}
	return finishDuelPayout(w, s)
}
