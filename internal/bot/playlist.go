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

	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/stream"
	"github.com/codera1ex/crispy-music/internal/utils"

	td "github.com/AshokShau/gotdbot"
)

func sendPlaylistCard(c *td.Client, chatID int64, text string, markup td.ReplyMarkup) error {
	if markup == nil {
		markup = closeOnlyKeyboard()
	}
	_, err := c.SendMessage(chatID, text, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	return err
}

func resolveUserPlaylist(userID int64, idOrName string) (*store.Playlist, error) {
	query := strings.TrimSpace(idOrName)
	if query == "" {
		return nil, fmt.Errorf("missing playlist identifier")
	}

	if playlist, err := store.Instance.GetPlaylist(query); err == nil && playlist != nil {
		return playlist, nil
	}

	if userID > 0 {
		if playlists, err := store.Instance.GetUserPlaylists(userID); err == nil {
			var match *store.Playlist
			for i := range playlists {
				if strings.EqualFold(strings.TrimSpace(playlists[i].Name), query) {
					if match != nil {
						return nil, fmt.Errorf("multiple playlists match name %q; use playlist ID", query)
					}
					match = &playlists[i]
				}
			}
			if match != nil {
				return match, nil
			}
		}
	}

	return nil, fmt.Errorf("playlist not found")
}

func playlistRoomAndCloseRow(botUsername string, chatID int64) []td.InlineKeyboardButton {
	var row []td.InlineKeyboardButton
	if botUsername != "" {
		row = append(row, td.InlineKeyboardButton{
			Text:  "ᴏᴘᴇɴ ʀᴏᴏᴍ",
			Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s/web?startapp=%d", botUsername, chatID)},
			Style: td.ButtonStylePrimary{},
		})
	}
	row = append(row, td.InlineKeyboardButton{
		Text:  "ᴄʟᴏsᴇ",
		Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
		Style: td.ButtonStyleDanger{},
	})
	return row
}

func myPlaylistsKeyboard(playlists []store.Playlist, userID int64, botUsername string, chatID int64) *td.ReplyMarkupInlineKeyboard {
	var rows [][]td.InlineKeyboardButton

	var currentRow []td.InlineKeyboardButton
	for _, p := range playlists {
		cbData := fmt.Sprintf("playlist_view:%s:%d", p.ID, userID)
		if len(cbData) > 64 {
			continue
		}
		label := strings.TrimSpace(truncate(p.Name, 18))
		if label == "" {
			label = p.ID
		}
		currentRow = append(currentRow, td.InlineKeyboardButton{
			Text:  label,
			Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte(cbData)},
			Style: td.ButtonStyleDefault{},
		})
		if len(currentRow) == 2 {
			rows = append(rows, currentRow)
			currentRow = nil
		}
	}
	if len(currentRow) > 0 {
		rows = append(rows, currentRow)
	}

	rows = append(rows, playlistRoomAndCloseRow(botUsername, chatID))
	return &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

func playlistInfoKeyboard(ownerID int64, botUsername string, chatID int64) *td.ReplyMarkupInlineKeyboard {
	var rows [][]td.InlineKeyboardButton
	if ownerID > 0 {
		rows = append(rows, []td.InlineKeyboardButton{
			{
				Text:  "ʙᴀᴄᴋ",
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte(fmt.Sprintf("playlist_list:%d", ownerID))},
				Style: td.ButtonStylePrimary{},
			},
			{
				Text:  "ᴄʟᴏsᴇ",
				Type:  &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
				Style: td.ButtonStyleDanger{},
			},
		})
		if botUsername != "" {
			rows = append(rows, []td.InlineKeyboardButton{
				{
					Text:  "ᴏᴘᴇɴ ʀᴏᴏᴍ",
					Type:  &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s/web?startapp=%d", botUsername, chatID)},
					Style: td.ButtonStyleDefault{},
				},
			})
		}
		return &td.ReplyMarkupInlineKeyboard{Rows: rows}
	}

	rows = append(rows, playlistRoomAndCloseRow(botUsername, chatID))
	return &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

func buildMyPlaylistsView(c *td.Client, userID, chatID int64) (string, *td.ReplyMarkupInlineKeyboard, error) {
	playlists, err := store.Instance.GetUserPlaylists(userID)
	if err != nil {
		return "", nil, err
	}

	_, botUsername := botIdentity(c)

	if len(playlists) == 0 {
		text := "📁 <b>ʏᴏᴜʀ ᴘʟᴀʏʟɪsᴛs</b> (<code>0/10</code>)\n\n" +
			"<blockquote>You have no saved playlists yet.\n\n" +
			"Create one with <code>/createplaylist My Favorites</code> — it syncs automatically with your Mini App library.</blockquote>"
		return text, &td.ReplyMarkupInlineKeyboard{Rows: [][]td.InlineKeyboardButton{playlistRoomAndCloseRow(botUsername, chatID)}}, nil
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("📁 <b>ʏᴏᴜʀ ᴘʟᴀʏʟɪsᴛs</b> (<code>%d/10</code>)\n\n<blockquote>", len(playlists)))
	for i, p := range playlists {
		if i > 0 {
			b.WriteString("\n\n")
		}
		b.WriteString(fmt.Sprintf(
			"<b>%d.</b> <b>%s</b>\n└ <code>%s</code> · <code>%d</code> track(s)",
			i+1,
			html.EscapeString(p.Name),
			html.EscapeString(p.ID),
			len(p.Songs),
		))
	}
	b.WriteString("</blockquote>\n\nTap a playlist below to inspect its tracks. Syncs automatically with your Mini App library.")

	return b.String(), myPlaylistsKeyboard(playlists, userID, botUsername, chatID), nil
}

func buildPlaylistInfoView(c *td.Client, playlist *store.Playlist, chatID int64) (string, *td.ReplyMarkupInlineKeyboard) {
	ownerName := resolveUserDisplayName(c, playlist.UserID)
	ownerMention := formatUserMention(playlist.UserID, ownerName)
	_, botUsername := botIdentity(c)

	var b strings.Builder
	b.WriteString(fmt.Sprintf("🎵 <b>%s</b>\n\n", html.EscapeString(playlist.Name)))
	b.WriteString("<blockquote>")
	b.WriteString(fmt.Sprintf("✦ <b>ᴘʟᴀʏʟɪsᴛ ɪᴅ :-</b> <code>%s</code>\n", html.EscapeString(playlist.ID)))
	b.WriteString(fmt.Sprintf("✦ <b>ᴏᴡɴᴇʀ :-</b> %s\n", ownerMention))
	b.WriteString(fmt.Sprintf("✦ <b>ᴛʀᴀᴄᴋs :-</b> <code>%d</code>", len(playlist.Songs)))

	if len(playlist.Songs) == 0 {
		b.WriteString("\n\nNo tracks added yet. Use <code>/addtoplaylist " + html.EscapeString(playlist.ID) + " [url]</code>.")
	} else {
		b.WriteString("\n")
		const maxPlaylistMessageLen = 3850
		for i, song := range playlist.Songs {
			title := html.EscapeString(truncate(song.Name, 44))
			if strings.TrimSpace(song.URL) != "" {
				title = fmt.Sprintf("<a href=\"%s\">%s</a>", html.EscapeString(song.URL), title)
			}
			dur := "LIVE"
			if song.Duration > 0 {
				dur = utils.SecToMin(song.Duration)
			}
			entry := fmt.Sprintf("\n<b>%d.</b> %s — <code>%s</code>", i+1, title, dur)
			if b.Len()+len(entry)+64 > maxPlaylistMessageLen {
				b.WriteString(fmt.Sprintf("\n\n...and %d more track(s)", len(playlist.Songs)-i))
				break
			}
			b.WriteString(entry)
		}
	}

	b.WriteString("</blockquote>\n\nSyncs automatically with your Mini App library.")
	return b.String(), playlistInfoKeyboard(playlist.UserID, botUsername, chatID)
}

func playlistCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	if cb == nil {
		return nil
	}
	if !ensureForceSubCB(c, cb) {
		return nil
	}

	data := cb.DataString()
	parts := strings.Split(data, ":")

	switch parts[0] {
	case "playlist_list":
		var ownerID int64
		if len(parts) >= 2 {
			ownerID, _ = strconv.ParseInt(parts[1], 10, 64)
		}
		if ownerID > 0 && cb.SenderUserId != ownerID {
			_ = cb.Answer(c, "Send /myplaylists to browse your own playlists.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if ownerID == 0 {
			ownerID = cb.SenderUserId
		}

		text, markup, err := buildMyPlaylistsView(c, ownerID, cb.ChatId)
		if err != nil {
			_ = cb.Answer(c, "Unable to fetch playlists right now.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Playlists", nil)
		_, _ = cb.EditMessageText(c, text, &td.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
		return nil

	case "playlist_view":
		if len(parts) < 2 {
			_ = cb.Answer(c, "Invalid playlist button.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		playlistID := parts[1]
		if len(parts) >= 3 {
			if ownerID, err := strconv.ParseInt(parts[2], 10, 64); err == nil && ownerID > 0 && cb.SenderUserId != ownerID {
				_ = cb.Answer(c, "Send /playlistinfo "+playlistID+" to view this playlist.", &td.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
		}

		playlist, err := store.Instance.GetPlaylist(playlistID)
		if err != nil || playlist == nil {
			_ = cb.Answer(c, "Playlist not found.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		text, markup := buildPlaylistInfoView(c, playlist, cb.ChatId)
		_ = cb.Answer(c, playlist.Name, nil)
		_, _ = cb.EditMessageText(c, text, &td.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
		return nil

	default:
		_ = cb.Answer(c, "", nil)
		return nil
	}
}

func createPlaylistHandler(c *td.Client, m *td.Message) error {
	if !ensureForceSub(c, m) {
		return td.EndGroups
	}
	deleteCmd(c, m)

	userID := m.SenderID()
	args := strings.TrimSpace(Args(m))
	if args == "" {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"📁 <b>ᴄʀᴇᴀᴛᴇ ᴘʟᴀʏʟɪsᴛ</b>\n\n"+
				"<blockquote>Provide a name to create a playlist synced with the Mini App.\n\n"+
				"• <code>/createplaylist Late Night Mix</code></blockquote>",
			nil,
		)
	}

	userPlaylists, err := store.Instance.GetUserPlaylists(userID)
	if err != nil {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"⚠ <b>ᴘʟᴀʏʟɪsᴛs ᴜɴᴀᴠᴀɪʟᴀʙʟᴇ</b>\n\n<blockquote>Unable to fetch your playlists right now. Please try again later.</blockquote>",
			nil,
		)
	}

	if len(userPlaylists) >= 10 {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"⚠ <b>ᴘʟᴀʏʟɪsᴛ ʟɪᴍɪᴛ ʀᴇᴀᴄʜᴇᴅ</b>\n\n<blockquote>You can store up to <code>10</code> personal playlists. Delete an existing one with <code>/deleteplaylist [id]</code>.</blockquote>",
			nil,
		)
	}

	if len([]rune(args)) > 40 {
		args = string([]rune(args)[:40])
	}

	playlistID, err := store.Instance.CreatePlaylist(args, userID)
	if err != nil {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"✕ <b>ᴄʀᴇᴀᴛɪᴏɴ ꜰᴀɪʟᴇᴅ</b>\n\n<blockquote>Unable to create your playlist right now. Please try again later.</blockquote>",
			nil,
		)
	}

	_, botUsername := botIdentity(c)
	return sendPlaylistCard(
		c,
		m.ChatId,
		fmt.Sprintf(
			"✓ <b>ᴘʟᴀʏʟɪsᴛ ᴄʀᴇᴀᴛᴇᴅ</b>\n\n"+
				"<blockquote>✦ <b>ɴᴀᴍᴇ :-</b> %s\n"+
				"✦ <b>ɪᴅ :-</b> <code>%s</code>\n\n"+
				"Add tracks with <code>/addtoplaylist %s [url]</code>. Syncs automatically with your Mini App library.</blockquote>",
			html.EscapeString(args),
			html.EscapeString(playlistID),
			html.EscapeString(playlistID),
		),
		&td.ReplyMarkupInlineKeyboard{Rows: [][]td.InlineKeyboardButton{playlistRoomAndCloseRow(botUsername, m.ChatId)}},
	)
}

func deletePlaylistHandler(c *td.Client, m *td.Message) error {
	if !ensureForceSub(c, m) {
		return td.EndGroups
	}
	deleteCmd(c, m)

	userID := m.SenderID()
	args := strings.TrimSpace(Args(m))
	if args == "" {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"🗑 <b>ᴅᴇʟᴇᴛᴇ ᴘʟᴀʏʟɪsᴛ</b>\n\n"+
				"<blockquote>Provide a playlist ID or exact name to delete.\n\n"+
				"• <code>/deleteplaylist tgpl_xxxxx</code></blockquote>",
			nil,
		)
	}

	playlist, err := resolveUserPlaylist(userID, args)
	if err != nil {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"✕ <b>ᴘʟᴀʏʟɪsᴛ ɴᴏᴛ ꜰᴏᴜɴᴅ</b>\n\n<blockquote>Check the playlist ID or name with <code>/myplaylists</code> and try again.</blockquote>",
			nil,
		)
	}

	if playlist.UserID != userID {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"⛔ <b>ɴᴏᴛ ʏᴏᴜʀ ᴘʟᴀʏʟɪsᴛ</b>\n\n<blockquote>You can only delete playlists that you created.</blockquote>",
			nil,
		)
	}

	if err = store.Instance.DeletePlaylist(playlist.ID, userID); err != nil {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"✕ <b>ᴅᴇʟᴇᴛᴇ ꜰᴀɪʟᴇᴅ</b>\n\n<blockquote>Unable to delete the playlist right now. Please try again later.</blockquote>",
			nil,
		)
	}

	return sendPlaylistCard(
		c,
		m.ChatId,
		fmt.Sprintf(
			"🗑 <b>ᴘʟᴀʏʟɪsᴛ ᴅᴇʟᴇᴛᴇᴅ</b>\n\n"+
				"<blockquote>✦ <b>ɴᴀᴍᴇ :-</b> %s\n"+
				"✦ <b>ɪᴅ :-</b> <code>%s</code>\n\n"+
				"Removed from your Mini App library automatically.</blockquote>",
			html.EscapeString(playlist.Name),
			html.EscapeString(playlist.ID),
		),
		nil,
	)
}

func addToPlaylistHandler(c *td.Client, m *td.Message) error {
	if !ensureForceSub(c, m) {
		return td.EndGroups
	}
	deleteCmd(c, m)

	userID := m.SenderID()
	args := strings.SplitN(strings.TrimSpace(Args(m)), " ", 2)
	if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"📁 <b>ᴀᴅᴅ ᴛᴏ ᴘʟᴀʏʟɪsᴛ</b>\n\n"+
				"<blockquote>Save a song link directly into your playlist.\n\n"+
				"• <code>/addtoplaylist tgpl_xxxxx https://youtu.be/...</code></blockquote>",
			nil,
		)
	}

	playlistRef := strings.TrimSpace(args[0])
	songURL := strings.TrimSpace(args[1])

	playlist, err := resolveUserPlaylist(userID, playlistRef)
	if err != nil {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"✕ <b>ᴘʟᴀʏʟɪsᴛ ɴᴏᴛ ꜰᴏᴜɴᴅ</b>\n\n<blockquote>Check the playlist ID with <code>/myplaylists</code> and try again.</blockquote>",
			nil,
		)
	}

	if playlist.UserID != userID {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"⛔ <b>ɴᴏᴛ ʏᴏᴜʀ ᴘʟᴀʏʟɪsᴛ</b>\n\n<blockquote>You can only modify playlists that you created.</blockquote>",
			nil,
		)
	}

	wrapper := stream.NewDlWrapper(songURL)
	if !wrapper.IsValid() {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"✕ <b>ᴜɴsᴜᴘᴘᴏʀᴛᴇᴅ ʟɪɴᴋ</b>\n\n<blockquote>Provide a valid YouTube, Spotify, Apple Music, SoundCloud, or JioSaavn link.</blockquote>",
			nil,
		)
	}

	trackInfo, err := wrapper.GetInfo()
	if err != nil {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"⚠ <b>ʟᴏᴏᴋᴜᴘ ꜰᴀɪʟᴇᴅ</b>\n\n<blockquote>Unable to retrieve track information right now. Please try again later.</blockquote>",
			nil,
		)
	}

	if trackInfo.Results == nil || len(trackInfo.Results) == 0 {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"✕ <b>ɴᴏ ᴛʀᴀᴄᴋs ꜰᴏᴜɴᴅ</b>\n\n<blockquote>No playable tracks were found for the provided link.</blockquote>",
			nil,
		)
	}

	song := store.Song{
		URL:      trackInfo.Results[0].Url,
		Name:     trackInfo.Results[0].Title,
		TrackID:  trackInfo.Results[0].Id,
		Duration: trackInfo.Results[0].Duration,
		Platform: trackInfo.Results[0].Platform,
	}

	if err = store.Instance.AddSongToPlaylist(playlist.ID, song, userID); err != nil {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"✕ <b>sᴀᴠᴇ ꜰᴀɪʟᴇᴅ</b>\n\n<blockquote>Unable to add that track to your playlist right now.</blockquote>",
			nil,
		)
	}

	_, botUsername := botIdentity(c)
	return sendPlaylistCard(
		c,
		m.ChatId,
		fmt.Sprintf(
			"✓ <b>ᴛʀᴀᴄᴋ sᴀᴠᴇᴅ</b>\n\n"+
				"<blockquote>✦ <b>ᴛʀᴀᴄᴋ :-</b> %s\n"+
				"✦ <b>ᴘʟᴀʏʟɪsᴛ :-</b> %s\n"+
				"✦ <b>ɪᴅ :-</b> <code>%s</code>\n\n"+
				"Syncs automatically with your Mini App library.</blockquote>",
			html.EscapeString(song.Name),
			html.EscapeString(playlist.Name),
			html.EscapeString(playlist.ID),
		),
		playlistInfoKeyboard(playlist.UserID, botUsername, m.ChatId),
	)
}

