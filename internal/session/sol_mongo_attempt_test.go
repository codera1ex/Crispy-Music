package session

import (
	"context"
	"errors"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"os"
	"testing"
	"time"
)

func TestSOLMongoPendingAttemptRestart(t *testing.T) {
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
	db := c.Database("sol_lease_" + bson.NewObjectID().Hex())
	defer db.Drop(ctx)
	clock := time.Now()
	cfg := Config{BootID: "first", StartingTTL: time.Second, Clock: func() time.Time { return clock }}
	m := NewManager(NewMongoBackend(db), cfg)
	h, _, err := m.TryAcquireStarting(ctx, AcquireRequest{ChatID: -501, Engine: EngineVCAssistant})
	if err != nil {
		t.Fatal(err)
	}
	if err = m.BeginVCAttempt(ctx, h, "fictional", 1); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(3 * time.Second)
	cfg.BootID = "second"
	m = NewManager(NewMongoBackend(db), cfg)
	if n, err := m.RecoverStaleBootLocks(ctx); n != 0 || err != nil {
		t.Fatalf("pending marker reaped %v %v", n, err)
	}
	if err = m.ForceStop(ctx, -501); !errors.Is(err, ErrVCCleanupPending) {
		t.Fatalf("forced release not rejected: %v", err)
	}
	if _, _, err = m.TryAcquireStarting(ctx, AcquireRequest{ChatID: -501, Engine: EngineWebApp}); err == nil {
		t.Fatal("unsafe replacement")
	}
	if err = m.ClearVCAttempt(ctx, h, 2); err == nil {
		t.Fatal("wrong generation cleared")
	}
	if err = m.PrepareVCStop(ctx, h, "fictional", 1); err != nil {
		t.Fatal(err)
	}
	if err = m.ClearVCAttempt(ctx, h, 1); err != nil {
		t.Fatal(err)
	}
	if err = m.Release(ctx, h); err != nil {
		t.Fatal(err)
	}
	if _, _, err = m.TryAcquireStarting(ctx, AcquireRequest{ChatID: -501, Engine: EngineWebApp}); err != nil {
		t.Fatal(err)
	}
}

func TestSOLMongoConfirmedVCLifetimeAndLegacy(t *testing.T) {
	if os.Getenv("CRISPY_REPAIR_LOCAL_MONGO") != "mongodb://127.0.0.1:27462" {
		t.Skip("explicit disposable mongo required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27462"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Disconnect(ctx)
	db := c.Database("sol_lifetime_" + bson.NewObjectID().Hex())
	defer db.Drop(ctx)
	checkLifetime(t, NewMongoBackend(db))
	b := NewMongoBackend(db)
	now := time.Now()
	if _, err = b.coll.InsertOne(ctx, bson.M{"_id": int64(-90102), "state": StateActive, "engine": EngineVCAssistant, "lease_token": "legacy", "lease_expires_at": now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	m := NewManager(b, Config{Clock: func() time.Time { return now }})
	if n, err := m.RecoverStaleBootLocks(ctx); err != nil || n != 0 {
		t.Fatalf("legacy cleared: %d %v", n, err)
	}
	if _, _, err = m.TryAcquireStarting(ctx, AcquireRequest{ChatID: -90102, Engine: EngineWebApp}); err == nil {
		t.Fatal("legacy admitted")
	}
	if err = m.ForceStop(ctx, -90102); !errors.Is(err, ErrVCCleanupPending) {
		t.Fatal(err)
	}
}

// Executed only by the disposable two-process harness, never a production DB.
func TestSOLMongoServerRestartDurableOwner(t *testing.T) {
	if os.Getenv("CRISPY_REPAIR_LOCAL_MONGO") != "mongodb://127.0.0.1:27462" {
		t.Skip("isolated Mongo only")
	}
	phase := os.Getenv("CRISPY_SOL_RESTART_PHASE")
	if phase != "seed" && phase != "verify" {
		t.Skip("explicit server restart harness only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	c, err := mongo.Connect(options.Client().ApplyURI("mongodb://127.0.0.1:27462"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Disconnect(ctx)
	db := c.Database("sol_disposable_server_restart_013")
	b := NewMongoBackend(db)
	const chatID int64 = -90139
	now := time.Unix(1700000000, 0)
	if phase == "seed" {
		m := NewManager(b, Config{BootID: "prior-process", LeaseTTL: time.Second, Clock: func() time.Time { return now }})
		h, _, err := m.TryAcquireStarting(ctx, AcquireRequest{ChatID: chatID, Engine: EngineVCAssistant})
		if err != nil {
			t.Fatal(err)
		}
		if err = m.BeginVCAttempt(ctx, h, "fictional", 23); err != nil {
			t.Fatal(err)
		}
		if _, err = m.Commit(ctx, h, "fictional", TrackSnapshot{}, 23); err != nil {
			t.Fatal(err)
		}
		return
	}
	defer db.Drop(ctx)
	now = now.Add(time.Hour)
	m := NewManager(b, Config{BootID: "fresh-process", Clock: func() time.Time { return now }})
	if n, err := m.RecoverStaleBootLocks(ctx); err != nil || n != 0 {
		t.Fatalf("restart discarded actual transport owner: %d %v", n, err)
	}
	doc, eng, err := m.Current(ctx, chatID)
	if err != nil || eng != EngineVCAssistant || !doc.HasExactVC() || doc.AttemptGeneration != 23 || doc.AttemptAssistant != "fictional" {
		t.Fatalf("restart lost exact persisted fence: %v %s %v", doc, eng, err)
	}
	if _, _, err = m.TryAcquireStarting(ctx, AcquireRequest{ChatID: chatID, Engine: EngineWebApp}); err == nil {
		t.Fatal("alternate admitted after server restart")
	}
	h := &LeaseHandle{ChatID: chatID, Engine: EngineVCAssistant, LeaseToken: doc.LeaseToken, Version: doc.AttemptVersion, BootID: doc.OwnerBootID}
	if err = m.PrepareVCStop(ctx, h, "fictional", 23); err != nil {
		t.Fatal(err)
	}
	if err = m.ClearVCAttempt(ctx, h, 22); err == nil {
		t.Fatal("stale ack cleared")
	}
	if err = m.ClearVCAttempt(ctx, h, 23); err != nil {
		t.Fatal(err)
	}
	if err = m.Release(ctx, h); err != nil {
		t.Fatal(err)
	}
	if _, _, err = m.TryAcquireStarting(ctx, AcquireRequest{ChatID: chatID, Engine: EngineWebApp}); err != nil {
		t.Fatal(err)
	}
}
