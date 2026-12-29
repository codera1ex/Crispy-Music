package store

import (
	"context"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"os"
	"sync"
	"testing"
	"time"
)

// Only a dedicated loopback fixture. This test never uses application credentials or sends messages.
func TestRepairMongoPlaylistAndDirectory(t *testing.T) {
	uri := os.Getenv("CRISPY_REPAIR_LOCAL_MONGO")
	if uri != "mongodb://127.0.0.1:27462" {
		t.Skip("disposable loopback mongo not selected")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cli, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	defer cli.Disconnect(ctx)
	d := cli.Database("repair_fixture_" + bson.NewObjectID().Hex())
	defer d.Drop(ctx)
	s := &Database{playlistDB: d.Collection("playlists"), chatDB: d.Collection("chats"), userDB: d.Collection("users")}
	if err = s.BindDirectoryBot(9000); err != nil {
		t.Fatal(err)
	}
	p, err := s.CreatePlaylist("fixture", 7)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.AddSongToPlaylist(p, Song{TrackID: "fixture"}, 7); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, err := s.GetPlaylist(p)
	if err != nil || len(got.Songs) != 1 {
		t.Fatal("non-atomic append", err)
	}
	if s.AddSongToPlaylist(p, Song{TrackID: "fixture"}, 8) == nil {
		t.Fatal("wrong owner accepted")
	}
	for i := int64(1); i <= 48; i++ {
		if _, err = s.chatDB.InsertOne(ctx, bson.M{"_id": -i}); err != nil {
			t.Fatal(err)
		}
	}
	if c, err := s.GetAllChats(); err != nil || len(c) != 48 {
		t.Fatal(len(c), err)
	}
	if _, err = s.userDB.InsertMany(ctx, []any{bson.M{"_id": int64(7)}, bson.M{"_id": "old", "user_id": int64(7)}, bson.M{"_id": int64(9)}}); err != nil {
		t.Fatal(err)
	}
	if u, err := s.GetAllUsers(); err != nil || len(u) != 2 {
		t.Fatal(len(u), err)
	}
	counts, err := s.CountDirectory(ctx)
	if err != nil || counts.ValidUsers != 2 || counts.RawUsers != 3 || counts.ValidGroups != 48 {
		t.Fatalf("directory count mismatch: %v %v", counts, err)
	}
	if err = s.RenamePlaylist(p, "renamed", 7); err != nil {
		t.Fatal(err)
	}
	if err = s.DeletePlaylist(p, 7); err != nil {
		t.Fatal(err)
	}
	if err = s.RenamePlaylist(p, "stale rename", 7); err == nil {
		t.Fatal("rename succeeded after delete")
	}
	if err = s.DeletePlaylist(p, 7); err == nil {
		t.Fatal("delete replay falsely reported deletion")
	}
	if _, err = s.userDB.InsertOne(ctx, bson.M{"_id": "bad", "user_id": bson.M{"unexpected": 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.GetAllUsers(); err == nil {
		t.Fatal("malformed directory silently undercounted")
	}
}
