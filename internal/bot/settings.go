/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"html"
	"strconv"
	"strings"

	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"

	td "github.com/AshokShau/gotdbot"
)

func isGroupSettingsAdminUser(c *td.Client, chatID, userID int64) bool {
	if isDevUserID(userID) {
		return true
	}
	if userID == 0 {
		return false
	}
	if userID == chatID {
		return true
	}
	member, err := room.GetUserAdmin(c, chatID, userID, false)
	if err != nil || member == nil {
		return false
	}
	switch member.Status.(type) {
	case *td.ChatMemberStatusCreator, *td.ChatMemberStatusAdministrator:
		return true
	default:
		return false
	}
}

func smallCapsState(on bool) string {
	if on {
		return "ᴏɴ"
	}
	return "ᴏꜰꜰ"
}

func smallCapsMode(mode string) string {
	if mode == utils.Admins {
		return "ᴀᴅᴍɪɴs"
	}
	return "ᴇᴠᴇʀʏᴏɴᴇ"
}

func buildSettingsCaption(
	c *td.Client,
	chatID int64,
	chatTitle string,
	playModeStr string,
	adminMode string,
	cmdDelete bool,
	chatEnabled bool,
	autoDelete bool,
	cleanMinutes int,
) string {
	botName, _ := botIdentity(c)
	safeGroup := html.EscapeString(strings.TrimSpace(chatTitle))
	if safeGroup == "" {
		safeGroup = fmt.Sprintf("<code>%d</code>", chatID)
	}

	chatTag := "ᴅɪsᴀʙʟᴇᴅ"
	if chatEnabled {
		chatTag = "ᴇɴᴀʙʟᴇᴅ"
	}

	autoDelTag := "ᴏꜰꜰ"
	if autoDelete {
		autoDelTag = fmt.Sprintf("ᴏɴ (%dm)", cleanMinutes)
	}

	return fmt.Sprintf(
		"⚙️ <b>%s · ʀᴏᴏᴍ sᴇᴛᴛɪɴɢs</b>\n"+
			"🏠 <b>ɢʀᴏᴜᴘ :-</b> %s\n\n"+
			"Configure playback permissions, room chat, and message cleanup. Only group admins can modify these controls.\n\n"+
			"<blockquote><b>✦ ᴄᴜʀʀᴇɴᴛ ᴄᴏɴꜰɪɢᴜʀᴀᴛɪᴏɴ</b>\n"+
			"• <b>ᴘʟᴀʏ ᴍᴏᴅᴇ :-</b> <code>%s</code>\n"+
			"  (Controls who can queue and play tracks)\n"+
			"• <b>ᴀᴅᴍɪɴ ᴄᴏɴᴛʀᴏʟs :-</b> <code>%s</code>\n"+
			"  (Restricts pause, skip, stop &amp; seek to admins)\n"+
			"• <b>ᴅᴇʟᴇᴛᴇ ᴄᴍᴅs :-</b> <code>%s</code> · <b>ʀᴏᴏᴍ ᴄʜᴀᴛ :-</b> <code>%s</code>\n"+
			"  (Deletes command triggers &amp; toggles player chat)\n"+
			"• <b>ᴀᴜᴛᴏ-ᴅᴇʟᴇᴛᴇ :-</b> <code>%s</code>\n"+
			"  (Clears bot messages after the active timer)</blockquote>\n\n"+
			"Tap any option below to update live room behavior.",
		botName,
		safeGroup,
		smallCapsMode(playModeStr),
		smallCapsMode(adminMode),
		smallCapsState(cmdDelete),
		chatTag,
		autoDelTag,
	)
}