func removeFromPlaylistHandler(c *td.Client, m *td.Message) error {
	if !ensureForceSub(c, m) {
		return td.EndGroups
	}
	deleteCmd(c, m)

	userID := m.SenderID()
	args := strings.SplitN(strings.TrimSpace(Args(m)), " ", 2)
	if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"🗑 <b>ʀᴇᴍᴏᴠᴇ ꜰʀᴏᴍ ᴘʟᴀʏʟɪsᴛ</b>\n\n"+
				"<blockquote>Remove a track by its position number or link.\n\n"+
				"• <code>/removefromplaylist tgpl_xxxxx 1</code></blockquote>",
			nil,
		)
	}

	playlistRef := strings.TrimSpace(args[0])
	songIdentifier := strings.TrimSpace(args[1])

	playlist, err := resolveUserPlaylist(userID, playlistRef)
	if err != nil {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"✕ <b>ᴘʟᴀʏʟɪsᴛ ɴᴏᴛ ꜰᴏᴜɴᴅ</b>\n\n<blockquote>Check the playlist ID with <code>/myplaylists</code> and try again.</blockquote>",
			nil,
		)
	}

	if playlist.UserID != userID {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"⛔ <b>ɴᴏᴛ ʏᴏᴜʀ ᴘʟᴀʏʟɪsᴛ</b>\n\n<blockquote>You can only modify playlists that you created.</blockquote>",
			nil,
		)
	}

	songIndex, err := strconv.Atoi(songIdentifier)
	var trackID string
	var removedName string

	if err == nil {
		if songIndex < 1 || songIndex > len(playlist.Songs) {
			return sendPlaylistCard(
				c,
				m.ChatId,
				fmt.Sprintf(
					"⚠ <b>ɪɴᴠᴀʟɪᴅ ᴘᴏsɪᴛɪᴏɴ</b>\n\n<blockquote>Choose a track number between <code>1</code> and <code>%d</code>.</blockquote>",
					len(playlist.Songs),
				),
				nil,
			)
		}
		trackID = playlist.Songs[songIndex-1].TrackID
		removedName = playlist.Songs[songIndex-1].Name
	} else {
		for _, song := range playlist.Songs {
			if song.URL == songIdentifier || song.TrackID == songIdentifier {
				trackID = song.TrackID
				removedName = song.Name
				break
			}
		}
	}

	if trackID == "" {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"✕ <b>ᴛʀᴀᴄᴋ ɴᴏᴛ ꜰᴏᴜɴᴅ</b>\n\n<blockquote>That track was not found inside this playlist.</blockquote>",
			nil,
		)
	}

	if err = store.Instance.RemoveSongFromPlaylist(playlist.ID, trackID, userID); err != nil {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"✕ <b>ʀᴇᴍᴏᴠᴇ ꜰᴀɪʟᴇᴅ</b>\n\n<blockquote>Unable to remove the track right now. Please try again later.</blockquote>",
			nil,
		)
	}

	_, botUsername := botIdentity(c)
	return sendPlaylistCard(
		c,
		m.ChatId,
		fmt.Sprintf(
			"🗑 <b>ᴛʀᴀᴄᴋ ʀᴇᴍᴏᴠᴇᴅ</b>\n\n"+
				"<blockquote>✦ <b>ᴛʀᴀᴄᴋ :-</b> %s\n"+
				"✦ <b>ᴘʟᴀʏʟɪsᴛ :-</b> %s\n"+
				"✦ <b>ɪᴅ :-</b> <code>%s</code>\n\n"+
				"Syncs automatically with your Mini App library.</blockquote>",
			html.EscapeString(removedName),
			html.EscapeString(playlist.Name),
			html.EscapeString(playlist.ID),
		),
		playlistInfoKeyboard(playlist.UserID, botUsername, m.ChatId),
	)
}

