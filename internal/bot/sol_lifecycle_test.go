package bot

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestSOLDirectoryCacheOnlyAfterPersist(t *testing.T) {
	key := "fictional-directory-retry"
	seenTrackedEntities.Delete(key)
	calls := 0
	persistTrackedEntity(key, func() error { calls++; return errors.New("synthetic database unavailable") })
	if _, ok := seenTrackedEntities.Get(key); ok {
		t.Fatal("failed persistence marked as cached")
	}
	persistTrackedEntity(key, func() error { calls++; return nil })
	persistTrackedEntity(key, func() error { calls++; return nil })
	if calls != 2 {
		t.Fatalf("expected fail, retry success, cached no-op: %d", calls)
	}
}
func TestSOLEconomyWorkerDrainsOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	entered, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		runEconomyRecovery(ctx, time.Hour, func(c context.Context) { close(entered); <-c.Done() })
	}()
	<-entered
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("recovery worker did not drain")
	}
}
