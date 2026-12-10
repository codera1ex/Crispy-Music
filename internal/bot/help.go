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

	"github.com/codera1ex/crispy-music/internal/config"

	td "github.com/AshokShau/gotdbot"
)

const helpCommandsPerPage = 5

type helpCommandItem struct {
	Usage string
	Desc  string
}

type helpCategoryDef struct {
	Title string
	Items []helpCommandItem
}

var helpCategories = map[string]helpCategoryDef{
	"help_user": {
		Title: "User Commands",
		Items: []helpCommandItem{
			{Usage: "/play [song or link]", Desc: "Play a song or queue a track in voice chat."},
			{Usage: "/fplay [song or link]", Desc: "Play a track immediately ahead of the queue."},
			{Usage: "/player", Desc: "Open the synchronized Mini App room player."},
			{Usage: "/queue", Desc: "View the current track and upcoming queue."},
			{Usage: "/ping", Desc: "Check bot latency, uptime, and system stats."},
			{Usage: "/privacy", Desc: "Read data handling and privacy details."},
		},
	},
	"help_admin": {
		Title: "Admin Commands",
		Items: []helpCommandItem{
			{Usage: "/pause", Desc: "Pause current room playback."},
			{Usage: "/resume", Desc: "Resume paused room playback."},
			{Usage: "/skip", Desc: "Skip to the next queued track."},
			{Usage: "/stop", Desc: "Stop playback and clear the room queue."},
			{Usage: "/seek [seconds]", Desc: "Jump forward in the current track."},
			{Usage: "/remove [position]", Desc: "Remove a queued track by index or range."},
			{Usage: "/loop [0-10]", Desc: "Set repeat count for the current track."},
			{Usage: "/settings", Desc: "Open group playback and room settings."},
			{Usage: "/auth / /removeauth", Desc: "Grant or revoke DJ playback permissions."},
			{Usage: "/auths", Desc: "List all authorized DJs in this group."},
			{Usage: "/reload", Desc: "Refresh the group administrator cache."},
		},
	},
	"help_playlist": {
		Title: "Playlist Commands",
		Items: []helpCommandItem{
			{Usage: "/createplaylist [name]", Desc: "Create a new personal playlist."},
			{Usage: "/deleteplaylist [id]", Desc: "Delete one of your saved playlists."},
			{Usage: "/addtoplaylist [id] [url]", Desc: "Save a track to your playlist."},
			{Usage: "/removefromplaylist [id] [num]", Desc: "Remove a saved track from a playlist."},
			{Usage: "/playlistinfo [id]", Desc: "View tracks saved inside a playlist."},
			{Usage: "/myplaylists", Desc: "List all of your saved playlists."},
		},
	},
}

var adminHelpCategory = helpCategoryDef{
	Title: "Admin & Developer Panel",
	Items: []helpCommandItem{
		{Usage: "/settings", Desc: "Configure group play rights, auto-clean, and room chat."},
		{Usage: "/stats", Desc: "View runtime, CPU, memory, and database statistics."},
		{Usage: "/av", Desc: "List all active voice rooms and current tracks."},
		{Usage: "/logger [on|off]", Desc: "Toggle bot event logging to the logger chat."},
	},
}

func isDevUserID(userID int64) bool {
	if userID == 0 {
		return false
	}
	if config.OwnerId != 0 && userID == config.OwnerId {
		return true
	}
	for _, dev := range config.DEVS {
		if dev == userID {
			return true
		}
	}
	return false
}

func helpMainCaption() string {
	return "✦ <b>ᴄᴏᴍᴍᴀɴᴅ ɢᴜɪᴅᴇ</b>\n\n" +
		"Select a category below to view available commands and usage."
}

func helpMainRichHTML() string {
	return "<p>✦ <b>ᴄᴏᴍᴍᴀɴᴅ ɢᴜɪᴅᴇ</b></p>\n" +
		"<p>Select a category below to view available commands and usage.</p>"
}

func helpMenuKeyboard() *td.ReplyMarkupInlineKeyboard {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  "ᴜsᴇʀs",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_user")},
					Style: td.ButtonStyleDefault{},
				},
				{
					Text:  "ᴀᴅᴍɪɴs",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_admin")},
					Style: td.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "ᴘʟᴀʏʟɪsᴛ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_playlist")},
					Style: td.ButtonStyleDefault{},
				},
				{
					Text:  "ʙᴀᴄᴋ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_back")},
					Style: td.ButtonStylePrimary{},
				},
			},
		},
	}
}

