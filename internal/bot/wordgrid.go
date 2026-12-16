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
	"os"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/games"

	"github.com/AshokShau/gotdbot"
)

const wordGridRefreshCooldown = 3 * time.Second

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
		_, err := c.SendMessage(m.ChatId, "⚠ <b>Word Grid</b> can only be played in group chats.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}

	game, err := games.DefaultManager.StartGame(m.ChatId, func(_ int64, summary *games.RoundSummary) {
		if summary == nil {
			return
		}
		go func() {
			deleteWordGridMessage(c, summary.ChatID, summary.LastFeedbackMsgID)
			_ = editWordGridBoardMedia(c, summary, false, true)
			postWordGridSummary(c, summary)
		}()
	})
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

	games.DefaultManager.SetStarter(m.ChatId, m.SenderID())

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
		msg, sendErr = c.SendPhoto(m.ChatId, gotdbot.InputFileLocal{Path: tmpPath}, &gotdbot.SendPhotoOpts{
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
		msg, sendErr = c.SendMessage(m.ChatId, caption, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
	}

	if sendErr != nil || msg == nil || msg.Id == 0 {
		games.DefaultManager.AbortGame(m.ChatId)
		return sendErr
	}

	games.DefaultManager.SetBoardMessage(m.ChatId, msg.Id, boardIsText)
	return nil
}

func endWordGridHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, "⚠ <b>Word Grid</b> can only be managed in group chats.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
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

	deleteWordGridMessage(c, summary.ChatID, summary.LastFeedbackMsgID)
	_ = editWordGridBoardMedia(c, summary, false, true)
	postWordGridSummary(c, summary)
	return nil
}

func wordGridCallbackHandler(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery) error {
	if c == nil || cb == nil {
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

	// Serialize guess processing + feedback replacement per chat to prevent out-of-order deletions.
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

	var sent *gotdbot.Message
	switch outcome.Result {
	case games.GuessTargetHit, games.GuessBonusHit:
		boardMsgID := games.DefaultManager.GetBoardMessageID(m.ChatId)
		if boardMsgID == 0 && completedSummary != nil {
			boardMsgID = completedSummary.BoardMessageID
		}
		unlockCard := formatWordUnlockedHTML(playerName, outcome.Word, outcome.Points, outcome.Result == games.GuessBonusHit)
		sent, _ = c.SendMessage(m.ChatId, unlockCard, &gotdbot.SendMessageOpts{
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
		msg := fmt.Sprintf("⚠️ <code>%s</code> was already found by <b>%s</b>!", html.EscapeString(outcome.Word), html.EscapeString(finder))
		sent, _ = c.SendMessage(m.ChatId, msg, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
	default:
		norm := strings.ToUpper(strings.TrimSpace(word))
		msg := fmt.Sprintf("❌ <code>%s</code> is not in this grid!", html.EscapeString(norm))
		sent, _ = c.SendMessage(m.ChatId, msg, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
	}

	if completedSummary == nil && sent != nil && sent.Id != 0 {
		if prevMsgID := games.DefaultManager.SwapFeedbackMessageID(m.ChatId, sent.Id); prevMsgID != 0 && prevMsgID != sent.Id {
			deleteWordGridMessage(c, m.ChatId, prevMsgID)
		}
	}

	if completedSummary != nil {
		deleteWordGridMessage(c, m.ChatId, completedSummary.LastFeedbackMsgID)
		_ = editWordGridBoardMedia(c, completedSummary, false, true)
		postWordGridSummary(c, completedSummary)
	}
}

func deleteWordGridMessage(c *gotdbot.Client, chatID, msgID int64) {
	if c == nil || chatID == 0 || msgID == 0 {
		return
	}
	_ = c.DeleteMessages(chatID, []int64{msgID}, &gotdbot.DeleteMessagesOpts{Revoke: true})
}

func writeWordGridTempPNG(summary *games.RoundSummary) (string, error) {
	pngBytes, err := games.RenderWordGridPNG(summary)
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
	_, _ = c.SendMessage(summary.ChatID, formatWordGridSummaryHTML(summary), &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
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

func goToGridKeyboard(chatID, boardMsgID int64) *gotdbot.ReplyMarkupInlineKeyboard {
	if chatID >= 0 || boardMsgID <= 0 {
		return nil
	}
	s := fmt.Sprintf("%d", chatID)
	if !strings.HasPrefix(s, "-100") || len(s) <= 4 {
		return nil
	}
	url := fmt.Sprintf("https://t.me/c/%s/%d", s[4:], boardMsgID)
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

func formatWordUnlockedHTML(playerName, word string, points int, isBonus bool) string {
	header := "💎 <b>WORD UNLOCKED!</b>"
	if isBonus {
		header = "🌟 <b>BONUS WORD UNLOCKED!</b>"
	}
	return fmt.Sprintf(
		"%s\n\n"+
			"👤 %s\n\n"+
			"<b>WORD:</b> <code>%s</code>\n"+
			"<b>POINTS:</b> +%d 💎\n\n"+
			"☑️ <i>Added to your score!</i>",
		header,
		html.EscapeString(playerName),
		html.EscapeString(word),
		points,
	)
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
	b.WriteString("\nFind these words:\n")
	hints := summary.FormatMaskedHints()
	if hints != "" {
		b.WriteString(html.EscapeString(hints))
		b.WriteString("\n\n")
	} else {
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "📊 <b>%d/%d</b> found", summary.TargetsFound, summary.TotalTargets)
	if summary.BonusFound > 0 {
		fmt.Fprintf(&b, " · 🌟 <b>%d</b> bonus", summary.BonusFound)
	}
	b.WriteString(" · Tap 🔄 Refresh Grid to mark!")
	return b.String()
}

func formatWordGridSummaryHTML(summary *games.RoundSummary) string {
	if summary == nil {
		return ""
	}
	var b strings.Builder
	switch {
	case summary.TimedOut:
		b.WriteString("⏱ <b>ᴡᴏʀᴅ ɢʀɪᴅ · ʀᴏᴜɴᴅ ᴇxᴘɪʀᴇᴅ</b>\n")
	case summary.TargetsFound >= summary.TotalTargets:
		b.WriteString("🏆 <b>ᴡᴏʀᴅ ɢʀɪᴅ · ʀᴏᴜɴᴅ ᴄᴏᴍᴘʟᴇᴛᴇ!</b>\n")
	default:
		b.WriteString("🏁 <b>ᴡᴏʀᴅ ɢʀɪᴅ · ʀᴏᴜɴᴅ ᴇɴᴅᴇᴅ</b>\n")
	}
	if summary.Category != "" {
		fmt.Fprintf(&b, "📂 <b>Category:</b> %s\n", html.EscapeString(summary.Category))
	}
	b.WriteByte('\n')

	fmt.Fprintf(&b, "📊 <b>Progress:</b> %d/%d target words · %d/%d bonus words\n\n",
		summary.TargetsFound, summary.TotalTargets, summary.BonusFound, summary.TotalBonus)

	b.WriteString("<b>Leaderboard</b>\n")
	if len(summary.Leaderboard) == 0 {
		b.WriteString("<blockquote>No words were found this round.</blockquote>\n")
	} else {
		b.WriteString("<blockquote>")
		for i, ps := range summary.Leaderboard {
			if i > 0 {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "<b>%d.</b> %s — <b>%d pts</b> (%d words)", i+1, html.EscapeString(ps.Name), ps.Points, ps.WordsFound)
		}
		b.WriteString("</blockquote>\n")
	}

	if len(summary.UnfoundTargets) > 0 {
		b.WriteString("\n<b>Missed Targets:</b> ")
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
		b.WriteString("\n<b>Bonus Words:</b> ")
		b.WriteString(strings.Join(allBonus, ", "))
	}

	return b.String()
}
