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

	"github.com/codera1ex/crispy-music/internal/games/mafia"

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
					Text:  "ɢᴀᴍᴇꜱ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_games")},
					Style: td.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "« ʙᴀᴄᴋ",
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
		captionHTML, kb := buildAdminCmdsCard(requestedPage)
		_ = cb.Answer(c, "Admin Commands", nil)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, captionHTML, kb)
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

	if key == "help_games" {
		capHTML, richHTML := buildGamesHelpCard()
		_ = cb.Answer(c, "Games", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, richHTML, capHTML, helpGamesKeyboard())
		return nil
	}

	if key == "help_games_chat" {
		capHTML, richHTML := buildChatGamesHelpCard()
		_ = cb.Answer(c, "On Chat Games", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, richHTML, capHTML, helpChatGamesKeyboard())
		return nil
	}

	if key == "help_games_web" {
		_ = cb.Answer(c, "Web Games are coming soon. Stay tuned!", &td.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}

	if key == "help_mafia" {
		capHTML, richHTML := buildMafiaHelpCard()
		_ = cb.Answer(c, "Mafia", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, richHTML, capHTML, helpMafiaKeyboard())
		return nil
	}

	if key == "help_mafia_roles" {
		text, kb := buildMafiaRolesBrowserCard("help_mafia_", "help_mafia")
		_ = cb.Answer(c, "Mafia Roles", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, text, text, kb)
		return nil
	}

	if strings.HasPrefix(data, "help_mafia_role:") {
		roleName := mafia.Role(strings.TrimPrefix(data, "help_mafia_role:"))
		text, kb := buildMafiaRoleDetailCard(roleName, "help_mafia_roles")
		_ = cb.Answer(c, string(roleName), nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, text, text, kb)
		return nil
	}

	if key == "help_mafia_profile" {
		_, userName := callbackUserDisplay(c, cb.SenderUserId)
		text, kb := buildMafiaProfileCard(c, cb.SenderUserId, userName, "help_", "help_mafia")
		_ = cb.Answer(c, "Mafia Profile", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, text, text, kb)
		return nil
	}

	if key == "help_mafia_store" {
		text, kb := buildMafiaStoreCard(cb.SenderUserId, "help_", "help_mafia_profile")
		_ = cb.Answer(c, "Buff Store", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, text, text, kb)
		return nil
	}

	if strings.HasPrefix(data, "help_mafia_item:") {
		itemKey := strings.TrimPrefix(data, "help_mafia_item:")
		text, kb := buildMafiaStoreItemCard(cb.SenderUserId, itemKey, "help_", "help_mafia_store")
		_ = cb.Answer(c, "Buff Details", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, text, text, kb)
		return nil
	}

	if strings.HasPrefix(data, "help_mafia_buy:") {
		itemKey := strings.TrimPrefix(data, "help_mafia_buy:")
		return handleMafiaBuyCallback(c, cb, itemKey, "help_", "help_mafia_store")
	}

	if key == "help_mafia_rules" {
		rulesHTML := buildMafiaRulesCard()
		_ = cb.Answer(c, "Mafia Rules", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, rulesHTML, rulesHTML, &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{
					{
						Text:  "« ʙᴀᴄᴋ",
						Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_mafia")},
						Style: td.ButtonStylePrimary{},
					},
				},
			},
		})
		return nil
	}

	if key == "help_wordgrid_rules" {
		rulesHTML := buildWordGridHelpRulesCard()
		_ = cb.Answer(c, "Word Grid Rules", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, rulesHTML, rulesHTML, &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{
					{
						Text:  "« ʙᴀᴄᴋ",
						Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_wordgrid")},
						Style: td.ButtonStylePrimary{},
					},
				},
			},
		})
		return nil
	}

	if key == "help_wordgrid" {
		_, botUsername := botIdentity(c)
		capHTML, richHTML := buildWordGridHelpCard()
		_ = cb.Answer(c, "Word Grid", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, richHTML, capHTML, helpWordGridKeyboard(botUsername))
		return nil
	}

	if key == "help_wg_rules" {
		rulesHTML := buildWordGridRulesHTML()
		_ = cb.Answer(c, "Word Grid Rules", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, rulesHTML, rulesHTML, &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{
					{
						Text:  "« ʙᴀᴄᴋ",
						Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_wordgrid")},
						Style: td.ButtonStylePrimary{},
					},
				},
			},
		})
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

