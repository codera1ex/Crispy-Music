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

func getHelpCategories() map[string]struct {
	Title   string
	Content string
	Markup  *td.ReplyMarkupInlineKeyboard
} {
	return map[string]struct {
		Title   string
		Content string
		Markup  *td.ReplyMarkupInlineKeyboard
	}{
		"help_user": {
			Title: "User Commands",
			Content: `<p>Commands available to all members of the chat.</p>

<details open>
  <summary>Playback</summary>
  <table bordered striped>
    <tr><th>Command</th><th>Description</th></tr>
    <tr><td><code>/play [song]</code></td><td>Play music from YouTube, Spotify, SoundCloud, and other supported platforms via the Web Player.</td></tr>
    <tr><td><code>/fplay [song]</code></td><td>Play a track immediately, skipping the current queue.</td></tr>
    <tr><td><code>/player</code></td><td>Open the interactive Web Player lounge.</td></tr>
  </table>
</details>

<details>
  <summary>General</summary>
  <table bordered striped>
    <tr><th>Command</th><th>Description</th></tr>
    <tr><td><code>/start</code></td><td>Start the bot or verify that it is online.</td></tr>
    <tr><td><code>/help</code></td><td>Open the interactive help menu.</td></tr>
    <tr><td><code>/ping</code></td><td>Display the bot's response time and system information.</td></tr>
    <tr><td><code>/privacy</code></td><td>Read how the bot and player use data, and how to request deletion.</td></tr>
    <tr><td><code>/queue</code></td><td>Display the current playback queue.</td></tr>
  </table>
</details>`,
			Markup: utils.BackHelpMenuKeyboard(),
		},
		"help_admin": {
			Title: "Admin Commands",
			Content: `<p>Commands available to chat administrators and authorized users.</p>

<details open>
  <summary>Playback Control</summary>
  <table bordered striped>
    <tr><th>Command</th><th>Description</th></tr>
    <tr><td><code>/skip</code></td><td>Skip the currently playing track.</td></tr>
    <tr><td><code>/pause</code></td><td>Pause playback.</td></tr>
    <tr><td><code>/resume</code></td><td>Resume playback.</td></tr>
    <tr><td><code>/seek [seconds]</code></td><td>Jump to a specific position in the current track.</td></tr>
    <tr><td><code>/stop</code></td><td>Stop playback and clear the room state.</td></tr>
    <tr><td><code>/mute</code></td><td>Mute guidance message for Web Player.</td></tr>
    <tr><td><code>/unmute</code></td><td>Unmute guidance message for Web Player.</td></tr>
  </table>
</details>

<details>
  <summary>Queue & Access</summary>
  <table bordered striped>
    <tr><th>Command</th><th>Description</th></tr>
    <tr><td><code>/remove [index]</code></td><td>Remove a track from the queue by its position.</td></tr>
    <tr><td><code>/loop [0-10]</code></td><td>Repeat the current track the specified number of times.</td></tr>
    <tr><td><code>/auth</code></td><td>Authorize a user to use administrator commands.</td></tr>
    <tr><td><code>/unauth</code></td><td>Remove a user's authorization.</td></tr>
    <tr><td><code>/authlist</code></td><td>Show all authorized users in the current chat.</td></tr>
    <tr><td><code>/reload</code></td><td>Refresh administrator cache.</td></tr>
  </table>
</details>`,
			Markup: utils.BackHelpMenuKeyboard(),
		},
		"help_devs": {
			Title: "Developer Commands",
			Content: `<p>Commands intended for bot developers and maintainers.</p>

<details open>
  <summary>System</summary>
  <table bordered striped>
    <tr><th>Command</th><th>Description</th></tr>
    <tr><td><code>/stats</code></td><td>Display bot, hosting, and database statistics.</td></tr>
    <tr><td><code>/av</code></td><td>View active voice and video chats.</td></tr>
    <tr><td><code>/logger</code></td><td>View the current logging configuration.</td></tr>
  </table>
</details>`,
			Markup: utils.BackHelpMenuKeyboard(),
		},
		"help_owner": {
			Title: "Chat Owner Commands",
			Content: `<p>Configuration options available to the chat owner.</p>

<details open>
  <summary>Chat Settings</summary>
  <table bordered striped>
    <tr><th>Command</th><th>Description</th></tr>
    <tr><td><code>/settings</code></td><td>Manage chat settings, including play mode, administrator mode, command auto-delete, and language preferences.</td></tr>
  </table>
</details>`,
			Markup: utils.BackHelpMenuKeyboard(),
		},
		"help_playlist": {
			Title: "Playlist Commands",
			Content: `<p>Create, organize, and manage your personal playlists.</p>

<details open>
  <summary>Playlist Management</summary>
  <table bordered striped>
    <tr><th>Command</th><th>Description</th></tr>
    <tr><td><code>/createplaylist</code></td><td>Create a new playlist.</td></tr>
    <tr><td><code>/deleteplaylist</code></td><td>Delete one of your playlists.</td></tr>
    <tr><td><code>/addtoplaylist</code></td><td>Add a track to a playlist.</td></tr>
    <tr><td><code>/removefromplaylist</code></td><td>Remove a track from a playlist.</td></tr>
    <tr><td><code>/playlistinfo</code></td><td>Display information about a playlist.</td></tr>
    <tr><td><code>/myplaylists</code></td><td>List all of your playlists.</td></tr>
  </table>
</details>`,
			Markup: utils.BackHelpMenuKeyboard(),
		},
	}
}

func helpCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	data := cb.DataString()

	user, err := c.GetUser(cb.SenderUserId)
	if err != nil {
		user = &td.User{FirstName: "User", Id: cb.SenderUserId}
	}

	helpCategories := getHelpCategories()

	if strings.Contains(data, "help_all") {
		_ = cb.Answer(c, "Commands", nil)
		botName := html.EscapeString(c.Me().FirstName)
		if botName == "" {
			botName = "Crispy Music"
		}
		response := fmt.Sprintf(
			"<h3>◈ %s · Command Guide</h3>\n"+
				"<p>Welcome, <b>%s</b>. Pick a category below to view available commands and permissions.</p>\n"+
				"<p><b>Sources:</b> <code>YouTube</code> · <code>Spotify</code> · <code>Apple Music</code> · <code>SoundCloud</code> · <code>Telegram Audio</code></p>",
			botName,
			html.EscapeString(user.FirstName),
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
				"<h3>Welcome, %s</h3>\n"+
				"<p><b>%s</b> delivers ultra-synchronized Web Player rooms and live voice chat right inside Telegram.</p>\n"+
				"<p><b>Sources:</b> <code>YouTube</code> · <code>Spotify</code> · <code>Apple Music</code> · <code>SoundCloud</code> · <code>Deezer</code></p>\n"+
				"<p>Add the bot to a group, send <code>/play</code>, and open the Mini App room.</p>",
			html.EscapeString(config.StartImg),
			html.EscapeString(user.FirstName),
			botName,
		)

		richMessage := &td.InputRichMessage{
			Source: &td.RichMessageSourceHtml{
				Text: response,
			},
		}
		_, _ = c.EditMessageTextContent(cb.ChatId, &td.InputMessageRichMessage{Message: richMessage}, cb.MessageId, &td.EditMessageTextContentOpts{ReplyMarkup: utils.AddMeMarkup(c.Me().Usernames.EditableUsername)})
		return nil
	}

	if category, ok := helpCategories[data]; ok {
		_ = cb.Answer(c, category.Title, nil)
		response := fmt.Sprintf("<h3>%s</h3>\n\n%s\n\n<i>Use the buttons below to go back.</i>", category.Title, category.Content)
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