func helpCategoryKeyboard(categoryKey string, page, totalPages int, isAdminPanel bool) *td.ReplyMarkupInlineKeyboard {
	var rows [][]td.InlineKeyboardButton

	if totalPages > 1 {
		prevPage := page - 1
		if prevPage < 1 {
			prevPage = totalPages
		}
		nextPage := page + 1
		if nextPage > totalPages {
			nextPage = 1
		}
		rows = append(rows, []td.InlineKeyboardButton{
			{
				Text:  "‹ ᴘʀᴇᴠ",
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte(fmt.Sprintf("%s:p%d", categoryKey, prevPage))},
				Style: td.ButtonStyleDefault{},
			},
			{
				Text:  fmt.Sprintf("%d/%d", page, totalPages),
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_noop")},
				Style: td.ButtonStyleDefault{},
			},
			{
				Text:  "ɴᴇxᴛ ›",
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte(fmt.Sprintf("%s:p%d", categoryKey, nextPage))},
				Style: td.ButtonStyleDefault{},
			},
		})
	}

	if isAdminPanel {
		rows = append(rows, []td.InlineKeyboardButton{
			{
				Text:  "ᴄʟᴏsᴇ",
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
				Style: td.ButtonStyleDanger{},
			},
		})
	} else {
		rows = append(rows, []td.InlineKeyboardButton{
			{
				Text:  "ʙᴀᴄᴋ",
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_all")},
				Style: td.ButtonStylePrimary{},
			},
			{
				Text:  "ʜᴏᴍᴇ",
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_back")},
				Style: td.ButtonStyleDefault{},
			},
		})
	}

	return &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

func helpGroupCategoryKeyboard(groupKey string, page, totalPages int, botUsername string) *td.ReplyMarkupInlineKeyboard {
	var rows [][]td.InlineKeyboardButton

	if totalPages > 1 {
		prevPage := page - 1
		if prevPage < 1 {
			prevPage = totalPages
		}
		nextPage := page + 1
		if nextPage > totalPages {
			nextPage = 1
		}
		rows = append(rows, []td.InlineKeyboardButton{
			{
				Text:  "‹ ᴘʀᴇᴠ",
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte(fmt.Sprintf("%s:p%d", groupKey, prevPage))},
				Style: td.ButtonStyleDefault{},
			},
			{
				Text:  fmt.Sprintf("%d/%d", page, totalPages),
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_noop")},
				Style: td.ButtonStyleDefault{},
			},
			{
				Text:  "ɴᴇxᴛ ›",
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte(fmt.Sprintf("%s:p%d", groupKey, nextPage))},
				Style: td.ButtonStyleDefault{},
			},
		})
	}

	var bottomRow []td.InlineKeyboardButton
	if botUsername != "" {
		bottomRow = append(bottomRow, td.InlineKeyboardButton{
			Text:  "ᴀʟʟ ᴄᴍᴅ",
			Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?start=help", botUsername)},
			Style: td.ButtonStylePrimary{},
		})
	}
	bottomRow = append(bottomRow, supportButton())
	rows = append(rows, bottomRow)

	return &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

func sendHelpMainMenu(c *td.Client, chatID int64) error {
	richMessage := &td.InputRichMessage{
		Source: &td.RichMessageSourceHtml{
			Text: helpMainRichHTML(),
		},
	}
	_, err := c.SendRichMessage(chatID, richMessage, &td.SendMessageOpts{
		ReplyMarkup: helpMenuKeyboard(),
	})
	return err
}

func renderCategoryPage(def helpCategoryDef, requestedPage int) (captionHTML, richHTML string, page, totalPages int) {
	total := len(def.Items)
	totalPages = (total + helpCommandsPerPage - 1) / helpCommandsPerPage
	if totalPages < 1 {
		totalPages = 1
	}

	page = requestedPage
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}

	startIdx := (page - 1) * helpCommandsPerPage
	endIdx := startIdx + helpCommandsPerPage
	if endIdx > total {
		endIdx = total
	}

	header := fmt.Sprintf("<b>%s</b>", html.EscapeString(def.Title))
	if totalPages > 1 {
		header = fmt.Sprintf("<b>%s</b> (%d/%d)", html.EscapeString(def.Title), page, totalPages)
	}

	var capB, richB strings.Builder
	capB.WriteString(header)
	richB.WriteString("<p>")
	richB.WriteString(header)
	richB.WriteString("</p>")

	for _, item := range def.Items[startIdx:endIdx] {
		escUsage := html.EscapeString(item.Usage)
		escDesc := html.EscapeString(item.Desc)
		capBlock := fmt.Sprintf("<blockquote><code>%s</code>\n%s</blockquote>", escUsage, escDesc)
		richBlock := fmt.Sprintf("<blockquote><code>%s</code><br/>%s</blockquote>", escUsage, escDesc)
		capB.WriteString("\n\n")
		capB.WriteString(capBlock)
		richB.WriteString("\n")
		richB.WriteString(richBlock)
	}

	return capB.String(), richB.String(), page, totalPages
}