func buildWordGridHelpCard() (captionHTML, richHTML string) {
	capHTML := "🎮 <b>Word Grid &amp; Coin Economy</b>\n\n" +
		"<b>Group Round Commands</b>\n" +
		"<blockquote><code>/new</code> — Start an 8×8 Word Grid round\n" +
		"<code>/grid</code> — Re-post the active board image\n" +
		"<code>/hint</code> — Unlock a private letter + coordinate hint\n" +
		"<code>/define &lt;word&gt;</code> — Look up a Word Grid word definition\n" +
		"<code>/scorecard</code> — Show the last completed round scorecard\n" +
		"<code>/endgame</code> — Stop the active round (admins/starter)\n" +
		"<code>/wgsettings</code> — Configure duration, difficulty, hints &amp; categories\n" +
		"<code>/gridquiet</code> — Toggle invalid-guess alerts</blockquote>\n\n" +
		"<b>Daily, Duels &amp; Progression</b>\n" +
		"<blockquote><code>/daily</code> — Play today's shared Daily Challenge (IST)\n" +
		"<code>/enddaily</code> — Pause your active Daily Challenge session\n" +
		"<code>/duel [wager]</code> — Challenge a player to a 60s 1v1 Blitz Duel\n" +
		"<code>/accept</code> — Accept a pending 1v1 duel challenge\n" +
		"<code>/leaderboard</code> — View Group, Global &amp; Daily Top 10\n" +
		"<code>/badges</code> — View unlocked badges &amp; progress\n" +
		"<code>/mystats</code> — View your personal Word Grid stats\n" +
		"<code>/balance</code> (<code>/coins</code>) · <code>/topcoins</code> — Coin wallet &amp; rankings</blockquote>"
	return capHTML, capHTML
}

func helpWordGridKeyboard(botUsername string) *td.ReplyMarkupInlineKeyboard {
	row1 := []td.InlineKeyboardButton{
		{
			Text:  "ʀᴜʟᴇꜱ",
			Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_wordgrid_rules")},
			Style: td.ButtonStyleDefault{},
		},
	}
	if botUsername != "" {
		row1 = append(row1, td.InlineKeyboardButton{
			Text:  "ꜰᴜʟʟ ʀᴜʟᴇꜱ",
			Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?start=wordgrid_rules", botUsername)},
			Style: td.ButtonStyleDefault{},
		})
	}

	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			row1,
			{
				{
					Text:  "« ʙᴀᴄᴋ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_games_chat")},
					Style: td.ButtonStylePrimary{},
				},
			},
		},
	}
}

func buildGamesHelpCard() (captionHTML, richHTML string) {
	capHTML := "🎮 <b>Games Hub</b>\n\n" +
		"<blockquote>Choose how you want to play:\n" +
		"• <b>On Chat Games</b> — Play interactive multiplayer games directly inside your Telegram group chat.\n" +
		"• <b>On Web Games</b> — Interactive Mini App games (coming soon).</blockquote>"
	return capHTML, capHTML
}

func helpGamesKeyboard() *td.ReplyMarkupInlineKeyboard {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  "ᴏɴ ᴄʜᴀᴛ ɢᴀᴍᴇꜱ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_games_chat")},
					Style: td.ButtonStyleDefault{},
				},
				{
					Text:  "ᴏɴ ᴡᴇʙ ɢᴀᴍᴇꜱ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_games_web")},
					Style: td.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "« ʙᴀᴄᴋ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_all")},
					Style: td.ButtonStylePrimary{},
				},
			},
		},
	}
}

func buildChatGamesHelpCard() (captionHTML, richHTML string) {
	capHTML := "💬 <b>On Chat Games</b>\n\n" +
		"<blockquote>Pick a group game below to view its rules and commands:\n" +
		"• <b>Word Grid</b> — 8×8 word-hunt puzzle, daily challenges &amp; 1v1 Blitz Duels.\n" +
		"• <b>Mafia</b> — Social deduction with hidden roles, night actions &amp; day voting.</blockquote>"
	return capHTML, capHTML
}

