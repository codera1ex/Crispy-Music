/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"context"
	"fmt"
	"html"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/games"
	"github.com/codera1ex/crispy-music/internal/room"

	"github.com/AshokShau/gotdbot"
)

const wgsCallbackCooldown = 500 * time.Millisecond

var (
	wgsRateMu    sync.Mutex
	wgsLastClick = make(map[string]time.Time)
)

func isGroupAdminUserID(c *gotdbot.Client, chatID, userID int64) bool {
	if userID <= 0 {
		return false
	}
	if isDevUserID(userID) {
		return true
	}
	if c == nil || chatID >= 0 {
		return false
	}
	member, err := room.GetUserAdmin(c, chatID, userID, false)
	if err != nil || member == nil {
		return false
	}
	switch member.Status.(type) {
	case *gotdbot.ChatMemberStatusCreator, *gotdbot.ChatMemberStatusAdministrator:
		return true
	default:
		return false
	}
}

func checkWGSCallbackRateLimit(chatID, userID int64) bool {
	key := fmt.Sprintf("%d:%d", chatID, userID)
	now := time.Now()
	wgsRateMu.Lock()
	defer wgsRateMu.Unlock()
	if prev, ok := wgsLastClick[key]; ok && now.Sub(prev) < wgsCallbackCooldown {
		return false
	}
	if len(wgsLastClick) > 512 {
		for k, ts := range wgsLastClick {
			if now.Sub(ts) >= 5*time.Second {
				delete(wgsLastClick, k)
			}
		}
	}
	wgsLastClick[key] = now
	return true
}

func getChatSettings(chatID int64) games.ChatSettings {
	if s := games.DefaultManager.SettingsStore(); s != nil {
		return s.GetSettings(context.Background(), chatID)
	}
	return games.DefaultChatSettings(chatID)
}

func saveChatSettings(s games.ChatSettings) games.ChatSettings {
	if st := games.DefaultManager.SettingsStore(); st != nil {
		return st.SaveSettings(context.Background(), s)
	}
	return s
}

func wgSettingsHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, "⚠️ Use <code>/wgsettings</code> inside a group chat.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	if !isGroupHelpAdmin(c, m) {
		_, err := c.SendMessage(m.ChatId, "⛔ <b>Admins Only</b> · Only group administrators can configure Word Grid settings.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	s := getChatSettings(m.ChatId)
	_, err := c.SendMessage(m.ChatId, formatWGSettingsMainHTML(s), &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		ReplyMarkup:           wgSettingsMainKeyboard(s),
	})
	return err
}