func parseHelpCategoryPayload(data string) (key string, page int) {
	page = 1
	if idx := strings.Index(data, ":p"); idx >= 0 {
		key = data[:idx]
		if parsed, err := strconv.Atoi(data[idx+2:]); err == nil && parsed > 0 {
			page = parsed
		}
		return key, page
	}
	return data, page
}

func editHelpCard(c *td.Client, chatID, messageID int64, richHTML, captionHTML string, markup td.ReplyMarkup) error {
	richMessage := &td.InputRichMessage{
		Source: &td.RichMessageSourceHtml{
			Text: richHTML,
		},
	}
	_, err := c.EditMessageTextContent(chatID, &td.InputMessageRichMessage{Message: richMessage}, messageID, &td.EditMessageTextContentOpts{
		ReplyMarkup: markup,
	})
	if err == nil {
		return nil
	}

	_, capErr := c.EditMessageCaption(chatID, messageID, captionHTML, &td.EditMessageCaptionOpts{
		ParseMode:   "HTML",
		ReplyMarkup: markup,
	})
	return capErr
}

// adminHelpHandler handles the /admin command for bot owner and sudo/dev users.
func adminHelpHandler(c *td.Client, m *td.Message) error {
	if !isDev(c, m) {
		if m.IsPrivate() {
			_, _ = m.ReplyText(c, "🔒 <b>Access Restricted</b> · Owner and developer access only.", replyOpts)
		}
		return td.EndGroups
	}

	deleteCmd(c, m)
	captionHTML, _, page, totalPages := renderCategoryPage(adminHelpCategory, 1)
	_, err := c.SendMessage(m.ChatId, captionHTML, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           helpCategoryKeyboard("help_sys", page, totalPages, true),
	})
	return err
}

func helpCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	data := cb.DataString()

	if data == "help_noop" {
		_ = cb.Answer(c, "", nil)
		return nil
	}

	if data == "help_all" {
		_ = cb.Answer(c, "Commands", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, helpMainRichHTML(), helpMainCaption(), helpMenuKeyboard())
		return nil
	}

	if data == "help_back" {
		_ = cb.Answer(c, "Home", nil)
		botName, botUsername := botIdentity(c)
		userID, userName := callbackUserDisplay(c, cb.SenderUserId)
		_ = editStartCard(
			c,
			cb.ChatId,
			cb.MessageId,
			buildPrivateStartRichHTML(nextStartBanner(), botName, userID, userName),
			buildPrivateStartCaption(botName, userID, userName),
			startKeyboard(botUsername),
		)
		return nil
	}

	key, requestedPage := parseHelpCategoryPayload(data)

	if key == "help_sys" {
		if !isDevUserID(cb.SenderUserId) {
			_ = cb.Answer(c, "Owner & developers only.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		captionHTML, richHTML, page, totalPages := renderCategoryPage(adminHelpCategory, requestedPage)
		_ = cb.Answer(c, fmt.Sprintf("Page %d/%d", page, totalPages), nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, richHTML, captionHTML, helpCategoryKeyboard("help_sys", page, totalPages, true))
		return nil
	}

	if key == "help_gadmin" || key == "help_guser" {
		targetKey := "help_user"
		if key == "help_gadmin" {
			targetKey = "help_admin"
		}
		def := helpCategories[targetKey]
		captionHTML, richHTML, page, totalPages := renderCategoryPage(def, requestedPage)
		_, botUsername := botIdentity(c)
		_ = cb.Answer(c, fmt.Sprintf("Page %d/%d", page, totalPages), nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, richHTML, captionHTML, helpGroupCategoryKeyboard(key, page, totalPages, botUsername))
		return nil
	}

	if def, ok := helpCategories[key]; ok {
		captionHTML, richHTML, page, totalPages := renderCategoryPage(def, requestedPage)
		_ = cb.Answer(c, def.Title, nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, richHTML, captionHTML, helpCategoryKeyboard(key, page, totalPages, false))
		return nil
	}

	_ = cb.Answer(c, "Unknown help category.", nil)
	return nil
}
