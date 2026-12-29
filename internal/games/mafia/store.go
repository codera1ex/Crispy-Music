/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package mafia

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

// BuffType identifies a coin-purchased Mafia buff.
type BuffType string

const (
	BuffProtection BuffType = "protection"
	BuffFakeID     BuffType = "fake_id"
	BuffActiveRole BuffType = "active_role"

	// Balanced against the 25-coin Mafia win reward.
	PriceProtection int64 = 40
	PriceFakeID     int64 = 50
	PriceActiveRole int64 = 60

	inventoryCollection = "mafia_inventory"
	statsCollection     = "mafia_stats"
)

var (
	ErrUnknownBuff           = errors.New("mafia: unknown buff type")
	ErrStoreNil              = errors.New("mafia: store is nil")
	ErrEconomyOffline        = errors.New("mafia: economy store is unavailable")
	ErrGrantRejected         = errors.New("mafia: buff grant permanently rejected")
	ErrOutcomeNotDurable     = errors.New("mafia: match journal durability not confirmed")
	ErrOutcomeDurablePending = errors.New("mafia: durable match journal pending application")
)

// BuffPrice returns the configured coin price for a buff.
func BuffPrice(b BuffType) (int64, bool) {
	switch b {
	case BuffProtection:
		return PriceProtection, true
	case BuffFakeID:
		return PriceFakeID, true
	case BuffActiveRole:
		return PriceActiveRole, true
	default:
		return 0, false
	}
}

// BuffDisplayName returns the human-readable name for a buff.
func BuffDisplayName(b BuffType) string {
	switch b {
	case BuffProtection:
		return "Protection"
	case BuffFakeID:
		return "Fake ID"
	case BuffActiveRole:
		return "Active Role"
	default:
		return string(b)
	}
}

// Inventory stores owned Mafia buffs for a user.
type Inventory struct {
	UserID           int64             `bson:"user_id" json:"user_id"`
	Protection       int               `bson:"protection" json:"protection"`
	FakeID           int               `bson:"fake_id" json:"fake_id"`
	ActiveRole       int               `bson:"active_role" json:"active_role"`
	UpdatedAt        time.Time         `bson:"updated_at" json:"updated_at"`
	PurchaseReceipts map[string]string `bson:"purchase_receipts,omitempty" json:"-"`
}

// Count returns the owned quantity of a specific buff.
func (inv Inventory) Count(b BuffType) int {
	switch b {
	case BuffProtection:
		return inv.Protection
	case BuffFakeID:
		return inv.FakeID
	case BuffActiveRole:
		return inv.ActiveRole
	default:
		return 0
	}
}

// PlayerStats stores persistent Mafia match statistics for a user.
type PlayerStats struct {
	UserID         int64     `bson:"user_id" json:"user_id"`
	GamesPlayed    int       `bson:"games_played" json:"games_played"`
	Wins           int       `bson:"wins" json:"wins"`
	Losses         int       `bson:"losses" json:"losses"`
	Survived       int       `bson:"survived" json:"survived"`
	BestStreak     int       `bson:"best_streak" json:"best_streak"`
	CurrentStreak  int       `bson:"current_streak" json:"current_streak"`
	AppliedGameIDs []string  `bson:"applied_game_ids,omitempty" json:"-"`
	UpdatedAt      time.Time `bson:"updated_at" json:"updated_at"`
}

// PlayerMatchOutcome summarizes a single player's outcome in a finished Mafia match.
type PlayerMatchOutcome struct {
	UserID   int64
	Won      bool
	Survived bool
}

// BuffStore abstracts Mafia inventory and stats persistence for engine & unit tests.
type BuffStore interface {
	GetInventory(ctx context.Context, userID int64) (Inventory, error)
	ConsumeBuff(ctx context.Context, userID int64, buff BuffType) (bool, error)
	GrantBuff(ctx context.Context, userID int64, buff BuffType, qty int) (Inventory, error)
	ApplyBuffPurchase(ctx context.Context, userID int64, buff BuffType, purchaseID string, grant bool) (Inventory, bool, error)
	GetStats(ctx context.Context, userID int64) (PlayerStats, error)
	RecordMatchOutcome(ctx context.Context, gameID string, outcomes []PlayerMatchOutcome) error
}

