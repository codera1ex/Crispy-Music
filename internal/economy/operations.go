package economy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

var ErrOperationMismatch = errors.New("reward ID belongs to a different operation")
var errOperationFinalized = errors.New("operation already finalized")

const (
	operationProtocol   = 1
	statusRejected      = "rejected"
	outcomeApplied      = "applied"
	outcomeFrozen       = "frozen"
	outcomeInsufficient = "insufficient"
)

type walletReceipt struct {
	Amount  int64  `bson:"amount"`
	Outcome string `bson:"outcome"`
}

type chatReservation struct {
	Amount int64  `bson:"amount"`
	Date   string `bson:"date"`
}

type operation struct {
	id, kind, typ, reason, game string
	user, chat, amount          int64
	bypass                      bool
	meta                        map[string]any
}

func receiptKey(id string, generation int64) string {
	sum := sha256.Sum256([]byte(strconv.FormatInt(generation, 10) + ":" + id))
	return hex.EncodeToString(sum[:])
}

func generationFilter(id string, generation int64) bson.M {
	f := bson.M{"reward_id": id}
	if generation == 0 {
		f["generation"] = bson.M{"$in": bson.A{int64(0), nil}}
	} else {
		f["generation"] = generation
	}
	return f
}

func (o operation) entry() LedgerEntry {
	return LedgerEntry{
		RewardID: o.id, UserID: o.user, ChatID: o.chat, GameID: o.game,
		Type: o.typ, Amount: o.amount, RequestedAmount: o.amount,
		OperationKind: o.kind, ProtocolVersion: operationProtocol,
		Reason: o.reason, BypassCaps: o.bypass, Meta: o.meta,
		Status: LedgerStatusPending, CreatedAt: time.Now().UTC(),
	}
}

func (o operation) matches(e LedgerEntry) bool {
	amount := e.RequestedAmount
	if amount == 0 {
		amount = e.Amount
	}
	kind := e.OperationKind
	if kind == "" {
		kind = e.Type
	}
	reason := e.Reason
	if reason == "" {
		if e.Type == "credit" {
			reason = "wordgrid_round_reward"
		} else {
			reason = "badge_purchase"
		}
	}
	return e.UserID == o.user && e.Type == o.typ && kind == o.kind &&
		amount == o.amount && e.ChatID == o.chat && e.GameID == o.game &&
		reason == o.reason && e.BypassCaps == o.bypass
}

func creditOperation(r CreditRequest) operation {
	reason := strings.TrimSpace(r.Reason)
	if reason == "" {
		reason = "wordgrid_round_reward"
	}
	return operation{id: r.RewardID, kind: "credit", typ: "credit", user: r.UserID,
		chat: r.ChatID, game: r.GameID, amount: r.RequestedCoins, reason: reason, bypass: r.BypassCaps, meta: r.Meta}
}

func spendOperation(r SpendRequest) operation {
	reason := strings.TrimSpace(r.Reason)
	if reason == "" {
		reason = "badge_purchase"
	}
	return operation{id: r.RewardID, kind: "debit", typ: "debit", user: r.UserID,
		chat: r.ChatID, amount: r.Amount, reason: reason, meta: r.Meta}
}

func (s *Store) creditMongo(ctx context.Context, req CreditRequest) (CreditResult, error) {
	r, err := s.runMongoOperation(ctx, creditOperation(req), false)
	if err != nil {
		return CreditResult{}, err
	}
	return CreditResult{Credited: r.credited, Balance: r.wallet.Balance, DailyEarned: r.wallet.DailyEarned,
		DailyDate: r.wallet.DailyDate, AlreadyCredited: r.already, Frozen: r.frozen,
		CappedByDaily: r.cappedDaily, CappedByChat: r.cappedChat}, nil
}

func (s *Store) spendMongo(ctx context.Context, req SpendRequest) (SpendResult, error) {
	r, err := s.runMongoOperation(ctx, spendOperation(req), true)
	if err != nil {
		return SpendResult{}, err
	}
	return SpendResult{Debited: r.debited, Balance: r.wallet.Balance, AlreadyApplied: r.already}, nil
}

type operationResult struct {
	wallet                                   Wallet
	credited, debited                        int64
	already, frozen, cappedDaily, cappedChat bool
}

