/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"
	"fmt"
	"html"
	"strconv"

	td "github.com/AshokShau/gotdbot"
)

// seekHandler handles the /seek command.
func seekHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}
	chatID := m.ChatId

	if !room.ChatCache.IsActive(chatID) {
		_, err := m.ReplyText(c, "▸ <b>Room Idle</b> · Nothing is playing right now.", replyOpts)
		return err
	}

	playingSong := room.ChatCache.GetPlayingTrack(chatID)
	if playingSong == nil {
		_, err := m.ReplyText(c, "▸ <b>Room Idle</b> · Nothing is playing right now.", replyOpts)
		return err
	}

	args := Args(m)
	if args == "" {
		_, _ = m.ReplyText(c, "▸ <b>Seek</b>\n────────────────────\n<b>Usage:</b> <code>/seek &lt;seconds&gt;</code>\n<b>Example:</b> <code>/seek 15</code>", replyOpts)
		return nil
	}

	seekTime, err := strconv.Atoi(args)
	if err != nil {
		_, _ = m.ReplyText(c, "✕ <b>Invalid Offset</b> · Enter a valid number of seconds.", replyOpts)
		return nil
	}

	if seekTime < 10 {
		_, _ = m.ReplyText(c, "⚠ Minimum seek step is <code>10s</code>.", replyOpts)
		return nil
	}

	currDurInt, err := web.Manager.PlayedTime(c, chatID)
	if err != nil {
		_, _ = m.ReplyText(c, "⚠ Unable to read current playback timestamp.", replyOpts)
		return nil
	}

	currDur := float64(currDurInt)
	toSeek := int32(currDur) + int32(seekTime)
	if toSeek >= playingSong.Duration {
		_, _ = m.ReplyText(c, fmt.Sprintf("⚠ Cannot seek past track end (<code>%s</code>).", utils.SecToMin(playingSong.Duration)), replyOpts)
		return nil
	}

	if _, err = web.Manager.SeekRoom(c, chatID, float64(toSeek)); err != nil {
		_, _ = m.ReplyText(c, "⚠ Unable to seek right now. Try again shortly.", replyOpts)
		return nil
	}

	_, _ = m.ReplyText(
		c,
		fmt.Sprintf("⏩ <b>Seeked</b> · <code>+%s</code> → <code>%s</code>\n👤 <b>By</b> · %s", utils.SecToMin(int32(seekTime)), utils.SecToMin(toSeek), html.EscapeString(firstName(c, m))),
		replyOpts,
	)
	return nil
}