// MongoBuffStore implements BuffStore backed by MongoDB (with an in-memory fallback when db == nil).
type MongoBuffStore struct {
	db          *mongo.Database
	invColl     *mongo.Collection
	stColl      *mongo.Collection
	outcomeColl *mongo.Collection

	memMu          sync.Mutex
	memInv         map[int64]Inventory
	memStats       map[int64]PlayerStats
	memGames       map[string]struct{}
	pendingMatches map[string][]PlayerMatchOutcome
	injectFail     error
}

// NewBuffStore creates a MongoBuffStore (or in-memory store when db is nil).
func NewBuffStore(db *mongo.Database) *MongoBuffStore {
	s := &MongoBuffStore{
		db:             db,
		memInv:         make(map[int64]Inventory),
		memStats:       make(map[int64]PlayerStats),
		memGames:       make(map[string]struct{}),
		pendingMatches: make(map[string][]PlayerMatchOutcome),
	}
	if db != nil {
		s.invColl = db.Collection(inventoryCollection)
		journal := true
		durability := options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: writeconcern.WCMajority, Journal: &journal}).SetReadConcern(readconcern.Majority())
		s.stColl = db.Collection(statsCollection, durability)
		s.outcomeColl = db.Collection("mafia_match_outcomes", durability)
	}
	return s
}

// EnsureIndexes idempotently creates unique user_id indexes on mafia_inventory and mafia_stats.
func (s *MongoBuffStore) EnsureIndexes(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}
	idx := mongo.IndexModel{
		Keys:    bson.D{{Key: "user_id", Value: 1}},
		Options: options.Index().SetUnique(true),
	}
	if _, err := s.invColl.Indexes().CreateOne(ctx, idx); err != nil {
		return fmt.Errorf("mafia_inventory index: %w", err)
	}
	if _, err := s.stColl.Indexes().CreateOne(ctx, idx); err != nil {
		return fmt.Errorf("mafia_stats index: %w", err)
	}
	return nil
}

func buffFieldName(b BuffType) (string, bool) {
	switch b {
	case BuffProtection:
		return "protection", true
	case BuffFakeID:
		return "fake_id", true
	case BuffActiveRole:
		return "active_role", true
	default:
		return "", false
	}
}

func (s *MongoBuffStore) GetInventory(ctx context.Context, userID int64) (Inventory, error) {
	if s == nil {
		return Inventory{}, ErrStoreNil
	}
	if userID <= 0 {
		return Inventory{}, nil
	}
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if inv, ok := s.memInv[userID]; ok {
			return inv, nil
		}
		return Inventory{UserID: userID}, nil
	}

	var inv Inventory
	err := s.invColl.FindOne(ctx, bson.M{"user_id": userID}).Decode(&inv)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return Inventory{UserID: userID}, nil
	}
	if err != nil {
		return Inventory{}, err
	}
	return inv, nil
}

func (s *MongoBuffStore) GrantBuff(ctx context.Context, userID int64, buff BuffType, qty int) (Inventory, error) {
	if s == nil {
		return Inventory{}, ErrStoreNil
	}
	if s.injectFail != nil {
		return Inventory{}, s.injectFail
	}
	field, ok := buffFieldName(buff)
	if !ok {
		return Inventory{}, ErrUnknownBuff
	}
	if userID <= 0 || qty <= 0 {
		return Inventory{UserID: userID}, nil
	}

	now := time.Now().UTC()
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		inv := s.memInv[userID]
		inv.UserID = userID
		switch buff {
		case BuffProtection:
			inv.Protection += qty
		case BuffFakeID:
			inv.FakeID += qty
		case BuffActiveRole:
			inv.ActiveRole += qty
		}
		inv.UpdatedAt = now
		s.memInv[userID] = inv
		return inv, nil
	}

	var updated Inventory
	opts := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)
	err := s.invColl.FindOneAndUpdate(
		ctx,
		bson.M{"user_id": userID},
		bson.M{
			"$setOnInsert": bson.M{"user_id": userID},
			"$inc":         bson.M{field: qty},
			"$set":         bson.M{"updated_at": now},
		},
		opts,
	).Decode(&updated)
	return updated, err
}

