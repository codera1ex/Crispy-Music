/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/codera1ex/crispy-music/internal/economy"
	"github.com/codera1ex/crispy-music/internal/games/mafia"

	"github.com/AshokShau/gotdbot"
)

const (
	mafiaGroupOnlyMsg   = "🎭 <b>Mafia</b> can only be played in group chats. Add me to a group and send <code>/mafia</code>!"
	mafiaAnonSenderMsg  = "ℹ️ Anonymous admins or channel senders cannot play Mafia. Please send commands as your personal account."
	mafiaWinRewardCoins = int64(25)
	mafiaBannersDir     = "internal/web/static/mafia"
)

var (
	mafiaPinMu      sync.Mutex
	mafiaPinnedMsgs = make(map[int64]int64)
	mafiaHookOnce   sync.Once
)

func ensureMafiaRewardHook() {
	mafiaHookOnce.Do(func() {
		mafia.DefaultManager.SetOnGameEnded(func(result mafia.GameResult) {
			awardMafiaWinners(result)
		})
	})
}

func awardMafiaWinners(result mafia.GameResult) {
	if result.Cancelled || result.PlayerCount < 4 || len(result.WinnerIDs) == 0 || result.GameID == "" {
		return
	}
	s, cfg := getEconomyStoreAndCfg()
	if s == nil || !cfg.CoinsEnabled {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
		defer cancel()

		for _, uid := range result.WinnerIDs {
			if uid <= 0 {
				continue
			}
			req := economy.CreditRequest{
				RewardID:       fmt.Sprintf("mafia:%d:%s:%d", result.ChatID, result.GameID, uid),
				UserID:         uid,
				ChatID:         result.ChatID,
				GameID:         result.GameID,
				RequestedCoins: mafiaWinRewardCoins,
				Reason:         "mafia_win_reward",
				Meta: map[string]any{
					"winner_team":  string(result.WinnerTeam),
					"player_count": result.PlayerCount,
				},
			}
			if _, err := s.CreditRoundReward(ctx, req); err != nil {
				slog.Warn("[Mafia][Economy] Credit failed; enqueuing retry",
					"reward_id", req.RewardID,
					"user_id", uid,
					"error", err,
				)
				enqueueEconomyRetry(req)
			}
		}
	}()
}

type tdMafiaDispatcher struct {
	client *gotdbot.Client
}

func mafiaBannerPath(name string) string {
	if name == "" {
		return ""
	}
	p := filepath.Join(mafiaBannersDir, name)
	if info, err := os.Stat(p); err == nil && !info.IsDir() {
		return p
	}
	return ""
}