func (s *Store) loadLedger(ctx context.Context, id string) (LedgerEntry, error) {
	var e LedgerEntry
	err := s.ledger.FindOne(ctx, bson.M{"reward_id": id}).Decode(&e)
	return e, err
}

// Receipt revisions fence workers that read a pending ledger before another
// worker finalized it and removed the corresponding document receipt.
func revisionFilter(rev int64) bson.M {
	if rev == 0 {
		return bson.M{"$or": bson.A{bson.M{"operation_revision": int64(0)}, bson.M{"operation_revision": bson.M{"$exists": false}}}}
	}
	return bson.M{"operation_revision": rev}
}

func (s *Store) runMongoOperation(ctx context.Context, op operation, retryRejected bool) (operationResult, error) {
	var result operationResult
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.ensureMongoWallet(ctx, op.user, time.Now().UTC(), todayIST()); err != nil {
		return result, err
	}
	_, err := s.ledger.InsertOne(ctx, op.entry())
	if err != nil && !mongo.IsDuplicateKeyError(err) {
		return result, err
	}
	retried := false
	for attempt := 0; attempt < 64; attempt++ {
		var w Wallet
		if err := s.wallets.FindOne(ctx, bson.M{"user_id": op.user}).Decode(&w); err != nil {
			return result, err
		}
		e, err := s.loadLedger(ctx, op.id)
		if err != nil {
			return result, err
		}
		if !op.matches(e) {
			return result, ErrOperationMismatch
		}
		status := effectiveLedgerStatus(e.Status)
		if status == statusRejected && retryRejected && !retried {
			if e.CleanupPending {
				s.cleanupOperation(e)
			}
			f := generationFilter(op.id, e.Generation)
			f["status"], f["cleanup_pending"] = statusRejected, bson.M{"$ne": true}
			res, err := s.ledger.UpdateOne(ctx, f, bson.M{
				"$set":   bson.M{"status": LedgerStatusPending, "amount": op.amount},
				"$unset": bson.M{"outcome": ""},
				"$inc":   bson.M{"generation": int64(1)},
			})
			if err != nil {
				return result, err
			}
			if res.MatchedCount != 0 {
				retried = true
				continue
			}
		}
		if status == LedgerStatusApplied || status == statusRejected {
			result.wallet, result.already = w, true
			if e.CleanupPending {
				s.cleanupOperation(e)
			}
			if status == statusRejected && e.Outcome != outcomeFrozen && e.Outcome != outcomeInsufficient {
				return result, errors.New("invalid rejected operation outcome")
			}
			return result, outcomeError(e.Outcome)
		}
		if status != LedgerStatusPending {
			return result, fmt.Errorf("reward %s requires manual review", op.id)
		}
		if e.ProtocolVersion != operationProtocol {
			// Old pending records have no durable amount receipt. Never replay an
			// ambiguous legacy mutation automatically.
			_, err = s.ledger.UpdateOne(ctx, bson.M{"reward_id": op.id, "status": LedgerStatusPending},
				bson.M{"$set": bson.M{"status": LedgerStatusStaleManual}})
			if err != nil {
				return result, err
			}
			return result, fmt.Errorf("legacy pending reward %s requires manual review", op.id)
		}
		key := receiptKey(op.id, e.Generation)
		receipt, exists := w.OperationReceipts[key]
		allowed := op.amount
		var reservation chatReservation
		needsChat := op.kind == "credit" && !op.bypass && op.chat != 0 && s.cfg.ChatDailyCoinCap > 0
		if !exists {
			if op.kind == "credit" && w.Frozen {
				result.wallet, result.frozen = w, true
				return result, nil
			}
			if needsChat {
				reservation, err = s.reserveChat(ctx, op, key)
				if errors.Is(err, errOperationFinalized) {
					continue
				}
				if err != nil {
					return result, err
				}
				allowed = reservation.Amount
			}
			receipt, w, err = s.applyWalletReceipt(ctx, op, key, w, allowed)
			if errors.Is(err, mongo.ErrNoDocuments) {
				continue
			}
			if err != nil {
				return result, err
			}
		} else if needsChat {
			reservation, err = s.reserveChat(ctx, op, key)
			if errors.Is(err, errOperationFinalized) {
				continue
			}
			if err != nil {
				return result, err
			}
			allowed = reservation.Amount
		}
		if receipt.Amount < 0 || receipt.Amount > op.amount ||
			(receipt.Outcome != outcomeApplied && receipt.Outcome != outcomeFrozen && receipt.Outcome != outcomeInsufficient) {
			return result, errors.New("invalid wallet operation receipt")
		}
		if needsChat && receipt.Outcome == outcomeApplied {
			if err := s.settleChat(ctx, op, key, receipt.Amount); errors.Is(err, errOperationFinalized) {
				continue
			} else if err != nil {
				return result, err
			}
		}
		status, completion := receiptCompletion(receipt)
		f := generationFilter(op.id, e.Generation)
		f["status"] = LedgerStatusPending
		u, err := s.ledger.UpdateOne(ctx, f, completion)
		if err != nil {
			return result, err
		}
		if u.MatchedCount == 0 {
			continue
		}
		e.Status, e.Outcome, e.CleanupPending = status, receipt.Outcome, true
		s.cleanupOperation(e)
		result.wallet = w
		if op.kind == "credit" || (op.kind == "adjust" && op.typ == "credit") {
			result.credited = receipt.Amount
			result.cappedChat = allowed < op.amount
			result.cappedDaily = receipt.Amount < allowed
		} else {
			result.debited = receipt.Amount
		}
		return result, outcomeError(receipt.Outcome)
	}
	return result, errors.New("economy operation contention; retry")
}