// ApplyBuffPurchase records a grant or cancellation in the same document as
// the inventory change. A cancellation tombstone fences concurrent grants.
func (s *MongoBuffStore) ApplyBuffPurchase(ctx context.Context, userID int64, buff BuffType, purchaseID string, grant bool) (Inventory, bool, error) {
	field, ok := buffFieldName(buff)
	if s == nil {
		return Inventory{}, false, ErrStoreNil
	}
	if !ok || userID <= 0 || purchaseID == "" {
		return Inventory{}, false, ErrUnknownBuff
	}
	key := fmt.Sprintf("%x", sha256.Sum256([]byte(purchaseID)))
	outcome := "cancelled"
	if grant {
		outcome = "granted"
	}
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		inv := s.memInv[userID]
		inv.UserID = userID
		if inv.PurchaseReceipts == nil {
			inv.PurchaseReceipts = make(map[string]string)
		}
		if old, exists := inv.PurchaseReceipts[key]; exists {
			return inv, old == "granted", nil
		}
		if grant && s.injectFail != nil {
			return inv, false, s.injectFail
		}
		if grant {
			switch buff {
			case BuffProtection:
				inv.Protection++
			case BuffFakeID:
				inv.FakeID++
			case BuffActiveRole:
				inv.ActiveRole++
			}
		}
		inv.PurchaseReceipts[key] = outcome
		inv.UpdatedAt = time.Now().UTC()
		s.memInv[userID] = inv
		return inv, grant, nil
	}
	path := "purchase_receipts." + key
	update := bson.M{"$setOnInsert": bson.M{"user_id": userID},
		"$set": bson.M{path: outcome, "updated_at": time.Now().UTC()}}
	if grant {
		update["$inc"] = bson.M{field: 1}
	}
	var inv Inventory
	err := s.invColl.FindOneAndUpdate(ctx, bson.M{"user_id": userID, path: bson.M{"$exists": false}},
		update, options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)).Decode(&inv)
	if mongo.IsDuplicateKeyError(err) {
		err = s.invColl.FindOne(ctx, bson.M{"user_id": userID}).Decode(&inv)
	}
	if err != nil {
		return Inventory{}, false, err
	}
	return inv, inv.PurchaseReceipts[key] == "granted", nil
}

func (s *MongoBuffStore) ConsumeBuff(ctx context.Context, userID int64, buff BuffType) (bool, error) {
	if s == nil {
		return false, ErrStoreNil
	}
	field, ok := buffFieldName(buff)
	if !ok {
		return false, ErrUnknownBuff
	}
	if userID <= 0 {
		return false, nil
	}

	now := time.Now().UTC()
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		inv := s.memInv[userID]
		switch buff {
		case BuffProtection:
			if inv.Protection < 1 {
				return false, nil
			}
			inv.Protection--
		case BuffFakeID:
			if inv.FakeID < 1 {
				return false, nil
			}
			inv.FakeID--
		case BuffActiveRole:
			if inv.ActiveRole < 1 {
				return false, nil
			}
			inv.ActiveRole--
		}
		inv.UserID = userID
		inv.UpdatedAt = now
		s.memInv[userID] = inv
		return true, nil
	}

	var updated Inventory
	err := s.invColl.FindOneAndUpdate(
		ctx,
		bson.M{"user_id": userID, field: bson.M{"$gte": 1}},
		bson.M{
			"$inc": bson.M{field: -1},
			"$set": bson.M{"updated_at": now},
		},
		options.FindOneAndUpdate().SetReturnDocument(options.After),
	).Decode(&updated)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *MongoBuffStore) GetStats(ctx context.Context, userID int64) (PlayerStats, error) {
	if s == nil {
		return PlayerStats{}, ErrStoreNil
	}
	if userID <= 0 {
		return PlayerStats{}, nil
	}
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if st, ok := s.memStats[userID]; ok {
			return st, nil
		}
		return PlayerStats{UserID: userID}, nil
	}

	var st PlayerStats
	err := s.stColl.FindOne(ctx, bson.M{"user_id": userID}).Decode(&st)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return PlayerStats{UserID: userID}, nil
	}
	if err != nil {
		return PlayerStats{}, err
	}
	return st, nil
}

