package games

import (
	"context"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"os"
	"testing"
	"time"
)

func assertSnapshotOrder(t *testing.T, s *ActiveGameStore) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	a := ActiveGameSnapshot{ChatID: -72001, GameID: "old-round", StartedAt: now, RoundEpoch: now.UnixNano(), Revision: 1, Deadline: now.Add(time.Hour), ExpiresAt: now.Add(2 * time.Hour)}
	a2 := a
	a2.Revision = 2
	a2.TargetsFoundCount = 3
	for _, x := range []ActiveGameSnapshot{a2, a} {
		if err := s.UpsertSnapshot(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	snaps, err := s.LoadAllSnapshots(ctx)
	if err != nil || len(snaps) != 1 || snaps[0].Revision != 2 {
		t.Fatalf("old revision overwrote newest: %v %v", snaps, err)
	}
	if err = s.DeleteSnapshot(ctx, a2); err != nil {
		t.Fatal(err)
	}
	if err = s.UpsertSnapshot(ctx, a2); err != nil {
		t.Fatal(err)
	}
	snaps, err = s.LoadAllSnapshots(ctx)
	if err != nil || len(snaps) != 0 {
		t.Fatalf("old round resurrected")
	}
	b := a
	b.GameID = "new-round"
	b.StartedAt = now.Add(time.Second)
	b.RoundEpoch = b.StartedAt.UnixNano()
	b.Revision = 1
	if err = s.UpsertSnapshot(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err = s.DeleteSnapshot(ctx, a2); err != nil {
		t.Fatal(err)
	}
	if err = s.UpsertSnapshot(ctx, a2); err != nil {
		t.Fatal(err)
	}
	snaps, err = s.LoadAllSnapshots(ctx)
	if err != nil || len(snaps) != 1 || snaps[0].GameID != b.GameID {
		t.Fatalf("old round erased replacement: %v %v", snaps, err)
	}
}
func TestSOLSnapshotIdentityMemory(t *testing.T) { assertSnapshotOrder(t, NewActiveGameStore(nil)) }
func TestSOLSnapshotIdentityMongo(t *testing.T) {
	if os.Getenv("CRISPY_REPAIR_LOCAL_MONGO") != "mongodb://127.0.0.1:27462" {
		t.Skip("explicit disposable mongo required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27462"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Disconnect(ctx)
	db := c.Database("sol_snapshot_" + bson.NewObjectID().Hex())
	defer db.Drop(ctx)
	s := NewActiveGameStore(db)
	if err = s.EnsureIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	assertSnapshotOrder(t, s)
}
