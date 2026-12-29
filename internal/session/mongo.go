/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package session

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

const sessionsCollectionName = "playback_sessions"

// Legacy nonidle VC without a reliable exact fence is quarantined.
func safeVCFilter() bson.M {
	return bson.M{"vc_attempt_pending": bson.M{"$ne": true}, "$or": bson.A{
		bson.M{"vc_transport_state": bson.M{"$in": bson.A{VCReserved, VCReleased}}},
		bson.M{"vc_transport_state": bson.M{"$in": bson.A{"", nil}}, "engine": bson.M{"$ne": EngineVCAssistant}, "pending_engine": bson.M{"$ne": EngineVCAssistant}},
	}}
}
func exactVCFilter(id int64, token, aid string, version int64, gen uint64) bson.M {
	f := bson.M{"_id": id, "lease_token": token, "attempt_version": version, "attempt_generation": gen, "attempt_assistant": bson.M{"$type": "string", "$ne": ""}}
	if aid != "" {
		f["attempt_assistant"] = aid
	}
	return f
}
func unresolvedExactFilter() bson.M {
	return bson.M{"$or": bson.A{bson.M{"vc_attempt_pending": true}, bson.M{"vc_transport_state": bson.M{"$in": bson.A{VCPreparing, VCActive, VCStopping}}}}}
}

// MongoBackend implements atomic per-group playback leases on top of MongoDB FindOneAndUpdate.
// Intentionally creates NO TTL indexes on active sessions or history; lease expiration and
// crash recovery are handled strictly via application timestamps and atomic queries.
type MongoBackend struct {
	coll *mongo.Collection
}

// NewMongoBackend binds the session backend to db.Collection("playback_sessions").
func NewMongoBackend(db *mongo.Database) *MongoBackend {
	journal := true
	return &MongoBackend{coll: db.Collection(sessionsCollectionName, options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: writeconcern.WCMajority, Journal: &journal}).SetReadConcern(readconcern.Majority()))}
}

func (m *MongoBackend) AcquireStarting(ctx context.Context, p acquireParams) (*SessionDoc, error) {
	acquirable := bson.A{
		bson.M{"state": StateIdle},
		bson.M{"state": StateActive, "lease_expires_at": bson.M{"$lte": p.Now}},
		bson.M{"state": StateStarting, "starting_expires_at": bson.M{"$lte": p.Now}},
	}
	if p.PreemptStartingWebApp {
		acquirable = append(acquirable, bson.M{
			"state":          StateStarting,
			"pending_engine": EngineWebApp,
		})
	}

	filter := bson.M{
		"_id":  p.ChatID,
		"$and": bson.A{safeVCFilter(), bson.M{"$or": acquirable}},
	}
	update := bson.M{
		"$set": bson.M{
			"engine":              EngineNone,
			"pending_engine":      p.Engine,
			"state":               StateStarting,
			"owner_boot_id":       p.BootID,
			"lease_token":         p.LeaseToken,
			"assistant_id":        "",
			"track":               p.Track,
			"lease_expires_at":    p.LeaseExpiresAt,
			"starting_expires_at": p.StartingExpiresAt,
			"last_heartbeat_at":   p.Now,
			"updated_at":          p.Now,
			"vc_transport_state":  VCReserved,
		},
		"$unset": bson.M{"attempt_assistant": "", "attempt_version": "", "attempt_generation": "", "vc_attempt_pending": ""},
		"$inc":   bson.M{"version": 1},
	}

	opts := options.FindOneAndUpdate().SetReturnDocument(options.After)
	for range 2 {
		var updated SessionDoc
		err := m.coll.FindOneAndUpdate(ctx, filter, update, opts).Decode(&updated)
		if err == nil {
			return &updated, nil
		}
		if !errors.Is(err, mongo.ErrNoDocuments) {
			return nil, err
		}

		// Document either does not exist yet or is currently held by a non-preemptable engine.
		seed := SessionDoc{
			ChatID:            p.ChatID,
			Engine:            EngineNone,
			PendingEngine:     p.Engine,
			State:             StateStarting,
			OwnerBootID:       p.BootID,
			LeaseToken:        p.LeaseToken,
			Track:             p.Track,
			LeaseExpiresAt:    p.LeaseExpiresAt,
			StartingExpiresAt: p.StartingExpiresAt,
			LastHeartbeatAt:   p.Now,
			UpdatedAt:         p.Now,
			Version:           1,
			VCTransportState:  VCReserved,
		}
		_, insertErr := m.coll.InsertOne(ctx, seed)
		if insertErr == nil {
			return &seed, nil
		}
		if mongo.IsDuplicateKeyError(insertErr) {
			// Inspect existing holder; retry loop once in case it just became idle/expired.
			existing, getErr := m.Get(ctx, p.ChatID)
			if getErr != nil {
				return nil, getErr
			}
			if existing != nil && !canAcquireDoc(existing, p) {
				return nil, conflictForDoc(existing, p.Engine)
			}
			continue
		}
		return nil, insertErr
	}

	existing, err := m.Get(ctx, p.ChatID)
	if err != nil {
		return nil, err
	}
	return nil, conflictForDoc(existing, p.Engine)
}

