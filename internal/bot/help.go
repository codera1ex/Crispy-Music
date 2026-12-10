/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/utils"
	"fmt"
	"html"
	"strings"

	td "github.com/AshokShau/gotdbot"
)

func helpMenuKeyboard() *td.ReplyMarkupInlineKeyboard {
	userBtn := utils.UserBtn
	userBtn.Text = "🎵 Listeners"
	adminBtn := utils.AdminBtn
	adminBtn.Text = "🛡 Admins"
	ownerBtn := utils.OwnerBtn
	ownerBtn.Text = "👑 Owner"
	playlistBtn := utils.PlaylistBtn
	playlistBtn.Text = "📁 Playlists"
	devsBtn := utils.DevsBtn
	devsBtn.Text = "⚙ Devs"

	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{userBtn, adminBtn, ownerBtn},
			{playlistBtn, devsBtn},
			{utils.HomeBtn, utils.CloseBtn},
		},
	}
}

func helpBackKeyboard() *td.ReplyMarkupInlineKeyboard {
	backBtn := utils.HelpBtn
	backBtn.Text = "← Back"
	backBtn.Style = td.ButtonStylePrimary{}

	homeBtn := utils.HomeBtn
	homeBtn.Style = td.ButtonStyleDefault{}

	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{backBtn, homeBtn},
			{utils.CloseBtn},
		},
	}
}

func getHelpCategories() map[string]struct {
	Title   string
	Content string
	Markup  *td.ReplyMarkupInlineKeyboard
} {
	back := helpBackKeyboard()
	return map[string]struct {
		Title   string
		Content string
		Markup  *td.ReplyMarkupInlineKeyboard
	}{
		"help_user": {
			Title: "🎵 Listener Commands",
			Content: `<p>• <code>/play &lt;song&gt;</code> — Play or queue a track<br/>` +
				`• <code>/fplay &lt;song&gt;</code> — Play immediately next<br/>` +
				`• <code>/player</code> — Open the Mini App player<br/>` +
				`• <code>/queue</code> — View current &amp; upcoming tracks<br/>` +
				`• <code>/ping</code> — Check bot latency &amp; uptime<br/>` +
				`• <code>/privacy</code> — Data use &amp; privacy details</p>`,
			Markup: back,
		},
		"help_admin": {
			Title: "🛡 Admin Commands",
			Content: `<p>• <code>/pause</code> — Pause room playback<br/>` +
				`• <code>/resume</code> — Resume paused playback<br/>` +
				`• <code>/skip</code> — Skip to the next track<br/>` +
				`• <code>/stop</code> — Stop playback &amp; clear room<br/>` +
				`• <code>/seek &lt;sec&gt;</code> — Jump forward in track<br/>` +
				`• <code>/remove &lt;pos&gt;</code> — Remove a queued track<br/>` +
				`• <code>/loop &lt;0-10&gt;</code> — Repeat current track<br/>` +
				`• <code>/auth</code> / <code>/unauth</code> — Manage DJ rights<br/>` +
				`• <code>/authlist</code> — List authorized DJs<br/>` +
				`• <code>/reload</code> — Refresh admin cache</p>`,
			Markup: back,
		},
		"help_devs": {
			Title: "⚙ Developer Commands",
			Content: `<p>• <code>/stats</code> — Runtime, CPU, memory &amp; DB stats<br/>` +
				`• <code>/av</code> — View active voice rooms<br/>` +
				`• <code>/logger</code> — Toggle event logging</p>`,
			Markup: back,
		},
		"help_owner": {
			Title: "👑 Owner Commands",
			Content: `<p>• <code>/settings</code> — Configure play rights, auto-clean &amp; room chat</p>`,
			Markup: back,
		},
		"help_playlist": {
			Title: "📁 Playlist Commands",
			Content: `<p>• <code>/createplaylist &lt;name&gt;</code> — Create a playlist<br/>` +
				`• <code>/deleteplaylist &lt;id&gt;</code> — Delete a playlist<br/>` +
				`• <code>/addtoplaylist &lt;id&gt; &lt;url&gt;</code> — Save a track<br/>` +
				`• <code>/removefromplaylist &lt;id&gt; &lt;n&gt;</code> — Remove a track<br/>` +
				`• <code>/playlistinfo &lt;id&gt;</code> — View playlist tracks<br/>` +
				`• <code>/myplaylists</code> — List your playlists</p>`,
			Markup: back,
		},
	}
}

func helpCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	data := cb.DataString()

	helpCategories := getHelpCategories()

	if strings.Contains(data, "help_all") {
		_ = cb.Answer(c, "Commands", nil)
		botName := html.EscapeString(c.Me().FirstName)
		if botName == "" {
			botName = "Crispy Music"
		}
		response := fmt.Sprintf(
			"<h3>📖 %s · Command Guide</h3>\n<p>Browse commands by category below.<br/>Tap any section to view usage &amp; controls.</p>",
			botName,
		)

		richMessage := &td.InputRichMessage{
			Source: &td.RichMessageSourceHtml{
				Text: response,
			},
		}
		_, _ = c.EditMessageTextContent(cb.ChatId, &td.InputMessageRichMessage{Message: richMessage}, cb.MessageId, &td.EditMessageTextContentOpts{ReplyMarkup: helpMenuKeyboard()})
		return nil
	}

	if strings.Contains(data, "help_back") {
		_ = cb.Answer(c, "Home", nil)
		botName := html.EscapeString(c.Me().FirstName)
		if botName == "" {
			botName = "Crispy Music"
		}

		response := fmt.Sprintf(
			"<img src=\"%s\"/>\n"+
				"<h3>🎵 %s</h3>\n"+
				"<p>Stream synchronized music &amp; live voice rooms together in Telegram.</p>\n"+
				"<p><b>Quick Start:</b> Add me to a group &amp; send <code>/play &lt;song&gt;</code></p>",
			html.EscapeString(config.StartImg),
			botName,
		)

		richMessage := &td.InputRichMessage{
			Source: &td.RichMessageSourceHtml{
				Text: response,
			},
		}
		_, _ = c.EditMessageTextContent(cb.ChatId, &td.InputMessageRichMessage{Message: richMessage}, cb.MessageId, &td.EditMessageTextContentOpts{ReplyMarkup: startKeyboard(c.Me().Usernames.EditableUsername)})
		return nil
	}

	if category, ok := helpCategories[data]; ok {
		_ = cb.Answer(c, category.Title, nil)
		response := fmt.Sprintf("<h3>%s</h3>\n%s", category.Title, category.Content)
		richMessage := &td.InputRichMessage{
			Source: &td.RichMessageSourceHtml{
				Text: response,
			},
		}
		_, _ = c.EditMessageTextContent(cb.ChatId, &td.InputMessageRichMessage{Message: richMessage}, cb.MessageId, &td.EditMessageTextContentOpts{ReplyMarkup: category.Markup})
		return nil
	}

	_ = cb.Answer(c, "Unknown help category.", nil)
	return nil
}