func receiptCompletion(receipt walletReceipt) (string, bson.M) {
	status := LedgerStatusApplied
	if receipt.Outcome != outcomeApplied {
		status = statusRejected
	}
	return status, bson.M{"$set": bson.M{"status": status, "amount": receipt.Amount,
		"outcome": receipt.Outcome, "cleanup_pending": true}}
}

func outcomeError(outcome string) error {
	switch outcome {
	case outcomeFrozen:
		return ErrWalletFrozen
	case outcomeInsufficient:
		return ErrInsufficientBalance
	default:
		return nil
	}
}

func (s *Store) reserveChat(ctx context.Context, op operation, key string) (chatReservation, error) {
	var zero chatReservation
	_, err := s.chatDaily.UpdateOne(ctx, bson.M{"chat_id": op.chat},
		bson.M{"$setOnInsert": bson.M{"chat_id": op.chat, "daily_date": todayIST(), "daily_earned": int64(0)}},
		options.UpdateOne().SetUpsert(true))
	if err != nil && !mongo.IsDuplicateKeyError(err) {
		return zero, err
	}
	for attempt := 0; attempt < 64; attempt++ {
		var chat ChatDaily
		if err := s.chatDaily.FindOne(ctx, bson.M{"chat_id": op.chat}).Decode(&chat); err != nil {
			return zero, err
		}
		e, err := s.loadLedger(ctx, op.id)
		if err != nil {
			return zero, err
		}
		if e.Status != LedgerStatusPending {
			return zero, errOperationFinalized
		}
		if r, ok := chat.Reservations[key]; ok {
			return r, nil
		}
		today := todayIST()
		if chat.DailyDate > today {
			return zero, errors.New("chat quota date is in the future")
		}
		used := chat.DailyEarned
		if chat.DailyDate != today {
			used = 0
		}
		amount := min(op.amount, max(int64(0), s.cfg.ChatDailyCoinCap-used))
		r := chatReservation{Amount: amount, Date: today}
		filter := revisionFilter(chat.OperationRevision)
		filter["chat_id"] = op.chat
		filter["reservations."+key] = bson.M{"$exists": false}
		res, err := s.chatDaily.UpdateOne(ctx, filter, bson.M{
			"$set": bson.M{"daily_date": today, "daily_earned": used + amount, "reservations." + key: r},
			"$inc": bson.M{"operation_revision": int64(1)},
		})
		if err != nil {
			return zero, err
		}
		if res.MatchedCount != 0 {
			return r, nil
		}
	}
	return zero, errors.New("chat quota contention; retry")
}

