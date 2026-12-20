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
	"time"
	"unicode"

	"github.com/codera1ex/crispy-music/internal/economy"
	"github.com/codera1ex/crispy-music/internal/games/mafia"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"

	"github.com/AshokShau/gotdbot"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	mafiaGroupOnlyMsg   = "🎭 <b>ᴍᴀꜰɪᴀ · ɢʀᴏᴜᴘ ᴏɴʟʏ</b>\n\n<pre>┌ Scope : Groups only\n└ Run /mafia in a group</pre>"
	mafiaAnonSenderMsg  = "ℹ️ Anonymous admins or channel senders cannot play Mafia. Please send commands as your personal account."
	mafiaWinRewardCoins = int64(25)
	mafiaBannersDir     = "internal/web/static/mafia"
)

var (
	mafiaPinMu             sync.Mutex
	mafiaPinnedMsgs        = make(map[int64]int64)
	mafiaHookOnce          sync.Once
	mafiaBuffStoreOnce     sync.Once
	mafiaBuffStoreInst     mafia.BuffStore
	mafiaSettingsStoreOnce sync.Once
	mafiaSettingsStoreInst mafia.GroupSettingsStore
	mafiaNotifyStoreOnce   sync.Once
	mafiaNotifyStoreInst   mafia.NotifyStore
	mafiaMuteMu            sync.Mutex
	mafiaSavedPerms        = make(map[int64]*gotdbot.ChatPermissions)
	mafiaMuteWarned        = make(map[int64]bool)
	mafiaMuteGeneration    = make(map[int64]uint64)
	mafiaMuteChatLocks     = make(map[int64]*mafiaChatLockEntry)
	mafiaJudgeMsgMu        sync.Mutex
	mafiaJudgeMsgs         = make(map[int64]int64)
)

type mafiaChatLockEntry struct {
	mu   sync.Mutex
	refs int
}

func getMafiaBuffStore() mafia.BuffStore {
	mafiaBuffStoreOnce.Do(func() {
		var db *mongo.Database
		if store.Instance != nil {
			db = store.Instance.DB
		}
		if db == nil {
			slog.Warn("[Mafia] MongoDB unavailable; buff/stats store running in memory-only fallback")
		}
		bs := mafia.NewBuffStore(db)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := bs.EnsureIndexes(ctx); err != nil {
			slog.Warn("[Mafia] Failed to ensure buff/stats indexes", "error", err)
		}
		cancel()
		mafiaBuffStoreInst = bs
	})
	return mafiaBuffStoreInst
}

func getMafiaGroupSettingsStore() mafia.GroupSettingsStore {
	mafiaSettingsStoreOnce.Do(func() {
		var db *mongo.Database
		if store.Instance != nil {
			db = store.Instance.DB
		}
		if db == nil {
			slog.Warn("[Mafia] MongoDB unavailable; group settings store running in memory-only fallback")
		}
		gs := mafia.NewGroupSettingsStore(db)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := gs.EnsureIndexes(ctx); err != nil {
			slog.Warn("[Mafia] Failed to ensure group settings indexes", "error", err)
		}
		cancel()
		mafiaSettingsStoreInst = gs
	})
	return mafiaSettingsStoreInst
}

func getMafiaNotifyStore() mafia.NotifyStore {
	mafiaNotifyStoreOnce.Do(func() {
		var db *mongo.Database
		if store.Instance != nil {
			db = store.Instance.DB
		}
		if db == nil {
			slog.Warn("[Mafia] MongoDB unavailable; notify store running in memory-only fallback")
		}
		ns := mafia.NewNotifyStore(db)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := ns.EnsureIndexes(ctx); err != nil {
			slog.Warn("[Mafia] Failed to ensure notify indexes", "error", err)
		}
		cancel()
		mafiaNotifyStoreInst = ns
	})
	return mafiaNotifyStoreInst
}

