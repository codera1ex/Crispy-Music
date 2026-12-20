/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"strings"
	"testing"

	"github.com/codera1ex/crispy-music/internal/games"

	"github.com/AshokShau/gotdbot"
)

func TestWordGridBoardKeyboardRulesDeepLinkAndHTML(t *testing.T) {
	kb := wordGridBoardKeyboard("melody_test_bot", "round-token")
	if kb == nil || len(kb.Rows) != 2 || len(kb.Rows[0]) != 2 || len(kb.Rows[1]) != 2 {
		t.Fatalf("expected 2 rows with 2 buttons each, got %+v", kb)
	}
	hintCb, ok := kb.Rows[0][0].Type.(*gotdbot.InlineKeyboardButtonTypeCallback)
	if !ok || string(hintCb.Data) != "wg_hint:round-token" {
		t.Fatalf("unexpected Hint button callback: %+v", kb.Rows[0][0].Type)
	}
	refreshCb, ok := kb.Rows[0][1].Type.(*gotdbot.InlineKeyboardButtonTypeCallback)
	if !ok || string(refreshCb.Data) != "wg_refresh:round-token" {
		t.Fatalf("unexpected Refresh button callback: %+v", kb.Rows[0][1].Type)
	}
	lbCb, ok := kb.Rows[1][0].Type.(*gotdbot.InlineKeyboardButtonTypeCallback)
	if !ok || string(lbCb.Data) != "wg_lb:weekly" {
		t.Fatalf("unexpected Leaderboard button callback: %+v", kb.Rows[1][0].Type)
	}
	endCb, ok := kb.Rows[1][1].Type.(*gotdbot.InlineKeyboardButtonTypeCallback)
	if !ok || string(endCb.Data) != "wg_end:round-token" {
		t.Fatalf("unexpected End Game button callback: %+v", kb.Rows[1][1].Type)
	}

	rulesHTML := buildWordGridRulesHTML()
	for _, want := range []string{"/new", "/endgame", "/balance", "/topcoins", "/wgsettings", "Points ≠ Coins", "+15 pts"} {
		if !strings.Contains(rulesHTML, want) {
			t.Fatalf("rules HTML missing %q", want)
		}
	}

	helpCap, _ := buildWordGridHelpCard("Melody Music")
	for _, want := range []string{"/new", "/endgame", "/wgsettings", "/gridquiet", "/balance", "/topcoins"} {
		if !strings.Contains(helpCap, want) {
			t.Fatalf("Word Grid help card missing %q", want)
		}
	}
}

func TestWGSettingsPermissionsAndFormatting(t *testing.T) {
	nonAdminMsg := &gotdbot.Message{
		ChatId:   -100123456,
		SenderId: &gotdbot.MessageSenderUser{UserId: 987654321},
	}
	if isGroupHelpAdmin(nil, nonAdminMsg) {
		t.Fatal("expected non-admin message to fail isGroupHelpAdmin")
	}
	if isGroupAdminUserID(nil, -100123456, 987654321) {
		t.Fatal("expected non-admin user ID to fail isGroupAdminUserID")
	}

	s := games.DefaultChatSettings(-100123456)
	s.Difficulty = games.DifficultyEasy
	htmlText := formatWGSettingsMainHTML(s)
	if !strings.Contains(htmlText, "NOT coin-eligible") || !strings.Contains(htmlText, "15 min") {
		t.Fatalf("unexpected settings HTML: %s", htmlText)
	}
	kb := wgSettingsMainKeyboard(s)
	if kb == nil || len(kb.Rows) < 4 {
		t.Fatalf("expected 4 keyboard rows, got %+v", kb)
	}
}