func (m *MongoBackend) CommitLease(ctx context.Context, p commitParams) (*SessionDoc, error) {
	filter := bson.M{"_id": p.ChatID, "lease_token": p.LeaseToken, "state": StateStarting, "pending_engine": p.Engine, "starting_expires_at": bson.M{"$gt": p.Now}}
	update := bson.M{
		"$set": bson.M{
			"engine":            p.Engine,
			"pending_engine":    "",
			"state":             StateActive,
			"assistant_id":      p.AssistantID,
			"track":             p.Track,
			"lease_expires_at":  p.LeaseExpiresAt,
			"last_heartbeat_at": p.Now,
			"updated_at":        p.Now,
		},
		"$unset": bson.M{"starting_expires_at": ""},
		"$inc":   bson.M{"version": 1},
	}

	if p.Engine == EngineVCAssistant {
		filter["vc_transport_state"] = VCPreparing
		filter["vc_attempt_pending"] = true
		filter["attempt_assistant"] = p.AssistantID
		filter["attempt_version"] = p.AcquisitionVersion
		filter["attempt_generation"] = p.Generation
		update["$set"].(bson.M)["vc_transport_state"] = VCActive
		update["$set"].(bson.M)["vc_attempt_pending"] = false
	} else {
		filter["$and"] = bson.A{safeVCFilter()}
	}

	var updated SessionDoc
	err := m.coll.FindOneAndUpdate(ctx, filter, update, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&updated)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrLeaseLost
	}
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

func (m *MongoBackend) TakeoverWebApp(ctx context.Context, p takeoverParams) (*SessionDoc, error) {
	filter := bson.M{
		"_id":  p.ChatID,
		"$and": bson.A{safeVCFilter()},
		"$or": bson.A{
			bson.M{"engine": EngineWebApp},
			bson.M{"pending_engine": EngineWebApp},
		},
	}
	if p.ExpectedVersion > 0 {
		filter["version"] = p.ExpectedVersion
	}
	if p.ExpectedToken != "" {
		filter["lease_token"] = p.ExpectedToken
	}

	update := bson.M{
		"$set": bson.M{
			"engine":              EngineNone,
			"pending_engine":      EngineVCAssistant,
			"state":               StateStarting,
			"owner_boot_id":       p.BootID,
			"lease_token":         p.NewLeaseToken,
			"assistant_id":        "",
			"track":               p.Track,
			"lease_expires_at":    p.LeaseExpiresAt,
			"starting_expires_at": p.StartingExpiresAt,
			"last_heartbeat_at":   p.Now,
			"updated_at":          p.Now,
			"vc_transport_state":  VCReserved,
		},
		"$unset": bson.M{"attempt_assistant": "", "attempt_version": "", "attempt_generation": "", "vc_attempt_pending": ""},
		"$inc":   bson.M{"version": 1},
	}

	var updated SessionDoc
	err := m.coll.FindOneAndUpdate(ctx, filter, update, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&updated)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrLeaseLost
	}
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

