package economy

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestEconomyUniqueIndexVerification(t *testing.T) {
	partial, err := bson.Marshal(bson.M{"reward_id": bson.M{"$type": "string"}})
	if err != nil {
		t.Fatal(err)
	}
	narrow, err := bson.Marshal(bson.M{"reward_id": bson.M{"$type": "string"}, "status": "applied"})
	if err != nil {
		t.Fatal(err)
	}
	base := economyIndexSpec{Key: bson.D{{Key: "reward_id", Value: int32(1)}}, Unique: true, Partial: partial}
	if !base.matchesUnique("reward_id", true) || base.matchesUnique("reward_id", false) {
		t.Fatal("expected only the specified partial unique index")
	}
	for _, idx := range []economyIndexSpec{
		{Key: base.Key, Partial: partial},
		{Key: base.Key, Unique: true, Sparse: true, Partial: partial},
		{Key: base.Key, Unique: true, Partial: narrow},
		{Key: bson.D{{Key: "other", Value: int32(1)}}, Unique: true, Partial: partial},
	} {
		if idx.matchesUnique("reward_id", true) {
			t.Fatalf("accepted invalid index: %+v", idx)
		}
	}
	if !(economyIndexSpec{Key: bson.D{{Key: "user_id", Value: int32(1)}}, Unique: true}).matchesUnique("user_id", false) {
		t.Fatal("expected full unique wallet index")
	}
}
