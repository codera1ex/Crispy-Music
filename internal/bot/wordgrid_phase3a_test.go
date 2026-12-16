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
	kb := wordGridBoardKeyboard("melody_test_bot")
	if kb == nil || len(kb.Rows) != 1 || len(kb.Rows[0]) != 3 {
		t.Fatalf("expected 1 row with 3 buttons, got %+v", kb)
	}
	hintBtn := kb.Rows[0][0]
	hintCb, ok := hintBtn.Type.(*gotdbot.InlineKeyboardButtonTypeCallback)
	if !ok || string(hintCb.Data) != "wg_hint" {
		t.Fatalf("unexpected Hint button callback: %+v", hintBtn.Type)
	}
	rulesBtn := kb.Rows[0][1]
	urlType, ok := rulesBtn.Type.(*gotdbot.InlineKeyboardButtonTypeUrl)
	if !ok || urlType.Url != "https://t.me/melody_test_bot?start=wordgrid_rules" {
		t.Fatalf("unexpected Rules button URL: %+v", rulesBtn.Type)
	}
	endBtn := kb.Rows[0][2]
	cbType, ok := endBtn.Type.(*gotdbot.InlineKeyboardButtonTypeCallback)
	if !ok || string(cbType.Data) != "wg_end" {
		t.Fatalf("unexpected End Round button callback: %+v", endBtn.Type)
	}

	rulesHTML := buildWordGridRulesHTML()
	for _, want := range []string{"/new", "/endgame", "/balance", "/topcoins", "/wgsettings", "Points ≠ Coins", "+15 pts"} {
		if !strings.Contains(rulesHTML, want) {
			t.Fatalf("rules HTML missing %q", want)
		}
	}

	helpCap, _ := buildWordGridHelpCard()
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
