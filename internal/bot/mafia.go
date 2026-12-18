/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"errors"
	"fmt"
	"html"
	"log/slog"
	"strconv"
	"strings"

	"github.com/codera1ex/crispy-music/internal/games/mafia"

	"github.com/AshokShau/gotdbot"
)

const (
	mafiaGroupOnlyMsg  = "🎭 <b>Mafia</b> can only be played in group chats. Add me to a group and send <code>/mafia</code>!"
	mafiaAnonSenderMsg = "ℹ️ Anonymous admins or channel senders cannot play Mafia. Please send commands as your personal account."
)

type tdMafiaDispatcher struct {
	client *gotdbot.Client
}

func (d *tdMafiaDispatcher) SendGroupMessage(chatID int64, htmlText string, keyboard *mafia.InlineKeyboard) {
	if d.client == nil || chatID == 0 {
		return
	}
	opts := &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           toMafiaTDKeyboard(keyboard),
	}
	if _, err := d.client.SendMessage(chatID, htmlText, opts); err != nil {
		slog.Warn("[Mafia] Failed to send group message", "chat_id", chatID, "error", err)
	}
}

func (d *tdMafiaDispatcher) SendDM(userID int64, htmlText string, keyboard *mafia.InlineKeyboard) error {
	if d.client == nil || userID <= 0 {
		return errors.New("invalid user or client")
	}
	opts := &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           toMafiaTDKeyboard(keyboard),
	}
	_, err := d.client.SendMessage(userID, htmlText, opts)
	return err
}

func (d *tdMafiaDispatcher) OnGameEnded(_ int64, _ []int64) {}

func toMafiaTDKeyboard(kb *mafia.InlineKeyboard) *gotdbot.ReplyMarkupInlineKeyboard {
	if kb == nil || len(kb.Rows) == 0 {
		return nil
	}
	rows := make([][]gotdbot.InlineKeyboardButton, 0, len(kb.Rows))
	for _, row := range kb.Rows {
		tdRow := make([]gotdbot.InlineKeyboardButton, 0, len(row))
		for _, btn := range row {
			tdRow = append(tdRow, gotdbot.InlineKeyboardButton{
				Text: btn.Text,
				Type: &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(btn.CallbackData)},
			})
		}
		rows = append(rows, tdRow)
	}
	return &gotdbot.ReplyMarkupInlineKeyboard{Rows: rows}
}

func mafiaUserInfo(c *gotdbot.Client, userID int64) (name, username string) {
	name = fmt.Sprintf("Player %d", userID)
	if c == nil || userID <= 0 {
		return name, ""
	}
	if u, err := c.GetUser(userID); err == nil && u != nil {
		if strings.TrimSpace(u.FirstName) != "" {
			name = strings.TrimSpace(u.FirstName)
		}
		if u.Usernames != nil && len(u.Usernames.ActiveUsernames) > 0 {
			username = u.Usernames.ActiveUsernames[0]
		}
	}
	return name, username
}

func mafiaHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, mafiaGroupOnlyMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	uid := m.SenderID()
	if uid <= 0 {
		_, err := c.SendMessage(m.ChatId, mafiaAnonSenderMsg, &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	_, botUsername := botIdentity(c)
	dispatcher := &tdMafiaDispatcher{client: c}
	_, err := mafia.DefaultManager.CreateRoom(m.ChatId, uid, botUsername, dispatcher)
	if err != nil {
		if errors.Is(err, mafia.ErrGameAlreadyActive) {
			_, sendErr := c.SendMessage(m.ChatId, "🎭 A Mafia game is already active in this chat. Use <code>/status</code> to check it or <code>/join</code> to enter.", &gotdbot.SendMessageOpts{
				ParseMode: "HTML",
				ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			})
			return sendErr
		}
		return err
	}

	name := firstName(c, m)
	_, username := mafiaUserInfo(c, uid)
	if _, count, joinErr := mafia.DefaultManager.JoinRoom(m.ChatId, uid, name, username); joinErr == nil {
		_, _ = c.SendMessage(m.ChatId, fmt.Sprintf("✅ <b>%s</b> joined the Mafia lobby! (%d players)", html.EscapeString(name), count), &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
		})
	}
	return nil
}

func mafiaJoinHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, mafiaGroupOnlyMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	uid := m.SenderID()
	if uid <= 0 {
		_, err := c.SendMessage(m.ChatId, mafiaAnonSenderMsg, &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	name := firstName(c, m)
	_, username := mafiaUserInfo(c, uid)
	_, count, err := mafia.DefaultManager.JoinRoom(m.ChatId, uid, name, username)
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠️ "+html.EscapeString(err.Error())+".", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}

	_, err = c.SendMessage(m.ChatId, fmt.Sprintf("✅ <b>%s</b> joined the Mafia game! (%d players)", html.EscapeString(name), count), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
	})
	return err
}

func mafiaStartGameHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, mafiaGroupOnlyMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	uid := m.SenderID()
	if uid <= 0 {
		_, err := c.SendMessage(m.ChatId, mafiaAnonSenderMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	room, ok := mafia.DefaultManager.GetRoom(m.ChatId)
	if !ok {
		_, err := c.SendMessage(m.ChatId, "ℹ️ No active Mafia game. Send <code>/mafia</code> to start one.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}
	if err := room.Start(uid, isGroupHelpAdmin(c, m)); err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠️ "+html.EscapeString(err.Error())+".", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}
	return nil
}

func mafiaStatusHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, mafiaGroupOnlyMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	room, ok := mafia.DefaultManager.GetRoom(m.ChatId)
	if !ok {
		_, err := c.SendMessage(m.ChatId, "ℹ️ No active Mafia game in this chat. Send <code>/mafia</code> to start one.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}
	_, err := c.SendMessage(m.ChatId, room.StatusHTML(), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return err
}

func mafiaCancelHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, mafiaGroupOnlyMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	uid := m.SenderID()
	if uid <= 0 {
		_, err := c.SendMessage(m.ChatId, mafiaAnonSenderMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	room, ok := mafia.DefaultManager.GetRoom(m.ChatId)
	if !ok {
		_, err := c.SendMessage(m.ChatId, "ℹ️ No active Mafia game to cancel.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}
	if err := room.Cancel(uid, isGroupHelpAdmin(c, m)); err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⛔ "+html.EscapeString(err.Error())+".", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}
	return nil
}

func mafiaCallbackHandler(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery) error {
	if c == nil || cb == nil {
		return nil
	}
	data := cb.DataString()
	uid := cb.SenderUserId
	chatID := cb.ChatId

	switch {
	case data == "mafia:join":
		name, username := mafiaUserInfo(c, uid)
		_, count, err := mafia.DefaultManager.JoinRoom(chatID, uid, name, username)
		if err != nil {
			_ = cb.Answer(c, err.Error(), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, fmt.Sprintf("Joined! (%d players)", count), nil)
		go func() {
			_, _ = c.SendMessage(chatID, fmt.Sprintf("✅ <b>%s</b> joined the Mafia game! (%d players)", html.EscapeString(name), count), &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		}()
		return nil

	case data == "mafia:start":
		room, ok := mafia.DefaultManager.GetRoom(chatID)
		if !ok {
			_ = cb.Answer(c, "No active Mafia game.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if err := room.Start(uid, isGroupAdminUserID(c, chatID, uid)); err != nil {
			_ = cb.Answer(c, err.Error(), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Starting Mafia game!", nil)
		return nil

	case data == "mafia:skip":
		room, ok := mafia.DefaultManager.GetRoom(chatID)
		if !ok {
			_ = cb.Answer(c, "No active Mafia game.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		msg, err := room.SubmitVote(uid, 0)
		if err != nil {
			_ = cb.Answer(c, err.Error(), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, msg, nil)
		return nil

	case strings.HasPrefix(data, "mafia:vote:"):
		targetStr := strings.TrimPrefix(data, "mafia:vote:")
		targetID, err := strconv.ParseInt(targetStr, 10, 64)
		if err != nil {
			_ = cb.Answer(c, "Invalid vote target.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		room, ok := mafia.DefaultManager.GetRoom(chatID)
		if !ok {
			_ = cb.Answer(c, "No active Mafia game.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		msg, err := room.SubmitVote(uid, targetID)
		if err != nil {
			_ = cb.Answer(c, err.Error(), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, msg, nil)
		return nil

	case data == "mafia:def:guilty" || data == "mafia:def:innocent":
		room, ok := mafia.DefaultManager.GetRoom(chatID)
		if !ok {
			_ = cb.Answer(c, "No active Mafia game.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		verdict := mafia.VerdictInnocent
		if data == "mafia:def:guilty" {
			verdict = mafia.VerdictGuilty
		}
		msg, err := room.SubmitDefenceVote(uid, verdict)
		if err != nil {
			_ = cb.Answer(c, err.Error(), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, msg, nil)
		return nil

	case strings.HasPrefix(data, "mafia:act:"):
		parts := strings.Split(strings.TrimPrefix(data, "mafia:act:"), ":")
		if len(parts) != 2 {
			_ = cb.Answer(c, "Invalid action.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		role, ok := mafia.RoleFromActionCode(parts[0])
		if !ok {
			_ = cb.Answer(c, "Unknown role action.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		targetID, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			_ = cb.Answer(c, "Invalid target.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		room, ok := mafia.DefaultManager.GetRoomForUser(uid)
		if !ok {
			_ = cb.Answer(c, "You are not in an active Mafia game.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		confirmMsg, err := room.SubmitNightAction(uid, role, targetID)
		if err != nil {
			_ = cb.Answer(c, err.Error(), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Action recorded!", nil)
		go func() {
			_, _ = c.EditMessageText(chatID, cb.MessageId, confirmMsg, &gotdbot.EditMessageTextOpts{ParseMode: "HTML"})
		}()
		return nil

	default:
		_ = cb.Answer(c, "Unknown Mafia action.", nil)
		return nil
	}
}
