package bot

import (
	"errors"
	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/store"
	"testing"
)

type observation struct {
	id    int64
	state store.DirectoryMembership
	at    int32
}
type fixtureMembershipRecorder struct{ observations []observation }

func (r *fixtureMembershipRecorder) ObserveDirectoryMembership(botID, id int64, state store.DirectoryMembership, at int32) (bool, error) {
	if botID != 9000 {
		return false, errors.New("foreign bot")
	}
	r.observations = append(r.observations, observation{id, state, at})
	return true, nil
}
func TestDirectoryMembershipUpdateEntry(t *testing.T) {
	const bot int64 = 9000
	r := &fixtureMembershipRecorder{}
	member := &td.ChatMemberStatusMember{}
	banned := &td.ChatMemberStatusBanned{}
	left := &td.ChatMemberStatusLeft{}
	restrictedOut := &td.ChatMemberStatusRestricted{IsMember: false}
	restrictedIn := &td.ChatMemberStatusRestricted{IsMember: true}
	for _, tc := range []struct {
		id, actor, target int64
		old, next         td.ChatMemberStatus
		want              store.DirectoryMembership
	}{
		{77, 77, bot, member, banned, store.DirectoryInactive},
		{77, 77, bot, banned, member, store.DirectoryActive},
		{-88, 22, bot, member, left, store.DirectoryInactive},
		{-88, 22, bot, left, member, store.DirectoryActive},
		{-88, 22, bot, member, restrictedOut, store.DirectoryInactive},
		{-88, 22, bot, member, restrictedIn, store.DirectoryActive},
		{-88, 22, 44, member, banned, ""},
		{77, 66, bot, member, banned, ""},
	} {
		before := len(r.observations)
		u := &td.UpdateChatMember{ChatId: tc.id, ActorUserId: tc.actor, Date: 100, OldChatMember: &td.ChatMember{MemberId: &td.MessageSenderUser{UserId: tc.target}, Status: tc.old}, NewChatMember: &td.ChatMember{MemberId: &td.MessageSenderUser{UserId: tc.target}, Status: tc.next}}
		handled, applied, state, err := recordOwnMembership(bot, u, r)
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == "" {
			if handled || applied || len(r.observations) != before {
				t.Fatal("foreign event recorded")
			}
			continue
		}
		if !handled || !applied || state != tc.want || r.observations[before] != (observation{tc.id, tc.want, 100}) {
			t.Fatalf("unexpected own status %v %v %s", handled, applied, state)
		}
	}
}
func TestDirectoryVoluntaryStartAndFailureEntry(t *testing.T) {
	const bot int64 = 9000
	r := &fixtureMembershipRecorder{}
	for _, m := range []*td.Message{
		{ChatId: 77, SenderId: &td.MessageSenderUser{UserId: 77}, Date: 200},
		{ChatId: 77, SenderId: &td.MessageSenderUser{UserId: 77}, Date: 201, IsOutgoing: true},
		{ChatId: -88, SenderId: &td.MessageSenderUser{UserId: 77}, Date: 202},
		{ChatId: 77, SenderId: &td.MessageSenderUser{UserId: 78}, Date: 203},
	} {
		if err := recordVoluntaryStart(bot, m, r); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.observations) != 1 || r.observations[0] != (observation{77, store.DirectoryActive, 200}) {
		t.Fatalf("voluntary activity wrong: %+v", r.observations)
	}
	for _, tc := range []struct {
		id     int64
		code   int32
		msg    string
		record bool
	}{
		{77, 403, "USER_IS_BLOCKED", true}, {-88, 400, "USER_NOT_PARTICIPANT", true},
		{-88, 403, "CHAT_WRITE_FORBIDDEN", false}, {77, 429, "FLOOD_WAIT_30", false}, {77, 500, "TIMEOUT", false},
		{77, 406, "USER_IS_BLOCKED", false}, {-88, 403, "CHANNEL_PRIVATE", false},
		{77, 400, "PEER_ID_INVALID", false}, {77, 403, "USER_IS_BLOCKED extra", false},
	} {
		before := len(r.observations)
		u := &td.UpdateMessageSendFailed{Message: &td.Message{ChatId: tc.id, Date: 300, IsOutgoing: true}, Error: &td.Error{Code: tc.code, Message: tc.msg}}
		if err := recordMembershipSendFailure(bot, u, r); err != nil {
			t.Fatal(err)
		}
		if tc.record {
			if len(r.observations) != before+1 || r.observations[before] != (observation{tc.id, store.DirectoryInactive, 300}) {
				t.Fatal("authoritative failure missed")
			}
		} else if len(r.observations) != before {
			t.Fatalf("ambiguous/transient error changed membership: %s", tc.msg)
		}
	}
}

func TestDirectoryPreservesExistingGroupDispatchGate(t *testing.T) {
	for _, id := range []int64{-88, -1001234567890} {
		calls := 0
		if chat, allowed := existingGroupDispatch(id, func(got int64) (*td.Supergroup, error) {
			calls++
			if got != id {
				t.Fatal("wrong chat")
			}
			return nil, errors.New("synthetic lookup unavailable")
		}); chat != nil || allowed || calls != 1 {
			t.Fatal("failed prior gate permitted dispatch")
		}
		if _, allowed := existingGroupDispatch(id, func(got int64) (*td.Supergroup, error) { return nil, nil }); allowed {
			t.Fatal("previously excluded nil lookup permits dispatch")
		}
		if _, allowed := existingGroupDispatch(id, func(got int64) (*td.Supergroup, error) { return &td.Supergroup{}, nil }); !allowed {
			t.Fatal("valid prior gate rejected")
		}
	}
	if _, allowed := existingGroupDispatch(77, func(int64) (*td.Supergroup, error) { t.Fatal("private chat queried"); return nil, nil }); allowed {
		t.Fatal("private group dispatch")
	}
}
