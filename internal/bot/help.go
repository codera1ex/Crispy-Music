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
	Desc  string
	Emoji string
	Items []helpCommandItem
}

var helpCategories = map[string]helpCategoryDef{
	"help_user": {
		Title: "User Commands",
		Desc:  "Play music, manage the queue, and view room status.",
		Emoji: "🎵",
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
		Desc:  "Control room playback, DJs, and group settings.",
		Emoji: "🛡️",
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
		Desc:  "Create and manage your personal saved playlists.",
		Emoji: "📀",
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

const helpBotName = "Crispy Music"

func formatHelpTreePanel(emoji, panelName, desc string, items []helpCommandItem) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s <b>—— %s ——</b> %s\n", emoji, html.EscapeString(helpBotName), emoji))
	sb.WriteString(fmt.Sprintf("<b>%s</b>\n\n", html.EscapeString(panelName)))
	sb.WriteString(fmt.Sprintf("<i>%s</i>\n\n", html.EscapeString(desc)))
	sb.WriteString(`<pre><code class="language-copy">`)

	maxUsage := 0
	for _, it := range items {
		if len(it.Usage) > maxUsage {
			maxUsage = len(it.Usage)
		}
	}
	if maxUsage > 28 {
		maxUsage = 28
	}

	for i, it := range items {
		prefix := "├"
		if i == 0 {
			prefix = "┌"
		} else if i == len(items)-1 {
			prefix = "└"
		}
		if len(items) == 1 {
			prefix = "└"
		}
		pad := maxUsage - len(it.Usage) + 3
		if pad < 2 {
			pad = 2
		}
		sb.WriteString(fmt.Sprintf(
			"%s %s%s%s",
			prefix,
			html.EscapeString(it.Usage),
			strings.Repeat(" ", pad),
			html.EscapeString(it.Desc),
		))
		if i < len(items)-1 {
			sb.WriteByte('\n')
		}
	}
	sb.WriteString("</code></pre>")
	return sb.String()
}

func helpMainCaption() string {
	return formatHelpTreePanel(
		"✦",
		"Command Guide",
		"Select a category below to explore commands and group games.",
		[]helpCommandItem{
			{Usage: "Users", Desc: "Play music, queue & room player"},
			{Usage: "Admins", Desc: "Playback controls, DJs & settings"},
			{Usage: "Playlist", Desc: "Personal saved playlists"},
			{Usage: "Games", Desc: "Word Grid & Mafia in group chat"},
		},
	)
}

func helpMainRichHTML() string {
	return helpMainCaption()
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

	panelTitle := def.Title
	if totalPages > 1 {
		panelTitle = fmt.Sprintf("%s (%d/%d)", def.Title, page, totalPages)
	}
	emoji := def.Emoji
	if emoji == "" {
		emoji = "🎵"
	}
	desc := def.Desc
	if desc == "" {
		desc = "Available commands and usage."
	}

	out := formatHelpTreePanel(emoji, panelTitle, desc, def.Items[startIdx:endIdx])
	return out, out, page, totalPages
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
	capHTML := formatHelpTreePanel(
		"🎮",
		"Word Grid & Coin Economy",
		"8x8 word-hunt rounds, Daily Challenges, 1v1 Blitz Duels & coin rewards.",
		[]helpCommandItem{
			{Usage: "/new", Desc: "Start an 8x8 Word Grid round"},
			{Usage: "/grid", Desc: "Re-post the active board image"},
			{Usage: "/hint", Desc: "Unlock a private letter + coordinate hint"},
			{Usage: "/define <word>", Desc: "Look up a Word Grid word definition"},
			{Usage: "/scorecard", Desc: "Show the last completed round scorecard"},
			{Usage: "/endgame", Desc: "Stop the active round (admins/starter)"},
			{Usage: "/wgsettings", Desc: "Configure duration, difficulty, hints & categories"},
			{Usage: "/gridquiet", Desc: "Toggle invalid-guess alerts"},
			{Usage: "/daily", Desc: "Play today's shared Daily Challenge (IST)"},
			{Usage: "/enddaily", Desc: "Pause your active Daily Challenge session"},
			{Usage: "/duel [wager]", Desc: "Challenge a player to a 60s 1v1 Blitz Duel"},
			{Usage: "/accept", Desc: "Accept a pending 1v1 duel challenge"},
			{Usage: "/leaderboard", Desc: "View Group, Global & Daily Top 10"},
			{Usage: "/badges", Desc: "View unlocked badges & progress"},
			{Usage: "/mystats", Desc: "View your personal Word Grid stats"},
			{Usage: "/balance (/coins) · /topcoins", Desc: "Coin wallet & rankings"},
		},
	)
	return capHTML, capHTML
}

func helpWordGridKeyboard(_ string) *td.ReplyMarkupInlineKeyboard {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text:  "ʀᴜʟᴇꜱ",
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_wordgrid_rules")},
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

func buildGamesHelpCard() (captionHTML, richHTML string) {
	capHTML := formatHelpTreePanel(
		"🎮",
		"Games Hub",
		"Choose how you want to play with your group or solo.",
		[]helpCommandItem{
			{Usage: "On Chat Games", Desc: "Play interactive multiplayer games in group chat"},
			{Usage: "On Web Games", Desc: "Interactive Mini App games (coming soon)"},
		},
	)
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
	capHTML := formatHelpTreePanel(
		"💬",
		"On Chat Games",
		"Pick a group game below to view its rules and commands.",
		[]helpCommandItem{
			{Usage: "Word Grid", Desc: "8x8 word-hunt puzzle, daily challenges & 1v1 Duels"},
			{Usage: "Mafia", Desc: "Social deduction with hidden roles & voting"},
		},
	)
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
	capHTML := formatHelpTreePanel(
		"🎭",
		"Mafia (Group Social Deduction)",
		"Secret roles & night actions in DM; discussion & voting in group chat.",
		[]helpCommandItem{
			{Usage: "/mafia", Desc: "Open a new Mafia lobby in the group"},
			{Usage: "/join", Desc: "Join the open Mafia lobby"},
			{Usage: "/leave", Desc: "Leave the active lobby or match"},
			{Usage: "/startgame", Desc: "Start the match early (4+ players)"},
			{Usage: "/status", Desc: "View alive players and current phase"},
			{Usage: "/profile", Desc: "View your Mafia coin balance & buffs"},
			{Usage: "/cancel", Desc: "Cancel the active lobby or match"},
		},
	)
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
	return formatHelpTreePanel(
		"🧩",
		"Word Grid — Rules & Scoring",
		"Find hidden words across all 8 directions before the timer ends.",
		[]helpCommandItem{
			{Usage: "8x8 Grid", Desc: "Words placed horizontally, vertically & diagonally"},
			{Usage: "Scoring", Desc: "Longer & faster finds earn more; bonus words add extra"},
			{Usage: "/hint", Desc: "Max 2 per round for a private starter clue"},
			{Usage: "Anti-Farming", Desc: "2+ active players, min points & cooldown (no easy coins)"},
		},
	)
}

func buildMafiaRulesCard() string {
	return formatHelpTreePanel(
		"🎭",
		"Mafia — Rules & Phases",
		"Outsmart rivals across Night DM actions and Day group trials.",
		[]helpCommandItem{
			{Usage: "Phases", Desc: "Night (DM) -> Morning -> Day -> Vote -> Judgement"},
			{Usage: "16 Roles", Desc: "Town (12), Mafia (Mafia, Don) & Neutral (Maniac, Suicide)"},
			{Usage: "Specials", Desc: "Mayor 2x vote, Journalist compare, Kamikaze drag, Suicide"},
			{Usage: "Settings", Desc: "Buffs, Night Mute, Detective Shoot & Phase Speed in lobby"},
			{Usage: "Rewards", Desc: "4+ player matches award coins to winners when enabled"},
		},
	)
}