func (s *Store) settleChat(ctx context.Context, op operation, key string, actual int64) error {
	for attempt := 0; attempt < 64; attempt++ {
		var chat ChatDaily
		if err := s.chatDaily.FindOne(ctx, bson.M{"chat_id": op.chat}).Decode(&chat); err != nil {
			return err
		}
		e, err := s.loadLedger(ctx, op.id)
		if err != nil {
			return err
		}
		if e.Status != LedgerStatusPending {
			return errOperationFinalized
		}
		r, ok := chat.Reservations[key]
		if !ok || actual > r.Amount || actual < 0 {
			return errors.New("invalid chat reservation")
		}
		if actual == r.Amount {
			return nil
		}
		used := chat.DailyEarned
		if chat.DailyDate == r.Date {
			used -= r.Amount - actual
		}
		if used < 0 {
			return errors.New("invalid chat quota balance")
		}
		filter := revisionFilter(chat.OperationRevision)
		filter["chat_id"] = op.chat
		res, err := s.chatDaily.UpdateOne(ctx, filter, bson.M{
			"$set": bson.M{"daily_earned": used, "reservations." + key + ".amount": actual},
			"$inc": bson.M{"operation_revision": int64(1)},
		})
		if err != nil {
			return err
		}
		if res.MatchedCount != 0 {
			return nil
		}
	}
	return errors.New("chat settlement contention; retry")
}

func (s *Store) applyWalletReceipt(ctx context.Context, op operation, key string, w Wallet, allowed int64) (walletReceipt, Wallet, error) {
	today := todayIST()
	filter := revisionFilter(w.OperationRevision)
	filter["user_id"] = op.user
	filter["operation_receipts."+key] = bson.M{"$exists": false}
	if op.kind == "credit" {
		filter["frozen"] = bson.M{"$ne": true}
	}
	actual := any(allowed)
	outcome := any(outcomeApplied)
	credit := op.typ == "credit"
	if credit && !op.bypass {
		daily := bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$daily_date", today}},
			bson.M{"$ifNull": bson.A{"$daily_earned", int64(0)}}, int64(0)}}
		actual = bson.M{"$min": bson.A{allowed, bson.M{"$max": bson.A{int64(0),
			bson.M{"$subtract": bson.A{s.cfg.DailyCoinCap, daily}}}}}}
	}
	if !credit {
		frozen := any(false)
		if op.kind != "adjust" {
			frozen = bson.M{"$eq": bson.A{"$frozen", true}}
		}
		outcome = bson.M{"$cond": bson.A{frozen, outcomeFrozen,
			bson.M{"$cond": bson.A{bson.M{"$gte": bson.A{bson.M{"$ifNull": bson.A{"$balance", int64(0)}}, op.amount}},
				outcomeApplied, outcomeInsufficient}}}}
		actual = bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$_econ_outcome", outcomeApplied}}, op.amount, int64(0)}}
	}
	set := bson.M{
		"operation_receipts." + key: bson.M{"amount": "$_econ_amount", "outcome": "$_econ_outcome"},
		"operation_revision":        bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$operation_revision", int64(0)}}, int64(1)}},
		"updated_at":                time.Now().UTC(),
	}
	balanceOp, lifetime := "$add", "lifetime_earned"
	if !credit {
		balanceOp, lifetime = "$subtract", "lifetime_spent"
	}
	set["balance"] = bson.M{balanceOp: bson.A{bson.M{"$ifNull": bson.A{"$balance", int64(0)}}, "$_econ_amount"}}
	set[lifetime] = bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$" + lifetime, int64(0)}}, "$_econ_amount"}}
	if credit && !op.bypass {
		set["daily_earned"] = bson.M{"$add": bson.A{
			bson.M{"$cond": bson.A{bson.M{"$eq": bson.A{"$daily_date", today}},
				bson.M{"$ifNull": bson.A{"$daily_earned", int64(0)}}, int64(0)}}, "$_econ_amount"}}
		set["daily_date"] = today
	}
	pipeline := bson.A{
		bson.M{"$set": bson.M{"_econ_outcome": outcome}},
		bson.M{"$set": bson.M{"_econ_amount": actual}},
		bson.M{"$set": set},
		bson.M{"$unset": bson.A{"_econ_outcome", "_econ_amount"}},
	}
	var after Wallet
	err := s.wallets.FindOneAndUpdate(ctx, filter, pipeline,
		options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&after)
	if err != nil {
		return walletReceipt{}, Wallet{}, err
	}
	return after.OperationReceipts[key], after, nil
}