func wgSettingsCallbackHandler(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery) error {
	if c == nil || cb == nil {
		return nil
	}
	if cb.ChatId >= 0 {
		_ = cb.Answer(c, "Use /wgsettings inside a group chat.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	if !isGroupAdminUserID(c, cb.ChatId, cb.SenderUserId) {
		_ = cb.Answer(c, "⛔ Group administrators only.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	if !checkWGSCallbackRateLimit(cb.ChatId, cb.SenderUserId) {
		_ = cb.Answer(c, "⏳ Slow down a bit...", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}

	data := cb.DataString()
	switch {
	case data == "wgs:close":
		_ = cb.Answer(c, "Closed", nil)
		_ = c.DeleteMessages(cb.ChatId, []int64{cb.MessageId}, &gotdbot.DeleteMessagesOpts{Revoke: true})
		return nil

	case data == "wgs:cats":
		s := getChatSettings(cb.ChatId)
		_ = cb.Answer(c, "Categories", nil)
		_, _ = c.EditMessageText(cb.ChatId, cb.MessageId, formatWGSettingsCatsHTML(s), &gotdbot.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           wgSettingsCatsKeyboard(s),
		})
		return nil

	case data == "wgs:back":
		s := getChatSettings(cb.ChatId)
		_ = cb.Answer(c, "Settings", nil)
		_, _ = c.EditMessageText(cb.ChatId, cb.MessageId, formatWGSettingsMainHTML(s), &gotdbot.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           wgSettingsMainKeyboard(s),
		})
		return nil

	case strings.HasPrefix(data, "wgs:dur:"):
		mins, err := strconv.Atoi(strings.TrimPrefix(data, "wgs:dur:"))
		if err != nil || (mins != 5 && mins != 10 && mins != 15) {
			_ = cb.Answer(c, "Invalid duration.", nil)
			return nil
		}
		s := getChatSettings(cb.ChatId)
		s.RoundDurationMinutes = mins
		s = saveChatSettings(s)
		_ = cb.Answer(c, fmt.Sprintf("Duration set to %dm (next round)", mins), nil)
		_, _ = c.EditMessageText(cb.ChatId, cb.MessageId, formatWGSettingsMainHTML(s), &gotdbot.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           wgSettingsMainKeyboard(s),
		})
		return nil

	case strings.HasPrefix(data, "wgs:diff:"):
		diff := strings.TrimPrefix(data, "wgs:diff:")
		if diff != games.DifficultyEasy && diff != games.DifficultyNormal && diff != games.DifficultyHard {
			_ = cb.Answer(c, "Invalid difficulty.", nil)
			return nil
		}
		s := getChatSettings(cb.ChatId)
		s.Difficulty = diff
		s = saveChatSettings(s)
		toast := fmt.Sprintf("Difficulty: %s (next round)", strings.ToUpper(diff))
		if diff == games.DifficultyEasy {
			toast = "Easy mode: coins disabled (next round)"
		}
		_ = cb.Answer(c, toast, nil)
		_, _ = c.EditMessageText(cb.ChatId, cb.MessageId, formatWGSettingsMainHTML(s), &gotdbot.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           wgSettingsMainKeyboard(s),
		})
		return nil

	case data == "wgs:quiet":
		s := getChatSettings(cb.ChatId)
		s.QuietInvalid = !s.QuietInvalid
		s = saveChatSettings(s)
		games.DefaultManager.SetQuietInvalid(cb.ChatId, s.QuietInvalid)
		label := "OFF"
		if s.QuietInvalid {
			label = "ON"
		}
		_ = cb.Answer(c, "Quiet mode: "+label, nil)
		_, _ = c.EditMessageText(cb.ChatId, cb.MessageId, formatWGSettingsMainHTML(s), &gotdbot.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           wgSettingsMainKeyboard(s),
		})
		return nil

	case strings.HasPrefix(data, "wgs:cat:"):
		idx, err := strconv.Atoi(strings.TrimPrefix(data, "wgs:cat:"))
		if err != nil || idx < 0 || idx >= len(games.WordCategories) {
			_ = cb.Answer(c, "Invalid category.", nil)
			return nil
		}
		catName := games.WordCategories[idx].Name
		s := getChatSettings(cb.ChatId)
		if s.IsCategoryDisabled(catName) {
			var updated []string
			for _, d := range s.DisabledCategories {
				if d != catName {
					updated = append(updated, d)
				}
			}
			s.DisabledCategories = updated
			s = saveChatSettings(s)
			_ = cb.Answer(c, "Enabled "+catName, nil)
		} else {
			enabledCount := len(games.WordCategories) - len(s.DisabledCategories)
			if enabledCount <= games.MinEnabledCategories {
				_ = cb.Answer(c, fmt.Sprintf("⚠️ At least %d categories must stay enabled!", games.MinEnabledCategories), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
			s.DisabledCategories = append(s.DisabledCategories, catName)
			s = saveChatSettings(s)
			_ = cb.Answer(c, "Disabled "+catName, nil)
		}
		_, _ = c.EditMessageText(cb.ChatId, cb.MessageId, formatWGSettingsCatsHTML(s), &gotdbot.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           wgSettingsCatsKeyboard(s),
		})
		return nil

	default:
		_ = cb.Answer(c, "", nil)
		return nil
	}
}

func formatWGSettingsMainHTML(s games.ChatSettings) string {
	quietLabel := "ON (❌ replies shown)"
	if s.QuietInvalid {
		quietLabel = "OFF (silent invalid guesses)"
	}
	diffNote := ""
	if s.Difficulty == games.DifficultyEasy {
		diffNote = "\n⚠️ <i>Easy difficulty rounds are NOT coin-eligible.</i>"
	}
	return fmt.Sprintf(
		"⚙️ <b>Word Grid Group Settings</b>\n\n"+
			"⏱ <b>Round Duration:</b> <code>%d min</code>\n"+
			"🎯 <b>Difficulty:</b> <code>%s</code>%s\n"+
			"❌ <b>Invalid Guess Feedback:</b> <code>%s</code>\n"+
			"📂 <b>Enabled Categories:</b> <code>%d / %d</code>\n\n"+
			"<i>Changes apply starting from the next round.</i>",
		s.RoundDurationMinutes,
		html.EscapeString(strings.ToUpper(s.Difficulty)),
		diffNote,
		quietLabel,
		len(s.EnabledCategoryNames()),
		len(games.WordCategories),
	)
}

