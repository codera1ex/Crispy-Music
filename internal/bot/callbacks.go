/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"strings"

	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"

	td "github.com/AshokShau/gotdbot"
)

func playCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	data := cb.DataString()
	if strings.Contains(data, "play_close") {
		_ = cb.Answer(c, "Closing...", &td.CallbackAnswerOpts{ShowAlert: false})
		cancelPlayingTickerForMessage(cb.ChatId, cb.MessageId)
		clearNowPlayingMessageID(cb.ChatId, cb.MessageId)
		_ = c.DeleteMessages(cb.ChatId, []int64{cb.MessageId}, &td.DeleteMessagesOpts{Revoke: true})
		return nil
	}

	if data == "play_queue" {
		chatID := cb.ChatId
		text, active := buildQueueCard(c, chatID)
		if !active {
			_ = cb.Answer(c, "Queue is empty.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		queue := room.ChatCache.GetQueue(chatID)
		_ = cb.Answer(c, fmt.Sprintf("%d track(s) in queue", len(queue)), nil)
		_, _ = c.SendMessage(chatID, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return nil
	}

	if !adminModeCB(c, cb) {
		return td.EndGroups
	}

	chatID := cb.ChatId
	_, botUsername := botIdentity(c)

	userName := "Unknown"
	if user, err := c.GetUser(cb.SenderUserId); err == nil && user != nil && strings.TrimSpace(user.FirstName) != "" {
		userName = user.FirstName
	}

	if strings.Contains(data, "play_stop") {
		return finishStopCallback(web.StopPlayback(c, chatID), func() error {
			clearNowPlayingMessageID(chatID, cb.MessageId)
			_ = cb.Answer(c, "Stream stopped.", nil)
			_ = c.DeleteMessages(chatID, []int64{cb.MessageId}, &td.DeleteMessagesOpts{Revoke: true})
			return sendActionFeedback(c, chatID, cb.SenderUserId, userName, "⏹ <b>sᴛʀᴇᴀᴍ sᴛᴏᴘᴘᴇᴅ</b>")
		}, func() error {
			return cb.Answer(c, "Stop not confirmed. Playback cleanup pending.", &td.CallbackAnswerOpts{ShowAlert: true})
		})
	}

	if !room.ChatCache.IsActive(chatID) && !web.IsRoomPlaybackActiveOrTransitioning(chatID) {
		_ = cb.Answer(c, "No active playback.", &td.CallbackAnswerOpts{ShowAlert: false})
		_, _ = c.EditMessageReplyMarkup(chatID, cb.MessageId, nil)
		return nil
	}

	currentTrack := room.ChatCache.GetPlayingTrack(chatID)
	if currentTrack == nil && !web.IsRoomPlaybackActiveOrTransitioning(chatID) {
		_ = cb.Answer(c, "No active playback.", nil)
		_, _ = c.EditMessageReplyMarkup(chatID, cb.MessageId, nil)
		return nil
	}

	progressBarLabel := func() string {
		if currentTrack == nil || currentTrack.Duration <= 0 {
			return "▄▬▬▬▬▬▬▬▬▬▬ 0%"
		}
		state := web.Manager.GetRoomStateData(c, chatID)
		return formatNowPlayingProgressBar(state.Playback.Position, float64(currentTrack.Duration))
	}

	switch {
	case strings.Contains(data, "play_skip"):
		clearNowPlayingMessageID(chatID, 0)
		_ = cb.Answer(c, "Track skipped.", nil)
		_ = c.DeleteMessages(chatID, []int64{cb.MessageId}, &td.DeleteMessagesOpts{Revoke: true})
		sendActionFeedback(c, chatID, cb.SenderUserId, userName, "⏭ <b>ᴛʀᴀᴄᴋ sᴋɪᴘᴘᴇᴅ</b>")
		go func() {
			if err := web.PlayNext(c, chatID); err != nil {
				c.Logger.Warn("play_skip: PlayNext failed", "chat_id", chatID, "error", err)
			}
		}()
		return nil

	case strings.Contains(data, "play_pause"):
		if _, err := web.Manager.Pause(c, chatID); err != nil {
			_ = cb.Answer(c, "Unable to pause.", nil)
			return nil
		}

		_ = cb.Answer(c, "Stream paused.", nil)
		markup := nowPlayingKeyboardWithProgress(true, room.ChatCache.GetAutoplay(chatID), botUsername, chatID, progressBarLabel())
		_, _ = c.EditMessageReplyMarkup(chatID, cb.MessageId, &td.EditMessageReplyMarkupOpts{ReplyMarkup: markup})
		sendActionFeedback(c, chatID, cb.SenderUserId, userName, "⏸ <b>sᴛʀᴇᴀᴍ ᴘᴀᴜsᴇᴅ</b>")
		return nil

	case strings.Contains(data, "play_resume"):
		if _, err := web.Manager.Resume(c, chatID); err != nil {
			_ = cb.Answer(c, "Unable to resume.", &td.CallbackAnswerOpts{ShowAlert: false})
			return nil
		}

		_ = cb.Answer(c, "Stream resumed.", &td.CallbackAnswerOpts{ShowAlert: false})
		markup := nowPlayingKeyboardWithProgress(false, room.ChatCache.GetAutoplay(chatID), botUsername, chatID, progressBarLabel())
		_, _ = c.EditMessageReplyMarkup(chatID, cb.MessageId, &td.EditMessageReplyMarkupOpts{ReplyMarkup: markup})
		sendActionFeedback(c, chatID, cb.SenderUserId, userName, "▶️ <b>sᴛʀᴇᴀᴍ ʀᴇsᴜᴍᴇᴅ</b>")
		return nil

	case data == "play_restart":
		if _, err := web.Manager.SeekRoom(c, chatID, 0); err != nil {
			_ = cb.Answer(c, "Unable to restart track.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Restarted from 00:00.", nil)
		sendActionFeedback(c, chatID, cb.SenderUserId, userName, "⏮ <b>ᴛʀᴀᴄᴋ ʀᴇsᴛᴀʀᴛᴇᴅ</b>")
		return nil

	case data == "play_autoplay":
		setNowPlayingMessageID(chatID, cb.MessageId)
		nextAutoplay := !room.ChatCache.GetAutoplay(chatID)
		web.SetAutoplay(c, chatID, nextAutoplay)
		statusText := "Autoplay: OFF"
		if nextAutoplay {
			statusText = "Autoplay: ON"
		}
		_ = cb.Answer(c, statusText, nil)
		paused := web.Manager.GetRoomStateData(c, chatID).Playback.Status == "paused"
		markup := nowPlayingKeyboardWithProgress(paused, nextAutoplay, botUsername, chatID, progressBarLabel())
		_, _ = c.EditMessageReplyMarkup(chatID, cb.MessageId, &td.EditMessageReplyMarkupOpts{ReplyMarkup: markup})
		return nil

	case strings.Contains(data, "play_add_to_list"):
		if currentTrack == nil {
			_ = cb.Answer(c, "No active track.", nil)
			return nil
		}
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

		if err := web.PlayNext(c, chatID); err != nil {
			_ = cb.Answer(c, "Unable to play the track.", nil)
			return nil
		}

		_ = cb.Answer(c, "Playing now.", nil)
		_ = c.DeleteMessages(chatID, []int64{cb.MessageId}, &td.DeleteMessagesOpts{Revoke: true})
		return nil

	default:
		_ = cb.Answer(c, "", nil)
		return nil
	}
}
