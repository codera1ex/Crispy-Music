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

const helpCommandsPerPage = 20

type helpCommandItem struct {
	Usage   string
	Aliases []string
	Desc    string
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
		Desc:  "Play music, manage the queue, and open the room player.",
		Emoji: "🎵",
		Items: []helpCommandItem{
			{Usage: "/play", Aliases: []string{"/p"}, Desc: "Play or queue a song/link in VC"},
			{Usage: "/fplay", Aliases: []string{"/fp"}, Desc: "Play immediately ahead of queue"},
			{Usage: "/player", Desc: "Open the Mini App room player"},
			{Usage: "/queue", Desc: "View current & upcoming tracks"},
			{Usage: "/ping", Desc: "Check latency, uptime & stats"},
			{Usage: "/privacy", Desc: "Read data & privacy details"},
		},
	},
	"help_admin": {
		Title: "Admin Commands",
		Desc:  "Control room playback, DJs, and group settings.",
		Emoji: "🛡️",
		Items: []helpCommandItem{
			{Usage: "/pause", Desc: "Pause room playback"},
			{Usage: "/resume", Desc: "Resume paused playback"},
			{Usage: "/skip", Desc: "Skip to the next track"},
			{Usage: "/stop", Aliases: []string{"/end"}, Desc: "Stop playback & clear queue"},
			{Usage: "/seek", Desc: "Jump forward in current track"},
			{Usage: "/remove", Desc: "Remove a track by position"},
			{Usage: "/loop", Desc: "Repeat current track (0-10)"},
			{Usage: "/settings", Desc: "Open group playback settings"},
			{Usage: "/auth", Aliases: []string{"/removeauth"}, Desc: "Grant or revoke DJ access"},
			{Usage: "/auths", Desc: "List authorized group DJs"},
			{Usage: "/reload", Desc: "Refresh group admin cache"},
		},
	},
	"help_playlist": {
		Title: "Playlist Commands",
		Desc:  "Create and manage your personal saved playlists.",
		Emoji: "📀",
		Items: []helpCommandItem{
			{Usage: "/createplaylist", Desc: "Create a new personal playlist"},
			{Usage: "/deleteplaylist", Desc: "Delete a saved playlist"},
			{Usage: "/addtoplaylist", Aliases: []string{"/addtoplist"}, Desc: "Save a track to a playlist"},
			{Usage: "/removefromplaylist", Aliases: []string{"/rmplist"}, Desc: "Remove a track from a playlist"},
			{Usage: "/playlistinfo", Aliases: []string{"/plistinfo"}, Desc: "View tracks in a playlist"},
			{Usage: "/myplaylists", Aliases: []string{"/myplist"}, Desc: "List your saved playlists"},
		},
	},
}

func resolveHelpBotName(botName string) string {
	trimmed := strings.TrimSpace(botName)
	if trimmed == "" {
		return "Music Bot"
	}
	return trimmed
}

func formatHelpCommandTokens(usage string, aliases []string) string {
	cmdPart := html.EscapeString(usage)
	if len(aliases) == 0 {
		return cmdPart
	}
	aliasParts := make([]string, 0, len(aliases))
	for _, a := range aliases {
		aliasParts = append(aliasParts, html.EscapeString(a))
	}
	return fmt.Sprintf("%s (%s)", cmdPart, strings.Join(aliasParts, ", "))
}

func formatHelpTreePanel(botName, emoji, panelName, desc string, items []helpCommandItem) string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("%s <b>%s · %s</b>\n\n", emoji, html.EscapeString(resolveHelpBotName(botName)), html.EscapeString(panelName)))
	sb.WriteString(fmt.Sprintf("<i>%s</i>\n\n", html.EscapeString(desc)))
	sb.WriteString("<pre>")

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
		sb.WriteString(fmt.Sprintf(
			"%s %s  %s",
			prefix,
			formatHelpCommandTokens(it.Usage, it.Aliases),
			html.EscapeString(it.Desc),
		))
		if i < len(items)-1 {
			sb.WriteByte('\n')
		}
	}
	sb.WriteString("</pre>")
	return sb.String()
}

