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
	"sort"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	walletsCollectionName        = "economy_wallets"
	ledgerCollectionName         = "economy_ledger"
	chatDailyCollectionName      = "economy_chat_daily"
	pendingRetriesCollectionName = "economy_pending_retries"
	maxAppliedRewardIDs          = 50
)

var (
	ErrInvalidAmount       = errors.New("amount must be positive")
	ErrInvalidUser         = errors.New("invalid user id")
	ErrInvalidRewardID     = errors.New("reward_id is required")
	ErrWalletFrozen        = errors.New("wallet is frozen")
	ErrInsufficientBalance = errors.New("insufficient coin balance")
	ErrCoinsDisabled       = errors.New("coins are currently in observation mode")
)

var istZone = time.FixedZone("IST", 5*3600+30*60)

// Wallet represents a user's coin wallet in MongoDB or in-memory fallback.
type Wallet struct {
	UserID           int64     `bson:"user_id" json:"user_id"`
	Balance          int64     `bson:"balance" json:"balance"`
	LifetimeEarned   int64     `bson:"lifetime_earned" json:"lifetime_earned"`
	LifetimeSpent    int64     `bson:"lifetime_spent" json:"lifetime_spent"`
	DailyEarned      int64     `bson:"daily_earned" json:"daily_earned"`
	DailyDate        string    `bson:"daily_date" json:"daily_date"`
	Frozen           bool      `bson:"frozen" json:"frozen"`
	FreezeReason     string    `bson:"freeze_reason,omitempty" json:"freeze_reason,omitempty"`
	AppliedRewardIDs []string  `bson:"applied_reward_ids" json:"applied_reward_ids"`
	LastCredit       int64     `bson:"last_credit,omitempty" json:"-"`
	UpdatedAt        time.Time `bson:"updated_at" json:"updated_at"`
}

// LedgerEntry records an immutable audit entry for a coin credit or debit.
type LedgerEntry struct {
	RewardID  string         `bson:"reward_id,omitempty" json:"reward_id,omitempty"`
	UserID    int64          `bson:"user_id" json:"user_id"`
	ChatID    int64          `bson:"chat_id,omitempty" json:"chat_id,omitempty"`
	GameID    string         `bson:"game_id,omitempty" json:"game_id,omitempty"`
	Type      string         `bson:"type" json:"type"` // "credit" | "debit"
	Amount    int64          `bson:"amount" json:"amount"`
	Reason    string         `bson:"reason" json:"reason"`
	Meta      map[string]any `bson:"meta,omitempty" json:"meta,omitempty"`
	CreatedAt time.Time      `bson:"created_at" json:"created_at"`
}

// ChatDaily tracks total coins minted in a group chat on a given UTC date.
type ChatDaily struct {
	ChatID      int64  `bson:"chat_id" json:"chat_id"`
	DailyEarned int64  `bson:"daily_earned" json:"daily_earned"`
	DailyDate   string `bson:"daily_date" json:"daily_date"`
	LastDelta   int64  `bson:"last_delta,omitempty" json:"-"`
}

// CreditRequest describes an idempotent round reward credit.
type CreditRequest struct {
	RewardID       string
	UserID         int64
	ChatID         int64
	GameID         string
	RequestedCoins int64
	Reason         string
	Meta           map[string]any
	BypassCaps     bool
}

// CreditResult reports the actual clamped outcome of CreditRoundReward.
type CreditResult struct {
	Credited        int64
	Balance         int64
	DailyEarned     int64
	DailyDate       string
	AlreadyCredited bool
	Frozen          bool
	CappedByDaily   bool
	CappedByChat    bool
}

// SpendRequest describes an atomic coin debit.
type SpendRequest struct {
	RewardID string
	UserID   int64
	ChatID   int64
	Amount   int64
	Reason   string
	Meta     map[string]any
}

// SpendResult reports the outcome of Spend.
type SpendResult struct {
	Debited        int64
	Balance        int64
	AlreadyApplied bool
}

// Store manages economy wallets, chat daily caps, and the audit ledger.
// When db is nil, it uses a thread-safe in-memory backend.
type Store struct {
	db  *mongo.Database
	cfg Config

	wallets        *mongo.Collection
	ledger         *mongo.Collection
	chatDaily      *mongo.Collection
	pendingRetries *mongo.Collection

	memMu        sync.Mutex
	memWallets   map[int64]*Wallet
	memLedger    []LedgerEntry
	memRewardSet map[string]struct{}
	memChatDaily map[int64]*ChatDaily
}

