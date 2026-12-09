/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"
	"fmt"
	"html"
	"strings"

	td "github.com/AshokShau/gotdbot"
)

func playCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	data := cb.DataString()
	if strings.Contains(data, "play_close") {
		_ = cb.Answer(c, "Closing...", &td.CallbackAnswerOpts{ShowAlert: false})
		_ = c.DeleteMessages(cb.ChatId, []int64{cb.MessageId}, &td.DeleteMessagesOpts{Revoke: true})
		return nil
	}

	if !adminModeCB(c, cb) {
		return td.EndGroups
	}

	chatID := cb.ChatId
	user, err := c.GetUser(cb.SenderUserId)
	if err != nil {
		user = &td.User{FirstName: "Unknown", Id: cb.SenderUserId}
	}
	if strings.Contains(data, "play_stop") {
		web.StopPlayback(c, chatID)
		msg := fmt.Sprintf("⏹ <b>Session Ended</b> · <code>STOPPED</code>\n────────────────────\n👤 <b>Stopped by</b> · %s", html.EscapeString(user.FirstName))
		_ = cb.Answer(c, "Playback stopped.", nil)
		_, err = cb.EditMessageText(c, msg, &td.EditMessageTextOpts{ReplyMarkup: web.WebAppControlButtons("", c.Me().Usernames.EditableUsername, chatID), ParseMode: "HTML", DisableWebPagePreview: true})
		return err
	}

	if !room.ChatCache.IsActive(chatID) {
		text := "▸ <b>Room Idle</b> · <code>IDLE</code>\n────────────────────\nNo active track is currently playing."
		_ = cb.Answer(c, "No active playback.", &td.CallbackAnswerOpts{ShowAlert: false})
		_, _ = cb.EditMessageText(c, text, &td.EditMessageTextOpts{ReplyMarkup: web.WebAppControlButtons("", c.Me().Usernames.EditableUsername, chatID), ParseMode: "HTML", DisableWebPagePreview: true})
		return nil
	}

	currentTrack := room.ChatCache.GetPlayingTrack(chatID)
	if currentTrack == nil {
		_ = cb.Answer(c, "No active playback.", nil)
		_, _ = cb.EditMessageText(c, "▸ <b>Room Idle</b> · <code>IDLE</code>\n────────────────────\nNo active track is currently playing.", &td.EditMessageTextOpts{ReplyMarkup: web.WebAppControlButtons("", c.Me().Usernames.EditableUsername, chatID), ParseMode: "HTML", DisableWebPagePreview: true})
		return nil
	}

	buildTrackMessage := func(status, badge, emoji string) string {
		escUser := html.EscapeString(currentTrack.User)
		title := html.EscapeString(currentTrack.Name)
		if strings.TrimSpace(currentTrack.URL) != "" {
			title = fmt.Sprintf("<a href='%s'>%s</a>", html.EscapeString(currentTrack.URL), title)
		}
		durTag := "LIVE"
		if currentTrack.Duration > 0 {
			durTag = utils.SecToMin(currentTrack.Duration)
		}
		return fmt.Sprintf("%s <b>%s</b> · <code>%s</code>\n────────────────────\n🎵 %s\n⏱ <b>Duration</b> · <code>%s</code>\n👤 <b>Requested by</b> · %s",
			emoji, status, badge,
			title,
			durTag,
			escUser,
		)
	}

	switch {
	case strings.Contains(data, "play_skip"):
		if err = web.PlayNext(c, chatID); err != nil {
			_ = cb.Answer(c, "Unable to skip track.", nil)
			_, _ = cb.EditMessageText(c, "⚠ Unable to skip the current track.", &td.EditMessageTextOpts{ReplyMarkup: web.WebAppControlButtons("", c.Me().Usernames.EditableUsername, chatID), ParseMode: "HTML", DisableWebPagePreview: true})
			return nil
		}

		_ = cb.Answer(c, "Skipped.", nil)
		_ = c.DeleteMessages(chatID, []int64{cb.MessageId}, &td.DeleteMessagesOpts{Revoke: true})
		return nil

	case strings.Contains(data, "play_pause"):
		if _, err = web.Manager.Pause(c, chatID); err != nil {
			_ = cb.Answer(c, "Unable to pause.", nil)
			_, _ = cb.EditMessageText(c, "⚠ Unable to pause playback.", &td.EditMessageTextOpts{ReplyMarkup: web.WebAppControlButtons("", c.Me().Usernames.EditableUsername, chatID), ParseMode: "HTML", DisableWebPagePreview: true})
			return nil
		}

		_ = cb.Answer(c, "Paused.", nil)
		text := buildTrackMessage("Playback Paused", "PAUSED", "⏸") + fmt.Sprintf("\n⏸ <b>Paused by</b> · %s", html.EscapeString(user.FirstName))
		markup := web.WebAppControlButtons("pause", c.Me().Usernames.EditableUsername, chatID)
		_, _ = cb.EditMessageText(c, text, &td.EditMessageTextOpts{ReplyMarkup: markup, ParseMode: "HTML", DisableWebPagePreview: true})
		return nil

	case strings.Contains(data, "play_resume"):
		if _, err = web.Manager.Resume(c, chatID); err != nil {
			_ = cb.Answer(c, "Unable to resume.", &td.CallbackAnswerOpts{ShowAlert: false})
			_, _ = cb.EditMessageText(c, "⚠ Unable to resume playback.", &td.EditMessageTextOpts{ReplyMarkup: web.WebAppControlButtons("pause", c.Me().Usernames.EditableUsername, chatID), ParseMode: "HTML", DisableWebPagePreview: true})
			return nil
		}
		_ = cb.Answer(c, "Resumed.", &td.CallbackAnswerOpts{ShowAlert: false})
		text := buildTrackMessage("Now Playing", "PLAYING", "▸") + fmt.Sprintf("\n▶ <b>Resumed by</b> · %s", html.EscapeString(user.FirstName))
		markup := web.WebAppControlButtons("resume", c.Me().Usernames.EditableUsername, chatID)
		_, _ = cb.EditMessageText(c, text, &td.EditMessageTextOpts{ReplyMarkup: markup, ParseMode: "HTML", DisableWebPagePreview: true})
		return nil

	case strings.Contains(data, "play_add_to_list"):
		playlists, err := store.Instance.GetUserPlaylists(cb.SenderUserId)
		if err != nil {
			_ = cb.Answer(c, "Unable to fetch playlists.", nil)
			return nil
		}

		var playlistID string
		if len(playlists) == 0 {
			playlistID, err = store.Instance.CreatePlaylist("Crispy Favorites", cb.SenderUserId)
			if err != nil {
				_ = cb.Answer(c, "Unable to create playlist.", &td.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
		} else {
			playlistID = playlists[0].ID
		}

		song := store.Song{
			URL:      currentTrack.URL,
			Name:     currentTrack.Name,
			TrackID:  currentTrack.TrackID,
			Duration: currentTrack.Duration,
			Platform: currentTrack.Platform,
		}

		err = store.Instance.AddSongToPlaylist(playlistID, song, cb.SenderUserId)
		if err != nil {
			_ = cb.Answer(c, "Unable to add track to playlist.", nil)
			return nil
		}

		playlist, err := store.Instance.GetPlaylist(playlistID)
		if err != nil {
			_ = cb.Answer(c, "Playlist not found.", nil)
			return nil
		}

		_ = cb.Answer(c, fmt.Sprintf("Track \"%s\" added to playlist \"%s\".", song.Name, playlist.Name), nil)
		return nil

	case strings.HasPrefix(data, "play_now_"):
		moved := false
		for _, track := range room.ChatCache.GetQueue(chatID) {
			if track != nil && utils.PlayNowCallbackData(track.TrackID) == data {
				moved = room.ChatCache.MoveTrackToFront(chatID, track.TrackID)
				break
			}
		}
		if !moved {
			_ = cb.Answer(c, "Track not found in queue.", nil)
			return nil
		}

		if err = web.PlayNext(c, chatID); err != nil {
			_ = cb.Answer(c, "Unable to play the track.", nil)
			return nil
		}

		_ = cb.Answer(c, "Playing now.", nil)
		_ = c.DeleteMessages(chatID, []int64{cb.MessageId}, &td.DeleteMessagesOpts{Revoke: true})
		return nil
	}

	text := buildTrackMessage("Now Playing", "PLAYING", "▸")
	_, _ = cb.EditMessageText(c, text, &td.EditMessageTextOpts{ReplyMarkup: web.WebAppControlButtons("resume", c.Me().Usernames.EditableUsername, chatID), ParseMode: "HTML", DisableWebPagePreview: true})
	return nil
}
