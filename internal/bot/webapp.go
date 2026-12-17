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

func styleWebAppMarkup(base *td.ReplyMarkupInlineKeyboard, includeFooter bool) *td.ReplyMarkupInlineKeyboard {
	if base == nil || len(base.Rows) == 0 {
		return base
	}

	lastRowIdx := len(base.Rows) - 1
	if len(base.Rows[lastRowIdx]) > 0 {
		btn := &base.Rows[lastRowIdx][0]
		if _, isCallback := btn.Type.(*td.InlineKeyboardButtonTypeCallback); isCallback {
			btn.Text = "🔐 ᴠᴇʀɪꜰʏ & ᴏᴘᴇɴ"
		} else {
			btn.Text = "ᴏᴘᴇɴ ʀᴏᴏᴍ"
		}
		btn.Style = td.ButtonStylePrimary{}
	}

	if includeFooter {
		base.Rows = append(base.Rows, []td.InlineKeyboardButton{
			{
				Text:  "ᴄʜᴀɴɴᴇʟ",
				Type:  &td.InlineKeyboardButtonTypeUrl{Url: channelURL},
				Style: td.ButtonStyleDefault{},
			},
			{
				Text:  "ᴄʟᴏsᴇ",
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
				Style: td.ButtonStyleDanger{},
			},
		})
	}

	return base
}

func buildWebAppCaption(c *td.Client, m *td.Message) string {
	chatID := m.ChatId
	botName, _ := botIdentity(c)
	callerID := m.SenderID()
	if callerID == 0 && m.IsPrivate() {
		callerID = chatID
	}
	callerMention := formatUserMention(callerID, firstName(c, m))

	roomScope := "ɢʀᴏᴜᴘ sᴏᴜɴᴅsᴛᴀɢᴇ"
	if chatID >= 0 {
		roomScope = "ᴘʀɪᴠᴀᴛᴇ sᴛᴜᴅɪᴏ"
	}

	autoplayTag := "ᴏꜰꜰ"
	if room.ChatCache.GetAutoplay(chatID) {
		autoplayTag = "ᴏɴ"
	}

	if room.ChatCache.IsActive(chatID) {
		if song := room.ChatCache.GetPlayingTrack(chatID); song != nil {
			title := html.EscapeString(truncate(song.Name, 48))
			if strings.TrimSpace(song.URL) != "" {
				title = fmt.Sprintf("<a href=\"%s\">%s</a>", html.EscapeString(song.URL), title)
			}
			queueCount := len(room.ChatCache.GetQueue(chatID))
			return fmt.Sprintf(
				"🎧 <b>%s</b> · ᴡᴇʙ ʀᴏᴏᴍ\n"+
					"👤 ᴏᴘᴇɴᴇᴅ ʙʏ :- %s\n\n"+
					"<blockquote><b>▶️ ɴᴏᴡ sᴛʀᴇᴀᴍɪɴɢ</b>\n"+
					"✦ <b>ᴛʀᴀᴄᴋ :-</b> %s\n"+
					"✦ <b>ǫᴜᴇᴜᴇ :-</b> <code>%d</code> · <b>ᴀᴜᴛᴏᴘʟᴀʏ :-</b> <code>%s</code>\n"+
					"✦ <b>ʀᴏᴏᴍ :-</b> <code>%s</code>\n\n"+
					"Tap below to launch the synced Mini App &amp; live voice room.</blockquote>",
				botName,
				callerMention,
				title,
				queueCount,
				autoplayTag,
				roomScope,
			)
		}
	}

	return fmt.Sprintf(
		"🎧 <b>%s</b> · ᴡᴇʙ ʀᴏᴏᴍ\n"+
			"👤 ᴏᴘᴇɴᴇᴅ ʙʏ :- %s\n\n"+
			"<blockquote>✦ <b>sᴛᴀᴛᴜs :-</b> <code>ɪᴅʟᴇ</code>\n"+
			"✦ <b>ᴀᴜᴛᴏᴘʟᴀʏ :-</b> <code>%s</code>\n"+
			"✦ <b>ʀᴏᴏᴍ :-</b> <code>%s</code>\n\n"+
			"Tap below to open the Mini App lounge, search tracks, and queue songs.</blockquote>",
		botName,
		callerMention,
		autoplayTag,
		roomScope,
	)
}

