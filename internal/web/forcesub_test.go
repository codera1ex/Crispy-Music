package web

import (
	"slices"
	"testing"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"

	td "github.com/AshokShau/gotdbot"
)

func TestWebForceSubCheckAndProtectedCommands(t *testing.T) {
	prevDevs := config.DEVS
	config.DEVS = []int64{9001}
	t.Cleanup(func() { config.DEVS = prevDevs })

	prevStore := store.Instance
	store.Instance = nil
	t.Cleanup(func() { store.Instance = prevStore })

	RegisterForceSubChecker(func(_ *td.Client, userID int64) (bool, string, string) {
		return userID == 777, "Melody Updates", "https://t.me/pplitsme"
	})
	t.Cleanup(func() { RegisterForceSubChecker(nil) })

	if err := store.Instance.SetForceSubSettings(store.ForceSubSettings{Enabled: false}); err != nil {
		t.Fatalf("disable force-sub failed: %v", err)
	}
	if ok, _, _ := checkForceSub(nil, 123); !ok {
		t.Fatal("expected checkForceSub to allow users when Force-Sub is OFF")
	}

	if err := store.Instance.SetForceSubSettings(store.ForceSubSettings{Enabled: true}); err != nil {
		t.Fatalf("enable force-sub failed: %v", err)
	}
	t.Cleanup(func() {
		_ = store.Instance.SetForceSubSettings(store.ForceSubSettings{Enabled: false})
	})

	if ok, _, _ := checkForceSub(nil, 9001); !ok {
		t.Fatal("expected bot admin in config.DEVS to bypass Force-Sub")
	}
	if !slices.Contains(config.DEVS, 9001) {
		t.Fatal("unexpected DEVS test setup")
	}
	if ok, _, _ := checkForceSub(nil, 777); !ok {
		t.Fatal("expected subscribed user to pass Force-Sub")
	}
	ok, title, joinURL := checkForceSub(nil, 123)
	if ok || title != "Melody Updates" || joinURL != "https://t.me/pplitsme" {
		t.Fatalf("expected non-member to be blocked with prompt details, got ok=%v title=%q joinURL=%q", ok, title, joinURL)
	}

	for _, cmd := range []string{"play", "enqueue", "create_playlist", "vc_join", "chat_message", "pause", "skip"} {
		if !isForceSubProtectedWSCommand(cmd) {
			t.Fatalf("expected WS command %q to be Force-Sub protected", cmd)
		}
	}
	for _, cmd := range []string{"join", "ping", "get_vc_state"} {
		if isForceSubProtectedWSCommand(cmd) {
			t.Fatalf("expected WS command %q NOT to be Force-Sub blocked", cmd)
		}
	}
}