func ensureMafiaRewardHook() {
	mafiaHookOnce.Do(func() {
		mafia.DefaultManager.SetBuffStore(getMafiaBuffStore())
		mafia.DefaultManager.SetGroupSettingsStore(getMafiaGroupSettingsStore())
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
			if res, err := s.CreditRoundReward(ctx, req); err != nil || res.Frozen {
				slog.Warn("[Mafia][Economy] Credit failed or wallet frozen; enqueuing retry",
					"reward_id", req.RewardID,
					"user_id", uid,
					"frozen", res.Frozen,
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
	} else if msg != nil && msg.Id != 0 && strings.Contains(htmlText, "Lynch Confirmation") {
		mafiaJudgeMsgMu.Lock()
		mafiaJudgeMsgs[chatID] = msg.Id
		mafiaJudgeMsgMu.Unlock()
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
	d.OnNightUnmute(chatID)
	mafiaJudgeMsgMu.Lock()
	delete(mafiaJudgeMsgs, chatID)
	mafiaJudgeMsgMu.Unlock()
}

func (d *tdMafiaDispatcher) OnNotifyMePrompt(chatID int64, userIDs []int64) {
	if d.client == nil || chatID == 0 || len(userIDs) == 0 {
		return
	}
	go func() {
		title, groupLink := getMafiaGroupTitleAndLink(d.client, chatID)
		text := fmt.Sprintf(
			"🔔 <b>Mafia — %s</b>\n\n"+
				"<pre>Want to be notified when the next Mafia game opens in this group?</pre>",
			html.EscapeString(title),
		)
		rows := [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "ɴᴏᴛɪꜰʏ ᴍᴇ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(fmt.Sprintf("mafia:notify:yes:%d", chatID))},
					Style: gotdbot.ButtonStylePrimary{},
				},
				{
					Text:  "ɴᴏ ᴛʜᴀɴᴋꜱ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(fmt.Sprintf("mafia:notify:no:%d", chatID))},
					Style: gotdbot.ButtonStyleDefault{},
				},
			},
		}
		if groupLink != "" {
			rows = append(rows, []gotdbot.InlineKeyboardButton{
				{
					Text:  "« ʙᴀᴄᴋ ᴛᴏ ɢʀᴏᴜᴘ",
					Type:  &gotdbot.InlineKeyboardButtonTypeUrl{Url: groupLink},
					Style: gotdbot.ButtonStyleDefault{},
				},
			})
		}
		kb := &gotdbot.ReplyMarkupInlineKeyboard{Rows: rows}
		for _, uid := range userIDs {
			if uid <= 0 {
				continue
			}
			_, _ = d.client.SendMessage(uid, text, &gotdbot.SendMessageOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           kb,
			})
		}
	}()
}

func (d *tdMafiaDispatcher) OnNightMute(chatID int64) {
	if d.client == nil || chatID >= 0 {
		return
	}
	gen := nextMafiaMuteGeneration(chatID)
	go func() {
		chatLock := acquireMafiaMuteChatLock(chatID)
		defer releaseMafiaMuteChatLock(chatID, chatLock)
		if !mafiaMuteGenerationCurrent(chatID, gen) {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		gs, err := getMafiaGroupSettingsStore().GetGroupSettings(ctx, chatID)
		cancel()
		if err != nil || !gs.NightMuteEnabled {
			return
		}

		me, err := d.client.GetMe()
		if err != nil || me == nil || me.Id == 0 {
			return
		}
		member, err := room.GetUserAdmin(d.client, chatID, me.Id, false)
		canRestrict := false
		if err == nil && member != nil {
			switch st := member.Status.(type) {
			case *gotdbot.ChatMemberStatusCreator:
				canRestrict = true
			case *gotdbot.ChatMemberStatusAdministrator:
				canRestrict = st.Rights != nil && st.Rights.CanRestrictMembers
			}
		}
		if !canRestrict {
			mafiaMuteMu.Lock()
			warned := mafiaMuteWarned[chatID]
			mafiaMuteWarned[chatID] = true
			mafiaMuteMu.Unlock()
			if !warned {
				slog.Warn("[Mafia] Night mute skipped: bot lacks CanRestrictMembers", "chat_id", chatID)
			}
			return
		}

		if curRoom, ok := mafia.DefaultManager.GetRoom(chatID); !ok || curRoom.Snapshot().Phase != mafia.PhaseNight {
			return
		}
		mafiaMuteMu.Lock()
		saved := mafiaSavedPerms[chatID]
		mafiaMuteMu.Unlock()
		if saved == nil {
			chat, err := d.client.GetChat(chatID)
			if err != nil || chat == nil || chat.Permissions == nil {
				slog.Warn("[Mafia] Night mute skipped: failed to snapshot chat permissions", "chat_id", chatID, "error", err)
				return
			}
			cp := *chat.Permissions
			if !mafiaMuteGenerationCurrent(chatID, gen) {
				return
			}
			mafiaMuteMu.Lock()
			if mafiaMuteGeneration[chatID] != gen {
				mafiaMuteMu.Unlock()
				return
			}
			mafiaSavedPerms[chatID] = &cp
			mafiaMuteMu.Unlock()
		}
		if !mafiaMuteGenerationCurrent(chatID, gen) {
			return
		}
		if err := d.client.SetChatPermissions(chatID, &gotdbot.ChatPermissions{}); err != nil {
			slog.Warn("[Mafia] Failed to mute chat for night", "chat_id", chatID, "error", err)
		}
	}()
}

func (d *tdMafiaDispatcher) OnNightUnmute(chatID int64) {
	if d.client == nil || chatID >= 0 {
		return
	}
	gen := nextMafiaMuteGeneration(chatID)
	go func() {
		chatLock := acquireMafiaMuteChatLock(chatID)
		defer releaseMafiaMuteChatLock(chatID, chatLock)
		if !mafiaMuteGenerationCurrent(chatID, gen) {
			return
		}
		mafiaMuteMu.Lock()
		saved, ok := mafiaSavedPerms[chatID]
		if (!ok || saved == nil) && mafiaMuteGeneration[chatID] == gen {
			delete(mafiaMuteGeneration, chatID)
		}
		mafiaMuteMu.Unlock()
		if !ok || saved == nil {
			return
		}
		err := d.client.SetChatPermissions(chatID, saved)
		if err != nil {
			time.Sleep(500 * time.Millisecond)
			err = d.client.SetChatPermissions(chatID, saved)
		}
		if err != nil {
			slog.Warn("[Mafia] Failed to restore chat permissions after night", "chat_id", chatID, "error", err)
			return
		}
		mafiaMuteMu.Lock()
		if mafiaMuteGeneration[chatID] == gen {
			delete(mafiaSavedPerms, chatID)
			delete(mafiaMuteGeneration, chatID)
		}
		mafiaMuteMu.Unlock()
	}()
}

func nextMafiaMuteGeneration(chatID int64) uint64 {
	mafiaMuteMu.Lock()
	mafiaMuteGeneration[chatID]++
	gen := mafiaMuteGeneration[chatID]
	mafiaMuteMu.Unlock()
	return gen
}

func mafiaMuteGenerationCurrent(chatID int64, gen uint64) bool {
	mafiaMuteMu.Lock()
	current := mafiaMuteGeneration[chatID] == gen
	mafiaMuteMu.Unlock()
	return current
}

func acquireMafiaMuteChatLock(chatID int64) *mafiaChatLockEntry {
	mafiaMuteMu.Lock()
	entry := mafiaMuteChatLocks[chatID]
	if entry == nil {
		entry = &mafiaChatLockEntry{}
		mafiaMuteChatLocks[chatID] = entry
	}
	entry.refs++
	mafiaMuteMu.Unlock()
	entry.mu.Lock()
	return entry
}

func releaseMafiaMuteChatLock(chatID int64, entry *mafiaChatLockEntry) {
	if entry == nil {
		return
	}
	entry.mu.Unlock()
	mafiaMuteMu.Lock()
	entry.refs--
	if entry.refs == 0 && mafiaMuteChatLocks[chatID] == entry {
		delete(mafiaMuteChatLocks, chatID)
	}
	mafiaMuteMu.Unlock()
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
		joinBtn := mafia.InlineButton{Text: "ᴊᴏɪɴ ɢᴀᴍᴇ", CallbackData: "mafia:join"}
		if keyboard != nil && len(keyboard.Rows) > 0 && len(keyboard.Rows[0]) > 0 {
			joinBtn = keyboard.Rows[0][0]
		}
		kb := &mafia.InlineKeyboard{
			Rows: [][]mafia.InlineButton{
				{
					joinBtn,
					{Text: "ʟᴇᴀᴠᴇ", CallbackData: "mafia:leave"},
				},
				{
					{Text: "ꜱᴛᴀʀᴛ ɢᴀᴍᴇ", CallbackData: "mafia:start"},
					{Text: "ꜱᴛᴀᴛᴜꜱ", CallbackData: "mafia:status"},
				},
				{
					{Text: "ꜱᴇᴛᴛɪɴɢꜱ", CallbackData: "mafia:settings"},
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
			if strings.HasPrefix(btn.CallbackData, "mafia:skip:") {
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
	if _, _, joinErr := mafia.DefaultManager.JoinRoom(m.ChatId, uid, name, username); joinErr == nil {
		refreshMafiaLobbyMessage(c, m.ChatId)
	}
	notifyOptedInMafiaPlayers(c, m.ChatId, botUsername)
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

func mafiaLeaveHandler(c *gotdbot.Client, m *gotdbot.Message) error {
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

	msg, err := mafia.DefaultManager.LeaveRoom(m.ChatId, uid)
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠️ "+html.EscapeString(mafiaCallbackErrorText(err)), &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}
	_, err = c.SendMessage(m.ChatId, "🚪 "+html.EscapeString(msg), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return err
}

func mafiaProfileHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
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
	text, kb := buildMafiaProfileCard(c, uid, name, "mafia_", "")
	_, err := c.SendMessage(m.ChatId, text, &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		ReplyMarkup:           kb,
	})
	return err
}

func toSmallCaps(s string) string {
	var table = map[rune]rune{
		'a': 'ᴀ', 'b': 'ʙ', 'c': 'ᴄ', 'd': 'ᴅ', 'e': 'ᴇ', 'f': 'ꜰ', 'g': 'ɢ',
		'h': 'ʜ', 'i': 'ɪ', 'j': 'ᴊ', 'k': 'ᴋ', 'l': 'ʟ', 'm': 'ᴍ', 'n': 'ɴ',
		'o': 'ᴏ', 'p': 'ᴘ', 'q': 'ǫ', 'r': 'ʀ', 's': 'ꜱ', 't': 'ᴛ', 'u': 'ᴜ',
		'v': 'ᴠ', 'w': 'ᴡ', 'x': 'x', 'y': 'ʏ', 'z': 'ᴢ',
	}
	var sb strings.Builder
	for _, r := range s {
		lower := unicode.ToLower(r)
		if sc, ok := table[lower]; ok {
			sb.WriteRune(sc)
		} else {
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func mafiaRoleWinCondition(role mafia.Role) string {
	if role == mafia.RoleSuicide {
		return "Suicide wins immediately upon being executed by Day Judgement vote!"
	}
	switch mafia.GetTeam(role) {
	case mafia.TeamMafia:
		return "Mafia wins when Mafia members equal or outnumber Town."
	case mafia.TeamNeutral:
		return "Maniac wins only by being the last survivor."
	default:
		return "Town wins when all Mafia and the Maniac are eliminated."
	}
}

func buildMafiaRolesBrowserCard(prefix, backCallback string) (string, *gotdbot.ReplyMarkupInlineKeyboard) {
	roles := mafia.AllRoles()
	text := fmt.Sprintf(
		"🎭 <b>Mafia Roles (%d)</b>\n\n"+
			"<pre>Select any role below to inspect its faction, ability, and win condition.</pre>",
		len(roles),
	)

	var rows [][]gotdbot.InlineKeyboardButton
	var currentRow []gotdbot.InlineKeyboardButton
	for _, r := range roles {
		currentRow = append(currentRow, gotdbot.InlineKeyboardButton{
			Text:  toSmallCaps(string(r)),
			Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(prefix + "role:" + string(r))},
			Style: gotdbot.ButtonStyleDefault{},
		})
		if len(currentRow) == 2 {
			rows = append(rows, currentRow)
			currentRow = nil
		}
	}
	if len(currentRow) > 0 {
		rows = append(rows, currentRow)
	}
	if backCallback != "" {
		rows = append(rows, []gotdbot.InlineKeyboardButton{
			{
				Text:  "« ʙᴀᴄᴋ",
				Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(backCallback)},
				Style: gotdbot.ButtonStylePrimary{},
			},
		})
	}
	return text, &gotdbot.ReplyMarkupInlineKeyboard{Rows: rows}
}

func buildMafiaRoleDetailCard(role mafia.Role, backCallback string) (string, *gotdbot.ReplyMarkupInlineKeyboard) {
	info := mafia.GetRoleInfo(role)
	teamLabel := "Town"
	switch info.Team {
	case mafia.TeamMafia:
		teamLabel = "Mafia"
	case mafia.TeamNeutral:
		teamLabel = "Neutral"
	}
	text := fmt.Sprintf(
		"<b>%s</b> · <i>%s</i>\n\n"+
			"<b>Ability</b>\n<pre>%s</pre>\n\n"+
			"<b>Win Condition</b>\n<pre>%s</pre>",
		html.EscapeString(string(info.Role)),
		html.EscapeString(teamLabel),
		html.EscapeString(info.Description),
		html.EscapeString(mafiaRoleWinCondition(info.Role)),
	)
	kb := &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "« ʙᴀᴄᴋ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(backCallback)},
					Style: gotdbot.ButtonStylePrimary{},
				},
			},
		},
	}
	return text, kb
}

func lookupMafiaCoinBalance(userID int64) (int64, bool) {
	s, cfg := getEconomyStoreAndCfg()
	if s == nil || !cfg.CoinsEnabled || userID <= 0 {
		return 0, false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	w, err := s.GetWallet(ctx, userID)
	if err != nil {
		return 0, false
	}
	return w.Balance, true
}

func buildMafiaProfileCard(c *gotdbot.Client, userID int64, userName, prefix, backCallback string) (string, *gotdbot.ReplyMarkupInlineKeyboard) {
	if strings.TrimSpace(userName) == "" {
		userName, _ = mafiaUserInfo(c, userID)
	}
	balance, online := lookupMafiaCoinBalance(userID)
	balanceLine := fmt.Sprintf("<code>%d</code> coins", balance)
	if !online {
		balanceLine = "<code>0</code> coins (economy offline)"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	bs := getMafiaBuffStore()
	inv, _ := bs.GetInventory(ctx, userID)
	stats, _ := bs.GetStats(ctx, userID)
	cancel()

	text := fmt.Sprintf(
		"🎭 <b>Mafia Profile — %s</b>\n\n"+
			"<b>Balance:</b> %s\n\n"+
			"<b>Match Stats</b>\n"+
			"<pre>• Games Played: %d\n"+
			"• Wins: %d  |  Losses: %d\n"+
			"• Survived: %d  |  Best Streak: %d</pre>\n\n"+
			"<b>Buff Inventory</b>\n"+
			"<pre>• Protection: %d\n"+
			"• Fake ID: %d\n"+
			"• Active role: %d</pre>",
		html.EscapeString(userName),
		balanceLine,
		stats.GamesPlayed,
		stats.Wins,
		stats.Losses,
		stats.Survived,
		stats.BestStreak,
		inv.Protection,
		inv.FakeID,
		inv.ActiveRole,
	)

	storeCB := "mafia:store"
	rolesCB := "mafia:roles"
	if prefix == "help_" {
		storeCB = "help_mafia_store"
		rolesCB = "help_mafia_roles"
	}

	rows := [][]gotdbot.InlineKeyboardButton{
		{
			{
				Text:  "ꜱᴛᴏʀᴇ",
				Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(storeCB)},
				Style: gotdbot.ButtonStyleDefault{},
			},
			{
				Text:  "ʀᴏʟᴇꜱ",
				Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(rolesCB)},
				Style: gotdbot.ButtonStyleDefault{},
			},
		},
	}
	if backCallback != "" {
		rows = append(rows, []gotdbot.InlineKeyboardButton{
			{
				Text:  "« ʙᴀᴄᴋ",
				Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(backCallback)},
				Style: gotdbot.ButtonStylePrimary{},
			},
		})
	}
	return text, &gotdbot.ReplyMarkupInlineKeyboard{Rows: rows}
}

func buildMafiaStoreCard(userID int64, prefix, backCallback string) (string, *gotdbot.ReplyMarkupInlineKeyboard) {
	balance, online := lookupMafiaCoinBalance(userID)
	balanceLine := fmt.Sprintf("<code>%d</code> coins", balance)
	if !online {
		balanceLine = "<code>0</code> coins (economy offline)"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	inv, _ := getMafiaBuffStore().GetInventory(ctx, userID)
	cancel()

	text := fmt.Sprintf(
		"🪙 <b>Mafia Buff Store</b>\n\n"+
			"<b>Balance:</b> %s\n\n"+
			"<pre>• Protection — %d coins (Owned: %d)\n"+
			"• Fake ID — %d coins (Owned: %d)\n"+
			"• Active role — %d coins (Owned: %d)</pre>\n\n"+
			"<i>Select an item below to view details and buy.</i>",
		balanceLine,
		mafia.PriceProtection, inv.Protection,
		mafia.PriceFakeID, inv.FakeID,
		mafia.PriceActiveRole, inv.ActiveRole,
	)

	itemPrefix := "mafia:item:"
	if prefix == "help_" {
		itemPrefix = "help_mafia_item:"
	}

	kb := &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "ꜰᴀᴋᴇ ɪᴅ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(itemPrefix + "fake_id")},
					Style: gotdbot.ButtonStyleDefault{},
				},
				{
					Text:  "ᴘʀᴏᴛᴇᴄᴛɪᴏɴ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(itemPrefix + "protection")},
					Style: gotdbot.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "ᴀᴄᴛɪᴠᴇ ʀᴏʟᴇ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(itemPrefix + "active_role")},
					Style: gotdbot.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "« ʙᴀᴄᴋ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(backCallback)},
					Style: gotdbot.ButtonStylePrimary{},
				},
			},
		},
	}
	return text, kb
}