// NewStore creates an economy Store backed by db (or in-memory if db == nil).
func NewStore(db *mongo.Database, cfg Config) *Store {
	if cfg.DailyCoinCap <= 0 {
		cfg.DailyCoinCap = DefaultConfig().DailyCoinCap
	}
	if cfg.ChatDailyCoinCap <= 0 {
		cfg.ChatDailyCoinCap = DefaultConfig().ChatDailyCoinCap
	}
	s := &Store{
		db:           db,
		cfg:          cfg,
		memWallets:   make(map[int64]*Wallet),
		memRewardSet: make(map[string]struct{}),
		memChatDaily: make(map[int64]*ChatDaily),
	}
	if db != nil {
		s.wallets = db.Collection(walletsCollectionName)
		s.ledger = db.Collection(ledgerCollectionName)
		s.chatDaily = db.Collection(chatDailyCollectionName)
		s.pendingRetries = db.Collection(pendingRetriesCollectionName)
	}
	return s
}

// Config returns the active Store configuration.
func (s *Store) Config() Config {
	return s.cfg
}

// EnsureIndexes creates required unique and query indexes on MongoDB collections.
func (s *Store) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	if _, err := s.wallets.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "user_id", Value: 1}},
		Options: options.Index().SetUnique(true),
	}); err != nil {
		return err
	}

	if _, err := s.ledger.Indexes().CreateMany(ctx, []mongo.IndexModel{
		{
			Keys: bson.D{{Key: "reward_id", Value: 1}},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{"reward_id": bson.M{"$type": "string"}}),
		},
		{
			Keys: bson.D{{Key: "user_id", Value: 1}, {Key: "created_at", Value: -1}},
		},
	}); err != nil {
		return err
	}

	if _, err := s.chatDaily.Indexes().CreateOne(ctx, mongo.IndexModel{
		Keys:    bson.D{{Key: "chat_id", Value: 1}},
		Options: options.Index().SetUnique(true),
	}); err != nil {
		return err
	}
	if s.pendingRetries != nil {
		if _, err := s.pendingRetries.Indexes().CreateOne(ctx, mongo.IndexModel{
			Keys:    bson.D{{Key: "reward_id", Value: 1}},
			Options: options.Index().SetUnique(true),
		}); err != nil {
			return err
		}
	}
	return nil
}

// CreditRoundReward atomically credits a user wallet (clamped by personal daily cap and chat daily cap)
// and writes an audit ledger entry recording the actual credited amount.
func (s *Store) CreditRoundReward(ctx context.Context, req CreditRequest) (CreditResult, error) {
	if s == nil {
		return CreditResult{}, errors.New("economy store is nil")
	}
	if req.UserID <= 0 {
		return CreditResult{}, ErrInvalidUser
	}
	if strings.TrimSpace(req.RewardID) == "" {
		return CreditResult{}, ErrInvalidRewardID
	}
	if req.RequestedCoins <= 0 {
		w, _ := s.GetWallet(ctx, req.UserID)
		if w == nil {
			return CreditResult{DailyDate: todayIST()}, nil
		}
		return CreditResult{Balance: w.Balance, DailyEarned: w.DailyEarned, DailyDate: w.DailyDate, Frozen: w.Frozen}, nil
	}
	if strings.TrimSpace(req.Reason) == "" {
		req.Reason = "wordgrid_round_reward"
	}

	if s.db == nil {
		return s.creditMemory(req), nil
	}
	return s.creditMongo(ctx, req)
}

func todayIST() string {
	return time.Now().In(istZone).Format("2006-01-02")
}

