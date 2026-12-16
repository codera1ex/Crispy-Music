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

func initWordGridPhase4(db *mongo.Database, statsStore *games.StatsStore, telemetry *games.TelemetryTracker, fileStore *games.FileStateStore) {
	dm := games.NewDailyManager(db, statsStore, telemetry)
	dm.AttachStateStore(fileStore)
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
		lines = append(lines, fmt.Sprintf("🏅 <b>New Badge Unlocked (%s):</b> %s", html.EscapeString(ps.Name), games.FormatUnlockedBadgesInline(badges)))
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

func dailyCompletedKeyboard(ownerID int64) *gotdbot.ReplyMarkupInlineKeyboard {
	closeData := "wg_close"
	if ownerID > 0 {
		closeData = fmt.Sprintf("wg_close:%d", ownerID)
	}
	return &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "🏆 Results",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_lb:daily")},
					Style: gotdbot.ButtonStylePrimary{},
				},
				{
					Text:  "🏅 Rankings",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_lb:global")},
					Style: gotdbot.ButtonStyleDefault{},
				},
			},
			{
				{
					Text:  "📊 My Stats",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_mystats")},
					Style: gotdbot.ButtonStyleDefault{},
				},
				{
					Text:  "✖ Close",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(closeData)},
					Style: gotdbot.ButtonStyleDanger{},
				},
			},
		},
	}
}

func dailyActiveBoardKeyboard(botUsername string) *gotdbot.ReplyMarkupInlineKeyboard {
	howToBtn := gotdbot.InlineKeyboardButton{
		Text:  "📖 How to Play",
		Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_daily_rules")},
		Style: gotdbot.ButtonStyleDefault{},
	}
	if botUsername != "" {
		howToBtn = gotdbot.InlineKeyboardButton{
			Text:  "📖 How to Play",
			Type:  &gotdbot.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?start=wordgrid_rules", botUsername)},
			Style: gotdbot.ButtonStyleDefault{},
		}
	}
	return &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "💡 Hint",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_daily_hint")},
					Style: gotdbot.ButtonStylePrimary{},
				},
				howToBtn,
			},
			{
				{
					Text:  "✖ End Challenge",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_daily_end")},
					Style: gotdbot.ButtonStyleDanger{},
				},
			},
		},
	}
}

func dailyChallengeHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	uid := m.SenderID()
	if uid <= 0 {
		_, err := c.SendMessage(m.ChatId, wordGridAnonSenderMsg, &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}
	userMu := getWordGridUserLock(uid)
	userMu.Lock()
	defer userMu.Unlock()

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
		diff := strings.ToUpper(games.DailyDifficultyForDate(res.Attempt.DateIST))
		var streak int
		if ss := games.DefaultManager.StatsStore(); ss != nil {
			if st, stErr := ss.GetPlayerStats(ctx, uid); stErr == nil && st != nil {
				streak = st.DailyStreak
			}
		}
		text := fmt.Sprintf(
			"📅 <b>Daily Word Grid · %s IST</b>  <code>%s</code>\n\n"+
				"✅ Already completed today!\n"+
				"🏆 <b>Rank:</b> <code>%s</code>  ·  💎 <b>Score:</b> <code>%d</code> pts\n"+
				"⏱ <b>Solve Time:</b> <code>%ds</code>  ·  🔥 <b>%d-day streak</b>\n"+
				"⏳ <b>Next Reset:</b> <code>%s</code>",
			html.EscapeString(res.Attempt.DateIST),
			diff,
			rankText,
			res.Attempt.Score,
			res.Attempt.SolveSeconds,
			streak,
			formatCountdown(res.Countdown),
		)
		_, err := c.SendMessage(m.ChatId, text, &gotdbot.SendMessageOpts{
			ParseMode:   "HTML",
			ReplyTo:     &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			ReplyMarkup: dailyCompletedKeyboard(uid),
		})
		return err
	}

	g := res.Game
	if g == nil {
		return nil
	}
	summary := g.SummaryLocked(false)
	summary.ChatID = m.ChatId
	summary.ModeLabel = "DAILY"

	var b strings.Builder
	fmt.Fprintf(&b, "📅 <b>DAILY WORD GRID · %s IST</b>  <code>%s</code>\n", html.EscapeString(res.DateIST), strings.ToUpper(g.Difficulty))
	fmt.Fprintf(&b, "👤 <b>Player:</b> %s  ·  📂 <b>%s</b>\n", html.EscapeString(name), html.EscapeString(g.Category))
	fmt.Fprintf(&b, "<code>%s</code> <b>%d/10</b>\n\n", formatProgressBar(res.TargetsFound, len(g.TargetOrder)), res.TargetsFound)
	b.WriteString("<b>Find these 10 words:</b>\n")
	if hints := g.FormatMaskedHints(); hints != "" {
		b.WriteString(html.EscapeString(hints))
		b.WriteByte('\n')
	}
	b.WriteString("\n💬 <i>Type words directly in chat to solve your Daily Challenge!</i>")
	caption := b.String()

	_, botUsername := botIdentity(c)
	dailyBoardKb := dailyActiveBoardKeyboard(botUsername)

	var (
		msg     *gotdbot.Message
		sendErr error
	)
	if tmpPath, pngErr := writeWordGridTempPNG(summary); pngErr == nil {
		defer os.Remove(tmpPath)
		msg, sendErr = c.SendPhoto(m.ChatId, gotdbot.InputFileLocal{Path: tmpPath}, &gotdbot.SendPhotoOpts{
			Caption:     caption,
			ParseMode:   "HTML",
			Width:       960,
			Height:      960,
			ReplyTo:     &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			ReplyMarkup: dailyBoardKb,
		})
	} else {
		sendErr = pngErr
	}
	if sendErr != nil {
		msg, sendErr = c.SendMessage(m.ChatId, caption, &gotdbot.SendMessageOpts{
			ParseMode:   "HTML",
			ReplyTo:     &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			ReplyMarkup: dailyBoardKb,
		})
	}
	if msg != nil && msg.Id != 0 {
		prevMsgID := dm.SetBoardMessageID(uid, msg.Id)
		if prevMsgID != 0 && prevMsgID != msg.Id {
			_, _ = c.EditMessageReplyMarkup(m.ChatId, prevMsgID, nil)
		}
	}
	return sendErr
}

func endDailyHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	uid := m.SenderID()
	if uid <= 0 {
		_, err := c.SendMessage(m.ChatId, wordGridAnonSenderMsg, &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}
	userMu := getWordGridUserLock(uid)
	userMu.Lock()
	defer userMu.Unlock()

	dm := getDailyManager()
	if dm == nil || !dm.CancelSessionInChat(uid, m.ChatId) {
		_, err := c.SendMessage(m.ChatId, "ℹ️ You don't have an active Daily Challenge session in this chat. Start one with /daily.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}
	_, err := c.SendMessage(m.ChatId, fmt.Sprintf("<b>Daily Challenge paused/ended</b> for <b>%s</b>.\n<i>Use /daily anytime today to resume or restart.</i>", html.EscapeString(firstName(c, m))), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return err
}

func handleDailyEndCallback(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery) error {
	if c == nil || cb == nil {
		return nil
	}
	if cb.SenderUserId <= 0 {
		_ = cb.Answer(c, "⚠️ Invalid user.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}
	userMu := getWordGridUserLock(cb.SenderUserId)
	userMu.Lock()
	defer userMu.Unlock()

	dm := getDailyManager()
	if dm == nil || !dm.CancelSessionInChatIfBoard(cb.SenderUserId, cb.ChatId, cb.MessageId) {
		_ = cb.Answer(c, "ℹ️ No matching active Daily Challenge session.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}
	actorName := fmt.Sprintf("Player %d", cb.SenderUserId)
	if u, err := c.GetUser(cb.SenderUserId); err == nil && u != nil && u.FirstName != "" {
		actorName = u.FirstName
	}
	_ = cb.Answer(c, "Daily Challenge paused.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
	_, _ = c.EditMessageReplyMarkup(cb.ChatId, cb.MessageId, nil)
	_, _ = c.SendMessage(cb.ChatId, fmt.Sprintf("<b>Daily Challenge paused/ended</b> for <b>%s</b>.\n<i>Use /daily anytime today to resume or restart.</i>", html.EscapeString(actorName)), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
	})
	return nil
}

func processDailyGuessAsync(c *gotdbot.Client, m *gotdbot.Message, word string) {
	if c == nil || m == nil {
		return
	}
	uid := m.SenderID()
	if uid <= 0 {
		return
	}
	userMu := getWordGridUserLock(uid)
	userMu.Lock()
	defer userMu.Unlock()

	dm := getDailyManager()
	if dm == nil {
		return
	}
	name := firstName(c, m)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	res, handled := dm.ProcessDailyGuess(ctx, uid, name, word)
	if !handled {
		return
	}
	if res.ExpiredYesterday {
		_, _ = c.SendMessage(m.ChatId, "⏳ Yesterday's Daily Challenge expired at IST midnight. Send <code>/daily</code> to start today's puzzle!", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return
	}
	if res.AlreadyFound {
		_, _ = c.SendMessage(m.ChatId, fmt.Sprintf("♻️ <code>%s</code> already found (%d/%d).", html.EscapeString(res.Word), res.TargetsFound, res.TotalTargets), &gotdbot.SendMessageOpts{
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
		diff := strings.ToUpper(games.DailyDifficultyForDate(res.Attempt.DateIST))
		countdown := formatCountdown(games.DailyCountdownIST(time.Now()))
		var b strings.Builder
		fmt.Fprintf(&b, "🎉 <b>DAILY CHALLENGE COMPLETE!</b>  <code>%s</code>\n\n", diff)
		fmt.Fprintf(&b, "📅 <b>Date:</b> <code>%s IST</code>  ·  👤 <b>%s</b>\n", html.EscapeString(res.Attempt.DateIST), html.EscapeString(name))
		fmt.Fprintf(&b, "💎 <b>Score:</b> <code>%d</code> pts  ·  ⏱ <b>%ds</b>\n", res.Score, res.SolveSeconds)
		fmt.Fprintf(&b, "🔥 <b>%d-day streak</b>  ·  ⏳ Next reset: <code>%s</code>", res.DailyStreak, countdown)
		if coinsAwarded > 0 {
			fmt.Fprintf(&b, "\n🪙 <b>Daily Bonus:</b> <code>+%d</code> coins", coinsAwarded)
		}
		if len(res.NewBadges) > 0 {
			fmt.Fprintf(&b, "\n🏅 <b>New Badge Unlocked:</b> %s", games.FormatUnlockedBadgesInline(res.NewBadges))
		}
		_, _ = c.SendMessage(m.ChatId, b.String(), &gotdbot.SendMessageOpts{
			ParseMode:   "HTML",
			ReplyTo:     &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			ReplyMarkup: dailyCompletedKeyboard(uid),
		})
		return
	}

	prefix := "✅"
	if res.IsBonus {
		prefix = "✨"
	}
	_, _ = c.SendMessage(m.ChatId, fmt.Sprintf("%s <b>%s</b> (+%d pts) — %d/%d found", prefix, html.EscapeString(res.Word), res.Points, res.TargetsFound, res.TotalTargets), &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
}

func leaderboardTabKeyboard(activeTab string, isGroup bool) *gotdbot.ReplyMarkupInlineKeyboard {
	styleFor := func(tab string) gotdbot.ButtonStyle {
		if activeTab == tab {
			return gotdbot.ButtonStylePrimary{}
		}
		return gotdbot.ButtonStyleDefault{}
	}
	var row1 []gotdbot.InlineKeyboardButton
	if isGroup {
		row1 = append(row1,
			gotdbot.InlineKeyboardButton{
				Text:  "Group Weekly",
				Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_lb:weekly")},
				Style: styleFor("weekly"),
			},
			gotdbot.InlineKeyboardButton{
				Text:  "Group All-Time",
				Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_lb:alltime")},
				Style: styleFor("alltime"),
			},
		)
	}
	row2 := []gotdbot.InlineKeyboardButton{
		{
			Text:  "Global",
			Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_lb:global")},
			Style: styleFor("global"),
		},
		{
			Text:  "Daily IST",
			Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_lb:daily")},
			Style: styleFor("daily"),
		},
	}
	var rows [][]gotdbot.InlineKeyboardButton
	if len(row1) > 0 {
		rows = append(rows, row1)
	}
	rows = append(rows, row2)
	return &gotdbot.ReplyMarkupInlineKeyboard{Rows: rows}
}

func buildLeaderboardHTML(ctx context.Context, chatID int64, tab string) (string, string, error) {
	ss := games.DefaultManager.StatsStore()
	if ss == nil {
		return "ℹ️ Leaderboards are currently unavailable.", "weekly", nil
	}

	norm := strings.ToLower(strings.TrimSpace(tab))
	var (
		title   string
		entries []games.LeaderboardEntry
		err     error
		isDaily bool
	)

	switch norm {
	case "daily":
		norm = "daily"
		isDaily = true
		dm := getDailyManager()
		dateIST := games.DailyDateIST(time.Now())
		title = fmt.Sprintf("📅 <b>Daily Challenge Top 10 (%s IST)</b>", dateIST)
		if dm != nil {
			entries, err = dm.GetDailyLeaderboard(ctx, dateIST, 10)
		}
	case "global", "global alltime", "alltime global":
		norm = "global"
		title = "🌍 <b>Global Word Grid Top 10 (Weekly)</b>"
		entries, err = ss.GetGlobalLeaderboard(ctx, "weekly", 10)
	case "alltime", "all":
		if chatID >= 0 {
			norm = "global"
			title = "🌍 <b>Global Word Grid Top 10 (All-Time)</b>"
			entries, err = ss.GetGlobalLeaderboard(ctx, "alltime", 10)
		} else {
			norm = "alltime"
			title = "🏆 <b>Group Word Grid Top 10 (All-Time)</b>"
			entries, err = ss.GetGroupLeaderboard(ctx, chatID, "alltime", 10)
		}
	default:
		if chatID >= 0 {
			norm = "global"
			title = "🌍 <b>Global Word Grid Top 10 (Weekly)</b>"
			entries, err = ss.GetGlobalLeaderboard(ctx, "weekly", 10)
		} else {
			norm = "weekly"
			title = "🏆 <b>Group Word Grid Top 10 (Weekly)</b>"
			entries, err = ss.GetGroupLeaderboard(ctx, chatID, "weekly", 10)
		}
	}
	if err != nil {
		return "", norm, err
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
	return strings.TrimRight(b.String(), "\n"), norm, nil
}

func leaderboardHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	text, activeTab, err := buildLeaderboardHTML(ctx, m.ChatId, Args(m))
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠️ Failed to load leaderboard.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}
	_, sendErr := c.SendMessage(m.ChatId, text, &gotdbot.SendMessageOpts{
		ParseMode:   "HTML",
		ReplyTo:     &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		ReplyMarkup: leaderboardTabKeyboard(activeTab, m.ChatId < 0),
	})
	return sendErr
}

func handleLeaderboardCallback(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery, tab string) error {
	if c == nil || cb == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	text, activeTab, err := buildLeaderboardHTML(ctx, cb.ChatId, tab)
	if err != nil {
		_ = cb.Answer(c, "⚠️ Failed to load leaderboard.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}

	_, editErr := c.EditMessageText(cb.ChatId, cb.MessageId, text, &gotdbot.EditMessageTextOpts{
		ParseMode:   "HTML",
		ReplyMarkup: leaderboardTabKeyboard(activeTab, cb.ChatId < 0),
	})
	if editErr != nil && !strings.Contains(strings.ToLower(editErr.Error()), "message is not modified") {
		_, _ = c.SendMessage(cb.ChatId, text, &gotdbot.SendMessageOpts{
			ParseMode:   "HTML",
			ReplyMarkup: leaderboardTabKeyboard(activeTab, cb.ChatId < 0),
		})
	}
	_ = cb.Answer(c, "🏆 Leaderboard updated", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
	return nil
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
		_, err := c.SendMessage(m.ChatId, wordGridAnonSenderMsg, &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}
	if games.DefaultManager.HasActiveGame(m.ChatId) {
		_, err := c.SendMessage(m.ChatId, "🧩 A group <b>Word Grid</b> round is currently active in this chat. Finish it before starting a <code>/duel</code>.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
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
			if v < 0 {
				_, sendErr := c.SendMessage(m.ChatId, "ℹ Wager must be between 0 and 100 coins.", &gotdbot.SendMessageOpts{
					ParseMode: "HTML",
					ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
				})
				return sendErr
			}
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
		_, err := c.SendMessage(m.ChatId, "⚔️ <b>1v1 Blitz Duel</b>\nReply to a player with <code>/duel [wager]</code> or use <code>/duel @username [wager]</code> (0–100 coins).", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	if opponentID == 0 && opponentUsername != "" {
		if chat, sErr := c.SearchPublicChat(opponentUsername); sErr == nil && chat != nil {
			if pt, ok := chat.Type.(*gotdbot.ChatTypePrivate); ok && pt != nil && pt.UserId > 0 {
				opponentID = pt.UserId
				if chat.Title != "" {
					opponentName = chat.Title
				}
			}
		}
	}

	if opponentID > 0 {
		if u, uErr := c.GetUser(opponentID); uErr == nil && u != nil {
			if _, isBot := u.Type.(*gotdbot.UserTypeBot); isBot {
				_, sendErr := c.SendMessage(m.ChatId, "ℹ You cannot challenge a bot to a duel.", &gotdbot.SendMessageOpts{
					ParseMode: "HTML",
					ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
				})
				return sendErr
			}
		}
	}
	if opponentUsername != "" {
		if cu, cErr := c.GetUser(challengerID); cErr == nil && cu != nil && cu.Usernames != nil {
			for _, uname := range cu.Usernames.ActiveUsernames {
				if strings.EqualFold(uname, opponentUsername) {
					_, sendErr := c.SendMessage(m.ChatId, "ℹ You cannot duel yourself.", &gotdbot.SendMessageOpts{
						ParseMode: "HTML",
						ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
					})
					return sendErr
				}
			}
		}
	}

	if wager > 0 {
		s, cfg := getEconomyStoreAndCfg()
		if !cfg.CoinsEnabled {
			_, sendErr := c.SendMessage(m.ChatId, "🧪 Coins are currently in observation mode — only free duels (<code>/duel</code> without wager) are enabled.", &gotdbot.SendMessageOpts{
				ParseMode: "HTML",
				ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
			})
			return sendErr
		}
		if s != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			w, wErr := s.GetWallet(ctx, challengerID)
			cancel()
			if wErr != nil || w.Balance < wager {
				_, sendErr := c.SendMessage(m.ChatId, fmt.Sprintf("🪙 You need at least <code>%d</code> coins to wager in a duel.", wager), &gotdbot.SendMessageOpts{
					ParseMode: "HTML",
					ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
				})
				return sendErr
			}
		}
	}

	return sendDuelChallenge(c, m.ChatId, m.Id, challengerID, challengerName, opponentID, opponentName, opponentUsername, wager)
}

func sendDuelChallenge(
	c *gotdbot.Client,
	chatID, replyToMsgID int64,
	challengerID int64, challengerName string,
	opponentID int64, opponentName, opponentUsername string,
	wager int64,
) error {
	dm := getDuelManager()
	if dm == nil {
		return nil
	}
	sess, err := dm.CreateChallenge(chatID, challengerID, challengerName, opponentID, opponentName, opponentUsername, wager, func(expired *games.DuelSession) {
		_, _ = c.SendMessage(expired.ChatID, "⌛ Duel challenge expired without acceptance.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
	})
	if err != nil {
		opts := &gotdbot.SendMessageOpts{ParseMode: "HTML"}
		if replyToMsgID > 0 {
			opts.ReplyTo = &gotdbot.InputMessageReplyToMessage{MessageId: replyToMsgID}
		}
		_, sendErr := c.SendMessage(chatID, fmt.Sprintf("⚠️ %s", html.EscapeString(err.Error())), opts)
		return sendErr
	}

	targetLabel := html.EscapeString(opponentName)
	if opponentID > 0 {
		if targetLabel == "" {
			targetLabel = fmt.Sprintf("Player %d", opponentID)
		}
		targetLabel = fmt.Sprintf(`<a href="tg://user?id=%d">%s</a>`, opponentID, targetLabel)
	} else if opponentUsername != "" {
		targetLabel = "@" + html.EscapeString(opponentUsername)
	}

	wagerLine := "🤝 <b>Match Type:</b> Friendly Match (No Wager)"
	if wager > 0 {
		wagerLine = fmt.Sprintf("🪙 <b>Wager:</b> <code>%d</code> 🪙  ·  <b>Winner Pot:</b> <code>%d</code> 🪙", wager, wager*2)
	}

	text := fmt.Sprintf(
		"⚔️ <b>1v1 BLITZ DUEL CHALLENGE</b>\n\n"+
			"🔵 <b>Challenger:</b> <a href=\"tg://user?id=%d\">%s</a>\n"+
			"🔴 <b>Opponent:</b> %s\n"+
			"%s\n"+
			"⏱ <b>Format:</b> 60s Sprint · Shared 8×8 Grid\n\n"+
			"<i>Expires in 60 seconds. Tap below or send /accept.</i>",
		challengerID,
		html.EscapeString(challengerName),
		targetLabel,
		wagerLine,
	)

	kb := &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "⚔️ Accept",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_duel_accept:" + sess.ID)},
					Style: gotdbot.ButtonStylePrimary{},
				},
				{
					Text:  "✖ Decline",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_duel_decline:" + sess.ID)},
					Style: gotdbot.ButtonStyleDanger{},
				},
			},
		},
	}

	opts := &gotdbot.SendMessageOpts{
		ParseMode:   "HTML",
		ReplyMarkup: kb,
	}
	if replyToMsgID > 0 {
		opts.ReplyTo = &gotdbot.InputMessageReplyToMessage{MessageId: replyToMsgID}
	}
	_, sendErr := c.SendMessage(chatID, text, opts)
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
		msg := err.Error()
		if errors.Is(err, games.ErrDuelNotOpponent) {
			msg = "Only the challenged player can accept this duel."
		}
		_ = cb.Answer(c, "⚠️ "+msg, &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	_ = cb.Answer(c, "⚔️ Duel started! Find words fast!", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
	return postDuelBoard(c, sess)
}

func handleDuelDeclineCallback(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery, duelID string) error {
	if c == nil || cb == nil {
		return nil
	}
	dm := getDuelManager()
	if dm == nil {
		_ = cb.Answer(c, "⚠️ Duel manager unavailable.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	uid := cb.SenderUserId
	username := ""
	actorName := fmt.Sprintf("Player %d", uid)
	if u, err := c.GetUser(uid); err == nil && u != nil {
		if u.FirstName != "" {
			actorName = u.FirstName
		}
		if u.Usernames != nil && len(u.Usernames.ActiveUsernames) > 0 {
			username = u.Usernames.ActiveUsernames[0]
		}
	}

	_, err := dm.DeclineChallenge(cb.ChatId, duelID, uid, username)
	if err != nil {
		msg := err.Error()
		if errors.Is(err, games.ErrDuelNotOpponent) {
			msg = "Only the challenger or challenged player can decline this duel."
		}
		_ = cb.Answer(c, "⚠️ "+msg, &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	_ = cb.Answer(c, "❌ Duel declined.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
	_, _ = c.EditMessageText(cb.ChatId, cb.MessageId, fmt.Sprintf("❌ <b>Duel Cancelled</b> by %s.", html.EscapeString(actorName)), &gotdbot.EditMessageTextOpts{
		ParseMode: "HTML",
	})
	return nil
}

func handleDuelRematchCallback(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery, payload string) error {
	if c == nil || cb == nil {
		return nil
	}
	parts := strings.Split(payload, ":")
	if len(parts) < 3 {
		_ = cb.Answer(c, "⚠️ Invalid rematch request.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	id1, _ := strconv.ParseInt(parts[0], 10, 64)
	id2, _ := strconv.ParseInt(parts[1], 10, 64)
	wager, _ := strconv.ParseInt(parts[2], 10, 64)

	if cb.SenderUserId != id1 && cb.SenderUserId != id2 {
		_ = cb.Answer(c, "Only the two duel players can request a rematch.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	oppID := id2
	if cb.SenderUserId == id2 {
		oppID = id1
	}
	if oppID <= 0 || oppID == cb.SenderUserId {
		_ = cb.Answer(c, "⚠️ Use /duel to challenge an opponent.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	if games.DefaultManager.HasActiveGame(cb.ChatId) {
		_ = cb.Answer(c, "🧩 A group Word Grid round is currently active in this chat.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}
	if wager > 0 {
		s, cfg := getEconomyStoreAndCfg()
		if !cfg.CoinsEnabled {
			_ = cb.Answer(c, "🧪 Coins are in observation mode — only free duels are enabled.", &gotdbot.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if s != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			w, wErr := s.GetWallet(ctx, cb.SenderUserId)
			cancel()
			if wErr != nil || w.Balance < wager {
				_ = cb.Answer(c, fmt.Sprintf("🪙 You need at least %d coins to wager in a rematch.", wager), &gotdbot.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
		}
	}
	challengerName := fmt.Sprintf("Player %d", cb.SenderUserId)
	if u, err := c.GetUser(cb.SenderUserId); err == nil && u != nil && u.FirstName != "" {
		challengerName = u.FirstName
	}
	oppName := fmt.Sprintf("Player %d", oppID)
	if u, err := c.GetUser(oppID); err == nil && u != nil && u.FirstName != "" {
		oppName = u.FirstName
	}
	_ = cb.Answer(c, "🔁 Sending rematch challenge...", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
	return sendDuelChallenge(c, cb.ChatId, 0, cb.SenderUserId, challengerName, oppID, oppName, "", wager)
}

func startAcceptedDuel(c *gotdbot.Client, chatID int64, duelID string, accepterID int64, accepterName, accepterUser string) (*games.DuelSession, error) {
	if games.DefaultManager.HasActiveGame(chatID) {
		return nil, errors.New("a group Word Grid round is currently active in this chat")
	}
	dm := getDuelManager()
	if dm == nil {
		return nil, errors.New("duel manager unavailable")
	}
	return dm.AcceptChallengeWithRollback(
		chatID,
		duelID,
		accepterID,
		accepterName,
		accepterUser,
		func(d *games.DuelSession) error {
			return escrowDuelWager(d)
		},
		func(d *games.DuelSession) {
			rollbackDuelWager(d)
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
	summary.ModeLabel = "1v1 DUEL"

	var b strings.Builder
	fmt.Fprintf(&b, "⚔️ <b>BLITZ DUEL LIVE! (60s)</b>\n")
	fmt.Fprintf(&b, "🔵 %s vs 🔴 %s\n", html.EscapeString(sess.ChallengerName), html.EscapeString(sess.OpponentName))
	if sess.Wager > 0 {
		fmt.Fprintf(&b, "🪙 Pot: <code>%d</code> 🪙\n", sess.Wager*2)
	}
	fmt.Fprintf(&b, "📂 <b>Category:</b> %s\n\n", html.EscapeString(sess.Game.Category))
	b.WriteString("<b>Target Words:</b>\n")
	if hints := sess.Game.FormatMaskedHints(); hints != "" {
		b.WriteString(html.EscapeString(hints))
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
	guessMu := getWordGridGuessLock(m.ChatId)
	guessMu.Lock()
	defer guessMu.Unlock()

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

	prefix := "⚔️"
	if res.IsBonus {
		prefix = "✨"
	}
	_, _ = c.SendMessage(m.ChatId, fmt.Sprintf("%s <b>%s</b> found <code>%s</code> (+%d pts) · <code>%d/%d</code>", prefix, html.EscapeString(name), html.EscapeString(res.Word), res.Points, res.TargetsFound, res.TotalTargets), &gotdbot.SendMessageOpts{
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
	payoutErr := settleDuelPayout(summary)

	var b strings.Builder
	b.WriteString("⚔️ <b>1v1 BLITZ DUEL COMPLETE!</b>\n\n")
	fmt.Fprintf(&b, "🔵 <b>%s:</b> %d words (<code>%d</code> pts)\n", html.EscapeString(summary.ChallengerName), summary.TargetsChallenger, summary.ScoreChallenger)
	fmt.Fprintf(&b, "🔴 <b>%s:</b> %d words (<code>%d</code> pts)\n\n", html.EscapeString(summary.OpponentName), summary.TargetsOpponent, summary.ScoreOpponent)

	if summary.IsDraw {
		b.WriteString("🤝 <b>Result:</b> Exact Draw!")
		if summary.Wager > 0 {
			if payoutErr != nil {
				b.WriteString(" ⏳ Refund syncing in background.")
			} else {
				fmt.Fprintf(&b, " Both players refunded <code>%d</code> 🪙.", summary.Wager)
			}
		}
	} else {
		fmt.Fprintf(&b, "🏆 <b>Winner:</b> %s!", html.EscapeString(summary.WinnerName))
		if summary.Wager > 0 {
			if payoutErr != nil {
				b.WriteString(" ⏳ Payout syncing in background.")
			} else {
				fmt.Fprintf(&b, " Payout: <code>+%d</code> 🪙!", summary.Wager*2)
			}
		}
	}

	if len(summary.NewBadges) > 0 {
		for _, uid := range []int64{summary.ChallengerID, summary.OpponentID} {
			if badges := summary.NewBadges[uid]; len(badges) > 0 {
				pName := summary.ChallengerName
				if uid == summary.OpponentID {
					pName = summary.OpponentName
				}
				fmt.Fprintf(&b, "\n🏅 <b>New Badge Unlocked (%s):</b> %s", html.EscapeString(pName), games.FormatUnlockedBadgesInline(badges))
			}
		}
	}

	rematchData := fmt.Sprintf("wg_duel_rematch:%d:%d:%d", summary.ChallengerID, summary.OpponentID, summary.Wager)
	kb := &gotdbot.ReplyMarkupInlineKeyboard{
		Rows: [][]gotdbot.InlineKeyboardButton{
			{
				{
					Text:  "🔁 Rematch",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte(rematchData)},
					Style: gotdbot.ButtonStylePrimary{},
				},
				{
					Text:  "🏆 Results",
					Type:  &gotdbot.InlineKeyboardButtonTypeCallback{Data: []byte("wg_lb:weekly")},
					Style: gotdbot.ButtonStyleDefault{},
				},
			},
		},
	}

	_, _ = c.SendMessage(summary.ChatID, b.String(), &gotdbot.SendMessageOpts{
		ParseMode:   "HTML",
		ReplyMarkup: kb,
	})
}

func buildBadgesHTML(ctx context.Context, uid int64, name string) (string, error) {
	ss := games.DefaultManager.StatsStore()
	if ss == nil {
		return "ℹ️ Badges are currently unavailable.", nil
	}
	st, err := ss.GetPlayerStats(ctx, uid)
	if err != nil {
		return "", err
	}
	owned := make(map[string]bool, len(st.UnlockedBadges))
	for _, id := range st.UnlockedBadges {
		owned[id] = true
	}

	var unlockedLines, lockedLines []string
	for _, badge := range games.AllBadges {
		if owned[badge.ID] {
			unlockedLines = append(unlockedLines, fmt.Sprintf("✅ %s <b>%s</b> — %s", badge.Emoji, html.EscapeString(badge.Title), html.EscapeString(badge.Description)))
		} else {
			cur, target := games.BadgeProgress(st, badge.ID)
			lockedLines = append(lockedLines, fmt.Sprintf("🔒 %s <b>%s</b> (<code>%d/%d</code>) — %s", badge.Emoji, html.EscapeString(badge.Title), cur, target, html.EscapeString(badge.Description)))
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "🎒 <b>Achievement Badges — %s</b>\n", html.EscapeString(name))
	if len(unlockedLines) > 0 {
		b.WriteString("\n<b>Unlocked:</b>\n")
		b.WriteString(strings.Join(unlockedLines, "\n"))
		b.WriteByte('\n')
	}
	if len(lockedLines) > 0 {
		b.WriteString("\n<b>Locked:</b>\n")
		b.WriteString(strings.Join(lockedLines, "\n"))
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func badgesHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	uid := m.SenderID()
	if uid <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	text, err := buildBadgesHTML(ctx, uid, firstName(c, m))
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠️ Failed to load badges.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}
	_, sendErr := c.SendMessage(m.ChatId, text, &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return sendErr
}

var (
	badgesRateMu    sync.Mutex
	badgesLastClick = make(map[int64]time.Time)
)

func handleBadgesCallback(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery) error {
	if c == nil || cb == nil {
		return nil
	}
	if cb.SenderUserId > 0 {
		now := time.Now()
		badgesRateMu.Lock()
		if prev, ok := badgesLastClick[cb.SenderUserId]; ok && now.Sub(prev) < 5*time.Second {
			badgesRateMu.Unlock()
			_ = cb.Answer(c, "⏳ Please wait a few seconds.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
			return nil
		}
		if len(badgesLastClick) > 512 {
			for k, ts := range badgesLastClick {
				if now.Sub(ts) >= 15*time.Second {
					delete(badgesLastClick, k)
				}
			}
		}
		badgesLastClick[cb.SenderUserId] = now
		badgesRateMu.Unlock()
	}
	name := fmt.Sprintf("Player %d", cb.SenderUserId)
	if u, err := c.GetUser(cb.SenderUserId); err == nil && u != nil && u.FirstName != "" {
		name = u.FirstName
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	text, err := buildBadgesHTML(ctx, cb.SenderUserId, name)
	if err != nil {
		_ = cb.Answer(c, "⚠️ Failed to load badges.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}
	_ = cb.Answer(c, "🎒 Loaded your badges", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
	_, _ = c.SendMessage(cb.ChatId, text, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
	return nil
}

func handleMyStatsCallback(c *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery) error {
	if c == nil || cb == nil {
		return nil
	}
	ss := games.DefaultManager.StatsStore()
	if ss == nil {
		_ = cb.Answer(c, "ℹ️ Stats unavailable.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	st, err := ss.GetPlayerStats(ctx, cb.SenderUserId)
	if err != nil {
		_ = cb.Answer(c, "⚠️ Failed to load stats.", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}
	name := st.Name
	if name == "" {
		if u, uErr := c.GetUser(cb.SenderUserId); uErr == nil && u != nil && u.FirstName != "" {
			name = u.FirstName
		} else {
			name = fmt.Sprintf("Player %d", cb.SenderUserId)
		}
	}
	text := fmt.Sprintf(
		"📊 <b>%s</b>\n\n"+
			"🎮 <b>Rounds:</b> <code>%d</code>  ·  👑 <b>Wins:</b> <code>%d</code>\n"+
			"🧩 <b>Words:</b> <code>%d</code>  ·  ✨ <b>Bonus:</b> <code>%d</code>\n"+
			"🔥 <b>Best Streak:</b> <code>%d</code>  ·  📅 <b>Daily Streak:</b> <code>%d</code>",
		html.EscapeString(name),
		st.RoundsPlayed,
		st.RoundsWon,
		st.TargetsFound,
		st.BonusFound,
		st.BestStreak,
		st.DailyStreak,
	)
	_ = cb.Answer(c, "📊 Loaded your stats", &gotdbot.CallbackAnswerOpts{ShowAlert: false})
	_, _ = c.SendMessage(cb.ChatId, text, &gotdbot.SendMessageOpts{ParseMode: "HTML"})
	return nil
}

func wordGridGuideHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	text := "🎮 <b>Word Grid Quick-Start Guide</b>\n\n" +
		"<b>Play Modes:</b>\n" +
		"• <code>/new</code> — Start a group 8×8 Word Grid round\n" +
		"• <code>/daily</code> — Play today's shared Daily Challenge (IST)\n" +
		"• <code>/duel [wager]</code> — Challenge a player to a 60s 1v1 Blitz Duel\n\n" +
		"<b>Helpers &amp; Progression:</b>\n" +
		"• <code>/hint</code> — Spend coins for a private letter+coordinate hint\n" +
		"• <code>/define &lt;word&gt;</code> — Look up any Word Grid word\n" +
		"• <code>/leaderboard</code> — Group, Global &amp; Daily Top 10 rankings\n" +
		"• <code>/badges</code> · <code>/mystats</code> · <code>/balance</code> — Badges, stats &amp; coin wallet"
	_, err := c.SendMessage(m.ChatId, text, &gotdbot.SendMessageOpts{
		ParseMode: "HTML",
		ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return err
}
