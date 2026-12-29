package store

import (
	"context"
	"os"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestDirectoryMembershipCountPure(t *testing.T) {
	var d DirectoryCounts
	applyMembershipCounts(&d, []int64{1, 1, 2, 3}, []int64{-1, -2, -2}, map[int64]DirectoryMembership{1: DirectoryActive, 2: DirectoryInactive, -1: DirectoryActive, -2: DirectoryInactive, 4: DirectoryActive})
	if d.ActiveUsers != 2 || d.InactiveUsers != 1 || d.UnknownUsers != 1 || d.ActiveGroups != 1 || d.InactiveGroups != 1 || d.UnknownGroups != 0 {
		t.Fatalf("bad disjoint accounting: %+v", d)
	}
}
func TestDirectoryMembershipMongoLifecycle(t *testing.T) {
	if os.Getenv("CRISPY_REPAIR_LOCAL_MONGO") != "mongodb://127.0.0.1:27462" {
		t.Skip("disposable loopback only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cli, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27462"))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Disconnect(ctx)
	d := cli.Database("membership_fiction_" + bson.NewObjectID().Hex())
	defer d.Drop(ctx)
	s := &Database{DB: d, chatDB: d.Collection("chats"), userDB: d.Collection("users")}
	if err = s.BindDirectoryBot(9000); err != nil {
		t.Fatal(err)
	}
	if _, err = s.chatDB.InsertMany(ctx, []any{bson.M{"_id": int64(-1), "chat_enabled": true, "chat_cooldown": 17}, bson.M{"_id": "-1"}, bson.M{"_id": int64(-2)}}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.userDB.InsertMany(ctx, []any{bson.M{"_id": int64(1)}, bson.M{"_id": "legacy", "user_id": int64(1)}, bson.M{"_id": int64(2)}}); err != nil {
		t.Fatal(err)
	}
	check := func(au, iu, uu, ag, ig, ug int64) {
		t.Helper()
		c, err := s.CountDirectory(ctx)
		if err != nil || c.ActiveUsers != au || c.InactiveUsers != iu || c.UnknownUsers != uu || c.ActiveGroups != ag || c.InactiveGroups != ig || c.UnknownGroups != ug || c.ValidUsers != 2 || c.ValidGroups != 2 || c.RawGroups != 3 || c.RawUsers != 3 {
			t.Fatalf("counts %+v %v", c, err)
		}
	}
	set := func(id int64, state DirectoryMembership, at int32, want bool) {
		t.Helper()
		applied, err := s.ObserveDirectoryMembership(9000, id, state, at)
		if err != nil || applied != want {
			t.Fatalf("observation applied=%v want=%v err=%v", applied, want, err)
		}
	}
	check(0, 0, 2, 0, 0, 2)
	set(1, DirectoryActive, 100, true)
	set(-1, DirectoryActive, 100, true)
	check(1, 0, 1, 1, 0, 1)
	set(1, DirectoryInactive, 101, true)
	set(-1, DirectoryInactive, 101, true)
	check(0, 1, 1, 0, 1, 1)
	set(1, DirectoryActive, 100, false)
	set(-1, DirectoryActive, 101, false)
	set(-1, DirectoryInactive, 101, false)
	check(0, 1, 1, 0, 1, 1)
	// Inactive group still retains its historical settings; no duplicate legacy membership count.
	var saved Chats
	if err = s.chatDB.FindOne(ctx, bson.M{"_id": int64(-1)}).Decode(&saved); err != nil || !saved.ChatEnabled || saved.ChatCooldown != 17 {
		t.Fatalf("departure deleted settings: %+v %v", saved, err)
	}
	// Existing group-list behavior only excludes observed departures, not adding any new ID.
	chats, err := s.GetAllChats()
	if err != nil || len(chats) != 1 || chats[0] != -2 {
		t.Fatalf("historic known-departure exclusion failed: %v %v", chats, err)
	}
	set(-1, DirectoryActive, 102, true)
	set(1, DirectoryActive, 102, true)
	check(1, 0, 1, 1, 0, 1)
	set(1, DirectoryInactive, 102, true)
	set(1, DirectoryActive, 102, false)
	check(0, 1, 1, 1, 0, 1)
	set(1, DirectoryActive, 103, true)
	check(1, 0, 1, 1, 0, 1)
	// Event-only observation must not create or expand an existing list of recipient IDs.
	set(3, DirectoryActive, 104, true)
	set(-3, DirectoryInactive, 104, true)
	check(2, 0, 1, 1, 1, 1)
	if n, err := s.userDB.CountDocuments(ctx, bson.M{}); err != nil || n != 3 {
		t.Fatalf("observation changed historic user docs %d %v", n, err)
	}
	if n, err := s.chatDB.CountDocuments(ctx, bson.M{}); err != nil || n != 3 {
		t.Fatalf("observation changed historic chat docs %d %v", n, err)
	}
	// A fresh database wrapper sees the same persisted state.
	s = &Database{DB: d, chatDB: d.Collection("chats"), userDB: d.Collection("users")}
	if err = s.BindDirectoryBot(9000); err != nil {
		t.Fatal(err)
	}
	check(2, 0, 1, 1, 1, 1)
	// Same shared DB, different authenticated bot: no borrowed reachability.
	other := &Database{DB: d, chatDB: d.Collection("chats"), userDB: d.Collection("users")}
	if err = other.BindDirectoryBot(9001); err != nil {
		t.Fatal(err)
	}
	oc, err := other.CountDirectory(ctx)
	if err != nil || oc.ActiveUsers != 0 || oc.ActiveGroups != 0 || oc.UnknownUsers != 2 || oc.UnknownGroups != 2 {
		t.Fatalf("cross-bot leaked status: %+v %v", oc, err)
	}
	if err = other.BindDirectoryBot(9000); err == nil {
		t.Fatal("mutable bot binding accepted")
	}
	// Direct callback from an invalid ID cannot register this bot as its own user.
	if _, err = s.ObserveDirectoryMembership(9000, 9000, DirectoryActive, 105); err == nil {
		t.Fatal("self observation accepted")
	}
	if _, err = s.ObserveDirectoryMembership(9001, 1, DirectoryInactive, 105); err == nil {
		t.Fatal("foreign authenticated bot changed bound ledger")
	}
	check(2, 0, 1, 1, 1, 1)
	// Simulate acknowledged Mongo read availability after a failed event write.
	// A disconnected client is purely disposable; no real DB is touched.
	closed, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27462"))
	if err != nil {
		t.Fatal(err)
	}
	if err = closed.Disconnect(ctx); err != nil {
		t.Fatal(err)
	}
	s.DB = closed.Database(d.Name())
	if _, err = s.ObserveDirectoryMembership(9000, 1, DirectoryInactive, 105); err == nil {
		t.Fatal("unacknowledged write reported success")
	}
	s.DB = d
	check(1, 0, 2, 1, 1, 1) // latest event unknown, not stale active
	set(1, DirectoryActive, 106, true)
	check(2, 0, 1, 1, 1, 1)

}