// Cleanup is retryable. The ledger flag survives a crash between document
// updates, and revision increments fence any worker holding an older snapshot.
func (s *Store) cleanupOperation(e LedgerEntry) {
	ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
	defer cancel()
	key := receiptKey(e.RewardID, e.Generation)
	path := "operation_receipts." + key
	_, err := s.wallets.UpdateOne(ctx, bson.M{"user_id": e.UserID, path: bson.M{"$exists": true}},
		bson.M{"$unset": bson.M{path: ""}, "$inc": bson.M{"operation_revision": int64(1)}})
	if err == nil && e.OperationKind == "credit" && !e.BypassCaps && e.ChatID != 0 {
		path = "reservations." + key
		_, err = s.chatDaily.UpdateOne(ctx, bson.M{"chat_id": e.ChatID, path: bson.M{"$exists": true}},
			bson.M{"$unset": bson.M{path: ""}, "$inc": bson.M{"operation_revision": int64(1)}})
	}
	if err == nil {
		_, err = s.ledger.UpdateOne(ctx, generationFilter(e.RewardID, e.Generation), bson.M{"$unset": bson.M{"cleanup_pending": ""}})
	}
	if err != nil {
		slog.Warn("[Economy] Receipt cleanup deferred", "reward_id", e.RewardID, "error", err)
	}
}

// AdminAdjust preserves the original API for callers without a request ID.
// Retrying callers should use AdminAdjustWithID with the same ID.
func (s *Store) AdminAdjust(ctx context.Context, userID, delta int64, reason string) (int64, error) {
	return s.AdminAdjustWithID(ctx, fmt.Sprintf("adj:%d:%d", userID, time.Now().UnixNano()), userID, delta, reason)
}

func (s *Store) AdminAdjustWithID(ctx context.Context, id string, userID, delta int64, reason string) (int64, error) {
	if s == nil || userID <= 0 {
		return 0, ErrInvalidUser
	}
	if strings.TrimSpace(id) == "" {
		return 0, ErrInvalidRewardID
	}
	if delta == 0 || delta == math.MinInt64 {
		return 0, ErrInvalidAmount
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "admin_adjust"
	}
	op := operation{id: id, kind: "adjust", typ: "credit", user: userID, amount: delta, reason: reason, bypass: true}
	if delta < 0 {
		op.typ, op.amount = "debit", -delta
	}
	if s.db != nil {
		r, err := s.runMongoOperation(ctx, op, true)
		return r.wallet.Balance, err
	}
	s.memMu.Lock()
	defer s.memMu.Unlock()
	w := s.memWallets[userID]
	if w == nil {
		w = &Wallet{UserID: userID, DailyDate: todayIST()}
		s.memWallets[userID] = w
	}
	if idx, ok := s.memLedgerIdx[id]; ok {
		if !op.matches(s.memLedger[idx]) {
			return w.Balance, ErrOperationMismatch
		}
		return w.Balance, nil
	}
	if delta < 0 && w.Balance < -delta {
		return w.Balance, ErrInsufficientBalance
	}
	w.Balance += delta
	if delta > 0 {
		w.LifetimeEarned += delta
	} else {
		w.LifetimeSpent += -delta
	}
	w.UpdatedAt = time.Now().UTC()
	e := op.entry()
	e.Status, e.Outcome = LedgerStatusApplied, outcomeApplied
	s.memLedgerIdx[id] = len(s.memLedger)
	s.memLedger = append(s.memLedger, e)
	return w.Balance, nil
}

type ledgerCursor struct {
	created time.Time
	id      bson.ObjectID
}

func ledgerPageFilter(cutoff time.Time, cursor *ledgerCursor) bson.M {
	filter := bson.M{"$or": bson.A{
		bson.M{"status": LedgerStatusPending, "created_at": bson.M{"$lte": cutoff}},
		bson.M{"cleanup_pending": true},
	}}
	if cursor != nil {
		filter["$and"] = bson.A{bson.M{"$or": bson.A{
			bson.M{"created_at": bson.M{"$gt": cursor.created}},
			bson.M{"created_at": cursor.created, "_id": bson.M{"$gt": cursor.id}},
		}}}
	}
	return filter
}