func (s *Store) creditMemory(req CreditRequest) CreditResult {
	s.memMu.Lock()
	defer s.memMu.Unlock()

	now := time.Now().UTC()
	today := todayIST()

	w := s.memWallets[req.UserID]
	if w == nil {
		w = &Wallet{UserID: req.UserID, DailyDate: today}
		s.memWallets[req.UserID] = w
	}
	if w.Frozen {
		return CreditResult{Balance: w.Balance, DailyEarned: w.DailyEarned, DailyDate: w.DailyDate, Frozen: true}
	}
	if _, dup := s.memRewardSet[req.RewardID]; dup {
		return CreditResult{Balance: w.Balance, DailyEarned: w.DailyEarned, DailyDate: w.DailyDate, AlreadyCredited: true}
	}
	for _, id := range w.AppliedRewardIDs {
		if id == req.RewardID {
			return CreditResult{Balance: w.Balance, DailyEarned: w.DailyEarned, DailyDate: w.DailyDate, AlreadyCredited: true}
		}
	}

	actualCredit := req.RequestedCoins
	cappedByChat := false
	cappedByDaily := false
	curDaily := w.DailyEarned
	if w.DailyDate != today {
		curDaily = 0
	}

	if !req.BypassCaps {
		// Enforce per-chat daily cap.
		allowed := req.RequestedCoins
		if req.ChatID != 0 && s.cfg.ChatDailyCoinCap > 0 {
			cd := s.memChatDaily[req.ChatID]
			if cd == nil {
				cd = &ChatDaily{ChatID: req.ChatID, DailyDate: today}
				s.memChatDaily[req.ChatID] = cd
			}
			if cd.DailyDate != today {
				cd.DailyDate = today
				cd.DailyEarned = 0
			}
			chatRem := s.cfg.ChatDailyCoinCap - cd.DailyEarned
			if chatRem < 0 {
				chatRem = 0
			}
			if allowed > chatRem {
				allowed = chatRem
				cappedByChat = true
			}
		}

		// Enforce personal daily cap.
		remDaily := s.cfg.DailyCoinCap - curDaily
		if remDaily < 0 {
			remDaily = 0
		}
		actualCredit = allowed
		if actualCredit > remDaily {
			actualCredit = remDaily
			cappedByDaily = true
		}
		w.DailyEarned = curDaily + actualCredit
		w.DailyDate = today
		if req.ChatID != 0 && actualCredit > 0 {
			cd := s.memChatDaily[req.ChatID]
			cd.DailyEarned += actualCredit
			cd.DailyDate = today
		}
	}

	w.Balance += actualCredit
	w.LifetimeEarned += actualCredit
	w.AppliedRewardIDs = append(w.AppliedRewardIDs, req.RewardID)
	if len(w.AppliedRewardIDs) > maxAppliedRewardIDs {
		w.AppliedRewardIDs = w.AppliedRewardIDs[len(w.AppliedRewardIDs)-maxAppliedRewardIDs:]
	}
	w.UpdatedAt = now

	if _, dup := s.memRewardSet[req.RewardID]; !dup {
		s.memRewardSet[req.RewardID] = struct{}{}
		s.memLedger = append(s.memLedger, LedgerEntry{
			RewardID:  req.RewardID,
			UserID:    req.UserID,
			ChatID:    req.ChatID,
			GameID:    req.GameID,
			Type:      "credit",
			Amount:    actualCredit,
			Reason:    req.Reason,
			Meta:      req.Meta,
			CreatedAt: now,
		})
	}

	return CreditResult{
		Credited:      actualCredit,
		Balance:       w.Balance,
		DailyEarned:   w.DailyEarned,
		DailyDate:     w.DailyDate,
		CappedByDaily: cappedByDaily,
		CappedByChat:  cappedByChat,
	}
}

func (s *Store) ensureMongoWallet(ctx context.Context, userID int64, now time.Time, today string) error {
	_, err := s.wallets.UpdateOne(
		ctx,
		bson.M{"user_id": userID},
		bson.M{
			"$setOnInsert": bson.M{
				"user_id":            userID,
				"balance":            int64(0),
				"lifetime_earned":    int64(0),
				"lifetime_spent":     int64(0),
				"daily_earned":       int64(0),
				"daily_date":         today,
				"frozen":             false,
				"applied_reward_ids": bson.A{},
				"updated_at":         now,
			},
		},
		options.UpdateOne().SetUpsert(true),
	)
	if err != nil && !mongo.IsDuplicateKeyError(err) {
		return err
	}
	return nil
}