func webAppCommandHandler(c *td.Client, m *td.Message) error {
	if !ensureForceSub(c, m) {
		return td.EndGroups
	}
	deleteCmd(c, m)
	chatID := m.ChatId
	_, botUsername := botIdentity(c)

	caption := buildWebAppCaption(c, m)
	markup := styleWebAppMarkup(web.WebAppControlButtons("webapp", botUsername, chatID), true)

	banner := resolvePlayingPhotoBanner()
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

	_, err := c.SendMessage(chatID, caption, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	return err
}

func isGroupRoomVerified(chatID int64) bool {
	if chatID >= 0 {
		return true
	}
	instance, err := store.Instance.GetTelegramChatInstance(chatID)
	return err == nil && strings.TrimSpace(instance) != ""
}

func roomActionButton(label, verifyData, botUsername string, chatID int64) td.InlineKeyboardButton {
	if isGroupRoomVerified(chatID) {
		return td.InlineKeyboardButton{
			Text: label, Style: td.ButtonStylePrimary{},
			Type: &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s/web?startapp=%d", botUsername, chatID)},
		}
	}
	return td.InlineKeyboardButton{
		Text: "🔐 ᴠᴇʀɪꜰʏ & ᴏᴘᴇɴ", Style: td.ButtonStylePrimary{},
		Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte(verifyData)},
	}
}

func groupWelcomeKeyboard(botUsername string, chatID int64) *td.ReplyMarkupInlineKeyboard {
	var rows [][]td.InlineKeyboardButton
	if botUsername != "" {
		rows = append(rows, []td.InlineKeyboardButton{roomActionButton("ᴏᴘᴇɴ ʀᴏᴏᴍ", "webapp_verify:welcome", botUsername, chatID)})
	}
	rows = append(rows, []td.InlineKeyboardButton{
		{Text: "ᴄʜᴀɴɴᴇʟ", Type: &td.InlineKeyboardButtonTypeUrl{Url: channelURL}, Style: td.ButtonStyleDefault{}},
		{Text: "ᴄʟᴏsᴇ", Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")}, Style: td.ButtonStyleDanger{}},
	})
	return &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

func webAppVerifyCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	if !ensureForceSubCB(c, cb) {
		return nil
	}
	data := cb.DataString()
	if cb.ChatId >= 0 || cb.ChatInstance == 0 {
		return cb.Answer(c, "Open the player from the Telegram group you want to use.", &td.CallbackAnswerOpts{ShowAlert: true})
	}
	instance, err := store.Instance.GetTelegramChatInstance(cb.ChatId)
	if err != nil || instance != strconv.FormatInt(cb.ChatInstance, 10) {
		return cb.Answer(c, "Unable to verify this group right now. Try again later.", &td.CallbackAnswerOpts{ShowAlert: true})
	}
	_, botUsername := botIdentity(c)
	var markup *td.ReplyMarkupInlineKeyboard
	switch data {
	case "webapp_verify:welcome":
		markup = groupWelcomeKeyboard(botUsername, cb.ChatId)
	case "webapp_verify:np:0":
		markup = nowPlayingKeyboard(false, room.ChatCache.GetAutoplay(cb.ChatId), botUsername, cb.ChatId)
	case "webapp_verify:np:1":
		markup = nowPlayingKeyboard(true, room.ChatCache.GetAutoplay(cb.ChatId), botUsername, cb.ChatId)
	case "webapp_verify:q:0":
		markup = queuedTrackKeyboard(false, botUsername, cb.ChatId)
	case "webapp_verify:q:1":
		markup = queuedTrackKeyboard(true, botUsername, cb.ChatId)
	default:
		mode, valid := web.PlayerContextCallbackMode(data)
		if !valid {
			return cb.Answer(c, "Open a fresh player message from this group.", &td.CallbackAnswerOpts{ShowAlert: true})
		}
		markup = styleWebAppMarkup(utils.WebAppControlButtons(mode, botUsername, cb.ChatId), mode == "webapp")
	}
	if _, err = c.EditMessageReplyMarkup(cb.ChatId, cb.MessageId, &td.EditMessageReplyMarkupOpts{ReplyMarkup: markup}); err != nil {
		c.Logger.Warnf("webAppVerifyCallbackHandler: %v", err)
		_ = cb.Answer(c, "Group verified. Open a fresh bot player message.", &td.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	return cb.Answer(c, "Group verified. Tap Open Room to join.", &td.CallbackAnswerOpts{ShowAlert: true})
}