func buildMafiaStoreItemCard(userID int64, itemKey, prefix, backCallback string) (string, *gotdbot.ReplyMarkupInlineKeyboard) {
	buff := mafia.BuffType(itemKey)
	title := mafia.BuffDisplayName(buff)
	price, valid := mafia.BuffPrice(buff)
	desc := "Single-use match buff."
	switch buff {
	case mafia.BuffFakeID:
		desc = "Disguises your Mafia alignment as Innocent from Detective investigations for one check."
	case mafia.BuffProtection:
		desc = "Shields you from a single lethal night attack during the match."
	case mafia.BuffActiveRole:
		desc = "Boosts your priority for receiving an active (non-Town) role at match start."
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	inv, _ := getMafiaBuffStore().GetInventory(ctx, userID)
	cancel()
	owned := 0
	switch buff {
	case mafia.BuffProtection:
		owned = inv.Protection
	case mafia.BuffFakeID:
		owned = inv.FakeID
	case mafia.BuffActiveRole:
		owned = inv.ActiveRole
	}

	balance, online := lookupMafiaCoinBalance(userID)
	balanceLine := fmt.Sprintf("<code>%d</code> coins", balance)
	if !online {
		balanceLine = "economy offline"
	}

	text := fmt.Sprintf(
		"🪙 <b>%s</b>\n\n"+
			"<pre>%s\n"+
			"• Price: %d coins\n"+
			"• Owned: %d\n"+
			"• Balance: %s</pre>",
		html.EscapeString(title),
		html.EscapeString(desc),
		price,
		owned,
		balanceLine,
	)

	buyPrefix := "mafia:buy:"
	if prefix == "help_" {
		buyPrefix = "help_mafia_buy:"
	}

	var rows [][]gotdbot.InlineKeyboardButton
	if valid {
		rows = append(rows, []gotdbot.InlineKeyboardButton{
			{
				Text:  fmt.Sprintf("ʙᴜʏ (%d)", price),
				Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(buyPrefix + itemKey)},
				Style: gotdbot.ButtonStylePrimary{},
			},
		})
	}
	rows = append(rows, []gotdbot.InlineKeyboardButton{
		{
			Text:  "« ʙᴀᴄᴋ",
			Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(backCallback)},
			Style: gotdbot.ButtonStyleDefault{},
		},
	})
	return text, &gotdbot.ReplyMarkupInlineKeyboard{Rows: rows}
}