type matchJournal struct {
	ID       string               `bson:"_id"`
	Outcomes []PlayerMatchOutcome `bson:"outcomes"`
	Done     bool                 `bson:"done"`
}

func canonicalOutcomes(in []PlayerMatchOutcome) ([]PlayerMatchOutcome, error) {
	out := append([]PlayerMatchOutcome(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].UserID < out[j].UserID })
	for i, v := range out {
		if v.UserID <= 0 || (i > 0 && out[i-1].UserID == v.UserID) {
			return nil, fmt.Errorf("invalid or duplicated match participant")
		}
	}
	return out, nil
}
func (s *MongoBuffStore) RecordMatchOutcome(ctx context.Context, gameID string, in []PlayerMatchOutcome) error {
	if s == nil {
		return ErrStoreNil
	}
	gameID = strings.TrimSpace(gameID)
	if gameID == "" || len(in) == 0 {
		return fmt.Errorf("%w: missing match identity or outcomes", ErrOutcomeNotDurable)
	}
	outcomes, err := canonicalOutcomes(in)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if _, dup := s.memGames[gameID]; dup {
			if !slices.Equal(s.pendingMatches[gameID], outcomes) {
				return fmt.Errorf("conflicting match outcome")
			}
			return nil
		}
		s.memGames[gameID] = struct{}{}
		s.pendingMatches[gameID] = outcomes
		for _, o := range outcomes {
			if o.UserID <= 0 {
				continue
			}
			st := s.memStats[o.UserID]
			st.UserID = o.UserID
			st.GamesPlayed++
			if o.Survived {
				st.Survived++
			}
			if o.Won {
				st.Wins++
				st.CurrentStreak++
				if st.CurrentStreak > st.BestStreak {
					st.BestStreak = st.CurrentStreak
				}
			} else {
				st.Losses++
				st.CurrentStreak = 0
			}
			st.UpdatedAt = now
			s.memStats[o.UserID] = st
		}
		return nil
	}

	// Retain a locally pending copy even if the initial journal operation fails.
	// Acknowledged Mongo journal writes, not this memory copy, survive restart.
	s.memMu.Lock()
	if old, ok := s.pendingMatches[gameID]; ok && !slices.Equal(old, outcomes) {
		s.memMu.Unlock()
		return fmt.Errorf("conflicting match outcome")
	}
	s.pendingMatches[gameID] = outcomes
	s.memMu.Unlock()
	_, err = s.outcomeColl.UpdateOne(ctx, bson.M{"_id": gameID}, bson.M{"$setOnInsert": bson.M{"outcomes": outcomes, "done": false, "created_at": now}}, options.UpdateOne().SetUpsert(true))
	if err != nil && !mongo.IsDuplicateKeyError(err) {
		return errors.Join(ErrOutcomeNotDurable, err)
	}
	var journal matchJournal
	if err = s.outcomeColl.FindOne(ctx, bson.M{"_id": gameID}).Decode(&journal); err != nil {
		return errors.Join(ErrOutcomeNotDurable, err)
	}
	saved, err := canonicalOutcomes(journal.Outcomes)
	if err != nil {
		return err
	}
	if !slices.Equal(saved, outcomes) {
		return fmt.Errorf("conflicting durable match outcome")
	}
	if !journal.Done {
		for _, o := range outcomes {
			if err := s.applyMatchPlayer(ctx, gameID, o, now); err != nil {
				return errors.Join(ErrOutcomeDurablePending, err)
			}
		}
		res, err := s.outcomeColl.UpdateOne(ctx, bson.M{"_id": gameID}, bson.M{"$set": bson.M{"done": true, "completed_at": time.Now().UTC()}})
		if err != nil {
			return errors.Join(ErrOutcomeDurablePending, err)
		}
		if res.MatchedCount != 1 {
			return fmt.Errorf("%w: match journal disappeared", ErrOutcomeDurablePending)
		}
	}
	s.memMu.Lock()
	delete(s.pendingMatches, gameID)
	s.memMu.Unlock()
	return nil
}
func (s *MongoBuffStore) applyMatchPlayer(ctx context.Context, gameID string, o PlayerMatchOutcome, now time.Time) error {
	nil0 := func(field string) bson.M { return bson.M{"$ifNull": bson.A{"$" + field, 0}} }
	increment := func(field string, n int) bson.M { return bson.M{"$add": bson.A{nil0(field), n}} }
	win, loss, surv := 0, 0, 0
	var streak any = 0
	if o.Won {
		win = 1
		streak = increment("current_streak", 1)
	} else {
		loss = 1
	}
	if o.Survived {
		surv = 1
	}
	pipe := mongo.Pipeline{bson.D{{Key: "$set", Value: bson.M{
		"user_id": o.UserID, "games_played": increment("games_played", 1), "wins": increment("wins", win), "losses": increment("losses", loss), "survived": increment("survived", surv),
		"current_streak": streak, "best_streak": bson.M{"$max": bson.A{nil0("best_streak"), streak}}, "updated_at": now,
		"applied_game_ids": bson.M{"$concatArrays": bson.A{bson.M{"$ifNull": bson.A{"$applied_game_ids", bson.A{}}}, bson.M{"$literal": bson.A{gameID}}}},
	}}}}
	filter := bson.M{"user_id": o.UserID, "applied_game_ids": bson.M{"$ne": gameID}}
	for range 2 {
		res, err := s.stColl.UpdateOne(ctx, filter, pipe, options.UpdateOne().SetUpsert(true))
		if err == nil && (res.MatchedCount == 1 || res.UpsertedCount == 1) {
			return nil
		}
		if err != nil && !mongo.IsDuplicateKeyError(err) {
			return err
		}
		err = s.stColl.FindOne(ctx, bson.M{"user_id": o.UserID, "applied_game_ids": gameID}).Err()
		if err == nil {
			return nil
		}
		if err != mongo.ErrNoDocuments {
			return err
		}
	}
	return fmt.Errorf("match player update not confirmed")
}
func (s *MongoBuffStore) RecoverMatchOutcomes(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	s.memMu.Lock()
	local := make(map[string][]PlayerMatchOutcome)
	for id, o := range s.pendingMatches {
		local[id] = append([]PlayerMatchOutcome(nil), o...)
		if len(local) >= 20 {
			break
		}
	}
	s.memMu.Unlock()
	var errs error
	for id, o := range local {
		if ctx.Err() != nil {
			return errors.Join(errs, ctx.Err())
		}
		errs = errors.Join(errs, s.RecordMatchOutcome(ctx, id, o))
	}
	cur, err := s.outcomeColl.Find(ctx, bson.M{"done": false}, options.Find().SetLimit(20).SetSort(bson.D{{Key: "created_at", Value: 1}}))
	if err != nil {
		return errors.Join(errs, err)
	}
	defer cur.Close(ctx)
	for cur.Next(ctx) {
		var j matchJournal
		if err = cur.Decode(&j); err != nil {
			return errors.Join(errs, err)
		}
		errs = errors.Join(errs, s.RecordMatchOutcome(ctx, j.ID, j.Outcomes))
	}
	return errors.Join(errs, cur.Err())
}

// PurchaseResult describes the outcome of PurchaseBuff.
type PurchaseResult struct {
	Inventory      Inventory
	Balance        int64
	AlreadyApplied bool
	Price          int64
}