func helpMainCaption(botName string) string {
	return formatHelpTreePanel(
		botName,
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

func helpMainRichHTML(botName string) string {
	return helpMainCaption(botName)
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
	if c == nil || chatID == 0 {
		return nil
	}
	botName, _ := botIdentity(c)
	_, err := c.SendMessage(chatID, helpMainCaption(botName), &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           helpMenuKeyboard(),
	})
	return err
}

func renderCategoryPage(botName string, def helpCategoryDef, requestedPage int) (captionHTML, richHTML string, page, totalPages int) {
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

	out := formatHelpTreePanel(botName, emoji, panelTitle, desc, def.Items[startIdx:endIdx])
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
	if c == nil || chatID == 0 || messageID == 0 {
		return nil
	}
	_, textErr := c.EditMessageText(chatID, messageID, captionHTML, &td.EditMessageTextOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	if textErr == nil || strings.Contains(strings.ToLower(textErr.Error()), "not modified") {
		return nil
	}

	richMessage := &td.InputRichMessage{
		Source: &td.RichMessageSourceHtml{
			Text: richHTML,
		},
	}
	_, err := c.EditMessageTextContent(chatID, &td.InputMessageRichMessage{Message: richMessage}, messageID, &td.EditMessageTextContentOpts{
		ReplyMarkup: markup,
	})
	if err == nil || strings.Contains(strings.ToLower(err.Error()), "not modified") {
		return nil
	}

	_, capErr := c.EditMessageCaption(chatID, messageID, captionHTML, &td.EditMessageCaptionOpts{
		ParseMode:   "HTML",
		ReplyMarkup: markup,
	})
	if capErr != nil && strings.Contains(strings.ToLower(capErr.Error()), "not modified") {
		return nil
	}
	return capErr
}

func helpCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	data := cb.DataString()

	if data == "help_noop" {
		_ = cb.Answer(c, "", nil)
		return nil
	}

	if data == "help_all" {
		botName, _ := botIdentity(c)
		_ = cb.Answer(c, "Commands", nil)
		isTextMsg := false
		if msg, getErr := c.GetMessage(cb.ChatId, cb.MessageId); getErr == nil && msg != nil {
			_, isTextMsg = msg.Content.(*td.MessageText)
		}
		if isTextMsg {
			_ = editHelpCard(c, cb.ChatId, cb.MessageId, helpMainRichHTML(botName), helpMainCaption(botName), helpMenuKeyboard())
			return nil
		}
		_ = c.DeleteMessages(cb.ChatId, []int64{cb.MessageId}, &td.DeleteMessagesOpts{Revoke: true})
		_ = sendHelpMainMenu(c, cb.ChatId)
		return nil
	}

	if data == "help_back" {
		_ = cb.Answer(c, "Home", nil)
		botName, botUsername := botIdentity(c)
		userID, userName := callbackUserDisplay(c, cb.SenderUserId)
		banner := nextStartBanner()
		_ = c.DeleteMessages(cb.ChatId, []int64{cb.MessageId}, &td.DeleteMessagesOpts{Revoke: true})
		_ = sendStartBannerMessage(
			c,
			cb.ChatId,
			banner,
			buildPrivateStartCaption(botName, userID, userName),
			buildPrivateStartRichHTML(banner, botName, userID, userName),
			startKeyboard(botUsername),
		)
		return nil
	}

	key, requestedPage := parseHelpCategoryPayload(data)
	botName, _ := botIdentity(c)

	if key == "help_sys" {
		if !isDevUserID(cb.SenderUserId) {
			_ = cb.Answer(c, "Owner & developers only.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		captionHTML, kb := buildAdminCmdsCard(botName, requestedPage)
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
		captionHTML, richHTML, page, totalPages := renderCategoryPage(botName, def, requestedPage)
		_, botUsername := botIdentity(c)
		_ = cb.Answer(c, fmt.Sprintf("Page %d/%d", page, totalPages), nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, richHTML, captionHTML, helpGroupCategoryKeyboard(key, page, totalPages, botUsername))
		return nil
	}

	if key == "help_games" || key == "help_games_chat" {
		capHTML, richHTML := buildGamesHelpCard(botName)
		_ = cb.Answer(c, "Games", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, richHTML, capHTML, helpGamesKeyboard())
		return nil
	}

	if key == "help_mafia" {
		capHTML, richHTML := buildMafiaHelpCard(botName)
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
		rulesHTML := buildMafiaRulesCard(botName)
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

	if key == "help_wordgrid_rules" || key == "help_wg_rules" {
		rulesHTML := buildWordGridHelpRulesCard(botName)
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
		capHTML, richHTML := buildWordGridHelpCard(botName)
		_ = cb.Answer(c, "Word Grid", nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, richHTML, capHTML, helpWordGridKeyboard(botUsername))
		return nil
	}

	if def, ok := helpCategories[key]; ok {
		captionHTML, richHTML, page, totalPages := renderCategoryPage(botName, def, requestedPage)
		_ = cb.Answer(c, def.Title, nil)
		_ = editHelpCard(c, cb.ChatId, cb.MessageId, richHTML, captionHTML, helpCategoryKeyboard(key, page, totalPages, false))
		return nil
	}

	_ = cb.Answer(c, "Unknown help category.", nil)
	return nil
}

func buildWordGridHelpCard(botName string) (captionHTML, richHTML string) {
	capHTML := formatHelpTreePanel(
		botName,
		"🎮",
		"Word Grid & Coin Economy",
		"8x8 word-hunt rounds, Daily Challenges, 1v1 Duels & coins.",
		[]helpCommandItem{
			{Usage: "/new", Desc: "Start an 8x8 Word Grid round"},
			{Usage: "/grid", Desc: "Re-post active board image"},
			{Usage: "/hint", Desc: "Private letter + cell hint"},
			{Usage: "/define", Desc: "Look up word definition"},
			{Usage: "/scorecard", Desc: "Last completed scorecard"},
			{Usage: "/endgame", Desc: "Stop active round (admin)"},
			{Usage: "/wgsettings", Desc: "Duration, difficulty & topics"},
			{Usage: "/gridquiet", Aliases: []string{"/wgquiet"}, Desc: "Toggle invalid alerts"},
			{Usage: "/daily", Desc: "Shared Daily Challenge (IST)"},
			{Usage: "/enddaily", Desc: "Pause Daily session"},
			{Usage: "/duel", Desc: "Challenge to 1v1 Blitz Duel"},
			{Usage: "/accept", Desc: "Accept pending duel"},
			{Usage: "/leaderboard", Aliases: []string{"/top"}, Desc: "Group, Global & Daily Top 10"},
			{Usage: "/badges", Desc: "Unlocked badges & progress"},
			{Usage: "/mystats", Desc: "Personal Word Grid stats"},
			{Usage: "/balance", Aliases: []string{"/coins", "/wallet"}, Desc: "Coin wallet"},
			{Usage: "/topcoins", Aliases: []string{"/rich"}, Desc: "Coin rankings"},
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
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_games")},
					Style: td.ButtonStylePrimary{},
				},
			},
		},
	}
}

func buildGamesHelpCard(botName string) (captionHTML, richHTML string) {
	capHTML := formatHelpTreePanel(
		botName,
		"🎮",
		"Games",
		"Pick a group game below to view its rules and commands.",
		[]helpCommandItem{
			{Usage: "Word Grid", Desc: "8x8 word-hunt puzzle, daily challenges & 1v1 Duels"},
			{Usage: "Mafia", Desc: "Social deduction with hidden roles & voting"},
		},
	)
	return capHTML, capHTML
}

func helpGamesKeyboard() *td.ReplyMarkupInlineKeyboard {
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
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_all")},
					Style: td.ButtonStylePrimary{},
				},
			},
		},
	}
}

func buildMafiaHelpCard(botName string) (captionHTML, richHTML string) {
	capHTML := formatHelpTreePanel(
		botName,
		"🎭",
		"Mafia (Group Social Deduction)",
		"Secret roles & night actions in DM; discussion & voting in group chat.",
		[]helpCommandItem{
			{Usage: "/mafia", Desc: "Open a new Mafia lobby in group"},
			{Usage: "/join", Desc: "Join the open Mafia lobby"},
			{Usage: "/leave", Desc: "Leave the active lobby or match"},
			{Usage: "/startgame", Desc: "Start match early (4+ players)"},
			{Usage: "/status", Desc: "View alive players & phase"},
			{Usage: "/profile", Desc: "View Mafia coin balance & buffs"},
			{Usage: "/cancel", Desc: "Cancel active lobby or match"},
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
					Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("help_games")},
					Style: td.ButtonStylePrimary{},
				},
			},
		},
	}
}

func buildWordGridHelpRulesCard(botName string) string {
	return formatHelpTreePanel(
		botName,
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

func buildMafiaRulesCard(botName string) string {
	return formatHelpTreePanel(
		botName,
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
