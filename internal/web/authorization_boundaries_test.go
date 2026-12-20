package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	td "github.com/AshokShau/gotdbot"
	tgwebapp "github.com/AshokShau/gotdbot/webapp"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
)

func TestVCEventsRequireConfiguredBearer(t *testing.T) {
	previous := config.VCBridgeToken
	t.Cleanup(func() { config.VCBridgeToken = previous })
	for _, tc := range []struct {
		token, header string
		status        int
	}{
		{"", "", http.StatusServiceUnavailable},
		{"  ", "Bearer anything", http.StatusServiceUnavailable},
		{"secret", "", http.StatusUnauthorized},
		{"secret", "secret", http.StatusUnauthorized},
		{"secret", "Bearer wrong", http.StatusUnauthorized},
		{"secret", "Bearer secret", http.StatusBadRequest},
	} {
		config.VCBridgeToken = tc.token
		req := httptest.NewRequest(http.MethodPost, "/api/vc/events", strings.NewReader("{}"))
		req.Header.Set("Authorization", tc.header)
		rec := httptest.NewRecorder()
		vcEventsHandler(nil, rec, req)
		if rec.Code != tc.status {
			t.Errorf("token configured %t, header %q: got %d, want %d", tc.token != "", tc.header, rec.Code, tc.status)
		}
	}
}

func TestUnauthenticatedPingDoesNotAllocateRoom(t *testing.T) {
	const id int64 = -99123456789
	client := voiceTestClient(id, 0, false)
	handleClientMessage(nil, client, ClientMessage{Type: "ping"})
	Manager.mu.RLock()
	_, exists := Manager.rooms[id]
	Manager.mu.RUnlock()
	if exists {
		t.Fatal("unauthenticated ping allocated a room")
	}
	if len(client.outbox) != 1 {
		t.Fatal("transport pong missing")
	}
}

func TestConnectedPermissionsRefreshAfterRevocation(t *testing.T) {
	const chatID, userID int64 = -99123456788, 987654321
	previous := store.Instance
	store.Instance = nil
	t.Cleanup(func() { store.Instance = previous; room.ClearAdminCache(chatID) })
	key := "admins:-99123456788"
	room.AdminCache.Set(key, []*td.ChatMember{{MemberId: &td.MessageSenderUser{UserId: userID}}})
	client := voiceTestClient(chatID, userID, false)
	client.SetUser(userID, &tgwebapp.WebAppInitData{}, false)
	client.sessionActive = true
	bot := &td.Client{}
	client.refreshPermissions(bot)
	_, admin, control, _, _, _ := client.GetInfo()
	if !admin || !control {
		t.Fatal("cached administrator was not recognized")
	}
	room.AdminCache.Set(key, []*td.ChatMember{})
	handleClientMessage(bot, client, ClientMessage{Type: "vc_admin_mute", TargetUserID: 1, Muted: true})
	_, admin, control, _, _, _ = client.GetInfo()
	if admin || control {
		t.Fatal("revoked administrator retained authority")
	}
	// An earlier authorized-DJ permission must also be replaced by the current result.
	client.SetPermissions(permissionsForRole(false, true, "Admins", true))
	client.refreshPermissions(bot)
	_, _, control, play, _, _ := client.GetInfo()
	if control || play {
		t.Fatal("revoked DJ retained authority")
	}
}

func TestPartnerPolicyChangesInvalidateAdmissionsAndPendingJoins(t *testing.T) {
	previous := partnerInvites
	partnerInvites = &partnerInviteStore{}
	t.Cleanup(func() { partnerInvites = previous })
	if err := partnerInvites.checkRoomAccess(42, 43, ""); err != nil {
		t.Fatal(err)
	}
	stale := voiceTestClient(42, 43, false)
	stale.inviteVersion = partnerInvites.policyVersion(42)
	if err := partnerInvites.setPassword(42, "new-password"); err != nil {
		t.Fatal(err)
	}
	if err := partnerInvites.checkRoomAccess(42, 43, ""); err == nil {
		t.Fatal("old admission bypassed password")
	}
	hub := &Hub{clients: make(map[int64][]*Client), streamSessions: make(map[string]*Client)}
	if _, ok := hub.claimSession(stale, false); ok {
		t.Fatal("stale in-flight join accepted")
	}
	if err := partnerInvites.checkRoomAccess(42, 43, "new-password"); err != nil {
		t.Fatal(err)
	}
	partnerInvites.setPublicAccess(42, false)
	if err := partnerInvites.checkRoomAccess(42, 43, ""); err == nil {
		t.Fatal("disabled access retained old admission")
	}
}

func TestIndividualVoiceMuteSurvivesRejoin(t *testing.T) {
	manager := newVCManager()
	admin, user := voiceTestClient(-99123456787, 1, true), voiceTestClient(-99123456787, 2, false)
	manager.JoinVC(nil, admin)
	manager.JoinVC(nil, user)
	manager.AdminMuteUser(nil, admin, 2, true)
	manager.LeaveVC(nil, user)
	manager.JoinVC(nil, user)
	manager.SetSelfMute(nil, user, false)
	_, participant := manager.participant(user)
	if participant == nil || !participant.IsAdminMuted || participant.CanSpeak() {
		t.Fatal("rejoin bypassed admin mute")
	}
	manager.AdminMuteUser(nil, admin, 2, false)
	manager.SetSelfMute(nil, user, false)
	if !participant.CanSpeak() {
		t.Fatal("authorized unmute did not restore speaking")
	}
	manager.LeaveVC(nil, user)
	manager.LeaveVC(nil, admin)
}

func TestTrackEndCannotAdvanceFromClient(t *testing.T) {
	client := voiceTestClient(-99123456786, 2, false)
	client.sessionActive = true
	client.AllowsWriteToPM = true
	handleClientMessage(nil, client, ClientMessage{Type: "track_end"})
	if len(client.outbox) == 0 {
		t.Fatal("client completion was not rejected")
	}
}

func TestChatSignalRateLimits(t *testing.T) {
	client := &Client{}
	now := time.Now()
	if !client.allowChatSignal(false, now) || client.allowChatSignal(false, now) ||
		!client.allowChatSignal(true, now) || client.allowChatSignal(true, now) ||
		!client.allowChatSignal(false, now.Add(500*time.Millisecond)) ||
		!client.allowChatSignal(true, now.Add(time.Second)) {
		t.Fatal("unexpected chat signal rate limits")
	}
}
