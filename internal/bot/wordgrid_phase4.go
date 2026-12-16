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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/games"

	"github.com/AshokShau/gotdbot"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

var (
	phase4Mu            sync.RWMutex
	defaultDailyManager *games.DailyManager
	defaultDuelManager  *games.DuelManager
)

func initWordGridPhase4(db *mongo.Database, statsStore *games.StatsStore, telemetry *games.TelemetryTracker) {
	dm := games.NewDailyManager(db, statsStore, telemetry)
	duelMgr := games.NewDuelManager(statsStore, telemetry)

	phase4Mu.Lock()
	defaultDailyManager = dm
	defaultDuelManager = duelMgr
	phase4Mu.Unlock()

	if db != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := dm.EnsureIndexes(ctx); err != nil {
				slog.Warn("[WordGrid][Daily] EnsureIndexes failed", "error", err)
			}
		}()
	}
}

func getDailyManager() *games.DailyManager {
	phase4Mu.RLock()
	dm := defaultDailyManager
	phase4Mu.RUnlock()
	return dm
}

func getDuelManager() *games.DuelManager {
	phase4Mu.RLock()
	dm := defaultDuelManager
	phase4Mu.RUnlock()
	return dm
}

func formatRoundUnlockedBadgesHTML(summary *games.RoundSummary) string {
	if summary == nil || len(summary.NewBadges) == 0 {
		return ""
	}
	var lines []string
	for _, ps := range summary.Leaderboard {
		badges := summary.NewBadges[ps.UserID]
		if len(badges) == 0 {
			continue
		}
		lines = append(lines, fmt.Sprintf("🏅 <b>%s</b> unlocked: %s", html.EscapeString(ps.Name), games.FormatUnlockedBadgesInline(badges)))
	}
	return strings.Join(lines, "\n")
}

func formatCountdown(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	return fmt.Sprintf("%02dh %02dm", h, m)
}

func dailyChallengeHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	uid := m.SenderID()
	if uid <= 0 {
		return nil
	}
	dm := getDailyManager()
	if dm == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ️ Daily Challenge is initializing, please try again shortly.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}

	name := firstName(c, m)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	res, err := dm.StartOrResumeDaily(ctx, uid, name, m.ChatId)
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠️ Could not start today's Daily Challenge.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}

	if res.AlreadyCompleted && res.Attempt != nil {
		rankText := "Unranked"
		if res.Rank > 0 {
			rankText = fmt.Sprintf("#%d", res.Rank)
		}
		text := fmt.Sprintf(
			"📅 <b>Daily Word Grid (%s IST)</b>\n\n"+
				"✅ You already completed today's challenge!\n"+
				"🏆 <b>Today's Rank:</b> <code>%s</code>\n"+
				"💎 <b>Score:</b> <code>%d</code> pts\n"+
				"⏱ <b>Solve Time:</b> <code>%ds</code>\n"+
				"⏳ <b>Next Reset:</b> <code>%s</code>",
			html.EscapeString(res.Attempt.DateIST),
			rankText,
			res.Attempt.Score,
			res.Attempt.SolveSeconds,
			formatCountdown(res.Countdown),
		)
		_, err := c.SendMessage(m.ChatId, text, &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	g := res.Game
	if g == nil {
		return nil
	}
	summary := g.SummaryLocked(false)
	summary.ChatID = m.ChatId

	var b strings.Builder
	fmt.Fprintf(&b, "📅 <b>DAILY WORD GRID (%s IST)</b>\n", html.EscapeString(res.Session.DateIST))
	fmt.Fprintf(&b, "👤 <b>Player:</b> %s · <b>Mode:</b> %s\n", html.EscapeString(name), strings.ToUpper(g.Difficulty))
	fmt.Fprintf(&b, "📂 <b>Category:</b> %s\n\n", html.EscapeString(g.Category))
	b.WriteString("<b>Find these 10 words:</b>\n")
	for _, line := range g.MaskedHintLinesLocked() {
		b.WriteString("• ")
		b.WriteString(html.EscapeString(line))
		b.WriteByte('\n')
	}
	b.WriteString("\n<i>Type words directly in chat to solve your personal Daily Challenge!</i>")
	caption := b.String()

	var (
		msg     *gotdbot.Message
		sendErr error
	)
	if tmpPath, pngErr := writeWordGridTempPNG(summary); pngErr == nil {
		defer os.Remove(tmpPath)
		msg, sendErr = c.SendPhoto(m.ChatId, gotdbot.InputFileLocal{Path: tmpPath}, &gotdbot.SendPhotoOpts{
			Caption:   caption,
			ParseMode: "HTML",
			Width:     960,
			Height:    960,
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
	} else {
		sendErr = pngErr
	}
	if sendErr != nil {
		msg, sendErr = c.SendMessage(m.ChatId, caption, &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
	}
	if msg != nil && msg.Id != 0 {
		res.Session.BoardMsgID = msg.Id
	}
	return sendErr
}

func processDailyGuessAsync(c *gotdbot.Client, m *gotdbot.Message, word string) {
	if c == nil || m == nil {
		return
	}
	dm := getDailyManager()
	if dm == nil {
		return
	}
	uid := m.SenderID()
	name := firstName(c, m)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	res, handled := dm.ProcessDailyGuess(ctx, uid, name, word)
	if !handled {
		return
	}
	if res.AlreadyFound {
		_, _ = c.SendMessage(m.ChatId, fmt.Sprintf("♻️ <code>%s</code> already found in your Daily Challenge (%d/%d).", html.EscapeString(res.Word), res.TargetsFound, res.TotalTargets), &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return
	}
	if !res.Matched {
		return
	}

	if res.Completed && res.Attempt != nil {
		coinsAwarded := mintWordGridDailyReward(m.ChatId, uid, res.Attempt.DateIST, games.DailyBonusCoins)
		var b strings.Builder
		fmt.Fprintf(&b, "🎉 <b>DAILY CHALLENGE COMPLETE!</b>\n\n")
		fmt.Fprintf(&b, "👤 <b>Player:</b> %s\n", html.EscapeString(name))
		fmt.Fprintf(&b, "💎 <b>Final Score:</b> <code>%d</code> pts\n", res.Score)
		fmt.Fprintf(&b, "⏱ <b>Solve Time:</b> <code>%ds</code>\n", res.SolveSeconds)
		fmt.Fprintf(&b, "🔥 <b>Daily Streak:</b> <code>%d</code> day(s)", res.DailyStreak)
		if coinsAwarded > 0 {
			fmt.Fprintf(&b, "\n🪙 <b>Daily Bonus:</b> <code>+%d</code> coins", coinsAwarded)
		}
		if len(res.NewBadges) > 0 {
			fmt.Fprintf(&b, "\n🏅 <b>Badges Unlocked:</b> %s", games.FormatUnlockedBadgesInline(res.NewBadges))
		}
		_, _ = c.SendMessage(m.ChatId, b.String(), &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return
	}

	tag := "💎"
	if res.IsBonus {
		tag = "🌟 Bonus"
	}
	_, _ = c.SendMessage(m.ChatId, fmt.Sprintf("%s <b>%s</b> (+%d pts) · Daily Progress: <code>%d/%d</code>", tag, html.EscapeString(res.Word), res.Points, res.TargetsFound, res.TotalTargets), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
}

func leaderboardHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	ss := games.DefaultManager.StatsStore()
	if ss == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ️ Leaderboards are currently unavailable.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}

	arg := strings.ToLower(strings.TrimSpace(Args(m)))
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	var (
		title   string
		entries []games.LeaderboardEntry
		err     error
		isDaily bool
	)

	switch {
	case arg == "daily":
		isDaily = true
		dm := getDailyManager()
		dateIST := games.DailyDateIST(time.Now())
		title = fmt.Sprintf("📅 <b>Daily Challenge Top 10 (%s IST)</b>", dateIST)
		if dm != nil {
			entries, err = dm.GetDailyLeaderboard(ctx, dateIST, 10)
		}
	case arg == "global":
		title = "🌍 <b>Global Word Grid Top 10 (Weekly)</b>"
		entries, err = ss.GetGlobalLeaderboard(ctx, "weekly", 10)
	case arg == "global alltime" || arg == "alltime global":
		title = "🌍 <b>Global Word Grid Top 10 (All-Time)</b>"
		entries, err = ss.GetGlobalLeaderboard(ctx, "alltime", 10)
	case arg == "alltime" || arg == "all":
		if m.ChatId >= 0 {
			title = "🌍 <b>Global Word Grid Top 10 (All-Time)</b>"
			entries, err = ss.GetGlobalLeaderboard(ctx, "alltime", 10)
		} else {
			title = "🏆 <b>Group Word Grid Top 10 (All-Time)</b>"
			entries, err = ss.GetGroupLeaderboard(ctx, m.ChatId, "alltime", 10)
		}
	default:
		if m.ChatId >= 0 {
			title = "🌍 <b>Global Word Grid Top 10 (Weekly)</b>"
			entries, err = ss.GetGlobalLeaderboard(ctx, "weekly", 10)
		} else {
			title = "🏆 <b>Group Word Grid Top 10 (Weekly)</b>"
			entries, err = ss.GetGroupLeaderboard(ctx, m.ChatId, "weekly", 10)
		}
	}

	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠️ Failed to load leaderboard.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}

	var b strings.Builder
	b.WriteString(title)
	b.WriteString("\n\n")
	if len(entries) == 0 {
		b.WriteString("<i>No entries recorded yet. Start a round with /new or /daily!</i>")
	} else {
		medals := [3]string{"🥇", "🥈", "🥉"}
		for _, e := range entries {
			rankStr := fmt.Sprintf("%d.", e.Rank)
			if e.Rank >= 1 && e.Rank <= 3 {
				rankStr = medals[e.Rank-1]
			}
			displayName := html.EscapeString(e.Name)
			if displayName == "" {
				displayName = fmt.Sprintf("User %d", e.UserID)
			}
			if isDaily {
				fmt.Fprintf(&b, "%s <b>%s</b> — <code>%d</code> pts · <code>%ds</code>\n", rankStr, displayName, e.Points, e.SolveSeconds)
			} else {
				fmt.Fprintf(&b, "%s <b>%s</b> — <code>%d</code> pts (%d words, %d wins)\n", rankStr, displayName, e.Points, e.WordsFound, e.RoundsWon)
			}
		}
	}
	b.WriteString("\n<i>Tip: /leaderboard global · /leaderboard daily · /leaderboard alltime</i>")

	_, sendErr := c.SendMessage(m.ChatId, b.String(), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return sendErr
}

func duelHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if m.ChatId >= 0 {
		_, err := c.SendMessage(m.ChatId, wordGridPrivateMsg, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	dm := getDuelManager()
	if dm == nil {
		return nil
	}
	challengerID := m.SenderID()
	challengerName := firstName(c, m)
	if challengerID <= 0 {
		return nil
	}

	var (
		opponentID       int64
		opponentName     string
		opponentUsername string
		wager            int64
	)

	fields := strings.Fields(Args(m))
	for _, f := range fields {
		if strings.HasPrefix(f, "@") {
			opponentUsername = strings.TrimPrefix(f, "@")
			continue
		}
		if v, err := strconv.ParseInt(f, 10, 64); err == nil {
			wager = v
		}
	}

	if m.ReplyToMessageID() != 0 {
		if replied, err := getRepliedMessage(c, m); err == nil && replied != nil && replied.SenderID() > 0 {
			opponentID = replied.SenderID()
			opponentName = firstName(c, replied)
		}
	}

	if opponentID == 0 && opponentUsername == "" {
		_, err := c.SendMessage(m.ChatId, "⚔️ <b>1v1 Blitz Duel</b>\nReply to someone with <code>/duel [wager]</code> or use <code>/duel @username [wager]</code> (0–100 coins).", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	sess, err := dm.CreateChallenge(m.ChatId, challengerID, challengerName, opponentID, opponentName, opponentUsername, wager, func(expired *games.DuelSession) {
		_, _ = c.SendMessage(expired.ChatID, "⌛ Duel challenge expired without acceptance.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
	})
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, fmt.Sprintf("⚠️ %s", html.EscapeString(err.Error())), &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}

	targetLabel := html.EscapeString(opponentName)
	if targetLabel == "" && opponentUsername != "" {
		targetLabel = "@" + html.EscapeString(opponentUsername)
	}
	wagerLine := "Friendly match (no wager)"
	if wager > 0 {
		wagerLine = fmt.Sprintf("🪙 Wager: <code>%d</code> coins each (Winner takes <code>%d</code>)", wager, wager*2)
	}

	text := fmt.Sprintf(
		"⚔️ <b>1v1 BLITZ DUEL CHALLENGE!</b>\n\n"+
			"👤 <b>Challenger:</b> %s\n"+
			"🎯 <b>Opponent:</b> %s\n"+
			"%s\n"+
			"⏱ <b>Duration:</b> 60 seconds · Same 8×8 grid!\n\n"+
			"Tap <b>Accept Duel</b> or send <code>/accept</code> within 60s.",
		html.EscapeString(challengerName),
		targetLabel,
		wagerLine,
	)

	kb := &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "⚔️ Accept Duel",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_duel_accept:" + sess.ID)},
					Style: gotdbot.ButtonStylePrimary{},
				},
			},
		},
	}

	_, sendErr := c.SendMessage(m.ChatId, text, &gotdbot.SendMessageOpts{
		ParseMode:   "HTML",
		ReplyTo:     &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		ReplyMarkup: kb,
	})
	return sendErr
}

func acceptDuelHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil || m.ChatId >= 0 {
		return nil
	}
	accepterID := m.SenderID()
	accepterName := firstName(c, m)
	accepterUser := ""
	if u, err := c.GetUser(accepterID); err == nil && u != nil && u.Usernames != nil && len(u.Usernames.ActiveUsernames) > 0 {
		accepterUser = u.Usernames.ActiveUsernames[0]
	}

	sess, err := startAcceptedDuel(c, m.ChatId, "", accepterID, accepterName, accepterUser)
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, fmt.Sprintf("⚠️ %s", html.EscapeString(err.Error())), &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}
	return postDuelBoard(c, sess)
}

func handleDuelAcceptCallback(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery, duelID string) error {
	if c == nil || cb == nil {
		return nil
	}
	accepterID := cb.SenderUserId
	accepterName := fmt.Sprintf("Player %d", accepterID)
	accepterUser := ""
	if u, err := c.GetUser(accepterID); err == nil && u != nil {
		if u.FirstName != "" {
			accepterName = u.FirstName
		}
		if u.Usernames != nil && len(u.Usernames.ActiveUsernames) > 0 {
			accepterUser = u.Usernames.ActiveUsernames[0]
		}
	}

	sess, err := startAcceptedDuel(c, cb.ChatId, duelID, accepterID, accepterName, accepterUser)
	if err != nil {
		_ = cb.Answer(c, "⚠️ "+err.Error(), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	_ = cb.Answer(c, "⚔️ Duel started! Find words fast!", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
	return postDuelBoard(c, sess)
}

func startAcceptedDuel(c *gotdbot.Client, chatID int64, duelID string, accepterID int64, accepterName, accepterUser string) (*games.DuelSession, error) {
	dm := getDuelManager()
	if dm == nil {
		return nil, errors.New("duel manager unavailable")
	}
	return dm.AcceptChallenge(
		chatID,
		duelID,
		accepterID,
		accepterName,
		accepterUser,
		func(d *games.DuelSession) error {
			return escrowDuelWager(d)
		},
		func(summary *games.DuelSummary) {
			postDuelSummary(c, summary)
		},
	)
}

func postDuelBoard(c *gotdbot.Client, sess *games.DuelSession) error {
	if c == nil || sess == nil || sess.Game == nil {
		return nil
	}
	summary := sess.Game.SummaryLocked(false)
	summary.ChatID = sess.ChatID

	var b strings.Builder
	fmt.Fprintf(&b, "⚔️ <b>BLITZ DUEL LIVE! (60s)</b>\n")
	fmt.Fprintf(&b, "🔵 %s vs 🔴 %s\n", html.EscapeString(sess.ChallengerName), html.EscapeString(sess.OpponentName))
	if sess.Wager > 0 {
		fmt.Fprintf(&b, "🪙 Pot: <code>%d</code> coins\n", sess.Wager*2)
	}
	fmt.Fprintf(&b, "📂 <b>Category:</b> %s\n\n", html.EscapeString(sess.Game.Category))
	b.WriteString("<b>Target Words:</b>\n")
	for _, line := range sess.Game.MaskedHintLinesLocked() {
		b.WriteString("• ")
		b.WriteString(html.EscapeString(line))
		b.WriteByte('\n')
	}
	caption := b.String()

	var (
		msg     *gotdbot.Message
		sendErr error
	)
	if tmpPath, pngErr := writeWordGridTempPNG(summary); pngErr == nil {
		defer os.Remove(tmpPath)
		msg, sendErr = c.SendPhoto(sess.ChatID, gotdbot.InputFileLocal{Path: tmpPath}, &gotdbot.SendPhotoOpts{
			Caption:   caption,
			ParseMode: "HTML",
			Width:     960,
			Height:    960,
		})
	} else {
		sendErr = pngErr
	}
	if sendErr != nil {
		msg, sendErr = c.SendMessage(sess.ChatID, caption, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
	}
	if msg != nil && msg.Id != 0 {
		if dm := getDuelManager(); dm != nil {
			dm.SetDuelBoardMessageID(sess.ChatID, msg.Id)
		}
	}
	return sendErr
}

func processDuelGuessAsync(c *gotdbot.Client, m *gotdbot.Message, word string) {
	if c == nil || m == nil {
		return
	}
	dm := getDuelManager()
	if dm == nil {
		return
	}
	uid := m.SenderID()
	name := firstName(c, m)
	res, handled := dm.ProcessDuelGuess(m.ChatId, uid, name, word)
	if !handled {
		return
	}
	if res.AlreadyFound {
		_, _ = c.SendMessage(m.ChatId, fmt.Sprintf("♻️ %s already found <code>%s</code>!", html.EscapeString(name), html.EscapeString(res.Word)), &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return
	}
	if !res.Matched {
		return
	}

	tag := "⚔️"
	if res.IsBonus {
		tag = "🌟"
	}
	_, _ = c.SendMessage(m.ChatId, fmt.Sprintf("%s <b>%s</b> found <code>%s</code> (+%d pts) · Score: <code>%d</code>", tag, html.EscapeString(name), html.EscapeString(res.Word), res.Points, res.PlayerScore), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})

	if res.Finished && res.Summary != nil {
		postDuelSummary(c, res.Summary)
	}
}

func postDuelSummary(c *gotdbot.Client, summary *games.DuelSummary) {
	if c == nil || summary == nil {
		return
	}
	settleDuelPayout(summary)

	var b strings.Builder
	b.WriteString("⚔️ <b>1v1 BLITZ DUEL COMPLETE!</b>\n\n")
	fmt.Fprintf(&b, "🔵 <b>%s:</b> <code>%d</code> pts (%d targets)\n", html.EscapeString(summary.ChallengerName), summary.ScoreChallenger, summary.TargetsChallenger)
	fmt.Fprintf(&b, "🔴 <b>%s:</b> <code>%d</code> pts (%d targets)\n\n", html.EscapeString(summary.OpponentName), summary.ScoreOpponent, summary.TargetsOpponent)

	if summary.IsDraw {
		b.WriteString("🤝 <b>Result:</b> Exact Draw!")
		if summary.Wager > 0 {
			fmt.Fprintf(&b, " Each player refunded <code>%d</code> 🪙.", summary.Wager)
		}
	} else {
		fmt.Fprintf(&b, "🏆 <b>Winner:</b> %s!", html.EscapeString(summary.WinnerName))
		if summary.Wager > 0 {
			fmt.Fprintf(&b, " Won <code>%d</code> 🪙!", summary.Wager*2)
		}
	}

	if len(summary.NewBadges) > 0 {
		for _, uid := range []int64{summary.ChallengerID, summary.OpponentID} {
			if badges := summary.NewBadges[uid]; len(badges) > 0 {
				pName := summary.ChallengerName
				if uid == summary.OpponentID {
					pName = summary.OpponentName
				}
				fmt.Fprintf(&b, "\n🏅 <b>%s</b> unlocked: %s", html.EscapeString(pName), games.FormatUnlockedBadgesInline(badges))
			}
		}
	}

	_, _ = c.SendMessage(summary.ChatID, b.String(), &gotdbot.SendMessageOpts{ParseMode: "HTML"})
}

func badgesHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	ss := games.DefaultManager.StatsStore()
	if ss == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ️ Badges are currently unavailable.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	uid := m.SenderID()
	name := firstName(c, m)
	if uid <= 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := ss.GetPlayerStats(ctx, uid)
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠️ Failed to load badges.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}

	owned := make(map[string]bool, len(st.UnlockedBadges))
	for _, id := range st.UnlockedBadges {
		owned[id] = true
	}

	var b strings.Builder
	fmt.Fprintf(&b, "🏅 <b>Achievement Badges — %s</b>\n\n", html.EscapeString(name))
	for _, badge := range games.AllBadges {
		if owned[badge.ID] {
			fmt.Fprintf(&b, "✅ %s <b>%s</b> — %s\n", badge.Emoji, html.EscapeString(badge.Title), html.EscapeString(badge.Description))
		} else {
			cur, target := games.BadgeProgress(st, badge.ID)
			fmt.Fprintf(&b, "🔒 %s <b>%s</b> (<code>%d/%d</code>) — %s\n", badge.Emoji, html.EscapeString(badge.Title), cur, target, html.EscapeString(badge.Description))
		}
	}

	_, sendErr := c.SendMessage(m.ChatId, strings.TrimRight(b.String(), "\n"), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return sendErr
}
