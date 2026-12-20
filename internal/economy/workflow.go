package economy

import (
	"bytes"
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Workflow is a durable intent. Data is immutable, and state changes use CAS.
type Workflow struct {
	ID        string    `bson:"_id"`
	Kind      string    `bson:"kind"`
	State     string    `bson:"state"`
	Done      bool      `bson:"done"`
	Data      bson.Raw  `bson:"data"`
	Result    bson.Raw  `bson:"result,omitempty"`
	CreatedAt time.Time `bson:"created_at"`
}

func (s *Store) CreateWorkflow(ctx context.Context, id, kind, state string, data any) (Workflow, error) {
	var empty Workflow
	if s == nil || id == "" || kind == "" {
		return empty, errors.New("invalid workflow")
	}
	raw, err := bson.Marshal(data)
	if err != nil {
		return empty, err
	}
	w := Workflow{ID: id, Kind: kind, State: state, Data: raw, CreatedAt: time.Now().UTC()}
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if old, ok := s.memWorkflows[id]; ok {
			if old.Kind != kind || !bytes.Equal(old.Data, raw) {
				return empty, ErrOperationMismatch
			}
			return old, nil
		}
		s.memWorkflows[id] = w
		return w, nil
	}
	_, err = s.workflows.InsertOne(ctx, w)
	if mongo.IsDuplicateKeyError(err) {
		old, err := s.GetWorkflow(ctx, id)
		if err != nil {
			return empty, err
		}
		if old.Kind != kind || !bytes.Equal(old.Data, raw) {
			return empty, ErrOperationMismatch
		}
		return old, nil
	}
	return w, err
}

func (s *Store) GetWorkflow(ctx context.Context, id string) (Workflow, error) {
	var w Workflow
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		var ok bool
		w, ok = s.memWorkflows[id]
		if !ok {
			return w, mongo.ErrNoDocuments
		}
		return w, nil
	}
	err := s.workflows.FindOne(ctx, bson.M{"_id": id}).Decode(&w)
	return w, err
}

func (s *Store) TransitionWorkflow(ctx context.Context, id, from, to string, done bool, result any) (bool, error) {
	var raw bson.Raw
	if result != nil {
		var err error
		raw, err = bson.Marshal(result)
		if err != nil {
			return false, err
		}
	}
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		w, ok := s.memWorkflows[id]
		if !ok || w.State != from {
			return false, nil
		}
		w.State, w.Done = to, done
		if raw != nil {
			w.Result = raw
		}
		s.memWorkflows[id] = w
		return true, nil
	}
	set := bson.M{"state": to, "done": done}
	if raw != nil {
		set["result"] = raw
	}
	res, err := s.workflows.UpdateOne(ctx, bson.M{"_id": id, "state": from}, bson.M{"$set": set})
	return err == nil && res.MatchedCount != 0, err
}

func (s *Store) OpenWorkflows(ctx context.Context, kind string) ([]Workflow, error) {
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		var out []Workflow
		for _, w := range s.memWorkflows {
			if w.Kind == kind && !w.Done {
				out = append(out, w)
			}
		}
		return out, nil
	}
	cur, err := s.workflows.Find(ctx, bson.M{"kind": kind, "done": false},
		options.Find().SetSort(bson.D{{Key: "created_at", Value: 1}}))
	if err != nil {
		return nil, err
	}
	var out []Workflow
	err = cur.All(ctx, &out)
	return out, err
}

// LedgerOperation returns the durable operation record, including pending
// debits whose result must be resolved before a compensating credit.
func (s *Store) LedgerOperation(ctx context.Context, id string) (LedgerEntry, error) {
	if s.db == nil {
		s.memMu.Lock()
		defer s.memMu.Unlock()
		if i, ok := s.memLedgerIdx[id]; ok {
			return s.memLedger[i], nil
		}
		return LedgerEntry{}, mongo.ErrNoDocuments
	}
	return s.loadLedger(ctx, id)
}