func formatWGSettingsCatsHTML(s games.ChatSettings) string {
	return fmt.Sprintf(
		"📂 <b>Word Grid Categories</b>\n\n"+
			"Tap any category below to toggle it ON or OFF.\n"+
			"Enabled: <b>%d / %d</b> (minimum <b>%d</b> required).",
		len(s.EnabledCategoryNames()),
		len(games.WordCategories),
		games.MinEnabledCategories,
	)
}

func wgSettingsMainKeyboard(s games.ChatSettings) *gotdbot.ReplyMarkupInlineKeyboard {
	durBtn := func(mins int) gotdbot.InlineKeyboardButton {
		label := fmt.Sprintf("%dm", mins)
		var style gotdbot.ButtonStyle = gotdbot.ButtonStyleDefault{}
		if s.RoundDurationMinutes == mins {
			label = "✓ " + label
			style = gotdbot.ButtonStylePrimary{}
		}
		return gotdbot.InlineKeyboardButton{
			Text:  label,
			Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(fmt.Sprintf("wgs:dur:%d", mins))},
			Style: style,
		}
	}

	diffBtn := func(diff, label string) gotdbot.InlineKeyboardButton {
		var style gotdbot.ButtonStyle = gotdbot.ButtonStyleDefault{}
		if s.Difficulty == diff {
			label = "✓ " + label
			style = gotdbot.ButtonStylePrimary{}
		}
		return gotdbot.InlineKeyboardButton{
			Text:  label,
			Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wgs:diff:" + diff)},
			Style: style,
		}
	}

	quietLabel := "❌ Feedback: ON"
	var quietStyle gotdbot.ButtonStyle = gotdbot.ButtonStylePrimary{}
	if s.QuietInvalid {
		quietLabel = "🔇 Feedback: OFF"
		quietStyle = gotdbot.ButtonStyleDefault{}
	}

	return &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{durBtn(5), durBtn(10), durBtn(15)},
			{diffBtn(games.DifficultyEasy, "Easy"), diffBtn(games.DifficultyNormal, "Normal"), diffBtn(games.DifficultyHard, "Hard")},
			{
				{
					Text:  quietLabel,
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wgs:quiet")},
					Style: quietStyle,
				},
				{
					Text:  fmt.Sprintf("📂 Categories (%d)", len(s.EnabledCategoryNames())),
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wgs:cats")},
					Style: gotdbot.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "Close",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wgs:close")},
					Style: gotdbot.ButtonStyleDanger{},
				},
			},
		},
	}
}

func wgSettingsCatsKeyboard(s games.ChatSettings) *gotdbot.ReplyMarkupInlineKeyboard {
	var rows [][]gotdbot.InlineKeyboardButton
	var row []gotdbot.InlineKeyboardButton

	for i, cat := range games.WordCategories {
		prefix := "✅ "
		var style gotdbot.ButtonStyle = gotdbot.ButtonStylePrimary{}
		if s.IsCategoryDisabled(cat.Name) {
			prefix = "⬜ "
			style = gotdbot.ButtonStyleDefault{}
		}
		row = append(row, gotdbot.InlineKeyboardButton{
			Text:  prefix + cat.Name,
			Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(fmt.Sprintf("wgs:cat:%d", i))},
			Style: style,
		})
		if len(row) == 2 {
			rows = append(rows, row)
			row = nil
		}
	}
	if len(row) > 0 {
		rows = append(rows, row)
	}

	rows = append(rows, []gotdbot.InlineKeyboardButton{
		{
			Text:  "‹ Back",
			Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wgs:back")},
			Style: gotdbot.ButtonStyleDefault{},
		},
		{
			Text:  "Close",
			Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wgs:close")},
			Style: gotdbot.ButtonStyleDanger{},
		},
	})

	return &gotdbot.ReplyMarkupInlineKeyboard{Rows: rows}
}
