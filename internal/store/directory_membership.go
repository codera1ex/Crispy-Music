package store

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readconcern"
	"go.mongodb.org/mongo-driver/v2/mongo/writeconcern"
)

// DirectoryMembership is an observation about the bot-facing relationship,
// not permission to contact a user and not proof of future deliverability.
type DirectoryMembership string

const (
	DirectoryActive   DirectoryMembership = "active"
	DirectoryInactive DirectoryMembership = "inactive"
)

type directoryMembershipRecord struct {
	ID      int64               `bson:"_id"`
	State   DirectoryMembership `bson:"state"`
	EventAt int32               `bson:"event_at"`
}

// Bind the ledger to this single authenticated bot. A shared Mongo database
// may back several bots; their observations must never overwrite each other.
func (db *Database) BindDirectoryBot(botID int64) error {
	if db == nil || botID <= 0 {
		return fmt.Errorf("directory bot identity unavailable")
	}
	if db.directoryBotID.CompareAndSwap(0, botID) || db.directoryBotID.Load() == botID {
		return nil
	}
	return fmt.Errorf("directory bot identity already bound")
}
func (db *Database) membershipCollection() *mongo.Collection {
	if db == nil {
		return nil
	}
	botID := db.directoryBotID.Load()
	if botID <= 0 {
		return nil
	}
	name := fmt.Sprintf("directory_membership_%d", botID)
	journal := true
	opts := options.Collection().SetWriteConcern(&writeconcern.WriteConcern{W: writeconcern.WCMajority, Journal: &journal}).SetReadConcern(readconcern.Majority())
	if db.DB != nil {
		return db.DB.Collection(name, opts)
	}
	if db.chatDB != nil {
		return db.chatDB.Database().Collection(name, opts)
	}
	return nil
}

// ObserveDirectoryMembership records only a legitimate received event or an
// authoritative failure from an already-attempted operation. Never polls peers.
// A conservative inactive observation wins an equal-second conflict; older
// updates and exact duplicate observations cannot resurrect or erase records.
func (db *Database) ObserveDirectoryMembership(botID, id int64, state DirectoryMembership, at int32) (bool, error) {
	if db == nil || botID <= 0 || db.directoryBotID.Load() != botID || id == 0 || id == botID || at <= 0 || (state != DirectoryActive && state != DirectoryInactive) {
		return false, fmt.Errorf("invalid or unbound directory observation")
	}
	coll := db.membershipCollection()
	if coll == nil {
		db.markMembershipUncertain(id, at)
		return false, fmt.Errorf("directory observation unavailable")
	}

	ctx, cancel := db.ctx()
	defer cancel()
	choices := bson.A{bson.M{"event_at": bson.M{"$lt": at}}, bson.M{"event_at": bson.M{"$exists": false}}}
	if state == DirectoryInactive {
		choices = append(choices, bson.M{"event_at": at, "state": bson.M{"$ne": DirectoryInactive}})
	}
	filter := bson.M{"_id": id, "$or": choices}
	update := bson.M{"$set": bson.M{"state": state, "event_at": at}}
	res, err := coll.UpdateOne(ctx, filter, update, options.UpdateOne().SetUpsert(true))
	if mongo.IsDuplicateKeyError(err) {
		// A stale update collides with an existing ID; a concurrent insert could
		// also win first. Retry the same conditional update, never overwrite blindly.
		res, err = coll.UpdateOne(ctx, filter, update)
	}
	if err != nil {
		db.markMembershipUncertain(id, at)
		return false, err
	}
	applied := res.MatchedCount > 0 || res.UpsertedCount > 0
	if applied {
		if old, ok := db.directoryUncertain.Load(id); ok && at > old.(int32) {
			db.directoryUncertain.CompareAndDelete(id, old)
		}
	}
	return applied, nil
}

// Retain last unacknowledged event in process. A later DB read cannot be
// advertised as current for that ID until an observed newer write is known.
// This uncertainty affects aggregate counts ONLY, never historic-list eligibility.
func (db *Database) markMembershipUncertain(id int64, at int32) {
	for {
		old, loaded := db.directoryUncertain.LoadOrStore(id, at)
		if !loaded || old.(int32) >= at || db.directoryUncertain.CompareAndSwap(id, old, at) {
			return
		}
	}
}
func (db *Database) membershipCountStates(records map[int64]directoryMembershipRecord) map[int64]DirectoryMembership {
	states := make(map[int64]DirectoryMembership, len(records))
	for id, rec := range records {
		states[id] = rec.State
	}
	db.directoryUncertain.Range(func(key, value any) bool {
		id, at := key.(int64), value.(int32)
		if rec, ok := records[id]; !ok || rec.EventAt <= at {
			states[id] = ""
		} else {
			db.directoryUncertain.CompareAndDelete(id, value)
		}
		return true
	})
	return states
}
func (db *Database) membershipStates(ctx context.Context) (map[int64]directoryMembershipRecord, error) {
	coll := db.membershipCollection()
	if coll == nil {
		return nil, fmt.Errorf("membership accounting unavailable")
	}
	cur, err := coll.Find(ctx, bson.M{}, options.Find().SetProjection(bson.M{"_id": 1, "state": 1, "event_at": 1}))
	if err != nil {
		return nil, err
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = cur.Close(closeCtx)
	}()
	out := make(map[int64]directoryMembershipRecord)
	for cur.Next(ctx) {
		var rec directoryMembershipRecord
		if err = cur.Decode(&rec); err != nil {
			return nil, err
		}
		if rec.ID == 0 || rec.EventAt <= 0 || (rec.State != DirectoryActive && rec.State != DirectoryInactive) {
			return nil, fmt.Errorf("invalid membership accounting record")
		}
		out[rec.ID] = rec
	}
	return out, cur.Err()
}

// Count membership observation statuses without treating historical IDs as
// currently reachable or constructing a new message-target list.
func applyMembershipCounts(out *DirectoryCounts, users, groups []int64, states map[int64]DirectoryMembership) {
	known := make(map[int64]struct{}, len(users)+len(groups))
	for _, id := range users {
		known[id] = struct{}{}
	}
	for _, id := range groups {
		known[id] = struct{}{}
	}
	for id := range states {
		known[id] = struct{}{}
	}
	for id := range known {
		state := states[id]
		if id > 0 {
			switch state {
			case DirectoryActive:
				out.ActiveUsers++
			case DirectoryInactive:
				out.InactiveUsers++
			default:
				out.UnknownUsers++
			}
		} else if id < 0 {
			switch state {
			case DirectoryActive:
				out.ActiveGroups++
			case DirectoryInactive:
				out.InactiveGroups++
			default:
				out.UnknownGroups++
			}
		}
	}
}
