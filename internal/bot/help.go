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

func helpBackKeyboard() *td.ReplyMarkupInlineKeyboard {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{utils.HelpBtn, utils.HomeBtn},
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
			Title: "Listener Commands",
			Content: `<table bordered striped>
  <tr><th>Command</th><th>Action</th></tr>
  <tr><td><code>/play [query]</code></td><td>Play or queue a song or link.</td></tr>
  <tr><td><code>/fplay [query]</code></td><td>Play immediately ahead of the queue.</td></tr>
  <tr><td><code>/player</code></td><td>Open the Web Player room.</td></tr>
  <tr><td><code>/queue</code></td><td>View current &amp; upcoming tracks.</td></tr>
  <tr><td><code>/ping</code></td><td>Check latency and uptime.</td></tr>
  <tr><td><code>/privacy</code></td><td>Data use &amp; privacy details.</td></tr>
</table>`,
			Markup: back,
		},
		"help_admin": {
			Title: "Admin Commands",
			Content: `<table bordered striped>
  <tr><th>Command</th><th>Action</th></tr>
  <tr><td><code>/pause</code> · <code>/resume</code></td><td>Pause or resume room playback.</td></tr>
  <tr><td><code>/skip</code> · <code>/stop</code></td><td>Skip track or stop the session.</td></tr>
  <tr><td><code>/seek [sec]</code></td><td>Jump forward in the track.</td></tr>
  <tr><td><code>/remove [idx]</code></td><td>Remove a queued track.</td></tr>
  <tr><td><code>/loop [0-10]</code></td><td>Repeat the current track.</td></tr>
  <tr><td><code>/auth</code> · <code>/unauth</code></td><td>Grant or revoke DJ rights.</td></tr>
  <tr><td><code>/authlist</code> · <code>/reload</code></td><td>List DJs or refresh admins.</td></tr>
</table>`,
			Markup: back,
		},
		"help_devs": {
			Title: "Developer Commands",
			Content: `<table bordered striped>
  <tr><th>Command</th><th>Action</th></tr>
  <tr><td><code>/stats</code></td><td>Runtime, CPU, memory &amp; DB stats.</td></tr>
  <tr><td><code>/av</code></td><td>List active rooms.</td></tr>
  <tr><td><code>/logger</code></td><td>Toggle startup &amp; error logging.</td></tr>
</table>`,
			Markup: back,
		},
		"help_owner": {
			Title: "Owner Commands",
			Content: `<table bordered striped>
  <tr><th>Command</th><th>Action</th></tr>
  <tr><td><code>/settings</code></td><td>Configure play rights, auto-clean &amp; chat.</td></tr>
</table>`,
			Markup: back,
		},
		"help_playlist": {
			Title: "Playlist Commands",
			Content: `<table bordered striped>
  <tr><th>Command</th><th>Action</th></tr>
  <tr><td><code>/createplaylist [name]</code></td><td>Create a personal playlist.</td></tr>
  <tr><td><code>/deleteplaylist [id]</code></td><td>Delete a playlist.</td></tr>
  <tr><td><code>/addtoplaylist [id] [url]</code></td><td>Save a track to a playlist.</td></tr>
  <tr><td><code>/removefromplaylist [id] [n]</code></td><td>Remove a saved track.</td></tr>
  <tr><td><code>/playlistinfo [id]</code></td><td>View tracks in a playlist.</td></tr>
  <tr><td><code>/myplaylists</code></td><td>List all your playlists.</td></tr>
</table>`,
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
			"<h3>◈ %s · Commands</h3>\n<p>Choose a category below.</p>",
			botName,
		)

		richMessage := &td.InputRichMessage{
			Source: &td.RichMessageSourceHtml{
				Text: response,
			},
		}
		_, _ = c.EditMessageTextContent(cb.ChatId, &td.InputMessageRichMessage{Message: richMessage}, cb.MessageId, &td.EditMessageTextContentOpts{ReplyMarkup: utils.HelpMenuKeyboard()})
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
				"<h3>%s</h3>\n"+
				"<p>Synchronized music rooms &amp; live voice chat right inside Telegram.<br/>Add to a group and send <code>/play</code>.</p>",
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
		response := fmt.Sprintf("<h3>◈ %s</h3>\n%s", category.Title, category.Content)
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