func (m *MongoBackend) RenewLease(ctx context.Context, p renewParams) (*SessionDoc, error) {
	filter := bson.M{
		"_id":              p.ChatID,
		"lease_token":      p.LeaseToken,
		"state":            StateActive,
		"lease_expires_at": bson.M{"$gt": p.Now},
	}
	setFields := bson.M{
		"lease_expires_at":  p.LeaseExpiresAt,
		"last_heartbeat_at": p.Now,
		"updated_at":        p.Now,
	}
	filter["vc_transport_state"] = bson.M{"$ne": VCStopping}
	if p.AssistantID != "" {
		filter["$or"] = bson.A{bson.M{"engine": bson.M{"$ne": EngineVCAssistant}}, bson.M{"attempt_assistant": p.AssistantID}, bson.M{"attempt_assistant": bson.M{"$in": bson.A{"", nil}}}}
		setFields["assistant_id"] = p.AssistantID
	}
	if p.Track != nil {
		setFields["track"] = *p.Track
	}
	update := bson.M{
		"$set": setFields,
		"$inc": bson.M{"version": 1},
	}

	var updated SessionDoc
	err := m.coll.FindOneAndUpdate(ctx, filter, update, options.FindOneAndUpdate().SetReturnDocument(options.After)).Decode(&updated)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrLeaseLost
	}
	if err != nil {
		return nil, err
	}
	return &updated, nil
}

func (m *MongoBackend) ReleaseLease(ctx context.Context, chatID int64, leaseToken string, now time.Time) error {
	filter := bson.M{
		"_id":         chatID,
		"lease_token": leaseToken,
		"$and":        bson.A{safeVCFilter()},
	}
	update := bson.M{
		"$set": bson.M{
			"engine":     EngineNone,
			"state":      StateIdle,
			"updated_at": now,
		},
		"$unset": bson.M{
			"pending_engine":      "",
			"lease_token":         "",
			"assistant_id":        "",
			"track":               "",
			"lease_expires_at":    "",
			"starting_expires_at": "", "vc_transport_state": "", "vc_attempt_pending": "", "attempt_assistant": "", "attempt_version": "", "attempt_generation": "",
		},
		"$inc": bson.M{"version": 1},
	}
	res, err := m.coll.UpdateOne(ctx, filter, update)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		doc, readErr := m.Get(ctx, chatID)
		if readErr != nil {
			return readErr
		}
		if doc != nil && doc.LeaseToken == leaseToken && doc.HasUnresolvedVC() {
			return ErrVCCleanupPending
		}
		return ErrLeaseLost
	}
	return nil
}

func (m *MongoBackend) ForceIdle(ctx context.Context, chatID int64, now time.Time) error {
	filter := bson.M{"_id": chatID, "$and": bson.A{safeVCFilter()}}
	update := bson.M{
		"$set": bson.M{
			"engine":     EngineNone,
			"state":      StateIdle,
			"updated_at": now,
		},
		"$unset": bson.M{
			"pending_engine":      "",
			"lease_token":         "",
			"assistant_id":        "",
			"track":               "",
			"lease_expires_at":    "",
			"starting_expires_at": "", "vc_transport_state": "", "vc_attempt_pending": "", "attempt_assistant": "", "attempt_version": "", "attempt_generation": "",
		},
		"$inc": bson.M{"version": 1},
	}
	res, err := m.coll.UpdateOne(ctx, filter, update)
	if err != nil {
		return err
	}
	if res.MatchedCount == 0 {
		doc, readErr := m.Get(ctx, chatID)
		if readErr != nil {
			return readErr
		}
		if doc != nil && doc.HasUnresolvedVC() {
			return ErrVCCleanupPending
		}
	}
	return nil
}

func (m *MongoBackend) Get(ctx context.Context, chatID int64) (*SessionDoc, error) {
	var doc SessionDoc
	err := m.coll.FindOne(ctx, bson.M{"_id": chatID}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &doc, nil
}

func (m *MongoBackend) ListNonIdle(ctx context.Context) ([]*SessionDoc, error) {
	cursor, err := m.coll.Find(ctx, bson.M{
		"state": bson.M{"$ne": StateIdle},
	})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var docs []*SessionDoc
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, err
	}
	return docs, nil
}

func (m *MongoBackend) RecoverStaleBootLocks(ctx context.Context, currentBootID string, now time.Time) (int64, error) {
	filter := bson.M{
		"state": bson.M{"$ne": StateIdle},
		"$and":  bson.A{safeVCFilter()},
		"$or": bson.A{
			bson.M{"state": StateActive, "lease_expires_at": bson.M{"$lte": now}},
			bson.M{"state": StateStarting, "starting_expires_at": bson.M{"$lte": now}},
		},
	}
	update := bson.M{
		"$set": bson.M{
			"engine":     EngineNone,
			"state":      StateIdle,
			"updated_at": now,
		},
		"$unset": bson.M{
			"pending_engine":      "",
			"lease_token":         "",
			"assistant_id":        "",
			"track":               "",
			"lease_expires_at":    "",
			"starting_expires_at": "", "vc_transport_state": "", "vc_attempt_pending": "", "attempt_assistant": "", "attempt_version": "", "attempt_generation": "",
		},
		"$inc": bson.M{"version": 1},
	}
	res, err := m.coll.UpdateMany(ctx, filter, update)
	if err != nil {
		return 0, err
	}
	return res.ModifiedCount, nil
}