func helpChatGamesKeyboard() *td.ReplyMarkupInlineKeyboard {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  "ᴡᴏʀᴅ ɢʀɪᴅ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_wordgrid")},
					Style: td.ButtonStyleDefault{},
				},
				{
					Text:  "ᴍᴀꜰɪᴀ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_mafia")},
					Style: td.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "« ʙᴀᴄᴋ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_games")},
					Style: td.ButtonStylePrimary{},
				},
			},
		},
	}
}

func buildMafiaHelpCard() (captionHTML, richHTML string) {
	capHTML := "🎭 <b>Mafia (Group Social Deduction)</b>\n\n" +
		"<b>Lobby &amp; Match Commands</b>\n" +
		"<blockquote><code>/mafia</code> — Open a new Mafia lobby in the group\n" +
		"<code>/join</code> — Join the open Mafia lobby\n" +
		"<code>/leave</code> — Leave the active lobby or match\n" +
		"<code>/startgame</code> — Start the match early (4+ players)\n" +
		"<code>/status</code> — View alive players and current phase\n" +
		"<code>/profile</code> — View your Mafia coin balance &amp; buffs\n" +
		"<code>/cancel</code> — Cancel the active lobby or match</blockquote>\n\n" +
		"<b>How to Play</b>\n" +
		"<blockquote>• Secret roles (Mafia, Doctor, Detective, Villagers) are sent via bot DM.\n" +
		"• Night actions happen in DM; Day discussion &amp; elimination voting happen in group chat.\n" +
		"• Winning team members earn coins when Economy is enabled.</blockquote>"
	return capHTML, capHTML
}

func helpMafiaKeyboard() *td.ReplyMarkupInlineKeyboard {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  "ʀᴏʟᴇꜱ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_mafia_roles")},
					Style: td.ButtonStyleDefault{},
				},
				{
					Text:  "ᴍᴀꜰɪᴀ ᴘʀᴏꜰɪʟᴇ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_mafia_profile")},
					Style: td.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "ʀᴜʟᴇꜱ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_mafia_rules")},
					Style: td.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "« ʙᴀᴄᴋ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_games_chat")},
					Style: td.ButtonStylePrimary{},
				},
			},
		},
	}
}

func buildWordGridHelpRulesCard() string {
	return "<b>Word Grid — Rules &amp; Scoring</b>\n\n" +
		"<blockquote>• <b>8×8 Grid:</b> Find hidden words placed across all 8 directions (horizontal, vertical, diagonal, forward &amp; reverse).\n" +
		"• <b>Scoring:</b> Longer words and faster finds earn more points; bonus words grant extra points.\n" +
		"• <b>Hints:</b> Use <code>/hint</code> (max 2 per round) to reveal a private starter clue.\n" +
		"• <b>Anti-Farming:</b> Coin payouts require 2+ active players, minimum points, and group cooldowns (<code>easy</code> mode gives no coins).</blockquote>"
}

func buildMafiaRulesCard() string {
	return "<b>Mafia — Rules &amp; Phases</b>\n\n" +
		"<blockquote>• <b>Phases:</b> Night (DM actions) → Morning (results) → Day (discussion) → Vote (nominate) → Defense → Judgement (<code>Guilty</code> / <code>Innocent</code>).\n" +
		"• <b>16 Classic Roles:</b> Town (<code>Town</code>, <code>Detective</code>, <code>Sergeant</code>, <code>Doctor</code>, <code>Escort</code>, <code>Bodyguard</code>, <code>Lawyer</code>, <code>Mayor</code>, <code>Journalist</code>, <code>Lucky</code>, <code>Kamikaze</code>, <code>Witness</code>), Mafia (<code>Mafia</code>, <code>Don</code>), and Neutral (<code>Maniac</code>, <code>Suicide</code>).\n" +
		"• <b>Special Mechanics:</b> <code>Mayor</code> has a 2x Day &amp; Judgement vote; <code>Journalist</code> compares 2 players each night; <code>Kamikaze</code> gets a revenge window to drag 1 player down if lynched; <code>Suicide</code> wins solo if lynched.\n" +
		"• <b>Win Conditions:</b> Town wins when all Mafia &amp; Maniac are eliminated; Mafia wins at parity with Town; Maniac wins as last survivor; Suicide wins immediately on Day execution.\n" +
		"• <b>Rewards:</b> Matches with 4+ players award coins to winning team members when Economy is enabled.</blockquote>"
}