func (s *Store) reserveMongoChatDaily(ctx context.Context, chatID, requested int64, today string) (int64, error) {
	if chatID == 0 || s.cfg.ChatDailyCoinCap <= 0 || requested <= 0 {
		return requested, nil
	}
	_, err := s.chatDaily.UpdateOne(
		ctx,
		bson.M{"chat_id": chatID},
		bson.M{"$setOnInsert": bson.M{"chat_id": chatID, "daily_earned": int64(0), "daily_date": today}},
		options.UpdateOne().SetUpsert(true),
	)
	if err != nil && !mongo.IsDuplicateKeyError(err) {
		return 0, err
	}

	currentDailyExpr := bson.M{
		"$cond": bson.A{
			bson.M{"$eq": bson.A{"$daily_date", today}},
			bson.M{"$ifNull": bson.A{"$daily_earned", int64(0)}},
			int64(0),
		},
	}
	remainingExpr := bson.M{
		"$max": bson.A{
			int64(0),
			bson.M{"$subtract": bson.A{s.cfg.ChatDailyCoinCap, currentDailyExpr}},
		},
	}
	deltaExpr := bson.M{"$min": bson.A{requested, remainingExpr}}

	pipeline := bson.A{
		bson.M{"$set": bson.M{"_cur": currentDailyExpr}},
		bson.M{"$set": bson.M{"_delta": deltaExpr}},
		bson.M{"$set": bson.M{
			"daily_earned": bson.M{"$add": bson.A{"$_cur", "$_delta"}},
			"daily_date":   today,
			"last_delta":   "$_delta",
		}},
		bson.M{"$unset": bson.A{"_cur", "_delta"}},
	}

	var out ChatDaily
	err = s.chatDaily.FindOneAndUpdate(
		ctx,
		bson.M{"chat_id": chatID},
		pipeline,
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&out)
	if err != nil {
		return 0, err
	}
	return out.LastDelta, nil
}

func (s *Store) refundMongoChatDaily(ctx context.Context, chatID, unused int64, today string) {
	if chatID == 0 || unused <= 0 {
		return
	}
	_, _ = s.chatDaily.UpdateOne(
		ctx,
		bson.M{"chat_id": chatID, "daily_date": today, "daily_earned": bson.M{"$gte": unused}},
		bson.M{"$inc": bson.M{"daily_earned": -unused}},
	)
}