func operationFromEntry(e LedgerEntry) operation {
	amount := e.RequestedAmount
	if amount == 0 {
		amount = e.Amount
	}
	kind := e.OperationKind
	if kind == "" {
		kind = e.Type
	}
	reason := e.Reason
	if reason == "" {
		if e.Type == "credit" {
			reason = "wordgrid_round_reward"
		} else {
			reason = "badge_purchase"
		}
	}
	return operation{id: e.RewardID, kind: kind, typ: e.Type, user: e.UserID, chat: e.ChatID,
		game: e.GameID, amount: amount, reason: reason, bypass: e.BypassCaps, meta: e.Meta}
}

// ReconcilePendingCredits also resolves debits and adjustments. The historical
// name is retained for callers. Legacy Mongo pending entries require review
// because their bounded wallet history cannot prove the mutation outcome.
func (s *Store) ReconcilePendingCredits(ctx context.Context, minAge time.Duration) (ReconcileReport, error) {
	var report ReconcileReport
	if s == nil {
		return report, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if minAge <= 0 {
		minAge = time.Minute
	}
	cutoff := time.Now().UTC().Add(-minAge)
	process := func(entries []LedgerEntry) error {
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			report.Scanned++
			if e.CleanupPending && e.Status != LedgerStatusPending {
				s.cleanupOperation(e)
				continue
			}
			op := operationFromEntry(e)
			if op.id == "" || op.user <= 0 || op.amount <= 0 || (op.typ != "credit" && op.typ != "debit") {
				report.Failed++
				slog.Warn("[Economy][Reconcile] Invalid ledger entry", "reward_id", e.RewardID)
				continue
			}
			var already, frozen bool
			var err error
			if s.db != nil {
				var r operationResult
				r, err = s.runMongoOperation(ctx, op, false)
				already, frozen = r.already, r.frozen
			} else if op.kind == "credit" {
				var r CreditResult
				r, err = s.CreditRoundReward(ctx, CreditRequest{RewardID: op.id, UserID: op.user,
					ChatID: op.chat, GameID: op.game, RequestedCoins: op.amount, Reason: op.reason,
					BypassCaps: op.bypass, Meta: op.meta})
				already, frozen = r.AlreadyCredited, r.Frozen
			} else if op.kind == "debit" {
				var r SpendResult
				r, err = s.Spend(ctx, SpendRequest{RewardID: op.id, UserID: op.user, ChatID: op.chat,
					Amount: op.amount, Reason: op.reason, Meta: op.meta})
				already = r.AlreadyApplied
			} else {
				delta := op.amount
				if op.typ == "debit" {
					delta = -delta
				}
				_, err = s.AdminAdjustWithID(ctx, op.id, op.user, delta, op.reason)
			}
			if err != nil || frozen {
				report.Failed++
				slog.Warn("[Economy][Reconcile] Operation deferred", "reward_id", e.RewardID, "frozen", frozen, "error", err)
			} else if already {
				report.AlreadyApplied++
			} else {
				report.Reconciled++
			}
		}
		return nil
	}
	if s.db == nil {
		s.memMu.Lock()
		var entries []LedgerEntry
		for _, e := range s.memLedger {
			if e.Status == LedgerStatusPending && !e.CreatedAt.After(cutoff) {
				entries = append(entries, e)
			}
		}
		s.memMu.Unlock()
		err := process(entries)
		return report, err
	}
	const batchSize = int64(100)
	var cursor *ledgerCursor
	for {
		cur, err := s.ledger.Find(ctx, ledgerPageFilter(cutoff, cursor),
			options.Find().SetSort(bson.D{{Key: "created_at", Value: 1}, {Key: "_id", Value: 1}}).SetLimit(batchSize))
		if err != nil {
			return report, err
		}
		var batch []LedgerEntry
		if err := cur.All(ctx, &batch); err != nil {
			return report, err
		}
		if len(batch) == 0 {
			break
		}
		last := batch[len(batch)-1]
		cursor = &ledgerCursor{created: last.CreatedAt, id: last.ID}
		if err := process(batch); err != nil {
			return report, err
		}
		if int64(len(batch)) < batchSize {
			break
		}
	}
	return report, nil
}