func (d *tdMafiaDispatcher) SendGroupMessage(chatID int64, htmlText string, keyboard *mafia.InlineKeyboard) {
	if d.client == nil || chatID == 0 {
		return
	}
	formattedText, formattedKB, bannerName := formatMafiaGroupMessage(htmlText, keyboard)
	tdKB := toMafiaTDKeyboard(formattedKB)

	var (
		msg *gotdbot.Message
		err error
	)
	if bannerPath := mafiaBannerPath(bannerName); bannerPath != "" {
		msg, err = d.client.SendPhoto(chatID, gotdbot.InputFileLocal{Path: bannerPath}, &gotdbot.SendPhotoOpts{
			Caption:     formattedText,
			ParseMode:   "HTML",
			ReplyMarkup: tdKB,
		})
	}
	if bannerPath := mafiaBannerPath(bannerName); bannerPath == "" || err != nil {
		msg, err = d.client.SendMessage(chatID, formattedText, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           tdKB,
		})
	}
	if err != nil {
		slog.Warn("[Mafia] Failed to send group message", "chat_id", chatID, "error", err)
		return
	}
	if msg != nil && msg.Id != 0 && strings.Contains(htmlText, "Registration Open") {
		if _, active := mafia.DefaultManager.GetRoom(chatID); active {
			setMafiaPinnedMsg(chatID, msg.Id)
			go func(c *gotdbot.Client, cid, mid int64) {
				_ = c.PinChatMessage(cid, mid, &gotdbot.PinChatMessageOpts{DisableNotification: true})
			}(d.client, chatID, msg.Id)
		}
	} else if strings.Contains(htmlText, "Mafia Game Started") {
		unpinMafiaLobby(d.client, chatID)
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

func (d *tdMafiaDispatcher) OnGameEnded(chatID int64, _ []int64) {
	unpinMafiaLobby(d.client, chatID)
}

func setMafiaPinnedMsg(chatID, msgID int64) {
	mafiaPinMu.Lock()
	mafiaPinnedMsgs[chatID] = msgID
	mafiaPinMu.Unlock()
}

func unpinMafiaLobby(c *gotdbot.Client, chatID int64) {
	mafiaPinMu.Lock()
	msgID, ok := mafiaPinnedMsgs[chatID]
	if ok {
		delete(mafiaPinnedMsgs, chatID)
	}
	mafiaPinMu.Unlock()

	if c != nil && ok && msgID != 0 {
		go func() {
			_ = c.UnpinChatMessage(chatID, msgID)
		}()
	}
}

func formatMafiaGroupMessage(htmlText string, keyboard *mafia.InlineKeyboard) (string, *mafia.InlineKeyboard, string) {
	switch {
	case strings.Contains(htmlText, "Registration Open"):
		kb := &mafia.InlineKeyboard{
			Rows: [][]mafia.InlineButton{
				{
					{Text: "ᴊᴏɪɴ ɢᴀᴍᴇ", CallbackData: "mafia:join"},
					{Text: "ꜱᴛᴀʀᴛ ɢᴀᴍᴇ", CallbackData: "mafia:start"},
				},
				{
					{Text: "ꜱᴛᴀᴛᴜꜱ", CallbackData: "mafia:status"},
					{Text: "ᴄᴀɴᴄᴇʟ", CallbackData: "mafia:cancel"},
				},
			},
		}
		return htmlText, kb, "lobby.jpg"

	case strings.Contains(htmlText, "🌙 <b>Night"):
		return htmlText, keyboard, "night.jpg"

	case strings.Contains(htmlText, "Morning — Round"):
		return htmlText, keyboard, "morning.jpg"

	case strings.Contains(htmlText, "Game Over —"):
		return htmlText, keyboard, "victory.jpg"

	case strings.Contains(htmlText, "Voting"):
		return htmlText, compactMafiaVoteKeyboard(keyboard), ""

	default:
		return htmlText, keyboard, ""
	}
}

func compactMafiaVoteKeyboard(kb *mafia.InlineKeyboard) *mafia.InlineKeyboard {
	if kb == nil || len(kb.Rows) == 0 {
		return kb
	}
	var players []mafia.InlineButton
	var skipBtn *mafia.InlineButton
	for _, row := range kb.Rows {
		for _, btn := range row {
			if btn.CallbackData == "mafia:skip" {
				b := btn
				skipBtn = &b
				continue
			}
			players = append(players, btn)
		}
	}
	rows := make([][]mafia.InlineButton, 0, (len(players)+1)/2+1)
	for i := 0; i < len(players); i += 2 {
		end := i + 2
		if end > len(players) {
			end = len(players)
		}
		rows = append(rows, players[i:end])
	}
	if skipBtn != nil {
		rows = append(rows, []mafia.InlineButton{*skipBtn})
	}
	return &mafia.InlineKeyboard{Rows: rows}
}

func formatMafiaStatusCard(statusHTML string) (string, *gotdbot.ReplyMarkupInlineKeyboard) {
	kb := toMafiaTDKeyboard(&mafia.InlineKeyboard{
		Rows: [][]mafia.InlineButton{
			{
				{Text: "ʀᴇꜰʀᴇꜱʜ", CallbackData: "mafia:status"},
				{Text: "ᴄᴀɴᴄᴇʟ", CallbackData: "mafia:cancel"},
			},
		},
	})
	return statusHTML, kb
}

func mafiaButtonStyle(callbackData string) gotdbot.ButtonStyle {
	switch callbackData {
	case "mafia:join", "mafia:start":
		return gotdbot.ButtonStylePrimary{}
	case "mafia:def:guilty", "mafia:cancel":
		return gotdbot.ButtonStyleDanger{}
	default:
		return gotdbot.ButtonStyleDefault{}
	}
}

func toMafiaTDKeyboard(kb *mafia.InlineKeyboard) *gotdbot.ReplyMarkupInlineKeyboard {
	if kb == nil || len(kb.Rows) == 0 {
		return nil
	}
	rows := make([][]gotdbot.InlineKeyboardButton, 0, len(kb.Rows))
	for _, row := range kb.Rows {
		tdRow := make([]gotdbot.InlineKeyboardButton, 0, len(row))
		for _, btn := range row {
			var btnType gotdbot.InlineKeyboardButtonType
			if btn.URL != "" {
				btnType = &gotdbot.InlineKeyboardButtonTypeUrl{Url: btn.URL}
			} else {
				btnType = &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(btn.CallbackData)}
			}
			tdRow = append(tdRow, gotdbot.InlineKeyboardButton{
				Text:  btn.Text,
				Type:  btnType,
				Style: mafiaButtonStyle(btn.CallbackData),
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

	ensureMafiaRewardHook()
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
	statusText, statusKB := formatMafiaStatusCard(room.StatusHTML())
	_, err := c.SendMessage(m.ChatId, statusText, &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		ReplyMarkup:           statusKB,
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

func mafiaCallbackErrorText(err error) string {
	switch {
	case errors.Is(err, mafia.ErrNoActiveGame):
		return "This Mafia game has already ended."
	case errors.Is(err, mafia.ErrNotRegistration):
		return "Registration is already closed."
	case errors.Is(err, mafia.ErrInvalidPhase):
		return "This button is from an earlier phase and has expired."
	case errors.Is(err, mafia.ErrAlreadyJoined):
		return "You have already joined this game."
	case errors.Is(err, mafia.ErrRoomFull):
		return "This Mafia lobby is already full."
	case errors.Is(err, mafia.ErrNotEnoughPlayers):
		return "At least 4 players are needed to start."
	case errors.Is(err, mafia.ErrPlayerNotAlive):
		return "Only alive players can perform this action."
	case errors.Is(err, mafia.ErrCannotVoteSelf):
		return "You cannot vote on your own judgement."
	case errors.Is(err, mafia.ErrUnauthorized):
		return "Only the starter or a group admin can do that."
	default:
		return err.Error()
	}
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
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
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
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if err := room.Start(uid, isGroupAdminUserID(c, chatID, uid)); err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Starting Mafia game!", nil)
		return nil

	case data == "mafia:status":
		room, ok := mafia.DefaultManager.GetRoom(chatID)
		if !ok {
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Status updated.", nil)
		statusText, statusKB := formatMafiaStatusCard(room.StatusHTML())
		go func() {
			if cb.MessageId != 0 {
				if _, err := c.EditMessageText(chatID, cb.MessageId, statusText, &gotdbot.EditMessageTextOpts{
					ParseMode:             "HTML",
					DisableWebPagePreview: true,
					ReplyMarkup:           statusKB,
				}); err == nil {
					return
				}
			}
			_, _ = c.SendMessage(chatID, statusText, &gotdbot.SendMessageOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           statusKB,
			})
		}()
		return nil

	case data == "mafia:cancel":
		room, ok := mafia.DefaultManager.GetRoom(chatID)
		if !ok {
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if err := room.Cancel(uid, isGroupAdminUserID(c, chatID, uid)); err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Game cancelled.", nil)
		return nil

	case data == "mafia:skip":
		room, ok := mafia.DefaultManager.GetRoom(chatID)
		if !ok {
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		msg, err := room.SubmitVote(uid, 0)
		if err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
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
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		msg, err := room.SubmitVote(uid, targetID)
		if err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, msg, nil)
		return nil

	case data == "mafia:def:guilty" || data == "mafia:def:innocent":
		room, ok := mafia.DefaultManager.GetRoom(chatID)
		if !ok {
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		verdict := mafia.VerdictInnocent
		if data == "mafia:def:guilty" {
			verdict = mafia.VerdictGuilty
		}
		msg, err := room.SubmitDefenceVote(uid, verdict)
		if err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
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
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		confirmMsg, err := room.SubmitNightAction(uid, role, targetID)
		if err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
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