func (s *Store) creditMongo(ctx context.Context, req CreditRequest) (CreditResult, error) {
	now := time.Now().UTC()
	today := todayIST()

	if err := s.ensureMongoWallet(ctx, req.UserID, now, today); err != nil {
		return CreditResult{}, err
	}

	// Insert the unique reward_id ledger entry first as the atomic idempotency lock.
	_, ledgerErr := s.ledger.InsertOne(ctx, LedgerEntry{
		RewardID:  req.RewardID,
		UserID:    req.UserID,
		ChatID:    req.ChatID,
		GameID:    req.GameID,
		Type:      "credit",
		Amount:    req.RequestedCoins,
		Reason:    req.Reason,
		Meta:      req.Meta,
		CreatedAt: now,
	})
	if ledgerErr != nil {
		if mongo.IsDuplicateKeyError(ledgerErr) {
			existing, getErr := s.GetWallet(ctx, req.UserID)
			if getErr != nil {
				return CreditResult{}, getErr
			}
			if existing != nil {
				return CreditResult{Balance: existing.Balance, DailyEarned: existing.DailyEarned, DailyDate: existing.DailyDate, AlreadyCredited: true}, nil
			}
			return CreditResult{AlreadyCredited: true}, nil
		}
		return CreditResult{}, ledgerErr
	}

	allowedCoins := req.RequestedCoins
	cappedByChat := false
	if !req.BypassCaps && req.ChatID != 0 && s.cfg.ChatDailyCoinCap > 0 {
		reserved, err := s.reserveMongoChatDaily(ctx, req.ChatID, req.RequestedCoins, today)
		if err != nil {
			_, _ = s.ledger.DeleteOne(ctx, bson.M{"reward_id": req.RewardID})
			return CreditResult{}, err
		}
		if reserved < req.RequestedCoins {
			cappedByChat = true
		}
		allowedCoins = reserved
	}

	filter := bson.M{
		"user_id": req.UserID,
		"frozen":  bson.M{"$ne": true},
	}

	var pipeline bson.A
	if req.BypassCaps {
		pipeline = bson.A{
			bson.M{"$set": bson.M{
				"balance":         bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$balance", int64(0)}}, allowedCoins}},
				"lifetime_earned": bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$lifetime_earned", int64(0)}}, allowedCoins}},
				"applied_reward_ids": bson.M{
					"$slice": bson.A{
						bson.M{"$concatArrays": bson.A{
							bson.M{"$ifNull": bson.A{"$applied_reward_ids", bson.A{}}},
							bson.A{req.RewardID},
						}},
						-maxAppliedRewardIDs,
					},
				},
				"last_credit": allowedCoins,
				"updated_at":  now,
			}},
		}
	} else {
		currentDailyExpr := bson.M{
			"$cond": bson.A{
				bson.M{"$eq": bson.A{"$daily_date", today}},
				bson.M{"$ifNull": bson.A{"$daily_earned", int64(0)}},
				int64(0),
			},
		}
		remainingQuotaExpr := bson.M{
			"$max": bson.A{
				int64(0),
				bson.M{"$subtract": bson.A{s.cfg.DailyCoinCap, currentDailyExpr}},
			},
		}
		actualCreditExpr := bson.M{"$min": bson.A{allowedCoins, remainingQuotaExpr}}

		pipeline = bson.A{
			bson.M{"$set": bson.M{"_cur_daily": currentDailyExpr}},
			bson.M{"$set": bson.M{"_actual_credit": actualCreditExpr}},
			bson.M{"$set": bson.M{
				"balance":         bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$balance", int64(0)}}, "$_actual_credit"}},
				"lifetime_earned": bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$lifetime_earned", int64(0)}}, "$_actual_credit"}},
				"daily_earned":    bson.M{"$add": bson.A{"$_cur_daily", "$_actual_credit"}},
				"daily_date":      today,
				"applied_reward_ids": bson.M{
					"$slice": bson.A{
						bson.M{"$concatArrays": bson.A{
							bson.M{"$ifNull": bson.A{"$applied_reward_ids", bson.A{}}},
							bson.A{req.RewardID},
						}},
						-maxAppliedRewardIDs,
					},
				},
				"last_credit": "$_actual_credit",
				"updated_at":  now,
			}},
			bson.M{"$unset": bson.A{"_cur_daily", "_actual_credit"}},
		}
	}

	var after Wallet
	err := s.wallets.FindOneAndUpdate(
		ctx,
		filter,
		pipeline,
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&after)
	if errors.Is(err, mongo.ErrNoDocuments) {
		if !req.BypassCaps && req.ChatID != 0 && allowedCoins > 0 {
			s.refundMongoChatDaily(ctx, req.ChatID, allowedCoins, today)
		}
		_, _ = s.ledger.DeleteOne(ctx, bson.M{"reward_id": req.RewardID})
		existing, getErr := s.GetWallet(ctx, req.UserID)
		if getErr != nil {
			return CreditResult{}, getErr
		}
		if existing != nil && existing.Frozen {
			return CreditResult{Balance: existing.Balance, DailyEarned: existing.DailyEarned, DailyDate: existing.DailyDate, Frozen: true}, nil
		}
		return CreditResult{}, err
	}
	if err != nil {
		if !req.BypassCaps && req.ChatID != 0 && allowedCoins > 0 {
			s.refundMongoChatDaily(ctx, req.ChatID, allowedCoins, today)
		}
		_, _ = s.ledger.DeleteOne(ctx, bson.M{"reward_id": req.RewardID})
		return CreditResult{}, err
	}

	actualCredited := after.LastCredit
	if !req.BypassCaps && req.ChatID != 0 && allowedCoins > actualCredited {
		s.refundMongoChatDaily(ctx, req.ChatID, allowedCoins-actualCredited, today)
	}
	if actualCredited != req.RequestedCoins {
		_, _ = s.ledger.UpdateOne(ctx, bson.M{"reward_id": req.RewardID}, bson.M{"$set": bson.M{"amount": actualCredited}})
	}

	return CreditResult{
		Credited:      actualCredited,
		Balance:       after.Balance,
		DailyEarned:   after.DailyEarned,
		DailyDate:     after.DailyDate,
		CappedByDaily: actualCredited < allowedCoins,
		CappedByChat:  cappedByChat,
	}, nil
}

// Spend atomically debits coins from a user's wallet (never allowing negative balance)
// and records an idempotent "debit" entry in economy_ledger.
func (s *Store) Spend(ctx context.Context, req SpendRequest) (SpendResult, error) {
	if s == nil {
		return SpendResult{}, errors.New("economy store is nil")
	}
	if req.UserID <= 0 {
		return SpendResult{}, ErrInvalidUser
	}
	if req.Amount <= 0 {
		return SpendResult{}, ErrInvalidAmount
	}
	if strings.TrimSpace(req.RewardID) == "" {
		return SpendResult{}, ErrInvalidRewardID
	}
	if strings.TrimSpace(req.Reason) == "" {
		req.Reason = "badge_purchase"
	}

	if s.db == nil {
		return s.spendMemory(req)
	}
	return s.spendMongo(ctx, req)
}

