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
	"strings"

	"github.com/codera1ex/crispy-music/internal/games"

	"github.com/AshokShau/gotdbot"
)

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
		go postWordGridSummary(c, summary)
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

	gameSummary := func() *games.RoundSummary {
		return &games.RoundSummary{
			ChatID:       game.ChatID,
			GridText:     game.FormatGrid(),
			TargetsFound: 0,
			TotalTargets: len(game.TargetWords),
			BonusFound:   0,
			TotalBonus:   len(game.BonusWords),
		}
	}()

	msg, sendErr := c.SendMessage(m.ChatId, formatWordGridBoardHTML(gameSummary), &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	})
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

	editWordGridBoard(c, summary)
	postWordGridSummary(c, summary)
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
			editWordGridBoard(c, summary)
		},
	)

	switch outcome.Result {
	case games.GuessTargetHit:
		confirm := fmt.Sprintf(
			"✅ <b>%s</b> found <code>%s</code> (+%d pts) · <b>%d/%d</b>",
			html.EscapeString(playerName),
			html.EscapeString(outcome.Word),
			outcome.Points,
			outcome.TargetsFound,
			outcome.TotalTargets,
		)
		_, _ = c.SendMessage(m.ChatId, confirm, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
	case games.GuessBonusHit:
		confirm := fmt.Sprintf(
			"🌟 <b>%s</b> found bonus word <code>%s</code> (+%d pts)",
			html.EscapeString(playerName),
			html.EscapeString(outcome.Word),
			outcome.Points,
		)
		_, _ = c.SendMessage(m.ChatId, confirm, &gotdbot.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
	default:
		// GuessInvalid and GuessAlreadyFound are ignored silently to avoid chat spam.
		return
	}

	if completedSummary != nil {
		editWordGridBoard(c, completedSummary)
		postWordGridSummary(c, completedSummary)
	}
}

func editWordGridBoard(c *gotdbot.Client, summary *games.RoundSummary) {
	if c == nil || summary == nil || summary.ChatID == 0 || summary.BoardMessageID == 0 {
		return
	}
	_, _ = c.EditMessageText(summary.ChatID, summary.BoardMessageID, formatWordGridBoardHTML(summary), &gotdbot.EditMessageTextOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	})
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

func formatWordGridBoardHTML(summary *games.RoundSummary) string {
	var b strings.Builder
	b.WriteString("🧩 <b>ᴡᴏʀᴅ ɢʀɪᴅ</b>\n\n")
	b.WriteString("<pre>")
	b.WriteString(html.EscapeString(summary.GridText))
	b.WriteString("</pre>\n\n")
	fmt.Fprintf(&b, "📊 <b>%d/%d</b> words found", summary.TargetsFound, summary.TotalTargets)
	if summary.BonusFound > 0 {
		fmt.Fprintf(&b, " · 🌟 <b>%d</b> bonus", summary.BonusFound)
	}
	b.WriteString("\n<i>1st: +3 | Normal: +2 | 10th: +5</i>")

	if len(summary.FoundTargets) > 0 {
		b.WriteString("\n\n<b>Found:</b> ")
		words := make([]string, 0, len(summary.FoundTargets))
		for _, pw := range summary.FoundTargets {
			words = append(words, "<code>"+html.EscapeString(pw.Word)+"</code>")
		}
		b.WriteString(strings.Join(words, ", "))
	}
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