func settingsPanelKeyboard(chatID int64, playMode, adminMode string, cmdDelete bool, language string, chatEnabled bool) *td.ReplyMarkupInlineKeyboard {
	button := func(text, data string, style td.ButtonStyle) td.InlineKeyboardButton {
		return td.InlineKeyboardButton{
			Text:  text,
			Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte(data)},
			Style: style,
		}
	}

	var rows [][]td.InlineKeyboardButton

	if cleanSettings, err := store.Instance.GetCleanSettings(chatID); err == nil {
		nextVal := 1
		var autoStyle td.ButtonStyle = td.ButtonStyleDefault{}
		if cleanSettings.AutoDelete {
			nextVal = 0
			autoStyle = td.ButtonStylePrimary{}
		}
		rows = append(rows,
			[]td.InlineKeyboardButton{
				button("ᴀᴜᴛᴏ-ᴅᴇʟᴇᴛᴇ : "+smallCapsState(cleanSettings.AutoDelete), fmt.Sprintf("settings_autodelete_%d", nextVal), autoStyle),
			},
			[]td.InlineKeyboardButton{
				button(fmt.Sprintf("ᴅᴇʟᴇᴛᴇ ᴀꜰᴛᴇʀ : %d ᴍɪɴ", cleanSettings.Minutes), "settings_main", td.ButtonStyleDefault{}),
			},
		)

		var timers []td.InlineKeyboardButton
		for minutes := 2; minutes <= 7; minutes++ {
			label := strconv.Itoa(minutes)
			var style td.ButtonStyle = td.ButtonStyleDefault{}
			if minutes == cleanSettings.Minutes {
				label = "• " + label
				style = td.ButtonStylePrimary{}
			}
			timers = append(timers, button(label, fmt.Sprintf("settings_timer_%d", minutes), style))
		}
		rows = append(rows, timers)
	}

	var playStyle td.ButtonStyle = td.ButtonStyleDefault{}
	if playMode == utils.Admins {
		playStyle = td.ButtonStylePrimary{}
	}
	var adminStyle td.ButtonStyle = td.ButtonStyleDefault{}
	if adminMode == utils.Admins {
		adminStyle = td.ButtonStylePrimary{}
	}
	var delStyle td.ButtonStyle = td.ButtonStyleDefault{}
	if cmdDelete {
		delStyle = td.ButtonStylePrimary{}
	}
	chatTag := "ᴅɪsᴀʙʟᴇᴅ"
	var chatStyle td.ButtonStyle = td.ButtonStyleDefault{}
	if chatEnabled {
		chatTag = "ᴇɴᴀʙʟᴇᴅ"
		chatStyle = td.ButtonStylePrimary{}
	}
	langTag := "ᴇɴɢʟɪsʜ"
	if language != "en" && strings.TrimSpace(language) != "" {
		langTag = strings.ToLower(language)
	}

	rows = append(rows,
		[]td.InlineKeyboardButton{
			button("ᴘʟᴀʏ ᴍᴏᴅᴇ", "settings_main", td.ButtonStyleDefault{}),
			button(smallCapsMode(playMode), "settings_play", playStyle),
		},
		[]td.InlineKeyboardButton{
			button("ᴀᴅᴍɪɴ ᴄᴏɴᴛʀᴏʟs", "settings_main", td.ButtonStyleDefault{}),
			button(smallCapsMode(adminMode), "settings_admin", adminStyle),
		},
		[]td.InlineKeyboardButton{
			button("ᴅᴇʟᴇᴛᴇ ᴄᴍᴅs", "settings_main", td.ButtonStyleDefault{}),
			button(smallCapsState(cmdDelete), "settings_delete", delStyle),
		},
		[]td.InlineKeyboardButton{
			button("ʀᴏᴏᴍ ᴄʜᴀᴛ", "settings_main", td.ButtonStyleDefault{}),
			button(chatTag, "settings_chat", chatStyle),
		},
		[]td.InlineKeyboardButton{
			button("ʟᴀɴɢᴜᴀɢᴇ", "settings_main", td.ButtonStyleDefault{}),
			button(langTag, "settings_lang", td.ButtonStyleDefault{}),
		},
		[]td.InlineKeyboardButton{
			button("ᴄʟᴏsᴇ", "play_close", td.ButtonStyleDanger{}),
		},
	)

	return &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