func (s *Store) spendMemory(req SpendRequest) (SpendResult, error) {
	s.memMu.Lock()
	defer s.memMu.Unlock()

	w := s.memWallets[req.UserID]
	if _, dup := s.memRewardSet[req.RewardID]; dup {
		bal := int64(0)
		if w != nil {
			bal = w.Balance
		}
		return SpendResult{Balance: bal, AlreadyApplied: true}, nil
	}
	if w == nil || w.Balance < req.Amount {
		if w != nil && w.Frozen {
			return SpendResult{}, ErrWalletFrozen
		}
		return SpendResult{}, ErrInsufficientBalance
	}
	if w.Frozen {
		return SpendResult{}, ErrWalletFrozen
	}

	now := time.Now().UTC()
	w.Balance -= req.Amount
	w.LifetimeSpent += req.Amount
	w.UpdatedAt = now
	s.memRewardSet[req.RewardID] = struct{}{}
	s.memLedger = append(s.memLedger, LedgerEntry{
		RewardID:  req.RewardID,
		UserID:    req.UserID,
		ChatID:    req.ChatID,
		Type:      "debit",
		Amount:    req.Amount,
		Reason:    req.Reason,
		Meta:      req.Meta,
		CreatedAt: now,
	})
	return SpendResult{Debited: req.Amount, Balance: w.Balance}, nil
}

func (s *Store) spendMongo(ctx context.Context, req SpendRequest) (SpendResult, error) {
	now := time.Now().UTC()

	// Insert the unique reward_id ledger entry first as the atomic idempotency lock.
	_, ledgerErr := s.ledger.InsertOne(ctx, LedgerEntry{
		RewardID:  req.RewardID,
		UserID:    req.UserID,
		ChatID:    req.ChatID,
		Type:      "debit",
		Amount:    req.Amount,
		Reason:    req.Reason,
		Meta:      req.Meta,
		CreatedAt: now,
	})
	if ledgerErr != nil {
		if mongo.IsDuplicateKeyError(ledgerErr) {
			w, _ := s.GetWallet(ctx, req.UserID)
			bal := int64(0)
			if w != nil {
				bal = w.Balance
			}
			return SpendResult{Balance: bal, AlreadyApplied: true}, nil
		}
		return SpendResult{}, ledgerErr
	}

	var after Wallet
	err := s.wallets.FindOneAndUpdate(
		ctx,
		bson.M{
			"user_id": req.UserID,
			"frozen":  bson.M{"$ne": true},
			"balance": bson.M{"$gte": req.Amount},
		},
		bson.M{
			"$inc": bson.M{"balance": -req.Amount, "lifetime_spent": req.Amount},
			"$set": bson.M{"updated_at": now},
		},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&after)
	if errors.Is(err, mongo.ErrNoDocuments) {
		_, _ = s.ledger.DeleteOne(ctx, bson.M{"reward_id": req.RewardID})
		w, getErr := s.GetWallet(ctx, req.UserID)
		if getErr != nil {
			return SpendResult{}, getErr
		}
		if w != nil && w.Frozen {
			return SpendResult{}, ErrWalletFrozen
		}
		return SpendResult{}, ErrInsufficientBalance
	}
	if err != nil {
		_, _ = s.ledger.DeleteOne(ctx, bson.M{"reward_id": req.RewardID})
		return SpendResult{}, err
	}

	return SpendResult{Debited: req.Amount, Balance: after.Balance}, nil
}

// GetWallet returns the wallet for userID (or a zero-balance default if none exists yet).
func (s *Store) GetWallet(ctx context.Context, userID int64) (*Wallet, error) {
	if s == nil || userID <= 0 {
		return nil, ErrInvalidUser
	}
	today := todayIST()
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		w := s.memWallets[userID]
		if w == nil {
			return &Wallet{UserID: userID, DailyDate: today}, nil
		}
		cp := *w
		if cp.DailyDate != today {
			cp.DailyEarned = 0
			cp.DailyDate = today
		}
		return &cp, nil
	}

	var w Wallet
	err := s.wallets.FindOne(ctx, bson.M{"user_id": userID}).Decode(&w)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return &Wallet{UserID: userID, DailyDate: today}, nil
	}
	if err != nil {
		return nil, err
	}
	if w.DailyDate != today {
		w.DailyEarned = 0
		w.DailyDate = today
	}
	return &w, nil
}

