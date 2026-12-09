/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"
	"strconv"

	td "github.com/AshokShau/gotdbot"
)

func webAppCommandHandler(c *td.Client, m *td.Message) error {
	deleteCmd(c, m)
	chatID := m.ChatId
	botUsername := c.Me().Usernames.EditableUsername

	text := "◈ <b>Crispy Music · Room Player</b>\n" +
		"────────────────────\n" +
		"Tap below to launch the synchronized Mini App player and voice lounge for this chat."
	_, err := m.ReplyText(c, text, &td.SendMessageOpts{
		ParseMode:   "HTML",
		ReplyMarkup: web.WebAppControlButtons("webapp", botUsername, chatID),
	})

	return err
}

func webAppVerifyCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	mode, valid := web.PlayerContextCallbackMode(cb.DataString())
	if !valid {
		return cb.Answer(c, "Open a fresh player message from this group.", &td.CallbackAnswerOpts{ShowAlert: true})
	}

	if cb.ChatId >= 0 || cb.ChatInstance == 0 {
		return cb.Answer(c, "Open the player from the Telegram group you want to use.", &td.CallbackAnswerOpts{ShowAlert: true})
	}

	instance, err := store.Instance.GetTelegramChatInstance(cb.ChatId)
	if err != nil || instance != strconv.FormatInt(cb.ChatInstance, 10) {
		return cb.Answer(c, "Unable to verify this group right now. Try again later.", &td.CallbackAnswerOpts{ShowAlert: true})
	}

	_, err = c.EditMessageReplyMarkup(cb.ChatId, cb.MessageId, &td.EditMessageReplyMarkupOpts{
		ReplyMarkup: utils.WebAppControlButtons(mode, c.Me().Usernames.EditableUsername, cb.ChatId),
	})

	if err != nil {
		c.Logger.Warnf("webAppVerifyCallbackHandler: Error updating message: %v", err)
		_ = cb.Answer(c, "Group verified. Open a fresh bot player message.", &td.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}

	return cb.Answer(c, "Group ready. Tap Open Web App Player to join.", &td.CallbackAnswerOpts{ShowAlert: true})
}