func playlistInfoHandler(c *td.Client, m *td.Message) error {
	if !ensureForceSub(c, m) {
		return td.EndGroups
	}
	deleteCmd(c, m)

	args := strings.TrimSpace(Args(m))
	if args == "" {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"🎵 <b>ᴘʟᴀʏʟɪsᴛ ɪɴꜰᴏ</b>\n\n"+
				"<blockquote>View all tracks saved inside a playlist.\n\n"+
				"• <code>/playlistinfo tgpl_xxxxx</code></blockquote>",
			nil,
		)
	}

	playlist, err := resolveUserPlaylist(m.SenderID(), args)
	if err != nil {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"✕ <b>ᴘʟᴀʏʟɪsᴛ ɴᴏᴛ ꜰᴏᴜɴᴅ</b>\n\n<blockquote>Check the playlist ID or exact name with <code>/myplaylists</code>.</blockquote>",
			nil,
		)
	}

	text, markup := buildPlaylistInfoView(c, playlist, m.ChatId)
	return sendPlaylistCard(c, m.ChatId, text, markup)
}

func myPlaylistsHandler(c *td.Client, m *td.Message) error {
	if !ensureForceSub(c, m) {
		return td.EndGroups
	}
	deleteCmd(c, m)

	text, markup, err := buildMyPlaylistsView(c, m.SenderID(), m.ChatId)
	if err != nil {
		return sendPlaylistCard(
			c,
			m.ChatId,
			"⚠ <b>ᴘʟᴀʏʟɪsᴛs ᴜɴᴀᴠᴀɪʟᴀʙʟᴇ</b>\n\n<blockquote>Unable to fetch your playlists right now. Please try again later.</blockquote>",
			nil,
		)
	}

	return sendPlaylistCard(c, m.ChatId, text, markup)
}
