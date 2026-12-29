package mafia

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

func TestSOLImmutableMatchMemory(t *testing.T) {
	s := NewBuffStore(nil)
	ctx := context.Background()
	o := []PlayerMatchOutcome{{UserID: 101, Won: true, Survived: true}, {UserID: 102}}
	if err := s.RecordMatchOutcome(ctx, "fictional", o); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordMatchOutcome(ctx, "fictional", o); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordMatchOutcome(ctx, "fictional", []PlayerMatchOutcome{{UserID: 101}}); err == nil {
		t.Fatal("conflicting duplicate accepted")
	}
	st, _ := s.GetStats(ctx, 101)
	if st.GamesPlayed != 1 || st.Wins != 1 {
		t.Fatal(st)
	}
}
func TestSOLMafiaJournalPartialRestart(t *testing.T) {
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
	db := c.Database("sol_mafia_" + bson.NewObjectID().Hex())
	defer db.Drop(ctx)
	s := NewBuffStore(db)
	if err = s.EnsureIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	o := []PlayerMatchOutcome{{UserID: 201, Won: true, Survived: true}, {UserID: 202}}
	if _, err = s.outcomeColl.InsertOne(ctx, matchJournal{ID: "interrupted", Outcomes: o}); err != nil {
		t.Fatal(err)
	}
	if err = s.applyMatchPlayer(ctx, "interrupted", o[0], time.Now()); err != nil {
		t.Fatal(err)
	}
	// Simulate restart after one player row committed.
	second := NewBuffStore(db)
	if err = second.RecoverMatchOutcomes(ctx); err != nil {
		t.Fatal(err)
	}
	if err = second.RecoverMatchOutcomes(ctx); err != nil {
		t.Fatal(err)
	}
	if err = second.RecordMatchOutcome(ctx, "interrupted", o); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{201, 202} {
		st, err := second.GetStats(ctx, id)
		if err != nil || st.GamesPlayed != 1 {
			t.Fatalf("partial result not reconciled exactly once: %v %v", st, err)
		}
	}
	var journal matchJournal
	if err = second.outcomeColl.FindOne(ctx, bson.M{"_id": "interrupted"}).Decode(&journal); err != nil || !journal.Done {
		t.Fatal("outcome not finalized")
	}
}

func TestSOLMafiaInitialJournalFailureIsNotDurable(t *testing.T) {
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
	db := c.Database("sol_mafia_outage_" + bson.NewObjectID().Hex())
	defer db.Drop(ctx)
	first := NewBuffStore(db)
	if err = first.EnsureIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	outcomes := []PlayerMatchOutcome{{UserID: 301, Won: true, Survived: true}, {UserID: 302}}
	failed, abort := context.WithCancel(ctx)
	abort()
	if err = first.RecordMatchOutcome(failed, "not-yet-acknowledged", outcomes); !errors.Is(err, ErrOutcomeNotDurable) {
		t.Fatalf("unacknowledged write reported durable: %v", err)
	}
	if _, ok := first.pendingMatches["not-yet-acknowledged"]; !ok {
		t.Fatal("in-process pending copy lost")
	}
	restarted := NewBuffStore(db)
	if err = restarted.RecoverMatchOutcomes(ctx); err != nil {
		t.Fatal(err)
	}
	st, err := restarted.GetStats(ctx, 301)
	if err != nil || st.GamesPlayed != 0 {
		t.Fatalf("restart fabricated unacknowledged result: %+v %v", st, err)
	}
	// A live process can retry; once durable, a fresh process replays exactly once.
	if err = first.RecoverMatchOutcomes(ctx); err != nil {
		t.Fatal(err)
	}
	if err = restarted.RecoverMatchOutcomes(ctx); err != nil {
		t.Fatal(err)
	}
	if err = restarted.RecordMatchOutcome(ctx, "not-yet-acknowledged", outcomes); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{301, 302} {
		st, err := restarted.GetStats(ctx, id)
		if err != nil || st.GamesPlayed != 1 {
			t.Fatalf("durable application not exactly once: %+v %v", st, err)
		}
	}
}
