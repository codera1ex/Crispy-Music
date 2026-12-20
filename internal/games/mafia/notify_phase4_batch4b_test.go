package mafia

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestPopNotifyDocsPreservesConcurrentResubscribe(t *testing.T) {
	chatID, userID := int64(-100701), int64(77)
	row := notifySubDoc{ID: bson.NewObjectID(), ChatID: chatID, UserID: userID, Generation: "old"}
	var mu sync.Mutex
	rows := []notifySubDoc{row}
	readDone, resumePop := make(chan struct{}), make(chan struct{})
	result := make(chan []int64, 1)
	errCh := make(chan error, 1)
	go func() {
		subs, err := popNotifyDocs(context.Background(), chatID,
			func(context.Context, int64) ([]notifySubDoc, error) {
				mu.Lock()
				snapshot := append([]notifySubDoc(nil), rows...)
				mu.Unlock()
				close(readDone)
				<-resumePop
				return snapshot, nil
			},
			func(_ context.Context, _ int64, claimed []notifySubDoc) error {
				mu.Lock()
				defer mu.Unlock()
				for _, claim := range claimed {
					for i := 0; i < len(rows); i++ {
						if rows[i].ID == claim.ID && rows[i].Generation == claim.Generation {
							rows = append(rows[:i], rows[i+1:]...)
							i--
						}
					}
				}
				return nil
			},
		)
		result <- subs
		errCh <- err
	}()

	<-readDone
	mu.Lock()
	rows[0].Generation = "next-game"
	rows[0].CreatedAt = time.Now().UTC()
	mu.Unlock()
	close(resumePop)

	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if got := <-result; len(got) != 1 || got[0] != userID {
		t.Fatalf("pop returned unexpected subscribers: %v", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(rows) != 1 || rows[0].Generation != "next-game" {
		t.Fatalf("concurrent subscription was deleted: %+v", rows)
	}
}

func TestPopNotifyDocsReturnsDeleteFailure(t *testing.T) {
	wantErr := errors.New("delete unavailable")
	_, err := popNotifyDocs(context.Background(), -100702,
		func(context.Context, int64) ([]notifySubDoc, error) {
			return []notifySubDoc{{ID: bson.NewObjectID(), UserID: 88, Generation: "g1"}}, nil
		},
		func(context.Context, int64, []notifySubDoc) error { return wantErr },
	)
	if !errors.Is(err, wantErr) {
		t.Fatalf("delete error = %v, want %v", err, wantErr)
	}
}
