/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/economy"
	"github.com/codera1ex/crispy-music/internal/games"
	"github.com/codera1ex/crispy-music/internal/store"

	"github.com/AshokShau/gotdbot"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

const (
	wordGridRefreshCooldown = 3 * time.Second
	wordGridPrivateMsg      = "🎮 <b>ᴡᴏʀᴅ ɢʀɪᴅ · ɢʀᴏᴜᴘ ᴏɴʟʏ</b>\n\n<pre>┌ Scope : Groups only\n└ Run /new in a group</pre>"
	wordGridAnonSenderMsg   = "ℹ Anonymous admins or channel senders cannot play Word Grid commands. Please send as your personal account."
	wordGridRestartNotice   = "⚠️ Bot restarted — your active Word Grid round has ended. Send /new whenever you're ready for a fresh round!"
)

var errDuelConflictInChat = errors.New("a 1v1 duel is currently active in this chat")

func recoverWordGridPanic(label string) {
	if r := recover(); r != nil {
		slog.Error("[WordGrid] Recovered panic in async goroutine",
			"context", label,
			"panic", r,
			"stack", string(debug.Stack()),
		)
	}
}

func initWordGridPersistenceAndNotify(c *gotdbot.Client) {
	fileStore := games.NewFileStateStore(filepath.Join("data", "wordgrid_state.json"))
	games.DefaultManager.AttachStateStore(fileStore)

	var db *mongo.Database
	if store.Instance != nil {
		db = store.Instance.DB
	}

	settingsStore := games.NewChatSettingsStore(db)
	games.DefaultManager.AttachSettingsStore(settingsStore)
	if db != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := settingsStore.EnsureIndexes(ctx); err != nil {
				slog.Warn("[WordGrid][Settings] EnsureIndexes failed", "error", err)
			}
		}()
	}

	var activeStore *games.ActiveGameStore
	if games.IsPersistEnabled() {
		activeStore = games.NewActiveGameStore(db)
		games.DefaultManager.AttachActiveStore(activeStore)
		if db != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if err := activeStore.EnsureIndexes(ctx); err != nil {
				slog.Warn("[WordGrid][Persist] EnsureIndexes failed", "error", err)
			}
			cancel()
		}
	}

	statsStore := games.NewStatsStore(db)
	games.DefaultManager.AttachStatsStore(statsStore)
	telemetry := games.NewTelemetryTracker(db)
	games.DefaultManager.AttachTelemetry(telemetry)
	if db != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := statsStore.EnsureIndexes(ctx); err != nil {
				slog.Warn("[WordGrid][Stats] EnsureIndexes failed", "error", err)
			}
			if err := telemetry.EnsureIndexes(ctx); err != nil {
				slog.Warn("[WordGrid][Telemetry] EnsureIndexes failed", "error", err)
			}
		}()
	}
	initWordGridPhase4(db, statsStore, telemetry, fileStore)

	interrupted := games.DefaultManager.PopInterruptedChats()
	if c == nil {
		return
	}

	go func(chats []int64, as *games.ActiveGameStore) {
		defer recoverWordGridPanic("startup_recovery")
		time.Sleep(2 * time.Second)
		restored := make(map[int64]bool)
		if as != nil {
			restored = recoverWordGridGames(c, as)
		}
		for _, chatID := range chats {
			if chatID >= 0 || restored[chatID] {
				continue
			}
			if _, err := c.SendMessage(chatID, wordGridRestartNotice, &gotdbot.SendMessageOpts{ParseMode: "HTML"}); err != nil {
				slog.Warn("[WordGrid] Failed to send restart expiry notice", "chat_id", chatID, "error", err)
			}
		}
	}(interrupted, activeStore)
}

func recoverWordGridGames(c *gotdbot.Client, activeStore *games.ActiveGameStore) map[int64]bool {
	restored := make(map[int64]bool)
	if c == nil || activeStore == nil {
		return restored
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	snaps, err := activeStore.LoadAllSnapshots(ctx)
	cancel()
	if err != nil {
		slog.Warn("[WordGrid][Persist] LoadAllSnapshots failed", "error", err)
		return restored
	}

	for _, snap := range snaps {
		if snap.ChatID >= 0 {
			_ = activeStore.DeleteSnapshot(context.Background(), snap.ChatID)
			continue
		}
		remaining := time.Until(snap.Deadline)
		if remaining <= 0 {
			// Expired while bot was offline: close round, edit board, delete snapshot, mint NO coins.
			if snap.BoardMessageID != 0 {
				expiredMsg := "⏱ <b>Round ended while the bot was restarting.</b>\nSend /new to start a fresh round!"
				if snap.BoardIsText {
					_, _ = c.EditMessageText(snap.ChatID, snap.BoardMessageID, expiredMsg, &gotdbot.EditMessageTextOpts{ParseMode: "HTML"})
				} else {
					_, _ = c.EditMessageCaption(snap.ChatID, snap.BoardMessageID, expiredMsg, &gotdbot.EditMessageCaptionOpts{ParseMode: "HTML"})
				}
			}
			_ = activeStore.DeleteSnapshot(context.Background(), snap.ChatID)
			continue
		}

		// Live round: verify board message still exists with one safe Telegram call.
		if snap.BoardMessageID == 0 {
			_ = activeStore.DeleteSnapshot(context.Background(), snap.ChatID)
			continue
		}
		if msg, getErr := c.GetMessage(snap.ChatID, snap.BoardMessageID); getErr != nil || msg == nil || msg.Id == 0 {
			slog.Info("[WordGrid][Persist] Board message missing; aborting snapshot", "chat_id", snap.ChatID, "msg_id", snap.BoardMessageID)
			_ = activeStore.DeleteSnapshot(context.Background(), snap.ChatID)
			continue
		}

		g := games.DefaultManager.RestoreGame(snap, remaining, func(_ int64, summary *games.RoundSummary) {
			if summary == nil {
				return
			}
			go func() {
				defer recoverWordGridPanic("restore_timeout")
				_ = editWordGridBoardMedia(c, summary, false, true)
				postWordGridSummary(c, summary)
			}()
		})
		if g == nil {
			_ = activeStore.DeleteSnapshot(context.Background(), snap.ChatID)
			continue
		}
		games.DefaultManager.SetFinalClueHandler(snap.ChatID, func(summary *games.RoundSummary) {
			if summary == nil {
				return
			}
			_ = editWordGridBoardCaptionOnly(c, summary)
		})
		restored[snap.ChatID] = true
		slog.Info("[WordGrid][Persist] Resumed active round", "chat_id", snap.ChatID, "game_id", snap.GameID, "remaining", remaining.Round(time.Second))
	}
	return restored
}

// ShutdownWordGrid flushes active Word Grid snapshots to storage on graceful shutdown (SIGTERM).
func ShutdownWordGrid() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	games.DefaultManager.FlushSnapshots(ctx)
}

func toggleWordGridQuietHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, wordGridPrivateMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	if !isGroupHelpAdmin(c, m) {
		_, err := c.SendMessage(m.ChatId, "⛔ <b>Admins Only</b> · Only group administrators can toggle Word Grid quiet mode.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	next := !games.DefaultManager.IsQuietInvalid(m.ChatId)
	games.DefaultManager.SetQuietInvalid(m.ChatId, next)

	var text string
	if next {
		text = "🔇 <b>Word Grid Quiet Mode: ON</b>\nInvalid guesses (<code>❌ Not in this grid</code>) will be silently ignored. Unlock &amp; duplicate cards remain active."
	} else {
		text = "🔊 <b>Word Grid Quiet Mode: OFF</b>\nAll candidate guesses will receive feedback replies."
	}
	_, err := c.SendMessage(m.ChatId, text, &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return err
}

const wordGridLockShards = 256

var (
	wordGridGuessLockPool      [wordGridLockShards]sync.Mutex
	wordGridMediaLockPool      [wordGridLockShards]sync.Mutex
	wordGridUserLockPool       [wordGridLockShards]sync.Mutex
	wordGridDailyMediaLockPool [wordGridLockShards]sync.Mutex
)

func getWordGridGuessLock(chatID int64) *sync.Mutex {
	return &wordGridGuessLockPool[uint64(chatID)&(wordGridLockShards-1)]
}

func getWordGridMediaLock(chatID int64) *sync.Mutex {
	return &wordGridMediaLockPool[uint64(chatID)&(wordGridLockShards-1)]
}

func getWordGridUserLock(userID int64) *sync.Mutex {
	return &wordGridUserLockPool[uint64(userID)&(wordGridLockShards-1)]
}

func getWordGridDailyMediaLock(userID int64) *sync.Mutex {
	return &wordGridDailyMediaLockPool[uint64(userID)&(wordGridLockShards-1)]
}

func newWordGridHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, wordGridPrivateMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	if m.SenderID() <= 0 {
		_, err := c.SendMessage(m.ChatId, wordGridAnonSenderMsg, &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	err := startWordGridRound(c, m.ChatId, m.SenderID(), m.Id)
	if err != nil {
		if errors.Is(err, errDuelConflictInChat) {
			_, sendErr := c.SendMessage(m.ChatId, "⚔️ A <b>1v1 Blitz Duel</b> is currently pending or active in this chat. Finish it before starting <code>/new</code>.", &gotdbot.SendMessageOpts{
				ParseMode: "HTML",
				ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			})
			return sendErr
		}
		if errors.Is(err, games.ErrGameAlreadyActive) {
			_, sendErr := c.SendMessage(m.ChatId, "🧩 A <b>Word Grid</b> round is already running in this chat. Use <code>/endgame</code> to finish it.", &gotdbot.SendMessageOpts{
				ParseMode: "HTML",
				ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			})
			return sendErr
		}
		var cdErr *games.CooldownError
		if errors.As(err, &cdErr) {
			secs := int(cdErr.Remaining.Seconds()) + 1
			_, sendErr := c.SendMessage(m.ChatId, fmt.Sprintf("⏳ <b>ᴡᴏʀᴅ ɢʀɪᴅ · ᴄᴏᴏʟᴅᴏᴡɴ</b>\n\n<pre>┌ Wait : %ds\n└ Try /new again soon</pre>", secs), &gotdbot.SendMessageOpts{
				ParseMode: "HTML",
				ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			})
			return sendErr
		}
		_, sendErr := c.SendMessage(m.ChatId, "⚠ Could not start Word Grid right now. Please try again.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}
	return nil
}

const wordGridCommandCooldown = 15 * time.Second

func gridCommandHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, wordGridPrivateMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}

	summary, oldBoardMsgID, acquiredAt, remaining, ok := games.DefaultManager.TryAcquireGridCommand(m.ChatId, wordGridCommandCooldown)
	if !ok {
		if remaining > 0 {
			secs := int(remaining.Seconds()) + 1
			_, err := c.SendMessage(m.ChatId, fmt.Sprintf("⏳ Please wait <b>%ds</b> before re-posting the grid.", secs), &gotdbot.SendMessageOpts{
				ParseMode: "HTML",
				ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			})
			return err
		}
		_, err := c.SendMessage(m.ChatId, "ℹ No active <b>Word Grid</b> round in this chat. Start one with <code>/new</code>.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	go func(chatID, prevMsgID int64, acq time.Time, snap *games.RoundSummary) {
		defer recoverWordGridPanic("grid_command")
		caption := formatWordGridBoardHTML(snap)
		markup := wordGridBoardKeyboardForClient(c, snap.GameID)
		var (
			msg         *gotdbot.Message
			sendErr     error
			boardIsText bool
		)
		if tmpPath, pngErr := writeWordGridTempPNG(snap); pngErr == nil {
			defer os.Remove(tmpPath)
			msg, sendErr = c.SendPhoto(chatID, gotdbot.InputFileLocal{Path: tmpPath}, &gotdbot.SendPhotoOpts{
				Caption:     caption,
				ParseMode:   "HTML",
				Width:       960,
				Height:      960,
				ReplyMarkup: markup,
			})
		} else {
			sendErr = pngErr
		}
		if sendErr != nil {
			boardIsText = true
			msg, sendErr = c.SendMessage(chatID, caption, &gotdbot.SendMessageOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           markup,
			})
		}
		if sendErr != nil || msg == nil || msg.Id == 0 {
			games.DefaultManager.RefundGridCommand(chatID, acq)
			return
		}
		// Keep network SendPhoto outside MediaLock and perform BoardMessageID swap + old keyboard strip under MediaLock.
		mediaMu := getWordGridMediaLock(chatID)
		mediaMu.Lock()
		games.DefaultManager.SetBoardMessage(chatID, snap.GameID, msg.Id, boardIsText)
		if prevMsgID != 0 && prevMsgID != msg.Id {
			_, _ = c.EditMessageReplyMarkup(chatID, prevMsgID, nil)
		}
		mediaMu.Unlock()
	}(m.ChatId, oldBoardMsgID, acquiredAt, summary)
	return nil
}

func startWordGridRound(c *gotdbot.Client, chatID, starterID, replyToMsgID int64) error {
	_ = replyToMsgID
	if dm := getDuelManager(); dm != nil && dm.HasActiveDuelInChat(chatID) {
		return errDuelConflictInChat
	}
	game, err := games.DefaultManager.StartGameWithStarter(chatID, starterID, func(_ int64, summary *games.RoundSummary) {
		if summary == nil {
			return
		}
		go func() {
			_ = editWordGridBoardMedia(c, summary, false, true)
			postWordGridSummary(c, summary)
		}()
	})
	if err != nil {
		return err
	}

	games.DefaultManager.SetFinalClueHandler(chatID, func(summary *games.RoundSummary) {
		if summary == nil {
			return
		}
		_ = editWordGridBoardCaptionOnly(c, summary)
	})

	gameSummary := game.Summary()
	caption := formatWordGridBoardHTML(gameSummary)
	markup := wordGridBoardKeyboardForClient(c, gameSummary.GameID)

	var (
		msg         *gotdbot.Message
		sendErr     error
		boardIsText bool
	)

	if tmpPath, pngErr := writeWordGridTempPNG(gameSummary); pngErr == nil {
		defer os.Remove(tmpPath)
		msg, sendErr = c.SendPhoto(chatID, gotdbot.InputFileLocal{Path: tmpPath}, &gotdbot.SendPhotoOpts{
			Caption:     caption,
			ParseMode:   "HTML",
			Width:       960,
			Height:      960,
			ReplyMarkup: markup,
		})
	} else {
		sendErr = pngErr
	}

	if sendErr != nil {
		boardIsText = true
		msg, sendErr = c.SendMessage(chatID, caption, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
	}

	if sendErr != nil || msg == nil || msg.Id == 0 {
		games.DefaultManager.AbortGame(chatID)
		if sendErr == nil {
			return errors.New("empty board message response")
		}
		return sendErr
	}

	games.DefaultManager.SetBoardMessage(chatID, gameSummary.GameID, msg.Id, boardIsText)
	if tel := games.DefaultManager.Telemetry(); tel != nil {
		tel.Emit(games.EventRoundStarted, chatID, starterID, 1)
	}
	go func(cid int64) {
		defer recoverWordGridPanic("fetch_member_count")
		if count := fetchWordGridGroupMemberCount(c, cid); count > 0 {
			games.DefaultManager.SetMemberCount(cid, count)
		}
	}(chatID)
	return nil
}

func fetchWordGridGroupMemberCount(c *gotdbot.Client, chatID int64) int {
	if c == nil || chatID >= 0 {
		return 0
	}
	chat, err := c.GetChat(chatID)
	if err != nil || chat == nil || chat.Type == nil {
		return 0
	}
	switch t := chat.Type.(type) {
	case *gotdbot.ChatTypeSupergroup:
		if t != nil && t.SupergroupId != 0 {
			if info, err := c.GetSupergroupFullInfo(t.SupergroupId); err == nil && info != nil {
				return int(info.MemberCount)
			}
		}
	case *gotdbot.ChatTypeBasicGroup:
		if t != nil && t.BasicGroupId != 0 {
			if info, err := c.GetBasicGroupFullInfo(t.BasicGroupId); err == nil && info != nil {
				return len(info.Members)
			}
		}
	}
	return 0
}

func endWordGridHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, wordGridPrivateMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	if !isGroupHelpAdmin(c, m) && !games.DefaultManager.IsStarter(m.ChatId, m.SenderID()) {
		_, err := c.SendMessage(m.ChatId, "⛔ <b>Admins or Starter Only</b> · Only group administrators or the player who started the round can end it.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	summary, ok := games.DefaultManager.EndGame(m.ChatId)
	if !ok || summary == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ No active <b>Word Grid</b> round in this chat.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	_ = editWordGridBoardMedia(c, summary, false, true)
	postWordGridSummary(c, summary)
	return nil
}

func canCloseWordGridCard(c *gotdbot.Client, chatID, senderID, ownerID int64) bool {
	if senderID <= 0 {
		return false
	}
	if chatID > 0 {
		return true
	}
	if ownerID > 0 && senderID == ownerID {
		return true
	}
	return isGroupAdminUserID(c, chatID, senderID)
}

func wordGridCallbackHandler(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery) error {
	if c == nil || cb == nil {
		return nil
	}
	if cb.SenderUserId <= 0 {
		_ = cb.Answer(c, "⚠️ Invalid user.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}
	data := cb.DataString()
	if strings.HasPrefix(data, "wg_lb:") {
		return handleLeaderboardCallback(c, cb, strings.TrimPrefix(data, "wg_lb:"))
	}
	if data == "wg_badges" || strings.HasPrefix(data, "wg_badges:") {
		return handleBadgesCallback(c, cb)
	}
	if data == "wg_mystats" {
		return handleMyStatsCallback(c, cb)
	}
	if data == "wg_daily_end" {
		return handleDailyEndCallback(c, cb)
	}
	if data == "wg_daily_hint" {
		_ = cb.Answer(c, "💡 Type any 3–8 letter word directly in chat to solve today's Daily Challenge!", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	if data == "wg_daily_rules" {
		_ = cb.Answer(c, "📖 Find all 10 words on today's shared 8×8 IST grid! Everyone gets the same puzzle.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	if data == "wg_close" || strings.HasPrefix(data, "wg_close:") {
		var ownerID int64
		if strings.HasPrefix(data, "wg_close:") {
			ownerID, _ = strconv.ParseInt(strings.TrimPrefix(data, "wg_close:"), 10, 64)
		}
		if !canCloseWordGridCard(c, cb.ChatId, cb.SenderUserId, ownerID) {
			_ = cb.Answer(c, "Only the card owner can close this.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Closed", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		_ = c.DeleteMessages(cb.ChatId, []int64{cb.MessageId}, &gotdbot.DeleteMessagesOpts{Revoke: true})
		return nil
	}
	if cb.ChatId >= 0 {
		_ = cb.Answer(c, "⚠️ Word Grid can only be played inside group chats.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}

	if strings.HasPrefix(data, "wg_duel_accept:") {
		return handleDuelAcceptCallback(c, cb, strings.TrimPrefix(data, "wg_duel_accept:"))
	}
	if strings.HasPrefix(data, "wg_duel_decline:") {
		return handleDuelDeclineCallback(c, cb, strings.TrimPrefix(data, "wg_duel_decline:"))
	}
	if strings.HasPrefix(data, "wg_duel_rematch:") {
		return handleDuelRematchCallback(c, cb, strings.TrimPrefix(data, "wg_duel_rematch:"))
	}
	if strings.HasPrefix(data, "wg_hint:") {
		gameID, current := wordGridCallbackGameID(cb.ChatId, strings.TrimPrefix(data, "wg_hint:"))
		if !current {
			_ = cb.Answer(c, "This round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		var cost int64
		purchase, err := games.DefaultManager.AcquireHintPurchaseForGame(cb.ChatId, cb.SenderUserId, gameID, func(p games.HintPurchase) error {
			var spendErr error
			cost, spendErr = spendWordGridHintCoins(cb.ChatId, cb.SenderUserId, p.GameID, p.AttemptID, p.Slot)
			return spendErr
		}, func(p games.HintPurchase) {
			refundWordGridHintCoins(cb.ChatId, cb.SenderUserId, p.GameID, p.AttemptID, p.Slot, cost)
		})
		if err != nil {
			switch {
			case errors.Is(err, games.ErrMaxHintsReached):
				_ = cb.Answer(c, "⚠️ You've already used all 2 hints this round!", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			case errors.Is(err, games.ErrNoUnfoundWords):
				_ = cb.Answer(c, "🏁 No unfound target words remaining.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			case errors.Is(err, economy.ErrInsufficientBalance):
				_ = cb.Answer(c, fmt.Sprintf("🪙 Not enough coins! You need %d 🪙 for a hint.", cost), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			case errors.Is(err, economy.ErrWalletFrozen):
				_ = cb.Answer(c, "🧊 Your wallet is currently frozen.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			default:
				_ = cb.Answer(c, "⚠ Could not unlock a hint right now.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			}
			return nil
		}
		pw, hintNum := purchase.Word, purchase.Slot
		firstChar := '?'
		if len(pw.Word) > 0 {
			firstChar = rune(pw.Word[0])
		}
		_ = cb.Answer(c, fmt.Sprintf("💡 Hint #%d (-%d 🪙)\nStarts with '%c' at Row %d, Col %d!", hintNum, cost, firstChar, pw.StartRow+1, pw.StartCol+1), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}

	if strings.HasPrefix(data, "wg_end:") {
		gameID, current := wordGridCallbackGameID(cb.ChatId, strings.TrimPrefix(data, "wg_end:"))
		if !current {
			_ = cb.Answer(c, "This round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if !isGroupAdminUserID(c, cb.ChatId, cb.SenderUserId) && !games.DefaultManager.IsStarter(cb.ChatId, cb.SenderUserId) {
			_ = cb.Answer(c, "⛔ Only admins or the round starter can end this round.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		summary, ok := games.DefaultManager.EndGameForGame(cb.ChatId, gameID)
		if !ok || summary == nil {
			_ = cb.Answer(c, "🏁 This round has already ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
			return nil
		}
		_ = cb.Answer(c, "🛑 Round ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		_ = editWordGridBoardMedia(c, summary, false, true)
		postWordGridSummary(c, summary)
		return nil
	}

	if strings.HasPrefix(data, "wg_refresh:") {
		gameID, current := wordGridCallbackGameID(cb.ChatId, strings.TrimPrefix(data, "wg_refresh:"))
		if !current {
			_ = cb.Answer(c, "This round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		summary, oldBoardMsgID, acquiredAt, remaining, ok := games.DefaultManager.TryAcquireGridCommandForGame(cb.ChatId, gameID, wordGridCommandCooldown)
		if !ok {
			if remaining > 0 {
				secs := int(remaining.Seconds()) + 1
				_ = cb.Answer(c, fmt.Sprintf("⏳ Please wait %ds before refreshing the grid.", secs), &gotdbot.CallbackAnswerOpts{ShowAlert: false})
				return nil
			}
			_ = cb.Answer(c, "🏁 This round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
			return nil
		}
		_ = cb.Answer(c, "🔄 Refreshing grid...", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		_ = oldBoardMsgID
		go func(chatID int64, acq time.Time, snap *games.RoundSummary) {
			defer recoverWordGridPanic("refresh_callback")
			if err := editWordGridBoardMedia(c, snap, true, false); err != nil {
				games.DefaultManager.RefundGridCommand(chatID, acq)
			}
		}(cb.ChatId, acquiredAt, summary)
		return nil
	}

	if data == "wg_new" {
		err := startWordGridRound(c, cb.ChatId, cb.SenderUserId, 0)
		if err != nil {
			if errors.Is(err, games.ErrGameAlreadyActive) {
				_ = cb.Answer(c, "🧩 A Word Grid round is already active in this chat!", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
			var cdErr *games.CooldownError
			if errors.As(err, &cdErr) {
				secs := int(cdErr.Remaining.Seconds()) + 1
				_ = cb.Answer(c, fmt.Sprintf("⏳ Please wait %ds before starting a new round.", secs), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
			_ = cb.Answer(c, "⚠ Could not start a new round right now.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
			return nil
		}
		_ = cb.Answer(c, "🎮 New Word Grid round started!", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}

	_ = cb.Answer(c, "⚠️ Unknown Word Grid action.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
	return nil
}

func extractWordGridGuessText(m *gotdbot.Message) string {
	if m == nil {
		return ""
	}
	if text := strings.TrimSpace(m.Text()); text != "" {
		return text
	}
	if mt, ok := m.Content.(*gotdbot.MessageText); ok && mt != nil && mt.Text != nil {
		return strings.TrimSpace(mt.Text.Text)
	}
	return ""
}

type wordGridGuessRoute uint8

const (
	routeNone wordGridGuessRoute = iota
	routeDuel
	routeGroup
	routeDaily
)

func resolveWordGridGuessRouteWithManagers(
	duelMgr *games.DuelManager,
	gameMgr *games.GameManager,
	dailyMgr *games.DailyManager,
	chatID, userID int64,
	now time.Time,
) wordGridGuessRoute {
	if userID <= 0 || chatID == 0 {
		return routeNone
	}
	if chatID < 0 && duelMgr != nil && duelMgr.HasActiveParticipant(chatID, userID) {
		return routeDuel
	}
	if chatID < 0 && gameMgr != nil && gameMgr.HasActiveGame(chatID) {
		return routeGroup
	}
	if dailyMgr != nil && dailyMgr.HasActiveSessionInChat(userID, chatID, now) {
		return routeDaily
	}
	return routeNone
}

func handleWordGridGuess(c *gotdbot.Client, update *gotdbot.UpdateNewMessage) error {
	if c == nil || update == nil || update.Message == nil {
		return gotdbot.ContinueGroups
	}
	m := update.Message
	if m.IsOutgoing || m.ForwardInfo != nil {
		return gotdbot.ContinueGroups
	}
	uid := m.SenderID()
	if uid <= 0 {
		return gotdbot.ContinueGroups
	}

	route := resolveWordGridGuessRouteWithManagers(getDuelManager(), games.DefaultManager, getDailyManager(), m.ChatId, uid, time.Now())
	if route == routeNone {
		return gotdbot.ContinueGroups
	}

	text := extractWordGridGuessText(m)
	if text == "" || strings.HasPrefix(text, "/") || !games.IsQuickWordCandidate(text) {
		return gotdbot.ContinueGroups
	}
	slog.Debug("[WordGrid] Raw group msg", "chat_id", m.ChatId, "user_id", uid, "route", route, "text", text)

	switch route {
	case routeDuel:
		go func() {
			defer recoverWordGridPanic("duel_guess")
			processDuelGuessAsync(c, m, text)
		}()
	case routeGroup:
		go func() {
			defer recoverWordGridPanic("group_guess")
			processWordGridGuessAsync(c, m, text)
		}()
	case routeDaily:
		go func() {
			defer recoverWordGridPanic("daily_guess")
			processDailyGuessAsync(c, m, text)
		}()
	}
	return gotdbot.ContinueGroups
}

func processWordGridGuessAsync(c *gotdbot.Client, m *gotdbot.Message, word string) {
	if c == nil || m == nil {
		return
	}

	// Serialize guess state mutation per chat without holding the lock across network/render/DB I/O.
	guessMu := getWordGridGuessLock(m.ChatId)
	guessMu.Lock()

	if !games.DefaultManager.HasActiveGame(m.ChatId) {
		guessMu.Unlock()
		return
	}

	playerName := firstName(c, m)
	playerID := m.SenderID()

	outcome, completedSummary := games.DefaultManager.ProcessGuess(
		m.ChatId,
		word,
		playerName,
		playerID,
		func(summary *games.RoundSummary) {
			if summary == nil {
				return
			}
			go func(snap *games.RoundSummary) {
				defer recoverWordGridPanic("board_edit")
				_ = editWordGridBoardMedia(c, snap, true, false)
			}(summary)
		},
	)

	// Re-check active game for non-completion guesses so late goroutines never post orphaned replies after round end.
	if completedSummary == nil && !games.DefaultManager.HasActiveGame(m.ChatId) {
		guessMu.Unlock()
		return
	}

	var (
		replyText   string
		replyMarkup gotdbot.ReplyMarkup
	)
	switch outcome.Result {
	case games.GuessTargetHit, games.GuessBonusHit:
		boardMsgID := games.DefaultManager.GetBoardMessageID(m.ChatId)
		if boardMsgID == 0 && completedSummary != nil {
			boardMsgID = completedSummary.BoardMessageID
		}
		replyText = formatWordUnlockedHTML(playerName, outcome, outcome.Result == games.GuessBonusHit)
		replyMarkup = goToGridKeyboard(m.ChatId, boardMsgID)
	case games.GuessAlreadyFound:
		finder := strings.TrimSpace(outcome.FoundBy)
		if finder == "" {
			finder = "another player"
		}
		replyText = fmt.Sprintf("♻️ <code>%s</code> was already found by <b>%s</b>!", html.EscapeString(outcome.Word), html.EscapeString(finder))
	default:
		if !games.DefaultManager.IsQuietInvalid(m.ChatId) {
			norm := strings.ToUpper(strings.TrimSpace(word))
			replyText = fmt.Sprintf("❌ <code>%s</code> is not in this grid!", html.EscapeString(norm))
		}
	}
	guessMu.Unlock()

	if replyText != "" {
		_, _ = c.SendMessage(m.ChatId, replyText, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			ReplyMarkup:           replyMarkup,
		})
	}

	if completedSummary != nil {
		_ = editWordGridBoardMedia(c, completedSummary, false, true)
		postWordGridSummary(c, completedSummary)
	}
}

func writeWordGridTempPNG(summary *games.RoundSummary) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pngBytes, err := games.RenderWordGridPNGContext(ctx, summary)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp("", "wordgrid-*.png")
	if err != nil {
		return "", err
	}
	path := f.Name()
	if _, err := f.Write(pngBytes); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func editWordGridBoardCaptionOnly(c *gotdbot.Client, summary *games.RoundSummary) error {
	if c == nil || summary == nil || summary.ChatID == 0 || summary.BoardMessageID == 0 {
		return nil
	}

	mediaMu := getWordGridMediaLock(summary.ChatID)
	mediaMu.Lock()
	defer mediaMu.Unlock()

	if !games.DefaultManager.IsBoardEditCurrent(summary.ChatID, summary.EditSeq) {
		return nil
	}

	caption := formatWordGridBoardHTML(summary)
	markup := wordGridBoardKeyboardForClient(c, summary.GameID)
	if summary.BoardIsText {
		_, err := c.EditMessageText(summary.ChatID, summary.BoardMessageID, caption, &gotdbot.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
		return err
	}
	_, err := c.EditMessageCaption(summary.ChatID, summary.BoardMessageID, caption, &gotdbot.EditMessageCaptionOpts{
		ParseMode:   "HTML",
		ReplyMarkup: markup,
	})
	return err
}

func editWordGridBoardMedia(c *gotdbot.Client, summary *games.RoundSummary, keepButton, isFinal bool) error {
	if c == nil || summary == nil || summary.ChatID == 0 || summary.BoardMessageID == 0 {
		return nil
	}
	if isFinal {
		summary.RevealAll = true
	}

	mediaMu := getWordGridMediaLock(summary.ChatID)
	mediaMu.Lock()
	defer mediaMu.Unlock()

	if !isFinal && !games.DefaultManager.IsBoardEditCurrent(summary.ChatID, summary.EditSeq) {
		return nil
	}

	caption := formatWordGridBoardHTML(summary)
	var markup gotdbot.ReplyMarkup
	if keepButton {
		markup = wordGridBoardKeyboardForClient(c, summary.GameID)
	}

	if summary.BoardIsText {
		_, err := c.EditMessageText(summary.ChatID, summary.BoardMessageID, caption, &gotdbot.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
		return err
	}

	tmpPath, err := writeWordGridTempPNG(summary)
	if err != nil {
		return err
	}
	defer os.Remove(tmpPath)

	_, err = c.EditMessagePhoto(summary.ChatID, summary.BoardMessageID, gotdbot.InputFileLocal{Path: tmpPath}, &gotdbot.EditMessagePhotoOpts{
		Caption:     caption,
		ParseMode:   "HTML",
		ReplyMarkup: markup,
	})
	if err != nil {
		_, capErr := c.EditMessageCaption(summary.ChatID, summary.BoardMessageID, caption, &gotdbot.EditMessageCaptionOpts{
			ParseMode:   "HTML",
			ReplyMarkup: markup,
		})
		return capErr
	}
	return nil
}

func postWordGridSummary(c *gotdbot.Client, summary *games.RoundSummary) {
	_, botUsername := botIdentity(c)
	if c == nil || summary == nil || summary.ChatID == 0 {
		return
	}
	if summary.MemberCount == 0 && summary.ChatID < 0 {
		summary.MemberCount = fetchWordGridGroupMemberCount(c, summary.ChatID)
	}
	text := formatWordGridSummaryHTML(summary)
	if badgeNote := formatRoundUnlockedBadgesHTML(summary); badgeNote != "" {
		text += "\n\n" + badgeNote
	}
	_ = settleWordGridRound(summary)
	_, _ = c.SendMessage(summary.ChatID, text, &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           playAgainKeyboard(botUsername),
	})
}

func wordGridBoardKeyboardForClient(c *gotdbot.Client, gameID string) *gotdbot.ReplyMarkupInlineKeyboard {
	_, botUsername := botIdentity(c)
	return wordGridBoardKeyboard(botUsername, wordGridCallbackNonce(gameID))
}

func wordGridCallbackNonce(gameID string) string {
	sum := sha256.Sum256([]byte(gameID))
	return hex.EncodeToString(sum[:6])
}

func wordGridCallbackGameID(chatID int64, nonce string) (string, bool) {
	gameID := games.DefaultManager.GetActiveGameID(chatID)
	return gameID, gameID != "" && nonce != "" && wordGridCallbackNonce(gameID) == nonce
}

func wordGridBoardKeyboard(botUsername, nonce string) *gotdbot.ReplyMarkupInlineKeyboard {
	return &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "ʜɪɴᴛ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_hint:" + nonce)},
					Style: gotdbot.ButtonStylePrimary{},
				},
				{
					Text:  "ʀᴇꜰʀᴇsʜ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_refresh:" + nonce)},
					Style: gotdbot.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "ʟᴇᴀᴅᴇʀʙᴏᴀʀᴅ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_lb:weekly")},
					Style: gotdbot.ButtonStyleDefault{},
				},
				{
					Text:  "ᴇɴᴅ ɢᴀᴍᴇ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_end:" + nonce)},
					Style: gotdbot.ButtonStyleDanger{},
				},
			},
		},
	}
}

var (
	defineRateMu    sync.Mutex
	defineLastClick = make(map[int64]time.Time)
)

func hintHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, wordGridPrivateMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	uid := m.SenderID()
	if uid <= 0 {
		_, err := c.SendMessage(m.ChatId, wordGridAnonSenderMsg, &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}
	var cost int64
	purchase, err := games.DefaultManager.AcquireHintPurchase(m.ChatId, uid, func(p games.HintPurchase) error {
		var spendErr error
		cost, spendErr = spendWordGridHintCoins(m.ChatId, uid, p.GameID, p.AttemptID, p.Slot)
		return spendErr
	}, func(p games.HintPurchase) {
		refundWordGridHintCoins(m.ChatId, uid, p.GameID, p.AttemptID, p.Slot, cost)
	})
	if err != nil {
		var msg string
		switch {
		case errors.Is(err, games.ErrMaxHintsReached):
			msg = "⚠️ You've already used all <b>2</b> hints this round."
		case errors.Is(err, games.ErrNoUnfoundWords):
			msg = "🏁 No active unfound target words remaining."
		case errors.Is(err, economy.ErrInsufficientBalance):
			msg = fmt.Sprintf("🪙 Not enough coins! You need <code>%d</code> 🪙 for a hint.", cost)
		case errors.Is(err, economy.ErrWalletFrozen):
			msg = "🧊 Your wallet is currently frozen."
		default:
			msg = "⚠ Could not unlock a hint right now."
		}
		_, sendErr := c.SendMessage(m.ChatId, msg, &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}
	pw, hintNum := purchase.Word, purchase.Slot

	firstChar := '?'
	if len(pw.Word) > 0 {
		firstChar = rune(pw.Word[0])
	}
	dmText := fmt.Sprintf(
		"💡 <b>Word Grid Hint #%d</b> (-%d 🪙)\n\n"+
			"Starts with <code>%c</code> at <b>Row %d, Col %d</b> (%d letters)!",
		hintNum, cost, firstChar, pw.StartRow+1, pw.StartCol+1, len(pw.Word),
	)
	if _, dmErr := c.SendMessage(uid, dmText, &gotdbot.SendMessageOpts{ParseMode: "HTML"}); dmErr != nil {
		games.DefaultManager.RollbackHintPurchase(m.ChatId, uid, purchase)
		refundWordGridHintCoins(m.ChatId, uid, purchase.GameID, purchase.AttemptID, hintNum, cost)
		startHint := "Start me in DM first so I can send private hints without spoilers (no coins were charged)."
		_, botUsername := botIdentity(c)
		if botUsername != "" {
			startHint = fmt.Sprintf("Start me in DM first (<a href=\"https://t.me/%s?start=rules\">open DM</a>) so I can send private hints without spoilers (no coins were charged).", html.EscapeString(botUsername))
		}
		_, sendErr := c.SendMessage(m.ChatId, "💡 "+startHint, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}
	_, sendErr := c.SendMessage(m.ChatId, fmt.Sprintf("💡 Sent <b>Hint #%d</b> to your DM! (-%d 🪙)", hintNum, cost), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return sendErr
}

func defineWordHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	uid := m.SenderID()
	if uid > 0 {
		now := time.Now()
		defineRateMu.Lock()
		if prev, ok := defineLastClick[uid]; ok && now.Sub(prev) < 2*time.Second {
			defineRateMu.Unlock()
			return nil
		}
		if len(defineLastClick) > 512 {
			for k, ts := range defineLastClick {
				if now.Sub(ts) >= 10*time.Second {
					delete(defineLastClick, k)
				}
			}
		}
		defineLastClick[uid] = now
		defineRateMu.Unlock()
	}

	word := strings.TrimSpace(Args(m))
	if word == "" {
		_, err := c.SendMessage(m.ChatId, "📖 Usage: <code>/define &lt;word&gt;</code>", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	def, ok := games.LookupDefinition(word)
	if !ok {
		_, err := c.SendMessage(m.ChatId, fmt.Sprintf("📖 <code>%s</code> — not found in the Word Grid dictionary.", html.EscapeString(strings.ToUpper(word))), &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	text := fmt.Sprintf("📖 <b>%s</b>\n%s", html.EscapeString(strings.ToUpper(word)), html.EscapeString(def))
	_, err := c.SendMessage(m.ChatId, text, &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return err
}

func myStatsHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	ss := games.DefaultManager.StatsStore()
	if ss == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ️ Word Grid stats are currently unavailable.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	targetID := m.SenderID()
	targetName := firstName(c, m)
	if m.ReplyToMessageID() != 0 {
		if replied, err := getRepliedMessage(c, m); err == nil && replied != nil && replied.SenderID() > 0 {
			targetID = replied.SenderID()
			targetName = firstName(c, replied)
		}
	}
	if targetID <= 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := ss.GetPlayerStats(ctx, targetID)
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠ Could not load stats right now.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}
	if strings.TrimSpace(st.Name) != "" {
		targetName = st.Name
	}

	text := fmt.Sprintf(
		"📊 <b>Stats for - %s</b>\n\n"+
			"<pre>🏆 Total Score: %d\n"+
			"🎮 Games Played: %d\n"+
			"✍️ Words Found: %d</pre>\n"+
			"┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄┄\n"+
			"<pre>👑 Rounds Won: %d\n"+
			"🔥 Best Streak: %d  ·  📅 Daily: %dd</pre>",
		html.EscapeString(targetName),
		st.TotalPoints,
		st.RoundsPlayed,
		st.TargetsFound+st.BonusFound,
		st.RoundsWon,
		st.BestStreak,
		st.DailyStreak,
	)
	_, err = c.SendMessage(m.ChatId, text, &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return err
}

func scorecardHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	ss := games.DefaultManager.StatsStore()
	if ss == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ️ Word Grid scorecard is currently unavailable.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	targetID := m.SenderID()
	targetName := firstName(c, m)
	if m.ReplyToMessageID() != 0 {
		if replied, err := getRepliedMessage(c, m); err == nil && replied != nil && replied.SenderID() > 0 {
			targetID = replied.SenderID()
			targetName = firstName(c, replied)
		}
	}
	if targetID <= 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	st, err := ss.GetPlayerStats(ctx, targetID)
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠ Could not load scorecard right now.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}
	if strings.TrimSpace(st.Name) != "" {
		targetName = st.Name
	}

	globalRank := 0
	if topList, lbErr := ss.GetGlobalLeaderboard(ctx, "alltime", 500); lbErr == nil {
		for _, entry := range topList {
			if entry.UserID == targetID {
				globalRank = entry.Rank
				break
			}
		}
	}

	pngBytes, pngErr := games.RenderScorecardPNG(games.ScorecardRenderData{
		UserID:      targetID,
		PlayerName:  targetName,
		TotalScore:  st.TotalPoints,
		GlobalRank:  globalRank,
		GamesPlayed: st.RoundsPlayed,
		WordsFound:  st.TargetsFound + st.BonusFound,
		BadgeCount:  len(st.UnlockedBadges),
	})
	if pngErr == nil && len(pngBytes) > 0 {
		tmpPath := filepath.Join(os.TempDir(), fmt.Sprintf("wg_scorecard_%d_%d.png", targetID, time.Now().UnixNano()))
		if writeErr := os.WriteFile(tmpPath, pngBytes, 0o600); writeErr == nil {
			defer os.Remove(tmpPath)
			_, sendErr := c.SendPhoto(m.ChatId, &gotdbot.InputFileLocal{Path: tmpPath}, &gotdbot.SendPhotoOpts{
				Caption:   fmt.Sprintf("🪪 <b>%s</b>!", html.EscapeString(targetName)),
				ParseMode: "HTML",
				ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			})
			return sendErr
		}
	}

	_, err = c.SendMessage(m.ChatId, fmt.Sprintf("🪪 <b>%s</b> · Score: <b>%d</b> · Rank: <b>#%d</b>", html.EscapeString(targetName), st.TotalPoints, globalRank), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return err
}

func buildWordGridRulesHTML() string {
	return "🧩 <b>Word Grid — How to Play</b>\n\n" +
		"<b>Gameplay</b>\n" +
		"<pre>• Send /new in any group chat to start an 8×8 Word Grid round.\n" +
		"• Find the 10 main words hidden in the grid + 3–5 optional bonus words.\n" +
		"• Words can go in all 8 directions (horizontal, vertical, diagonal, forward &amp; reverse).\n" +
		"• Just type the word in the group chat (or reply to the board / mention the bot) to unlock it!</pre>\n\n" +
		"<b>Scoring &amp; Clues</b>\n" +
		"<pre>• Main words: +3 pts (1st), +2 pts (normal), +5 pts (10th).\n" +
		"• Hidden bonus words: +15 pts extra.\n" +
		"• ⚡ First Blood: +5 pts on the first word of the round.\n" +
		"• <tg-emoji emoji-id=\"6035084557378654059\">🔥</tg-emoji> Streak: +5 pts for consecutive unlocks by the same player.\n" +
		"• 💡 Final Minute Clue: With ≤60s left, the last letter of remaining words is revealed.</pre>\n\n" +
		"<b>Coins &amp; Fair Play</b>\n" +
		"<pre>• Points ≠ Coins: Only base word points convert to coins (First Blood &amp; Streak bonuses do not).\n" +
		"• Coins require 2+ active players, a group with 5+ members, and non-Easy difficulty.\n" +
		"• Protected by per-round, daily user, and group cooldown caps.</pre>\n\n" +
		"<b>Commands</b>\n" +
		"<pre>/new · Start a new round\n" +
		"/endgame · End the active round (Admin or Starter)\n" +
		"/balance · Check your coin wallet &amp; ledger\n" +
		"/topcoins · View global top coin holders\n" +
		"/wgsettings · Group admin settings panel</pre>"
}

func sendWordGridRulesDM(c *gotdbot.Client, chatID int64) error {
	if c == nil || chatID == 0 {
		return nil
	}
	_, err := c.SendMessage(chatID, buildWordGridRulesHTML(), &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	})
	return err
}

func playAgainKeyboard(botUsername string) *gotdbot.ReplyMarkupInlineKeyboard {
	_ = botUsername
	return &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "ʟᴇᴀᴅᴇʀʙᴏᴀʀᴅ",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_lb:weekly")},
					Style: gotdbot.ButtonStyleDefault{},
				},
			},
		},
	}
}

func goToGridKeyboard(chatID, boardMsgID int64) *gotdbot.ReplyMarkupInlineKeyboard {
	if chatID >= 0 || boardMsgID <= 0 {
		return nil
	}
	s := strconv.FormatInt(chatID, 10)
	if !strings.HasPrefix(s, "-100") || len(s) <= 4 {
		return nil
	}
	serverMsgID := boardMsgID >> 20
	if serverMsgID <= 0 {
		serverMsgID = boardMsgID
	}
	if serverMsgID <= 0 {
		return nil
	}
	cleanChatID := strings.TrimPrefix(s, "-100")
	url := fmt.Sprintf("https://t.me/c/%s/%d", cleanChatID, serverMsgID)
	return &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "ɢᴏ ᴛᴏ ɢʀɪᴅ",
					Type:  &gotdbot.InlineKeyboardButtonTypeUrl{Url: url},
					Style: gotdbot.ButtonStylePrimary{},
				},
			},
		},
	}
}

func formatWordUnlockedHTML(playerName string, outcome games.GuessOutcome, isBonus bool) string {
	var b strings.Builder
	b.WriteString("<tg-emoji emoji-id=\"5936088245560419529\">💎</tg-emoji> <b>ᴡᴏʀᴅ ᴜɴʟᴏᴄᴋᴇᴅ!</b>\n\n<blockquote>")
	fmt.Fprintf(&b, "<tg-emoji emoji-id=\"6037083366438737901\">👤</tg-emoji> <b>%s</b>\n", html.EscapeString(playerName))
	fmt.Fprintf(&b, "• Word: %s\n", html.EscapeString(outcome.Word))
	fmt.Fprintf(&b, "• Points: <b>+%d</b> <tg-emoji emoji-id=\"5936088245560419529\">💎</tg-emoji>", outcome.Points)
	if isBonus {
		b.WriteString(" (Bonus)")
	}
	if outcome.StreakCount >= 2 && outcome.StreakBonus > 0 {
		fmt.Fprintf(&b, " · <tg-emoji emoji-id=\"6035084557378654059\">🔥</tg-emoji> <b>%dx</b>", outcome.StreakCount)
	}
	fmt.Fprintf(&b, "\n• Progress: %d/%d</blockquote>", outcome.TargetsFound, outcome.TotalTargets)
	return b.String()
}

func formatTimeLeft(deadline time.Time) string {
	if deadline.IsZero() {
		return "15m"
	}
	rem := time.Until(deadline)
	if rem <= 0 {
		return "0s"
	}
	secs := int(rem.Round(time.Second).Seconds())
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := secs / 60
	remSecs := secs % 60
	if mins >= 5 || remSecs == 0 {
		return fmt.Sprintf("%dm", mins)
	}
	return fmt.Sprintf("%dm %ds", mins, remSecs)
}

func formatProgressBar(found, total int) string {
	if total <= 0 {
		total = games.TargetWordCount
	}
	if found < 0 {
		found = 0
	}
	if found > total {
		found = total
	}
	const slots = 10
	filled := (found * slots) / total
	return "[" + strings.Repeat("■", filled) + strings.Repeat("□", slots-filled) + "]"
}

func formatWordGridBoardHTML(summary *games.RoundSummary) string {
	if summary == nil {
		return "🧩 <b>ᴡᴏʀᴅ ɢʀɪᴅ</b>"
	}
	rawDiff := strings.ToLower(strings.TrimSpace(summary.Difficulty))
	diff := "MEDIUM"
	switch rawDiff {
	case games.DifficultyEasy:
		diff = "EASY"
	case games.DifficultyHard:
		diff = "HARD"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "🧩 <b>ᴡᴏʀᴅ ɢʀɪᴅ · %s</b>", html.EscapeString(diff))
	if summary.Category != "" {
		fmt.Fprintf(&b, "  ·  <code>%s</code>", html.EscapeString(summary.Category))
	}
	fmt.Fprintf(&b, "\n⏳ <b>%s</b>  ·  <b>%d/%d</b> found", formatTimeLeft(summary.Deadline), summary.TargetsFound, summary.TotalTargets)
	if summary.FinalMinuteClue {
		b.WriteString("  ·  💡 Clue")
	}

	b.WriteString("\n\n<b>Find these words:</b>\n")
	if len(summary.TargetWords) > 0 {
		showLast := rawDiff == games.DifficultyEasy || summary.FinalMinuteClue
		lines := make([]string, 0, len(summary.TargetWords))
		for _, pw := range summary.TargetWords {
			if pw == nil {
				continue
			}
			if pw.Found {
				lines = append(lines, fmt.Sprintf("✅ <code>%s</code>", html.EscapeString(pw.Word)))
			} else {
				runes := []rune(pw.Word)
				mask := strings.Repeat("•", len(runes))
				if showLast && len(runes) >= 2 {
					mask = string(runes[0]) + strings.Repeat("•", len(runes)-2) + string(runes[len(runes)-1])
				} else if len(runes) >= 1 {
					mask = string(runes[0]) + strings.Repeat("•", len(runes)-1)
				}
				lines = append(lines, fmt.Sprintf("▫️ <code>%s</code> (%d)", html.EscapeString(mask), len(runes)))
			}
		}
		if len(lines) > 0 {
			b.WriteString("<pre>" + strings.Join(lines, "\n") + "</pre>\n")
		}
	} else if hints := summary.FormatMaskedHints(); hints != "" {
		b.WriteString(html.EscapeString(hints))
		b.WriteByte('\n')
	}

	if len(summary.Leaderboard) > 0 {
		medals := [3]string{"🥇", "🥈", "🥉"}
		limit := len(summary.Leaderboard)
		if limit > 3 {
			limit = 3
		}
		parts := make([]string, 0, limit)
		for i := 0; i < limit; i++ {
			ps := summary.Leaderboard[i]
			parts = append(parts, fmt.Sprintf("%s %s — <b>%d</b>", medals[i], html.EscapeString(ps.Name), ps.Points))
		}
		b.WriteString("\n")
		b.WriteString(strings.Join(parts, "  ·  "))
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatRoundDuration(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}
	secs := int(d.Round(time.Second).Seconds())
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := secs / 60
	remSecs := secs % 60
	return fmt.Sprintf("%dm %ds", mins, remSecs)
}

func formatWordGridSummaryHTML(summary *games.RoundSummary) string {
	if summary == nil {
		return ""
	}
	var b strings.Builder
	switch {
	case summary.TargetsFound >= summary.TotalTargets:
		b.WriteString("<tg-emoji emoji-id=\"5837069325034331827\">🧩</tg-emoji> <b>ʀᴏᴜɴᴅ ᴄᴏᴍᴘʟᴇᴛᴇ</b> <tg-emoji emoji-id=\"5837069325034331827\">🧩</tg-emoji>")
	case summary.TimedOut:
		b.WriteString("⏳ <b>ᴛɪᴍᴇ's ᴜᴘ</b>")
	default:
		b.WriteString("🛑 <b>ʀᴏᴜɴᴅ ᴇɴᴅᴇᴅ</b>")
	}
	if summary.RoundDuration > 0 {
		fmt.Fprintf(&b, "  <i>(%s)</i>", formatRoundDuration(summary.RoundDuration))
	}
	b.WriteString("\n\n")

	if len(summary.Leaderboard) == 0 {
		b.WriteString("<pre>No words were found this round.</pre>\n")
	} else {
		b.WriteString("<b>ᴍᴠᴘ ᴏꜰ ᴛʜᴇ ʀᴏᴜɴᴅ</b>\n<blockquote>")
		medals := [3]string{"<tg-emoji emoji-id=\"5830184024307408209\">🥇</tg-emoji>", "🥈", "🥉"}
		for i, ps := range summary.Leaderboard {
			prefix := "•"
			if i < 3 {
				prefix = medals[i]
			}
			fmt.Fprintf(&b, "%s %s — %d pts", prefix, html.EscapeString(ps.Name), ps.Points)
			if i < len(summary.Leaderboard)-1 {
				b.WriteByte('\n')
			}
		}
		b.WriteString("</blockquote>\n")
	}

	if len(summary.UnfoundTargets) > 0 {
		b.WriteString("\n<b>Missed:</b> ")
		escaped := make([]string, 0, len(summary.UnfoundTargets))
		for _, w := range summary.UnfoundTargets {
			escaped = append(escaped, "<code>"+html.EscapeString(w)+"</code>")
		}
		b.WriteString(strings.Join(escaped, ", "))
		b.WriteByte('\n')
	}

	b.WriteString("\n<tg-emoji emoji-id=\"5994777444651898130\">✨</tg-emoji> <i>GG everyone! Start another game with /new.</i>")
	return b.String()
}