// GetLedger returns up to limit most recent ledger entries for userID.
func (s *Store) GetLedger(ctx context.Context, userID int64, limit int64) ([]LedgerEntry, error) {
	if s == nil || userID <= 0 {
		return nil, ErrInvalidUser
	}
	if limit <= 0 {
		limit = 10
	}
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		var out []LedgerEntry
		for i := len(s.memLedger) - 1; i >= 0 && int64(len(out)) < limit; i-- {
			if s.memLedger[i].UserID == userID {
				out = append(out, s.memLedger[i])
			}
		}
		return out, nil
	}

	cur, err := s.ledger.Find(
		ctx,
		bson.M{"user_id": userID},
		options.Find().SetSort(bson.D{{Key: "created_at", Value: -1}}).SetLimit(limit),
	)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)

	var entries []LedgerEntry
	if err := cur.All(ctx, &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// TopWallets returns the top non-frozen coin holders sorted by balance descending.
func (s *Store) TopWallets(ctx context.Context, limit int64) ([]Wallet, error) {
	if s == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 10
	}
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		var list []Wallet
		for _, w := range s.memWallets {
			if w != nil && !w.Frozen && w.Balance > 0 {
				list = append(list, *w)
			}
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].Balance != list[j].Balance {
				return list[i].Balance > list[j].Balance
			}
			return list[i].UserID < list[j].UserID
		})
		if int64(len(list)) > limit {
			list = list[:limit]
		}
		return list, nil
	}

	cur, err := s.wallets.Find(
		ctx,
		bson.M{"frozen": bson.M{"$ne": true}, "balance": bson.M{"$gt": int64(0)}},
		options.Find().SetSort(bson.D{{Key: "balance", Value: -1}, {Key: "user_id", Value: 1}}).SetLimit(limit),
	)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)

	var wallets []Wallet
	if err := cur.All(ctx, &wallets); err != nil {
		return nil, err
	}
	return wallets, nil
}

// FreezeWallet freezes a user's wallet with a reason.
func (s *Store) FreezeWallet(ctx context.Context, userID int64, reason string) error {
	if s == nil || userID <= 0 {
		return ErrInvalidUser
	}
	now := time.Now().UTC()
	today := todayIST()
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "admin_freeze"
	}

	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		w := s.memWallets[userID]
		if w == nil {
			w = &Wallet{UserID: userID, DailyDate: today}
			s.memWallets[userID] = w
		}
		w.Frozen = true
		w.FreezeReason = reason
		w.UpdatedAt = now
		return nil
	}

	if err := s.ensureMongoWallet(ctx, userID, now, today); err != nil {
		return err
	}
	_, err := s.wallets.UpdateOne(
		ctx,
		bson.M{"user_id": userID},
		bson.M{"$set": bson.M{"frozen": true, "freeze_reason": reason, "updated_at": now}},
	)
	return err
}

// UnfreezeWallet unfreezes a user's wallet.
func (s *Store) UnfreezeWallet(ctx context.Context, userID int64) error {
	if s == nil || userID <= 0 {
		return ErrInvalidUser
	}
	now := time.Now().UTC()
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if w := s.memWallets[userID]; w != nil {
			w.Frozen = false
			w.FreezeReason = ""
			w.UpdatedAt = now
		}
		return nil
	}
	_, err := s.wallets.UpdateOne(
		ctx,
		bson.M{"user_id": userID},
		bson.M{"$set": bson.M{"frozen": false, "freeze_reason": "", "updated_at": now}},
	)
	return err
}