func (m *MongoBackend) BeginVCAttempt(ctx context.Context, id int64, token, aid string, version int64, gen uint64, now time.Time) error {
	if token == "" || aid == "" || version <= 0 || gen == 0 {
		return ErrLeaseLost
	}
	live := bson.M{"$or": bson.A{bson.M{"state": StateStarting, "pending_engine": EngineVCAssistant, "starting_expires_at": bson.M{"$gt": now}}, bson.M{"state": StateActive, "engine": EngineVCAssistant, "lease_expires_at": bson.M{"$gt": now}}}}
	existing := exactVCFilter(id, token, aid, version, gen)
	existing["$and"] = bson.A{live}
	existing["vc_transport_state"] = bson.M{"$in": bson.A{VCPreparing, VCActive}}
	if err := m.coll.FindOne(ctx, existing).Err(); err == nil {
		return nil
	} else if !errors.Is(err, mongo.ErrNoDocuments) {
		return err
	}
	f := bson.M{"_id": id, "lease_token": token, "$and": bson.A{live, safeVCFilter(), bson.M{"$or": bson.A{bson.M{"vc_transport_state": VCReserved, "state": StateStarting, "version": version}, bson.M{"vc_transport_state": VCReleased, "attempt_version": version, "attempt_generation": bson.M{"$lt": gen}}}}}}
	res, err := m.coll.UpdateOne(ctx, f, bson.M{"$set": bson.M{"vc_transport_state": VCPreparing, "vc_attempt_pending": true, "attempt_assistant": aid, "attempt_version": version, "attempt_generation": gen}})
	if err != nil {
		return err
	}
	if res.MatchedCount != 1 {
		return ErrVCCleanupPending
	}
	return nil
}
func (m *MongoBackend) ConfirmVCActive(ctx context.Context, id int64, token, aid string, version int64, gen uint64) error {
	if token == "" || aid == "" || version <= 0 || gen == 0 {
		return ErrLeaseLost
	}
	f := exactVCFilter(id, token, aid, version, gen)
	f["vc_transport_state"] = bson.M{"$in": bson.A{VCPreparing, VCActive}}
	res, err := m.coll.UpdateOne(ctx, f, bson.M{"$set": bson.M{"vc_transport_state": VCActive, "vc_attempt_pending": false}})
	if err != nil {
		return err
	}
	if res.MatchedCount != 1 {
		return ErrLeaseLost
	}
	return nil
}
func (m *MongoBackend) PrepareVCStop(ctx context.Context, id int64, token, aid string, version int64, gen uint64) error {
	if token == "" || aid == "" || version <= 0 || gen == 0 {
		return ErrLeaseLost
	}
	f := exactVCFilter(id, token, aid, version, gen)
	f["$and"] = bson.A{unresolvedExactFilter()}
	res, err := m.coll.UpdateOne(ctx, f, bson.M{"$set": bson.M{"vc_transport_state": VCStopping, "vc_attempt_pending": true}})
	if err != nil {
		return err
	}
	if res.MatchedCount != 1 {
		return ErrLeaseLost
	}
	return nil
}
func (m *MongoBackend) ClearVCAttempt(ctx context.Context, id int64, token string, version int64, gen uint64) error {
	if token == "" || version <= 0 || gen == 0 {
		return ErrLeaseLost
	}
	f := exactVCFilter(id, token, "", version, gen)
	f["vc_transport_state"] = bson.M{"$in": bson.A{VCStopping, VCReleased}}
	res, err := m.coll.UpdateOne(ctx, f, bson.M{"$set": bson.M{"vc_transport_state": VCReleased, "vc_attempt_pending": false}})
	if err != nil {
		return err
	}
	if res.MatchedCount != 1 {
		return ErrLeaseLost
	}
	return nil
}