func handleMafiaBuyCallback(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery, itemKey, prefix, backCallback string) error {
	if cb == nil {
		return nil
	}
	uid := cb.SenderUserId
	buff := mafia.BuffType(itemKey)
	price, valid := mafia.BuffPrice(buff)
	if !valid {
		_ = cb.Answer(c, "Unknown buff item.", nil)
		return nil
	}
	ecoStore, _ := getEconomyStoreAndCfg()
	if ecoStore == nil {
		_ = cb.Answer(c, "Economy service is currently offline.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	bs := getMafiaBuffStore()
	purchaseID := fmt.Sprintf("mafia_buy:%d:%d", uid, cb.Id)
	res, err := mafia.PurchaseBuff(ctx, ecoStore, bs, uid, buff, purchaseID)
	if err != nil {
		switch {
		case errors.Is(err, economy.ErrInsufficientBalance):
			_ = cb.Answer(c, fmt.Sprintf("Not enough coins! Need %d coins.", price), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		case errors.Is(err, economy.ErrWalletFrozen):
			_ = cb.Answer(c, "Your wallet is currently frozen.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		case errors.Is(err, mafia.ErrEconomyOffline):
			_ = cb.Answer(c, "Economy service is currently offline.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		default:
			slog.Warn("[Mafia] Buff purchase failed", "user_id", uid, "buff", itemKey, "error", err)
			_ = cb.Answer(c, "Purchase failed. Please try again.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		}
		return nil
	}

	_ = cb.Answer(c, fmt.Sprintf("Purchased %s for %d coins! (Owned: %d)", mafia.BuffDisplayName(buff), res.Price, res.Inventory.Count(buff)), nil)
	text, kb := buildMafiaStoreItemCard(uid, itemKey, prefix, backCallback)
	go func() {
		_, _ = c.EditMessageText(cb.ChatId, cb.MessageId, text, &gotdbot.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           kb,
		})
	}()
	return nil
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
	case errors.Is(err, mafia.ErrStaleCallback):
		return "This game round has ended."
	case errors.Is(err, mafia.ErrAlreadyInRoom):
		return "Leave or finish your current Mafia game before joining another."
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
	case errors.Is(err, mafia.ErrNotInGame):
		return "You are not participating in this Mafia game."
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
		_ = cb.Answer(c, "Tap Join Game to enter via bot DM!", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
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

	case data == "mafia:leave":
		room, ok := mafia.DefaultManager.GetRoom(chatID)
		if !ok {
			_ = cb.Answer(c, "No active Mafia game in this chat.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		msg, err := room.Leave(uid)
		if err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, msg, nil)
		if room.Snapshot().Phase == mafia.PhaseRegistration {
			lobbyText := room.RegistrationText()
			_, lobbyKB, _ := formatMafiaGroupMessage("Registration Open", nil)
			tdKB := toMafiaTDKeyboard(lobbyKB)
			go func() {
				if _, capErr := c.EditMessageCaption(chatID, cb.MessageId, lobbyText, &gotdbot.EditMessageCaptionOpts{
					ParseMode:   "HTML",
					ReplyMarkup: tdKB,
				}); capErr != nil {
					_, _ = c.EditMessageText(chatID, cb.MessageId, lobbyText, &gotdbot.EditMessageTextOpts{
						ParseMode:   "HTML",
						ReplyMarkup: tdKB,
					})
				}
			}()
		}
		return nil

	case data == "mafia:settings" || data == "mafia:settings:back" || strings.HasPrefix(data, "mafia:set:"):
		room, hasRoom := mafia.DefaultManager.GetRoom(chatID)
		isStarter := hasRoom && room.Snapshot().StarterID == uid
		if !isGroupAdminUserID(c, chatID, uid) && !isStarter {
			_ = cb.Answer(c, "Only group admins or the game host can change Mafia settings.", nil)
			return nil
		}
		if data == "mafia:settings:back" {
			if !hasRoom {
				_ = cb.Answer(c, "Lobby is no longer active.", nil)
				return nil
			}
			_ = cb.Answer(c, "Back to Lobby", nil)
			snap := room.Snapshot()
			lobbyText := fmt.Sprintf(
				"🎭 <b>Mafia — Registration Open</b>\n\n"+
					"<pre>Players: %d / %d (Min: %d)</pre>",
				len(snap.Players), snap.MaxPlayers, snap.MinPlayers,
			)
			_, lobbyKB, _ := formatMafiaGroupMessage("Registration Open", nil)
			tdKB := toMafiaTDKeyboard(lobbyKB)
			go func() {
				_, _ = c.EditMessageText(chatID, cb.MessageId, lobbyText, &gotdbot.EditMessageTextOpts{
					ParseMode:   "HTML",
					ReplyMarkup: tdKB,
				})
			}()
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		ss := getMafiaGroupSettingsStore()
		gs, _ := ss.GetGroupSettings(ctx, chatID)
		if strings.HasPrefix(data, "mafia:set:") {
			field := strings.TrimPrefix(data, "mafia:set:")
			switch field {
			case "buffs":
				gs.BuffsEnabled = !gs.BuffsEnabled
			case "night_mute":
				gs.NightMuteEnabled = !gs.NightMuteEnabled
			case "det_shoot":
				gs.DetectiveShootEnabled = !gs.DetectiveShootEnabled
			case "speed":
				gs.PhaseSpeed = mafia.NextPhaseSpeed(gs.PhaseSpeed)
			}
			if err := ss.SaveGroupSettings(ctx, gs); err != nil {
				slog.Warn("[Mafia] Failed to save group settings", "chat_id", chatID, "error", err)
			}
			if hasRoom {
				room.ApplyGroupSettings(gs)
			}
			_ = cb.Answer(c, "Setting updated!", nil)
		} else {
			_ = cb.Answer(c, "Mafia Settings", nil)
		}
		cancel()
		text, kb := buildMafiaGroupSettingsCard(gs)
		go func() {
			_, _ = c.EditMessageText(chatID, cb.MessageId, text, &gotdbot.EditMessageTextOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           kb,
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

	case strings.HasPrefix(data, "mafia:skip:"):
		var (
			room *mafia.GameRoom
			ok   bool
		)
		if chatID > 0 {
			room, ok = mafia.DefaultManager.GetRoomForUser(uid)
		} else {
			room, ok = mafia.DefaultManager.GetRoom(chatID)
		}
		if !ok {
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		msg, err := room.SubmitVoteForRound(strings.TrimPrefix(data, "mafia:skip:"), uid, 0)
		if err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, msg, nil)
		if chatID > 0 {
			go func() {
				_, _ = c.EditMessageText(chatID, cb.MessageId, "⏭ <b>Vote skipped.</b>", &gotdbot.EditMessageTextOpts{ParseMode: "HTML"})
			}()
		}
		return nil

	case strings.HasPrefix(data, "mafia:vote:"):
		parts := strings.Split(strings.TrimPrefix(data, "mafia:vote:"), ":")
		if len(parts) != 2 {
			_ = cb.Answer(c, "This game round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		targetID, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			_ = cb.Answer(c, "Invalid vote target.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		var (
			room *mafia.GameRoom
			ok   bool
		)
		if chatID > 0 {
			room, ok = mafia.DefaultManager.GetRoomForUser(uid)
		} else {
			room, ok = mafia.DefaultManager.GetRoom(chatID)
		}
		if !ok {
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		msg, err := room.SubmitVoteForRound(parts[0], uid, targetID)
		if err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, msg, nil)
		if chatID > 0 {
			go func() {
				_, _ = c.EditMessageText(chatID, cb.MessageId, fmt.Sprintf("✅ <b>%s</b>", html.EscapeString(msg)), &gotdbot.EditMessageTextOpts{ParseMode: "HTML"})
			}()
		}
		return nil

	case strings.HasPrefix(data, "mafia:def:"):
		parts := strings.Split(strings.TrimPrefix(data, "mafia:def:"), ":")
		if len(parts) != 2 {
			_ = cb.Answer(c, "This game round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		room, ok := mafia.DefaultManager.GetRoom(chatID)
		if !ok {
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		verdict := mafia.VerdictInnocent
		if parts[1] == "guilty" {
			verdict = mafia.VerdictGuilty
		}
		msg, err := room.SubmitDefenceVoteForRound(parts[0], uid, verdict)
		if err != nil {
			if errors.Is(err, mafia.ErrCannotVoteSelf) || errors.Is(err, mafia.ErrPlayerNotAlive) || errors.Is(err, mafia.ErrNotInGame) {
				_ = cb.Answer(c, "This vote is not for you!", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, msg, nil)
		yesCnt, noCnt := room.DefenceCounts()
		if room.Snapshot().Phase == mafia.PhaseJudgement {
			liveKB := toMafiaTDKeyboard(&mafia.InlineKeyboard{
				Rows: [][]mafia.InlineButton{
					{
						{Text: fmt.Sprintf("👍 %d", yesCnt), CallbackData: "mafia:def:" + room.CallbackNonce() + ":guilty"},
						{Text: fmt.Sprintf("👎 %d", noCnt), CallbackData: "mafia:def:" + room.CallbackNonce() + ":innocent"},
					},
				},
			})
			go func() {
				_, _ = c.EditMessageReplyMarkup(chatID, cb.MessageId, &gotdbot.EditMessageReplyMarkupOpts{
					ReplyMarkup: liveKB,
				})
			}()
		}
		return nil

	case strings.HasPrefix(data, "mafia:notify:"):
		parts := strings.Split(strings.TrimPrefix(data, "mafia:notify:"), ":")
		if len(parts) != 2 {
			_ = cb.Answer(c, "Invalid notification choice.", nil)
			return nil
		}
		targetChatID, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || targetChatID == 0 {
			_ = cb.Answer(c, "Invalid group ID.", nil)
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		ns := getMafiaNotifyStore()
		if parts[0] == "yes" {
			if err := ns.Subscribe(ctx, targetChatID, uid); err != nil {
				slog.Warn("[Mafia] Failed to save next-game notification subscription", "chat_id", targetChatID, "user_id", uid, "error", err)
				_ = cb.Answer(c, "Could not save your notification choice. Please try again.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
			_ = cb.Answer(c, "Subscribed! We'll DM you when the next game opens.", nil)
			go func() {
				_, _ = c.EditMessageText(chatID, cb.MessageId, "🔔 <b>Notification Enabled</b>\n\n<pre>You will be notified when the next Mafia game opens in this group.</pre>", &gotdbot.EditMessageTextOpts{ParseMode: "HTML"})
			}()
		} else {
			_ = ns.Unsubscribe(ctx, targetChatID, uid)
			_ = cb.Answer(c, "Okay, we won't notify you.", nil)
			go func() {
				_, _ = c.EditMessageText(chatID, cb.MessageId, "🔕 <b>No Problem</b>\n\n<pre>You won't be notified for the next game.</pre>", &gotdbot.EditMessageTextOpts{ParseMode: "HTML"})
			}()
		}
		return nil

	case strings.HasPrefix(data, "mafia:dmode:"):
		parts := strings.Split(strings.TrimPrefix(data, "mafia:dmode:"), ":")
		if len(parts) != 2 {
			_ = cb.Answer(c, "This game round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		room, ok := mafia.DefaultManager.GetRoomForUser(uid)
		if !ok {
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if !room.ValidCallbackNonce(parts[0]) {
			_ = cb.Answer(c, "This game round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		text, kb, err := room.SetDetectiveShootModeForRound(parts[0], uid, parts[1] == "shoot")
		if err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Mode switched!", nil)
		tdKB := toMafiaTDKeyboard(kb)
		go func() {
			_, _ = c.EditMessageText(chatID, cb.MessageId, text, &gotdbot.EditMessageTextOpts{
				ParseMode:   "HTML",
				ReplyMarkup: tdKB,
			})
		}()
		return nil

	case strings.HasPrefix(data, "mafia:act:"):
		parts := strings.Split(strings.TrimPrefix(data, "mafia:act:"), ":")
		if len(parts) != 3 {
			_ = cb.Answer(c, "Invalid action.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		targetID, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			_ = cb.Answer(c, "Invalid target.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		room, ok := mafia.DefaultManager.GetRoomForUser(uid)
		if !ok {
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if !room.ValidCallbackNonce(parts[0]) {
			_ = cb.Answer(c, "This game round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		var confirmMsg string
		if parts[1] == "detective_shoot" {
			confirmMsg, err = room.SubmitDetectiveShootForRound(parts[0], uid, targetID)
		} else {
			role, ok := mafia.RoleFromActionCode(parts[1])
			if !ok {
				_ = cb.Answer(c, "Unknown role action.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
			confirmMsg, err = room.SubmitNightActionForRound(parts[0], uid, role, targetID)
		}
		if err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Action recorded!", nil)
		go func() {
			_, _ = c.EditMessageText(chatID, cb.MessageId, confirmMsg, &gotdbot.EditMessageTextOpts{ParseMode: "HTML"})
		}()
		return nil

	case strings.HasPrefix(data, "mafia:jpick:"):
		parts := strings.Split(strings.TrimPrefix(data, "mafia:jpick:"), ":")
		if len(parts) != 3 {
			_ = cb.Answer(c, "Invalid selection.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		step := parts[1]
		targetID, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			_ = cb.Answer(c, "Invalid target.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		room, ok := mafia.DefaultManager.GetRoomForUser(uid)
		if !ok {
			_ = cb.Answer(c, "This Mafia game has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if !room.ValidCallbackNonce(parts[0]) {
			_ = cb.Answer(c, "This game round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		text, kb, done, err := room.SelectJournalistPickForRound(parts[0], uid, step, targetID)
		if err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if done {
			_ = cb.Answer(c, "Comparison locked in!", nil)
		} else if step == "reset" {
			_ = cb.Answer(c, "Selection reset.", nil)
		} else {
			_ = cb.Answer(c, "First target selected! Now pick the second.", nil)
		}
		tdKB := toMafiaTDKeyboard(kb)
		go func() {
			_, _ = c.EditMessageText(chatID, cb.MessageId, text, &gotdbot.EditMessageTextOpts{
				ParseMode:   "HTML",
				ReplyMarkup: tdKB,
			})
		}()
		return nil

	case strings.HasPrefix(data, "mafia:kamikaze:"):
		parts := strings.Split(strings.TrimPrefix(data, "mafia:kamikaze:"), ":")
		if len(parts) != 2 {
			_ = cb.Answer(c, "This game round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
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
		if !room.ValidCallbackNonce(parts[0]) {
			_ = cb.Answer(c, "This game round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		confirmMsg, err := room.SubmitKamikazeRevengeForRound(parts[0], uid, targetID)
		if err != nil {
			_ = cb.Answer(c, mafiaCallbackErrorText(err), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Revenge choice locked!", nil)
		go func() {
			_, _ = c.EditMessageText(chatID, cb.MessageId, confirmMsg, &gotdbot.EditMessageTextOpts{ParseMode: "HTML"})
		}()
		return nil

	case data == "mafia:profile":
		_ = cb.Answer(c, "Mafia Profile", nil)
		name, _ := mafiaUserInfo(c, uid)
		text, kb := buildMafiaProfileCard(c, uid, name, "mafia_", "")
		go func() {
			_, _ = c.EditMessageText(chatID, cb.MessageId, text, &gotdbot.EditMessageTextOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           kb,
			})
		}()
		return nil

	case data == "mafia:store":
		_ = cb.Answer(c, "Buff Store", nil)
		text, kb := buildMafiaStoreCard(uid, "mafia_", "mafia:profile")
		go func() {
			_, _ = c.EditMessageText(chatID, cb.MessageId, text, &gotdbot.EditMessageTextOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           kb,
			})
		}()
		return nil

	case strings.HasPrefix(data, "mafia:item:"):
		itemKey := strings.TrimPrefix(data, "mafia:item:")
		_ = cb.Answer(c, "Buff Details", nil)
		text, kb := buildMafiaStoreItemCard(uid, itemKey, "mafia_", "mafia:store")
		go func() {
			_, _ = c.EditMessageText(chatID, cb.MessageId, text, &gotdbot.EditMessageTextOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           kb,
			})
		}()
		return nil

	case strings.HasPrefix(data, "mafia:buy:"):
		itemKey := strings.TrimPrefix(data, "mafia:buy:")
		return handleMafiaBuyCallback(c, cb, itemKey, "mafia_", "mafia:store")

	case data == "mafia:roles":
		_ = cb.Answer(c, "Mafia Roles", nil)
		text, kb := buildMafiaRolesBrowserCard("mafia:", "mafia:profile")
		go func() {
			_, _ = c.EditMessageText(chatID, cb.MessageId, text, &gotdbot.EditMessageTextOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           kb,
			})
		}()
		return nil

	case strings.HasPrefix(data, "mafia:role:"):
		roleName := mafia.Role(strings.TrimPrefix(data, "mafia:role:"))
		_ = cb.Answer(c, string(roleName), nil)
		text, kb := buildMafiaRoleDetailCard(roleName, "mafia:roles")
		go func() {
			_, _ = c.EditMessageText(chatID, cb.MessageId, text, &gotdbot.EditMessageTextOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           kb,
			})
		}()
		return nil

	default:
		_ = cb.Answer(c, "Unknown Mafia action.", nil)
		return nil
	}
}

func onOffSmallCaps(v bool) string {
	if v {
		return "ᴏɴ"
	}
	return "ᴏꜰꜰ"
}

func buildMafiaGroupSettingsCard(gs mafia.GroupSettings) (string, *gotdbot.ReplyMarkupInlineKeyboard) {
	speedLabel := toSmallCaps(mafia.NormalizePhaseSpeed(gs.PhaseSpeed))
	text := fmt.Sprintf(
		"⚙️ <b>Mafia Group Settings</b>\n\n"+
			"<pre>• Buffs Enabled: %v\n"+
			"• Night Chat Mute: %v\n"+
			"• Detective Shoot Mode: %v\n"+
			"• Phase Speed: %s</pre>\n\n"+
			"<i>Only group admins or the game host can adjust these settings.</i>",
		gs.BuffsEnabled,
		gs.NightMuteEnabled,
		gs.DetectiveShootEnabled,
		html.EscapeString(mafia.NormalizePhaseSpeed(gs.PhaseSpeed)),
	)
	kb := &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "ʙᴜꜰꜰꜱ: " + onOffSmallCaps(gs.BuffsEnabled),
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("mafia:set:buffs")},
					Style: gotdbot.ButtonStyleDefault{},
				},
				{
					Text:  "ɴɪɢʜᴛ ᴍᴜᴛᴇ: " + onOffSmallCaps(gs.NightMuteEnabled),
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("mafia:set:night_mute")},
					Style: gotdbot.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "ᴅᴇᴛᴇᴄᴛɪᴠᴇ ꜱʜᴏᴏᴛ: " + onOffSmallCaps(gs.DetectiveShootEnabled),
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("mafia:set:det_shoot")},
					Style: gotdbot.ButtonStyleDefault{},
				},
				{
					Text:  "ꜱᴘᴇᴇᴅ: " + speedLabel,
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("mafia:set:speed")},
					Style: gotdbot.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "« ʙᴀᴄᴋ ᴛᴏ ʟᴏʙʙʏ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("mafia:settings:back")},
					Style: gotdbot.ButtonStylePrimary{},
				},
			},
		},
	}
	return text, kb
}

func getMafiaGroupTitleAndLink(c *gotdbot.Client, chatID int64) (string, string) {
	title := "the group"
	var link string
	if c == nil || chatID == 0 {
		return title, link
	}
	chat, err := c.GetChat(chatID)
	if err == nil && chat != nil {
		if strings.TrimSpace(chat.Title) != "" {
			title = strings.TrimSpace(chat.Title)
		}
		if sg, ok := chat.Type.(*gotdbot.ChatTypeSupergroup); ok && sg.SupergroupId != 0 {
			if info, sgErr := c.GetSupergroup(sg.SupergroupId); sgErr == nil && info != nil && info.Usernames != nil && len(info.Usernames.ActiveUsernames) > 0 {
				link = "https://t.me/" + strings.TrimPrefix(info.Usernames.ActiveUsernames[0], "@")
			}
		}
	}
	return title, link
}

func refreshMafiaLobbyMessage(c *gotdbot.Client, chatID int64) {
	if c == nil || chatID == 0 {
		return
	}
	room, ok := mafia.DefaultManager.GetRoom(chatID)
	if !ok || room.Snapshot().Phase != mafia.PhaseRegistration {
		return
	}
	mafiaPinMu.Lock()
	msgID := mafiaPinnedMsgs[chatID]
	mafiaPinMu.Unlock()
	if msgID == 0 {
		return
	}

	_, botUsername := botIdentity(c)
	cleanUser := strings.TrimPrefix(strings.TrimSpace(botUsername), "@")
	var lobbyKB *mafia.InlineKeyboard
	if cleanUser != "" {
		lobbyKB = &mafia.InlineKeyboard{
			Rows: [][]mafia.InlineButton{
				{
					{Text: "ᴊᴏɪɴ ɢᴀᴍᴇ", URL: fmt.Sprintf("https://t.me/%s?start=mafia_join_%d", cleanUser, chatID)},
				},
			},
		}
	}
	lobbyText := room.RegistrationLobbyHTML()
	_, formattedKB, bannerName := formatMafiaGroupMessage("Registration Open", lobbyKB)
	tdKB := toMafiaTDKeyboard(formattedKB)

	go func() {
		if mafiaBannerPath(bannerName) != "" {
			if _, err := c.EditMessageCaption(chatID, msgID, lobbyText, &gotdbot.EditMessageCaptionOpts{
				ParseMode:   "HTML",
				ReplyMarkup: tdKB,
			}); err == nil {
				return
			}
		}
		_, _ = c.EditMessageText(chatID, msgID, lobbyText, &gotdbot.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           tdKB,
		})
	}()
}

func handleMafiaDeepLinkJoin(c *gotdbot.Client, m *gotdbot.Message, payload string) error {
	if c == nil || m == nil {
		return nil
	}
	rawID := strings.TrimPrefix(payload, "mafia_join_")
	targetChatID, err := strconv.ParseInt(strings.TrimSpace(rawID), 10, 64)
	if err != nil || targetChatID >= 0 {
		_, sendErr := c.SendMessage(m.ChatId, "⚠️ Invalid Mafia lobby link.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}

	uid := m.SenderID()
	if uid <= 0 {
		uid = m.ChatId
	}
	name := firstName(c, m)
	if strings.TrimSpace(name) == "" {
		name, _ = mafiaUserInfo(c, uid)
	}
	_, username := mafiaUserInfo(c, uid)

	room, count, joinErr := mafia.DefaultManager.JoinRoom(targetChatID, uid, name, username)
	if joinErr != nil {
		_, sendErr := c.SendMessage(m.ChatId, fmt.Sprintf("⚠️ <b>Could not join Mafia:</b>\n<pre>%s.</pre>", html.EscapeString(joinErr.Error())), &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}

	title, groupLink := getMafiaGroupTitleAndLink(c, targetChatID)
	snap := room.Snapshot()
	text := fmt.Sprintf(
		"✅ <b>Joined Mafia in %s</b>\n\n"+
			"<pre>You're in the lobby (%d / %d players). Stay tuned here for your secret role!</pre>",
		html.EscapeString(title),
		count,
		snap.MaxPlayers,
	)
	var kb *gotdbot.ReplyMarkupInlineKeyboard
	if groupLink != "" {
		kb = &gotdbot.ReplyMarkupInlineKeyboard{
			Rows: [][]gotdbot.InlineKeyboardButton{
				{
					{
						Text:  "« ʙᴀᴄᴋ ᴛᴏ ɢʀᴏᴜᴘ",
						Type:  &gotdbot.InlineKeyboardButtonTypeUrl{Url: groupLink},
						Style: gotdbot.ButtonStylePrimary{},
					},
				},
			},
		}
	}
	_, sendErr := c.SendMessage(m.ChatId, text, &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           kb,
	})
	refreshMafiaLobbyMessage(c, targetChatID)
	return sendErr
}

func notifyOptedInMafiaPlayers(c *gotdbot.Client, chatID int64, botUsername string) {
	if c == nil || chatID >= 0 {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		subs, err := getMafiaNotifyStore().PopSubscribers(ctx, chatID)
		cancel()
		if err != nil {
			slog.Warn("[Mafia] Failed to pop next-game notification subscribers", "chat_id", chatID, "error", err)
			return
		}
		if len(subs) == 0 {
			return
		}
		room, ok := mafia.DefaultManager.GetRoom(chatID)
		if !ok {
			return
		}
		snap := room.Snapshot()
		joined := make(map[int64]bool, len(snap.Players))
		for _, p := range snap.Players {
			joined[p.ID] = true
		}

		title, _ := getMafiaGroupTitleAndLink(c, chatID)
		cleanUser := strings.TrimPrefix(strings.TrimSpace(botUsername), "@")
		text := fmt.Sprintf(
			"🎭 <b>New Mafia Game Open in %s!</b>\n\n"+
				"<pre>A new lobby just opened. Tap below to join via DM!</pre>",
			html.EscapeString(title),
		)
		var kb *gotdbot.ReplyMarkupInlineKeyboard
		if cleanUser != "" {
			kb = &gotdbot.ReplyMarkupInlineKeyboard{
				Rows: [][]gotdbot.InlineKeyboardButton{
					{
						{
							Text:  "ᴊᴏɪɴ ɢᴀᴍᴇ",
							Type:  &gotdbot.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?start=mafia_join_%d", cleanUser, chatID)},
							Style: gotdbot.ButtonStylePrimary{},
						},
					},
				},
			}
		}
		for _, uid := range subs {
			if uid <= 0 || joined[uid] {
				continue
			}
			_, _ = c.SendMessage(uid, text, &gotdbot.SendMessageOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           kb,
			})
		}
	}()
}