// AdminAdjust manually credits or debits a user's wallet and records an "admin_adjust" ledger entry.
func (s *Store) AdminAdjust(ctx context.Context, userID, delta int64, reason string) (int64, error) {
	if s == nil || userID <= 0 {
		return 0, ErrInvalidUser
	}
	if delta == 0 {
		return 0, ErrInvalidAmount
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "admin_adjust"
	}
	now := time.Now().UTC()
	today := todayIST()
	rewardID := fmt.Sprintf("adj:%d:%d", userID, now.UnixNano())

	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		w := s.memWallets[userID]
		if w == nil {
			w = &Wallet{UserID: userID, DailyDate: today}
			s.memWallets[userID] = w
		}
		if delta < 0 && w.Balance+delta < 0 {
			return w.Balance, ErrInsufficientBalance
		}
		w.Balance += delta
		if delta > 0 {
			w.LifetimeEarned += delta
		} else {
			w.LifetimeSpent += -delta
		}
		w.UpdatedAt = now
		entryType := "credit"
		amt := delta
		if delta < 0 {
			entryType = "debit"
			amt = -delta
		}
		s.memLedger = append(s.memLedger, LedgerEntry{
			RewardID:  rewardID,
			UserID:    userID,
			Type:      entryType,
			Amount:    amt,
			Reason:    reason,
			CreatedAt: now,
		})
		return w.Balance, nil
	}

	if err := s.ensureMongoWallet(ctx, userID, now, today); err != nil {
		return 0, err
	}
	filter := bson.M{"user_id": userID}
	var inc bson.M
	entryType := "credit"
	amt := delta
	if delta > 0 {
		inc = bson.M{"balance": delta, "lifetime_earned": delta}
	} else {
		entryType = "debit"
		amt = -delta
		filter["balance"] = bson.M{"$gte": amt}
		inc = bson.M{"balance": delta, "lifetime_spent": amt}
	}

	var after Wallet
	err := s.wallets.FindOneAndUpdate(
		ctx,
		filter,
		bson.M{"$inc": inc, "$set": bson.M{"updated_at": now}},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&after)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return 0, ErrInsufficientBalance
	}
	if err != nil {
		return 0, err
	}

	_, ledgerErr := s.ledger.InsertOne(ctx, LedgerEntry{
		RewardID:  rewardID,
		UserID:    userID,
		Type:      entryType,
		Amount:    amt,
		Reason:    reason,
		CreatedAt: now,
	})
	if ledgerErr != nil && !mongo.IsDuplicateKeyError(ledgerErr) {
		return after.Balance, ledgerErr
	}
	return after.Balance, nil
}

// PendingRetry represents a persisted CreditRequest awaiting background retry after transient failure.
type PendingRetry struct {
	RewardID       string         `bson:"reward_id"`
	UserID         int64          `bson:"user_id"`
	ChatID         int64          `bson:"chat_id"`
	GameID         string         `bson:"game_id,omitempty"`
	RequestedCoins int64          `bson:"requested_coins"`
	Reason         string         `bson:"reason"`
	Meta           map[string]any `bson:"meta,omitempty"`
	BypassCaps     bool           `bson:"bypass_caps,omitempty"`
	CreatedAt      time.Time      `bson:"created_at"`
}

// EnqueuePendingRetry persists a failed CreditRequest in economy_pending_retries (no-op when db == nil).
func (s *Store) EnqueuePendingRetry(ctx context.Context, req CreditRequest) error {
	if s == nil || s.pendingRetries == nil || strings.TrimSpace(req.RewardID) == "" {
		return nil
	}
	_, err := s.pendingRetries.UpdateOne(
		ctx,
		bson.M{"reward_id": req.RewardID},
		bson.M{"$setOnInsert": PendingRetry{
			RewardID:       req.RewardID,
			UserID:         req.UserID,
			ChatID:         req.ChatID,
			GameID:         req.GameID,
			RequestedCoins: req.RequestedCoins,
			Reason:         req.Reason,
			Meta:           req.Meta,
			BypassCaps:     req.BypassCaps,
			CreatedAt:      time.Now().UTC(),
		}},
		options.UpdateOne().SetUpsert(true),
	)
	return err
}

// ListPendingRetries returns up to limit persisted pending retry requests ordered oldest-first.
func (s *Store) ListPendingRetries(ctx context.Context, limit int64) ([]CreditRequest, error) {
	if s == nil || s.pendingRetries == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 50
	}
	cur, err := s.pendingRetries.Find(
		ctx,
		bson.M{},
		options.Find().SetSort(bson.D{{Key: "created_at", Value: 1}}).SetLimit(limit),
	)
	if err != nil {
		return nil, err
	}
	defer cur.Close(ctx)

	var docs []PendingRetry
	if err := cur.All(ctx, &docs); err != nil {
		return nil, err
	}
	out := make([]CreditRequest, 0, len(docs))
	for _, d := range docs {
		out = append(out, CreditRequest{
			RewardID:       d.RewardID,
			UserID:         d.UserID,
			ChatID:         d.ChatID,
			GameID:         d.GameID,
			RequestedCoins: d.RequestedCoins,
			Reason:         d.Reason,
			Meta:           d.Meta,
			BypassCaps:     d.BypassCaps,
		})
	}
	return out, nil
}

// RemovePendingRetry deletes a settled pending retry by reward_id.
func (s *Store) RemovePendingRetry(ctx context.Context, rewardID string) error {
	if s == nil || s.pendingRetries == nil || strings.TrimSpace(rewardID) == "" {
		return nil
	}
	_, err := s.pendingRetries.DeleteOne(ctx, bson.M{"reward_id": rewardID})
	return err
}