func loadChatSettingsSnapshot(chatID int64) (playModeStr, adminMode string, cmdDelete bool, language string, chatEnabled, autoDelete bool, cleanMinutes int, err error) {
	cleanSettings, err := store.Instance.GetCleanSettings(chatID)
	if err != nil {
		return "", "", false, "", false, false, 0, err
	}

	playModeStr = utils.Everyone
	if store.Instance.GetPlayMode(chatID) {
		playModeStr = utils.Admins
	}
	adminMode = store.Instance.GetAdminMode(chatID)
	cmdDelete = store.Instance.GetCmdDelete(chatID)
	language, _ = store.Instance.GetLanguage(chatID)
	chatEnabled = store.Instance.GetChatEnabled(chatID)

	return playModeStr, adminMode, cmdDelete, language, chatEnabled, cleanSettings.AutoDelete, cleanSettings.Minutes, nil
}

func settingsHandler(c *td.Client, m *td.Message) error {
	if m.IsPrivate() {
		return nil
	}

	chatID := m.ChatId
	chatInfo, chatErr := m.GetChat(c)
	if chatErr != nil || !utils.IsGroup(chatInfo) {
		return nil
	}

	deleteCmd(c, m)

	if !isGroupHelpAdmin(c, m) {
		_, _ = c.SendMessage(chatID, "⛔ <b>ᴀᴅᴍɪɴs ᴏɴʟʏ</b> — Only group admins can access playback settings.", replyOpts)
		return td.EndGroups
	}

	playModeStr, adminMode, cmdDelete, language, chatEnabled, autoDelete, cleanMinutes, err := loadChatSettingsSnapshot(chatID)
	if err != nil {
		_, _ = c.SendMessage(chatID, "⚠ Unable to load settings right now. Please try again later.", replyOpts)
		return td.EndGroups
	}

	caption := buildSettingsCaption(c, chatID, chatInfo.Title, playModeStr, adminMode, cmdDelete, chatEnabled, autoDelete, cleanMinutes)
	markup := settingsPanelKeyboard(chatID, playModeStr, adminMode, cmdDelete, language, chatEnabled)
	banner := ensureSingleAnimatedBanner("settings_bg.png")

	if banner != "" && isAnimatedBanner(banner) {
		if _, err := c.SendAnimation(chatID, bannerInputFile(banner), &td.SendAnimationOpts{
			Caption:     caption,
			ParseMode:   "HTML",
			Width:       bannerWidth,
			Height:      bannerHeight,
			ReplyMarkup: markup,
		}); err == nil {
			return nil
		}
	}

	if banner != "" {
		if _, err := c.SendPhoto(chatID, bannerInputFile(banner), &td.SendPhotoOpts{
			Caption:     caption,
			ParseMode:   "HTML",
			Width:       bannerWidth,
			Height:      bannerHeight,
			ReplyMarkup: markup,
		}); err == nil {
			return nil
		}
	}

	_, err = c.SendMessage(chatID, caption, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	return err
}

func settingsCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery, cancelCleanup func(int64)) error {
	if cb.IsPrivate() {
		return nil
	}

	chatID := cb.ChatId

	chat, err := c.GetChat(chatID)
	if err != nil || !utils.IsGroup(chat) {
		return cb.Answer(c, "These settings are available only in groups.", &td.CallbackAnswerOpts{ShowAlert: true})
	}

	if !isGroupSettingsAdminUser(c, chatID, cb.SenderUserId) {
		return cb.Answer(c, "⛔ Admins only — only group admins can modify playback settings.", &td.CallbackAnswerOpts{ShowAlert: true})
	}

	data := cb.DataString()
	if data == "settings_main" {
		return cb.Answer(c, "Tap any option toggle to update settings.", nil)
	}

	parts := strings.Split(data, "_")
	if len(parts) < 2 || parts[0] != "settings" {
		return cb.Answer(c, "Invalid settings button. Open /settings again.", &td.CallbackAnswerOpts{ShowAlert: true})
	}

	settingType := parts[1]
	if _, err := store.Instance.GetCleanSettings(chatID); err != nil {
		return cb.Answer(c, "Unable to load settings. Try again later.", &td.CallbackAnswerOpts{ShowAlert: true})
	}

	if settingType == "autodelete" || settingType == "timer" {
		value, parseErr := parseCleanCallback(data)
		if parseErr != nil {
			return cb.Answer(c, parseErr.Error(), &td.CallbackAnswerOpts{ShowAlert: true})
		}
		switch settingType {
		case "autodelete":
			err = store.Instance.SetAutoDelete(chatID, value == 1)
			if err == nil && value == 0 && cancelCleanup != nil {
				cancelCleanup(chatID)
			}
		case "timer":
			err = store.Instance.SetAutoDeleteMinutes(chatID, value)
		}
	} else if len(parts) != 2 {
		return cb.Answer(c, "This settings button is outdated. Open /settings again.", &td.CallbackAnswerOpts{ShowAlert: true})
	} else {
		switch settingType {
		case "delete":
			cmdDelete := store.Instance.GetCmdDelete(chatID)
			if !cmdDelete {
				if !room.BotCanDeleteCommands(c, chatID) {
					_ = cb.Answer(c, "Bot needs Delete Messages permission in this chat.", &td.CallbackAnswerOpts{ShowAlert: true})
					return nil
				}
				err = store.Instance.SetCmdDelete(chatID, true)
			} else {
				err = store.Instance.SetCmdDelete(chatID, false)
			}
		case "play":
			getPlayMode := store.Instance.GetPlayMode(chatID)
			err = store.Instance.SetPlayMode(chatID, !getPlayMode)
		case "admin":
			getAdminMode := store.Instance.GetAdminMode(chatID)
			newMode := utils.Everyone
			if getAdminMode == utils.Everyone {
				newMode = utils.Admins
			}
			err = store.Instance.SetAdminMode(chatID, newMode)
		case "chat":
			chatEnabled := store.Instance.GetChatEnabled(chatID)
			err = store.Instance.SetChatEnabled(chatID, !chatEnabled)
		case "lang":
			return cb.Answer(c, "Language selection is not yet implemented via this menu.", &td.CallbackAnswerOpts{ShowAlert: true})
		default:
			return cb.Answer(c, "Unknown setting", &td.CallbackAnswerOpts{ShowAlert: true})
		}
	}

	if err != nil {
		return cb.Answer(c, "Unable to save settings. Please try again.", &td.CallbackAnswerOpts{ShowAlert: true})
	}
	web.HubInstance.BroadcastChatSettings(c, chatID)

	playModeStr, adminMode, cmdDelete, language, chatEnabled, autoDelete, cleanMinutes, snapErr := loadChatSettingsSnapshot(chatID)
	if snapErr != nil {
		return cb.Answer(c, "Settings saved.", nil)
	}

	chatTitle := ""
	if updatedChat, chatErr := c.GetChat(chatID); chatErr == nil && updatedChat != nil {
		chatTitle = updatedChat.Title
	}

	caption := buildSettingsCaption(c, chatID, chatTitle, playModeStr, adminMode, cmdDelete, chatEnabled, autoDelete, cleanMinutes)
	markup := settingsPanelKeyboard(chatID, playModeStr, adminMode, cmdDelete, language, chatEnabled)

	if _, capErr := c.EditMessageCaption(chatID, cb.MessageId, caption, &td.EditMessageCaptionOpts{
		ParseMode:   "HTML",
		ReplyMarkup: markup,
	}); capErr != nil {
		_, err = cb.EditMessageText(c, caption, &td.EditMessageTextOpts{
			ParseMode:             td.ParseModeHTML,
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
		if err != nil {
			return err
		}
	}

	_ = cb.Answer(c, "Settings updated.", nil)
	return nil
}

func parseCleanCallback(data string) (int, error) {
	parts := strings.Split(data, "_")
	if len(parts) != 3 || parts[0] != "settings" {
		return 0, fmt.Errorf("invalid settings button. Open /settings again")
	}
	value, err := strconv.Atoi(parts[2])
	if err != nil {
		return 0, fmt.Errorf("invalid setting value")
	}
	switch parts[1] {
	case "timer":
		if err := store.ValidateAutoDeleteMinutes(value); err != nil {
			return 0, err
		}
	case "autodelete":
		if value != 0 && value != 1 {
			return 0, fmt.Errorf("invalid setting value")
		}
	default:
		return 0, fmt.Errorf("unknown setting")
	}
	return value, nil
}
