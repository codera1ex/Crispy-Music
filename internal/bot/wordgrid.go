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

	"github.com/codera1ex/crispy-music/internal/games"

	"github.com/AshokShau/gotdbot"
)

const (
	wordGridRefreshCooldown = 3 * time.Second
	wordGridPrivateMsg      = "⚠️ <b>Word Grid</b> can only be played inside group chats. Add me to a group and send <code>/new</code>!"
	wordGridRestartNotice   = "⚠️ Bot restarted — your active Word Grid round has ended. Send /new whenever you're ready for a fresh round!"
)

func initWordGridPersistenceAndNotify(c *gotdbot.Client) {
	store := games.NewFileStateStore(filepath.Join("data", "wordgrid_state.json"))
	games.DefaultManager.AttachStateStore(store)
	interrupted := games.DefaultManager.PopInterruptedChats()
	if c == nil || len(interrupted) == 0 {
		return
	}
	go func(chats []int64) {
		time.Sleep(2 * time.Second)
		for _, chatID := range chats {
			if chatID >= 0 {
				continue
			}
			if _, err := c.SendMessage(chatID, wordGridRestartNotice, &gotdbot.SendMessageOpts{ParseMode: "HTML"}); err != nil {
				slog.Warn("[WordGrid] Failed to send restart expiry notice", "chat_id", chatID, "error", err)
			}
		}
	}(interrupted)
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

var (
	wordGridChatLocksMu sync.Mutex
	wordGridGuessLocks  = make(map[int64]*sync.Mutex)
	wordGridMediaLocks  = make(map[int64]*sync.Mutex)
)

func getWordGridGuessLock(chatID int64) *sync.Mutex {
	wordGridChatLocksMu.Lock()
	defer wordGridChatLocksMu.Unlock()
	mu := wordGridGuessLocks[chatID]
	if mu == nil {
		mu = &sync.Mutex{}
		wordGridGuessLocks[chatID] = mu
	}
	return mu
}

func getWordGridMediaLock(chatID int64) *sync.Mutex {
	wordGridChatLocksMu.Lock()
	defer wordGridChatLocksMu.Unlock()
	mu := wordGridMediaLocks[chatID]
	if mu == nil {
		mu = &sync.Mutex{}
		wordGridMediaLocks[chatID] = mu
	}
	return mu
}

func newWordGridHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, wordGridPrivateMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}

	err := startWordGridRound(c, m.ChatId, m.SenderID(), m.Id)
	if err != nil {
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
			_, sendErr := c.SendMessage(m.ChatId, fmt.Sprintf("⏳ Please wait <b>%ds</b> before starting a new Word Grid round.", secs), &gotdbot.SendMessageOpts{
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

func startWordGridRound(c *gotdbot.Client, chatID, starterID, replyToMsgID int64) error {
	_ = replyToMsgID
	game, err := games.DefaultManager.StartGame(chatID, func(_ int64, summary *games.RoundSummary) {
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

	games.DefaultManager.SetStarter(chatID, starterID)
	games.DefaultManager.SetFinalClueHandler(chatID, func(summary *games.RoundSummary) {
		if summary == nil {
			return
		}
		_ = editWordGridBoardCaptionOnly(c, summary)
	})

	gameSummary := game.Summary()
	caption := formatWordGridBoardHTML(gameSummary)
	markup := wordGridBoardKeyboard()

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

	games.DefaultManager.SetBoardMessage(chatID, msg.Id, boardIsText)
	go func(cid int64) {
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
				return int(info.MemberCount)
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

func wordGridCallbackHandler(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery) error {
	if c == nil || cb == nil {
		return nil
	}
	if cb.ChatId >= 0 {
		_ = cb.Answer(c, "⚠️ Word Grid can only be played inside group chats.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}

	data := cb.DataString()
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

	summary, remaining, ok := games.DefaultManager.TryAcquireMediaRefresh(cb.ChatId, wordGridRefreshCooldown)
	if !ok {
		if remaining > 0 {
			_ = cb.Answer(c, "⏳ Please wait a moment...", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
			return nil
		}
		_ = cb.Answer(c, "🏁 This round has ended.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}

	if summary.BoardMessageID != 0 && cb.MessageId != summary.BoardMessageID {
		games.DefaultManager.RefundMediaRefresh(cb.ChatId)
		_ = cb.Answer(c, "🏁 This board is from a previous round.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}
	if summary.BoardMessageID == 0 {
		summary.BoardMessageID = cb.MessageId
	}

	if err := editWordGridBoardMedia(c, summary, true, false); err != nil {
		games.DefaultManager.RefundMediaRefresh(cb.ChatId)
		_ = cb.Answer(c, "⚠ Could not refresh grid right now.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}

	_ = cb.Answer(c, "🔄 Grid updated!", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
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

func handleWordGridGuess(c *gotdbot.Client, update *gotdbot.UpdateNewMessage) error {
	if c == nil || update == nil || update.Message == nil {
		return gotdbot.ContinueGroups
	}
	m := update.Message
	if m.IsOutgoing || m.ChatId >= 0 || m.SenderID() <= 0 || !games.DefaultManager.HasActiveGame(m.ChatId) {
		return gotdbot.ContinueGroups
	}

	text := extractWordGridGuessText(m)
	if text != "" {
		slog.Info("[WordGrid] Raw group msg", "chat_id", m.ChatId, "user_id", m.SenderID(), "text", text)
	}
	if text == "" || strings.HasPrefix(text, "/") || !games.IsQuickWordCandidate(text) {
		return gotdbot.ContinueGroups
	}

	go processWordGridGuessAsync(c, m, text)
	return gotdbot.ContinueGroups
}

func processWordGridGuessAsync(c *gotdbot.Client, m *gotdbot.Message, word string) {
	if c == nil || m == nil {
		return
	}

	// Serialize guess processing per chat so unlock/feedback replies remain ordered.
	guessMu := getWordGridGuessLock(m.ChatId)
	guessMu.Lock()
	defer guessMu.Unlock()

	if !games.DefaultManager.HasActiveGame(m.ChatId) {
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
			_ = editWordGridBoardMedia(c, summary, true, false)
		},
	)

	// Re-check active game for non-completion guesses so late goroutines never post orphaned replies after round end.
	if completedSummary == nil && !games.DefaultManager.HasActiveGame(m.ChatId) {
		return
	}

	switch outcome.Result {
	case games.GuessTargetHit, games.GuessBonusHit:
		boardMsgID := games.DefaultManager.GetBoardMessageID(m.ChatId)
		if boardMsgID == 0 && completedSummary != nil {
			boardMsgID = completedSummary.BoardMessageID
		}
		unlockCard := formatWordUnlockedHTML(playerName, outcome, outcome.Result == games.GuessBonusHit)
		_, _ = c.SendMessage(m.ChatId, unlockCard, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			ReplyMarkup:           goToGridKeyboard(m.ChatId, boardMsgID),
		})
	case games.GuessAlreadyFound:
		finder := strings.TrimSpace(outcome.FoundBy)
		if finder == "" {
			finder = "another player"
		}
		msg := fmt.Sprintf("♻️ <code>%s</code> was already found by <b>%s</b>!", html.EscapeString(outcome.Word), html.EscapeString(finder))
		_, _ = c.SendMessage(m.ChatId, msg, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
	default:
		if games.DefaultManager.IsQuietInvalid(m.ChatId) {
			break
		}
		norm := strings.ToUpper(strings.TrimSpace(word))
		msg := fmt.Sprintf("❌ <code>%s</code> is not in this grid!", html.EscapeString(norm))
		_, _ = c.SendMessage(m.ChatId, msg, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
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
	markup := wordGridBoardKeyboard()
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

	mediaMu := getWordGridMediaLock(summary.ChatID)
	mediaMu.Lock()
	defer mediaMu.Unlock()

	if !isFinal && !games.DefaultManager.IsBoardEditCurrent(summary.ChatID, summary.EditSeq) {
		return nil
	}

	caption := formatWordGridBoardHTML(summary)
	var markup gotdbot.ReplyMarkup
	if keepButton {
		markup = wordGridBoardKeyboard()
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
	if c == nil || summary == nil || summary.ChatID == 0 {
		return
	}
	text := formatWordGridSummaryHTML(summary)
	if coinNote := settleWordGridRound(summary); coinNote != "" {
		text += "\n\n" + html.EscapeString(coinNote)
	}
	_, _ = c.SendMessage(summary.ChatID, text, &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           playAgainKeyboard(),
	})
}

func wordGridBoardKeyboard() *gotdbot.ReplyMarkupInlineKeyboard {
	return &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "🔄 Refresh Grid",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_refresh")},
					Style: gotdbot.ButtonStylePrimary{},
				},
			},
		},
	}
}

func playAgainKeyboard() *gotdbot.ReplyMarkupInlineKeyboard {
	return &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "🎮 Play Again",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_new")},
					Style: gotdbot.ButtonStylePrimary{},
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
					Text:  "Go to Grid ➡️",
					Type:  &gotdbot.InlineKeyboardButtonTypeUrl{Url: url},
					Style: gotdbot.ButtonStylePrimary{},
				},
			},
		},
	}
}

func formatWordUnlockedHTML(playerName string, outcome games.GuessOutcome, isBonus bool) string {
	header := "💎 <b>WORD UNLOCKED!</b>"
	if isBonus {
		header = "🌟 <b>BONUS WORD UNLOCKED!</b>"
	}

	breakdown := fmt.Sprintf("+%d pts", outcome.BasePoints)
	if outcome.FirstBlood && outcome.FirstBloodBonus > 0 {
		breakdown += fmt.Sprintf(" · ⚡ First Blood +%d", outcome.FirstBloodBonus)
	}
	if outcome.StreakCount >= 2 && outcome.StreakBonus > 0 {
		breakdown += fmt.Sprintf(" · 🔥 Streak x%d +%d", outcome.StreakCount, outcome.StreakBonus)
	}

	var b strings.Builder
	b.WriteString(header)
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "👤 <b>%s</b>\n\n", html.EscapeString(playerName))
	fmt.Fprintf(&b, "<b>WORD:</b> <code>%s</code>\n", html.EscapeString(outcome.Word))
	fmt.Fprintf(&b, "<b>POINTS:</b> +%d 💎 <i>(%s)</i>\n", outcome.Points, breakdown)
	if outcome.PlayerRank > 0 {
		fmt.Fprintf(&b, "🏅 <b>Rank #%d</b> · %d pts total\n", outcome.PlayerRank, outcome.PlayerTotalPoints)
	}
	fmt.Fprintf(&b, "📊 <b>Progress:</b> %d/%d Main Words", outcome.TargetsFound, outcome.TotalTargets)
	return b.String()
}

func formatProgressBar(found, total int) string {
	const width = 10
	if total <= 0 {
		return strings.Repeat("▱", width)
	}
	filled := (found * width) / total
	if filled < 0 {
		filled = 0
	}
	if filled > width {
		filled = width
	}
	return strings.Repeat("▰", filled) + strings.Repeat("▱", width-filled)
}

func formatWordGridBoardHTML(summary *games.RoundSummary) string {
	if summary == nil {
		return "🧩 <b>WORD GRID CHALLENGE</b>"
	}
	var b strings.Builder
	b.WriteString("🧩 <b>WORD GRID CHALLENGE</b>\n")
	if summary.Category != "" {
		fmt.Fprintf(&b, "📂 <b>Category:</b> %s\n", html.EscapeString(summary.Category))
	}
	if summary.FinalMinuteClue {
		b.WriteString("💡 <b>Final Minute Clue Active!</b> Last letters revealed!\n")
	}

	fmt.Fprintf(&b, "\n%s <b>%d/%d</b>", formatProgressBar(summary.TargetsFound, summary.TotalTargets), summary.TargetsFound, summary.TotalTargets)
	if summary.BonusFound > 0 {
		fmt.Fprintf(&b, " · 🌟 <b>%d</b> bonus", summary.BonusFound)
	}
	b.WriteString("\n\nFind these words:\n")
	hints := summary.FormatMaskedHints()
	if hints != "" {
		b.WriteString(html.EscapeString(hints))
		b.WriteString("\n")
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
			parts = append(parts, fmt.Sprintf("%s %s · %d pts", medals[i], html.EscapeString(ps.Name), ps.Points))
		}
		b.WriteString("\n🏆 <b>Top Scorers:</b> ")
		b.WriteString(strings.Join(parts, " | "))
		b.WriteByte('\n')
	}

	b.WriteString("\nTap 🔄 Refresh Grid to mark!")
	return b.String()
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
	rem := secs % 60
	return fmt.Sprintf("%dm %ds", mins, rem)
}

func formatWordGridSummaryHTML(summary *games.RoundSummary) string {
	if summary == nil {
		return ""
	}
	var b strings.Builder
	switch {
	case summary.TargetsFound >= summary.TotalTargets:
		b.WriteString("🏆 <b>ROUND COMPLETE!</b> — All 10 Words Unlocked!\n")
	case summary.TimedOut:
		b.WriteString("⏰ <b>TIME'S UP!</b> — Round Finished\n")
	default:
		b.WriteString("🏁 <b>ROUND ENDED</b>\n")
	}
	if summary.Category != "" {
		fmt.Fprintf(&b, "📂 <b>Category:</b> %s", html.EscapeString(summary.Category))
		if summary.RoundDuration > 0 {
			fmt.Fprintf(&b, " · ⏱ <b>%s</b>", formatRoundDuration(summary.RoundDuration))
		}
		b.WriteByte('\n')
	} else if summary.RoundDuration > 0 {
		fmt.Fprintf(&b, "⏱ <b>Duration:</b> %s\n", formatRoundDuration(summary.RoundDuration))
	}

	fmt.Fprintf(&b, "📊 <b>Scoreboard:</b> %d/%d main words · %d/%d bonus words\n\n",
		summary.TargetsFound, summary.TotalTargets, summary.BonusFound, summary.TotalBonus)

	if len(summary.Leaderboard) == 0 {
		b.WriteString("<blockquote>No words were found this round.</blockquote>\n")
	} else {
		mvp := summary.Leaderboard[0]
		fmt.Fprintf(&b, "👑 <b>MVP:</b> %s — <b>%d pts</b>\n", html.EscapeString(mvp.Name), mvp.Points)
		medals := [3]string{"🥇", "🥈", "🥉"}
		b.WriteString("<blockquote>")
		for i, ps := range summary.Leaderboard {
			if i > 0 {
				b.WriteByte('\n')
			}
			prefix := fmt.Sprintf("<b>#%d</b>", i+1)
			if i < 3 {
				prefix = medals[i]
			}
			line := fmt.Sprintf("%s %s — <b>%d pts</b> (%d words", prefix, html.EscapeString(ps.Name), ps.Points, ps.WordsFound)
			if ps.BonusWordsFound > 0 {
				line += fmt.Sprintf(" · 🌟 +%d bonus", ps.BonusWordsFound)
			}
			line += ")"
			b.WriteString(line)
		}
		b.WriteString("</blockquote>\n")
	}

	if len(summary.FoundTargets) > 0 {
		b.WriteString("\n✅ <b>Unlocked Words:</b> ")
		unlocked := make([]string, 0, len(summary.FoundTargets))
		for _, pw := range summary.FoundTargets {
			unlocked = append(unlocked, "<code>"+html.EscapeString(pw.Word)+"</code>")
		}
		b.WriteString(strings.Join(unlocked, ", "))
	}

	if len(summary.UnfoundTargets) > 0 {
		b.WriteString("\n❌ <b>Missed Words:</b> ")
		escaped := make([]string, 0, len(summary.UnfoundTargets))
		for _, w := range summary.UnfoundTargets {
			escaped = append(escaped, "<code>"+html.EscapeString(w)+"</code>")
		}
		b.WriteString(strings.Join(escaped, ", "))
	}

	allBonus := make([]string, 0, len(summary.FoundBonus)+len(summary.UnfoundBonus))
	for _, pw := range summary.FoundBonus {
		allBonus = append(allBonus, "<code>"+html.EscapeString(pw.Word)+"</code>✓")
	}
	for _, w := range summary.UnfoundBonus {
		allBonus = append(allBonus, "<code>"+html.EscapeString(w)+"</code>")
	}
	if len(allBonus) > 0 {
		b.WriteString("\n🌟 <b>Bonus Words:</b> ")
		b.WriteString(strings.Join(allBonus, ", "))
	}

	return b.String()
}
