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
	"os"
	"strings"
	"time"

	"github.com/codera1ex/crispy-music/internal/games"

	"github.com/AshokShau/gotdbot"
)

const wordGridRefreshCooldown = 3 * time.Second

func newWordGridHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if m == nil || m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, "⚠ <b>Word Grid</b> can only be played in group chats.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	if !isGroupHelpAdmin(c, m) {
		_, err := c.SendMessage(m.ChatId, "⛔ <b>Admins Only</b> · Only group administrators can start a Word Grid round.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	game, err := games.DefaultManager.StartGame(m.ChatId, func(_ int64, summary *games.RoundSummary) {
		go func() {
			editWordGridBoardMedia(c, summary, false)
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
		_, sendErr := c.SendMessage(m.ChatId, "⚠ Could not start Word Grid right now. Please try again.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}

	gameSummary := game.Summary()
	caption := formatWordGridBoardHTML(gameSummary)
	markup := wordGridBoardKeyboard()

	var (
		msg     *gotdbot.Message
		sendErr error
	)

	if tmpPath, pngErr := writeWordGridTempPNG(gameSummary); pngErr == nil {
		defer os.Remove(tmpPath)
		msg, sendErr = c.SendPhoto(m.ChatId, gotdbot.InputFileLocal{Path: tmpPath}, &gotdbot.SendPhotoOpts{
			Caption:     caption,
			ParseMode:   "HTML",
			Width:       640,
			Height:      640,
			ReplyMarkup: markup,
		})
	} else {
		sendErr = pngErr
	}

	if sendErr != nil {
		// Fallback to text board if photo upload fails.
		msg, sendErr = c.SendMessage(m.ChatId, caption, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
	}

	if sendErr != nil {
		_, _ = games.DefaultManager.EndGame(m.ChatId)
		return sendErr
	}
	if msg != nil && msg.Id != 0 {
		games.DefaultManager.SetBoardMessageID(m.ChatId, msg.Id)
	}
	return nil
}

func endWordGridHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if m == nil || m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, "⚠ <b>Word Grid</b> can only be managed in group chats.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	if !isGroupHelpAdmin(c, m) {
		_, err := c.SendMessage(m.ChatId, "⛔ <b>Admins Only</b> · Only group administrators can end a Word Grid round.", &gotdbot.SendMessageOpts{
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

	editWordGridBoardMedia(c, summary, false)
	postWordGridSummary(c, summary)
	return nil
}

func wordGridCallbackHandler(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery) error {
	if cb == nil {
		return nil
	}
	summary, remaining, ok := games.DefaultManager.TryAcquireMediaRefresh(cb.ChatId, wordGridRefreshCooldown)
	if !ok {
		if remaining > 0 {
			waitSecs := int(remaining.Seconds()) + 1
			_ = cb.Answer(c, fmt.Sprintf("Please wait %ds before refreshing the grid.", waitSecs), &gotdbot.CallbackAnswerOpts{ShowAlert: false})
			return nil
		}
		_ = cb.Answer(c, "No active Word Grid round.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}

	if summary.BoardMessageID == 0 {
		summary.BoardMessageID = cb.MessageId
	}

	if err := editWordGridBoardMedia(c, summary, true); err != nil {
		_ = cb.Answer(c, "Could not refresh grid right now.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}
	_ = cb.Answer(c, "Grid refreshed!", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
	return nil
}

func handleWordGridGuess(c *gotdbot.Client, update *gotdbot.UpdateNewMessage) error {
	if update == nil || update.Message == nil {
		return gotdbot.ContinueGroups
	}
	m := update.Message
	if m.IsOutgoing || m.ChatId >= 0 || !games.DefaultManager.HasActiveGame(m.ChatId) {
		return gotdbot.ContinueGroups
	}
	text := strings.TrimSpace(m.Text())
	if !games.IsQuickWordCandidate(text) {
		return gotdbot.ContinueGroups
	}

	go processWordGridGuessAsync(c, m, text)
	return gotdbot.ContinueGroups
}

func processWordGridGuessAsync(c *gotdbot.Client, m *gotdbot.Message, word string) {
	if c == nil || m == nil {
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
			editWordGridBoardCaption(c, summary)
		},
	)

	if outcome.Result != games.GuessTargetHit && outcome.Result != games.GuessBonusHit {
		// GuessInvalid and GuessAlreadyFound are ignored silently to avoid chat spam.
		return
	}

	boardMsgID := games.DefaultManager.GetBoardMessageID(m.ChatId)
	if boardMsgID == 0 && completedSummary != nil {
		boardMsgID = completedSummary.BoardMessageID
	}

	unlockCard := formatWordUnlockedHTML(playerName, outcome.Word, outcome.Points, outcome.Result == games.GuessBonusHit)
	_, _ = c.SendMessage(m.ChatId, unlockCard, &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		ReplyMarkup:           goToGridKeyboard(m.ChatId, boardMsgID),
	})

	if completedSummary != nil {
		editWordGridBoardMedia(c, completedSummary, false)
		postWordGridSummary(c, completedSummary)
	}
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

func editWordGridBoardCaption(c *gotdbot.Client, summary *games.RoundSummary) {
	if c == nil || summary == nil || summary.ChatID == 0 || summary.BoardMessageID == 0 {
		return
	}
	caption := formatWordGridBoardHTML(summary)
	markup := wordGridBoardKeyboard()
	_, err := c.EditMessageCaption(summary.ChatID, summary.BoardMessageID, caption, &gotdbot.EditMessageCaptionOpts{
		ParseMode:   "HTML",
		ReplyMarkup: markup,
	})
	if err != nil {
		_, _ = c.EditMessageText(summary.ChatID, summary.BoardMessageID, caption, &gotdbot.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
	}
}

func editWordGridBoardMedia(c *gotdbot.Client, summary *games.RoundSummary, keepButton bool) error {
	if c == nil || summary == nil || summary.ChatID == 0 || summary.BoardMessageID == 0 {
		return nil
	}
	caption := formatWordGridBoardHTML(summary)
	var markup gotdbot.ReplyMarkup
	if keepButton {
		markup = wordGridBoardKeyboard()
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
		_, _ = c.EditMessageCaption(summary.ChatID, summary.BoardMessageID, caption, &gotdbot.EditMessageCaptionOpts{
			ParseMode:   "HTML",
			ReplyMarkup: markup,
		})
	}
	return err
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
	var b strings.Builder
	b.WriteString("🧩 <b>WORD GRID CHALLENGE</b>\n\n")
	b.WriteString("Find these words:\n")
	hints := summary.FormatMaskedHints()
	if hints != "" {
		b.WriteString(html.EscapeString(hints))
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "📊 <b>%d/%d</b> found", summary.TargetsFound, summary.TotalTargets)
	if summary.BonusFound > 0 {
		fmt.Fprintf(&b, " · 🌟 <b>%d</b> bonus", summary.BonusFound)
	}
	b.WriteString(" · Tap 🔄 Refresh Grid to mark!")
	return b.String()
}

func formatWordGridSummaryHTML(summary *games.RoundSummary) string {
	var b strings.Builder
	switch {
	case summary.TimedOut:
		b.WriteString("⏱ <b>ᴡᴏʀᴅ ɢʀɪᴅ · ʀᴏᴜɴᴅ ᴇxᴘɪʀᴇᴅ</b>\n\n")
	case summary.TargetsFound >= summary.TotalTargets:
		b.WriteString("🏆 <b>ᴡᴏʀᴅ ɢʀɪᴅ · ʀᴏᴜɴᴅ ᴄᴏᴍᴘʟᴇᴛᴇ!</b>\n\n")
	default:
		b.WriteString("🏁 <b>ᴡᴏʀᴅ ɢʀɪᴅ · ʀᴏᴜɴᴅ ᴇɴᴅᴇᴅ</b>\n\n")
	}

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
