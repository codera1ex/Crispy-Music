package mafia

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/codera1ex/crispy-music/internal/economy"
	"go.mongodb.org/mongo-driver/v2/bson"
)

type buffPurchase struct {
	UserID int64    `bson:"user_id"`
	Buff   BuffType `bson:"buff"`
	Price  int64    `bson:"price"`
}

var purchaseLocks [64]sync.Mutex

func PurchaseBuff(ctx context.Context, eco *economy.Store, store BuffStore, userID int64, buff BuffType, id string) (PurchaseResult, error) {
	if eco == nil {
		return PurchaseResult{}, ErrEconomyOffline
	}
	if store == nil {
		return PurchaseResult{}, ErrStoreNil
	}
	price, ok := BuffPrice(buff)
	if !ok {
		return PurchaseResult{}, ErrUnknownBuff
	}
	if strings.TrimSpace(id) == "" {
		return PurchaseResult{}, economy.ErrInvalidRewardID
	}
	_, err := eco.CreateWorkflow(ctx, id, "mafia_buff", "debit", buffPurchase{userID, buff, price})
	if err != nil {
		return PurchaseResult{}, err
	}
	return ResumeBuffPurchase(ctx, eco, store, id)
}

// ResumeBuffPurchase can safely repeat each step after a process interruption.
func ResumeBuffPurchase(ctx context.Context, eco *economy.Store, store BuffStore, id string) (PurchaseResult, error) {
	if eco == nil || store == nil {
		return PurchaseResult{}, ErrEconomyOffline
	}
	hash := sha256.Sum256([]byte(id))
	lock := &purchaseLocks[int(hash[0])%len(purchaseLocks)]
	lock.Lock()
	defer lock.Unlock()
	wasDone := false
	for steps := 0; steps < 8; steps++ {
		w, err := eco.GetWorkflow(ctx, id)
		if err != nil {
			return PurchaseResult{}, err
		}
		if steps == 0 {
			wasDone = w.State == "done"
		}
		if w.Kind != "mafia_buff" {
			return PurchaseResult{}, economy.ErrOperationMismatch
		}
		var p buffPurchase
		if err := bson.Unmarshal(w.Data, &p); err != nil {
			return PurchaseResult{}, err
		}
		advance := func(to string, done bool) error {
			_, err := eco.TransitionWorkflow(ctx, id, w.State, to, done, nil)
			return err
		}
		switch w.State {
		case "debit":
			_, err := eco.Spend(ctx, economy.SpendRequest{RewardID: id, UserID: p.UserID,
				Amount: p.Price, Reason: "mafia_buff_" + string(p.Buff),
				Meta: map[string]any{"buff": string(p.Buff), "price": p.Price}})
			if errors.Is(err, economy.ErrInsufficientBalance) || errors.Is(err, economy.ErrWalletFrozen) {
				if e := advance("cancelled", true); e != nil {
					return PurchaseResult{}, e
				}
				return PurchaseResult{}, err
			}
			if err != nil {
				return PurchaseResult{}, err
			}
			if err := advance("grant", false); err != nil {
				return PurchaseResult{}, err
			}
		case "grant":
			_, granted, err := store.ApplyBuffPurchase(ctx, p.UserID, p.Buff, id, true)
			if errors.Is(err, ErrGrantRejected) {
				// The inventory receipt decides whether a concurrent grant won.
				_, granted, err = store.ApplyBuffPurchase(ctx, p.UserID, p.Buff, id, false)
				if err != nil {
					return PurchaseResult{}, err
				}
				if !granted {
					if err := advance("refund", false); err != nil {
						return PurchaseResult{}, err
					}
					continue
				}
			} else if err != nil {
				return PurchaseResult{}, err
			}
			if !granted {
				if err := advance("refund", false); err != nil {
					return PurchaseResult{}, err
				}
				continue
			}
			if err := advance("done", true); err != nil {
				return PurchaseResult{}, err
			}
		case "refund":
			res, err := eco.CreditRoundReward(ctx, economy.CreditRequest{RewardID: id + ":rollback",
				UserID: p.UserID, RequestedCoins: p.Price, Reason: "mafia_buff_refund", BypassCaps: true})
			if err != nil {
				return PurchaseResult{}, err
			}
			if res.Frozen {
				return PurchaseResult{}, economy.ErrWalletFrozen
			}
			if err := advance("cancelled", true); err != nil {
				return PurchaseResult{}, err
			}
		case "done":
			inv, err := store.GetInventory(ctx, p.UserID)
			if err != nil {
				return PurchaseResult{}, err
			}
			wallet, err := eco.GetWallet(ctx, p.UserID)
			if err != nil {
				return PurchaseResult{}, err
			}
			return PurchaseResult{Inventory: inv, Balance: wallet.Balance, Price: p.Price, AlreadyApplied: wasDone}, nil
		case "cancelled":
			return PurchaseResult{}, ErrGrantRejected
		default:
			return PurchaseResult{}, fmt.Errorf("unknown purchase state %s", w.State)
		}
	}
	return PurchaseResult{}, errors.New("purchase recovery did not converge")
}
