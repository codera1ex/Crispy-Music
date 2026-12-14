package bot

import (
	"strings"
	"testing"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"

	td "github.com/AshokShau/gotdbot"
)

func TestForceSubMemberStatus(t *testing.T) {
	if !isChannelMemberStatus(&td.ChatMemberStatusCreator{}) {
		t.Fatal("expected creator to be counted as member")
	}
	if !isChannelMemberStatus(&td.ChatMemberStatusAdministrator{}) {
		t.Fatal("expected administrator to be counted as member")
	}
	if !isChannelMemberStatus(&td.ChatMemberStatusMember{}) {
		t.Fatal("expected member to be counted as member")
	}
	if !isChannelMemberStatus(&td.ChatMemberStatusRestricted{IsMember: true}) {
		t.Fatal("expected restricted active member to be counted as member")
	}
	if isChannelMemberStatus(&td.ChatMemberStatusRestricted{IsMember: false}) {
		t.Fatal("expected restricted non-member not to be counted as member")
	}
	if isChannelMemberStatus(&td.ChatMemberStatusLeft{}) {
		t.Fatal("expected left status not to be counted as member")
	}
	if isChannelMemberStatus(&td.ChatMemberStatusBanned{}) {
		t.Fatal("expected banned status not to be counted as member")
	}
}

func TestForceSubDefaultsAndDevBypass(t *testing.T) {
	prevStore := store.Instance
	testDB := (*store.Database)(nil)
	store.Instance = testDB
	t.Cleanup(func() { store.Instance = prevStore })

	prevDevs := config.DEVS
	prevOwner := config.OwnerId
	prevLogger := config.LoggerId
	config.DEVS = []int64{424242}
	config.OwnerId = 424242
	config.LoggerId = 0
	t.Cleanup(func() {
		config.DEVS = prevDevs
		config.OwnerId = prevOwner
		config.LoggerId = prevLogger
	})

	if err := store.Instance.SetForceSubSettings(store.ForceSubSettings{Enabled: false}); err != nil {
		t.Fatalf("reset force-sub failed: %v", err)
	}

	if allowed, _ := checkUserForceSub(nil, 1001, true); !allowed {
		t.Fatal("expected Force-Sub disabled by default to allow users")
	}

	if err := store.Instance.SetForceSubSettings(store.ForceSubSettings{
		Enabled:    true,
		Channel:    "@pplitsme",
		ChannelID:  -1001122334455,
		InviteLink: "https://t.me/pplitsme",
	}); err != nil {
		t.Fatalf("enable force-sub failed: %v", err)
	}
	t.Cleanup(func() {
		_ = store.Instance.SetForceSubSettings(store.ForceSubSettings{Enabled: false})
	})

	if allowed, _ := checkUserForceSub(nil, 424242, true); !allowed {
		t.Fatal("expected configured bot developer/admin to bypass Force-Sub")
	}

	caption, _ := buildForceSubAdminCard(nil, store.Instance.GetForceSubSettings(), "")
	if !strings.Contains(caption, "ꜰᴏʀᴄᴇ-sᴜʙ sᴇᴛᴛɪɴɢs") || !strings.Contains(caption, "@pplitsme") {
		t.Fatalf("unexpected Force-Sub admin card caption: %s", caption)
	}

	homeCaption, _ := buildAdminHomeCard(nil)
	if !strings.Contains(homeCaption, "ꜰᴏʀᴄᴇ-sᴜʙ") {
		t.Fatalf("expected /admin home card to display Force-Sub state: %s", homeCaption)
	}
}
