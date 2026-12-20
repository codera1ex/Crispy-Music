/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/economy"
	"github.com/codera1ex/crispy-music/internal/games"
	"github.com/codera1ex/crispy-music/internal/store"

	"github.com/AshokShau/gotdbot"
)

const (
	ecoSettleTimeout = 3 * time.Second
	ecoMaxRetries    = 5
)

var (
	ecoMu         sync.RWMutex
	ecoStore      *economy.Store
	ecoCfg        = economy.LoadConfigFromEnv()
	ecoRetryOnce  sync.Once
	ecoRetryQueue = make(chan economy.CreditRequest, 128)
)

func initEconomy(_ *gotdbot.Client) {
	cfg := economy.LoadConfigFromEnv()
	ecoMu.Lock()
	ecoCfg = cfg
	ecoStore = nil
	ecoMu.Unlock()
	if store.Instance == nil || store.Instance.DB == nil {
		return
	}
	s := economy.NewStore(store.Instance.DB, cfg)
	if err := initializeEconomyStore(context.Background(), s, s.EnsureIndexes); err != nil {
		slog.Error("[Economy] Initialization failed; economic writes disabled", "error", err)
		return
	}

	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("[Economy] Recovered panic in startup reconcile", "panic", r, "stack", string(debug.Stack()))
			}
		}()
		recCtx, recCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer recCancel()
		if _, err := s.ReconcilePendingCredits(recCtx, time.Minute); err != nil {
			slog.Warn("[Economy][Reconcile] Startup reconcile failed", "error", err)
		}
	}()
	ecoRetryOnce.Do(func() { go runEconomyRetryWorker() })
}

// Publish only after all required indexes have been created and verified.
func initializeEconomyStore(ctx context.Context, candidate *economy.Store, ensure func(context.Context) error) error {
	ecoMu.Lock()
	ecoStore = nil
	ecoMu.Unlock()
	if candidate == nil || ensure == nil {
		return fmt.Errorf("economy initialization requires a store and index check")
	}
	idxCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := ensure(idxCtx); err != nil {
		return fmt.Errorf("ensure economy indexes: %w", err)
	}
	if err := idxCtx.Err(); err != nil {
		return err
	}
	ecoMu.Lock()
	ecoStore = candidate
	ecoMu.Unlock()
	return nil
}

func getEconomyStoreAndCfg() (*economy.Store, economy.Config) {
	ecoMu.RLock()
	s := ecoStore
	cfg := ecoCfg
	ecoMu.RUnlock()
	return s, cfg
}

func enqueueEconomyRetry(req economy.CreditRequest) {
	if s, _ := getEconomyStoreAndCfg(); s != nil {
		ctx, cancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
		if err := s.EnqueuePendingRetry(ctx, req); err != nil {
			slog.Warn("[Economy][Retry] Failed to persist pending retry", "reward_id", req.RewardID, "error", err)
		}
		cancel()
	}
	select {
	case ecoRetryQueue <- req:
	default:
		slog.Warn("[Economy] In-memory retry queue full; persisted retry will drain periodically", "reward_id", req.RewardID)
	}
}

func settlePendingEconomyReq(s *economy.Store, req economy.CreditRequest) bool {
	if s == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
	res, err := s.CreditRoundReward(ctx, req)
	cancel()
	if err == nil {
		if res.Frozen {
			slog.Warn("[Economy][Retry] Wallet frozen; retaining pending retry", "reward_id", req.RewardID, "user_id", req.UserID)
			return false
		}
		rmCtx, rmCancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
		if rmErr := s.RemovePendingRetry(rmCtx, req.RewardID); rmErr != nil {
			slog.Warn("[Economy][Retry] Failed removing settled pending retry", "reward_id", req.RewardID, "error", rmErr)
		}
		rmCancel()
		slog.Info("[Economy][Retry] Settled round reward",
			"reward_id", req.RewardID,
			"user_id", req.UserID,
			"credited", res.Credited,
			"already_credited", res.AlreadyCredited,
			"frozen", res.Frozen,
		)
		return true
	}
	slog.Warn("[Economy][Retry] Credit attempt failed",
		"reward_id", req.RewardID,
		"error", err,
	)
	return false
}

func drainPersistedEconomyRetries() {
	s, _ := getEconomyStoreAndCfg()
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
	pending, err := s.ListPendingRetries(ctx, 50)
	cancel()
	if err != nil || len(pending) == 0 {
		return
	}
	for _, req := range pending {
		settlePendingEconomyReq(s, req)
	}
}

func runEconomyRetryWorker() {
	backoffs := []time.Duration{
		2 * time.Second,
		5 * time.Second,
		15 * time.Second,
		30 * time.Second,
		60 * time.Second,
	}
	drainPersistedEconomyRetries()
	ticker := time.NewTicker(2 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			drainPersistedEconomyRetries()
			if s, _ := getEconomyStoreAndCfg(); s != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				if _, err := s.ReconcilePendingCredits(ctx, time.Minute); err != nil {
					slog.Warn("[Economy][Reconcile] Periodic sweep failed", "error", err)
				}
				cancel()
			}
		case req := <-ecoRetryQueue:
			s, _ := getEconomyStoreAndCfg()
			if s == nil {
				continue
			}
			var settled bool
			for attempt := 0; attempt < ecoMaxRetries; attempt++ {
				time.Sleep(backoffs[attempt])
				if settlePendingEconomyReq(s, req) {
					settled = true
					break
				}
			}
			if !settled {
				slog.Error("[Economy][Retry] Deferred settlement to persistent retry sweep after max immediate retries", "reward_id", req.RewardID, "user_id", req.UserID)
			}
		}
	}
}

// settleWordGridRound evaluates anti-farming gates and credits (or dry-run logs) round coins
// within a 3-second budget so scorecard delivery is never blocked.
func settleWordGridRound(summary *games.RoundSummary) string {
	if summary == nil {
		return ""
	}
	s, cfg := getEconomyStoreAndCfg()

	elig := games.CalculateRoundCoinPayouts(summary, games.CoinRules{
		PointsPerCoin:       cfg.PointsPerCoin,
		RoundCoinCap:        cfg.RoundCoinCap,
		MinRewardPlayers:    cfg.MinRewardPlayers,
		MinPlayerBasePoints: cfg.MinPlayerBasePoints,
		MinGroupMembers:     cfg.MinGroupMembers,
	})
	if !elig.Eligible {
		return "ℹ️ " + elig.Reason
	}

	if !cfg.CoinsEnabled {
		if _, ok := games.DefaultManager.CheckGroupCoinCooldown(summary.ChatID, cfg.GroupCoinCooldown); !ok {
			return "🧪 Coins in preview mode (group cooldown)"
		}
		for _, p := range elig.Payouts {
			slog.Info("[Economy][DryRun]",
				"game_id", summary.GameID,
				"chat_id", summary.ChatID,
				"user_id", p.UserID,
				"base_points", p.BasePoints,
				"would_credit_coins", p.Coins,
			)
		}
		return "🧪 Coins in preview mode"
	}

	if s == nil {
		return "ℹ️ Coins off"
	}

	if _, ok := games.DefaultManager.TryClaimGroupCoinCooldown(summary.ChatID, cfg.GroupCoinCooldown); !ok {
		return "⏳ Group coin cooldown active"
	}

	ctx, cancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
	defer cancel()

	var totalCredited int64
	var earnerLines []string
	var pending bool
	for _, p := range elig.Payouts {
		req := economy.CreditRequest{
			RewardID:       fmt.Sprintf("wg:%s:%d", summary.GameID, p.UserID),
			UserID:         p.UserID,
			ChatID:         summary.ChatID,
			GameID:         summary.GameID,
			RequestedCoins: p.Coins,
			Reason:         "wordgrid_round_reward",
			Meta: map[string]any{
				"base_points":       p.BasePoints,
				"words_found":       p.WordsFound,
				"bonus_words_found": p.BonusWordsFound,
				"player_count":      len(summary.Leaderboard),
			},
		}
		res, err := s.CreditRoundReward(ctx, req)
		if err != nil || res.Frozen {
			pending = true
			slog.Warn("[Economy] Settlement timed out or failed; enqueuing retry",
				"reward_id", req.RewardID,
				"user_id", p.UserID,
				"error", err,
			)
			enqueueEconomyRetry(req)
			continue
		}
		if res.Credited > 0 {
			totalCredited += res.Credited
			earnerLines = append(earnerLines, fmt.Sprintf("🪙 %s: +%d 🪙", p.Name, res.Credited))
		}
	}

	if pending {
		return "⏳ Coins pending (syncing in background)"
	}
	if totalCredited > 0 {
		if tel := games.DefaultManager.Telemetry(); tel != nil {
			tel.Emit(games.EventCoinsMinted, summary.ChatID, 0, totalCredited)
		}
		return strings.Join(earnerLines, "\n")
	}
	return "ℹ️ Daily/chat coin cap reached"
}

func spendWordGridHintCoins(chatID, userID int64, gameID string, hintNum int) (int64, error) {
	s, cfg := getEconomyStoreAndCfg()
	cost := cfg.HintCost
	if cost <= 0 {
		cost = 5
	}
	if s == nil {
		return cost, economy.ErrInsufficientBalance
	}
	ctx, cancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
	defer cancel()

	res, err := s.Spend(ctx, economy.SpendRequest{
		RewardID: fmt.Sprintf("hint:%s:%d:%d", gameID, userID, hintNum),
		UserID:   userID,
		ChatID:   chatID,
		Amount:   cost,
		Reason:   "wordgrid_hint",
		Meta: map[string]any{
			"game_id":  gameID,
			"hint_num": hintNum,
		},
	})
	if err != nil {
		return cost, err
	}
	if !res.AlreadyApplied && res.Debited > 0 {
		if tel := games.DefaultManager.Telemetry(); tel != nil {
			tel.Emit(games.EventCoinsSpent, chatID, userID, res.Debited)
		}
	}
	return cost, nil
}

func resolveTargetUserID(c *gotdbot.Client, m *gotdbot.Message, arg string) int64 {
	if arg != "" {
		if uid, err := strconv.ParseInt(strings.TrimSpace(arg), 10, 64); err == nil && uid > 0 {
			return uid
		}
	}
	if c != nil && m != nil && m.ReplyToMessageID() != 0 {
		if replied, err := getRepliedMessage(c, m); err == nil && replied != nil && replied.SenderID() > 0 {
			return replied.SenderID()
		}
	}
	return 0
}

func economyDisplayName(c *gotdbot.Client, userID int64) string {
	if c != nil && userID > 0 {
		if u, err := c.GetUser(userID); err == nil && u != nil && strings.TrimSpace(u.FirstName) != "" {
			return strings.TrimSpace(u.FirstName)
		}
	}
	return fmt.Sprintf("User %d", userID)
}

func balanceHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	s, cfg := getEconomyStoreAndCfg()
	if s == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ️ <b>Coins System</b> is currently offline (database unavailable).", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	uid := m.SenderID()
	if uid <= 0 {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	w, err := s.GetWallet(ctx, uid)
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠ Could not load your wallet right now. Please try again.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}
	entries, _ := s.GetLedger(ctx, uid, 3)

	name := firstName(c, m)
	var b strings.Builder
	fmt.Fprintf(&b, "🪙 <b>%s</b>\n\n", html.EscapeString(name))
	fmt.Fprintf(&b, "<b>Balance:</b> <code>%d</code> 🪙\n", w.Balance)
	fmt.Fprintf(&b, "<b>Today's Cap:</b> <code>%d / %d</code> 🪙\n", w.DailyEarned, cfg.DailyCoinCap)
	fmt.Fprintf(&b, "<b>Lifetime:</b> <code>+%d</code> earned  ·  <code>-%d</code> spent\n", w.LifetimeEarned, w.LifetimeSpent)
	if w.Frozen {
		fmt.Fprintf(&b, "🧊 <b>Frozen:</b> %s\n", html.EscapeString(w.FreezeReason))
	}

	if len(entries) > 0 {
		b.WriteString("\n<b>Recent</b>\n")
		for _, e := range entries {
			sign := "+"
			if e.Type == "debit" {
				sign = "-"
			}
			label := e.Reason
			if label == "wordgrid_round_reward" {
				label = "Word Grid"
			}
			fmt.Fprintf(&b, "%s%d 🪙 · %s  <i>(%s)</i>\n", sign, e.Amount, html.EscapeString(label), e.CreatedAt.UTC().Format("01-02"))
		}
	}

	_, err = c.SendMessage(m.ChatId, b.String(), &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return err
}

func topCoinsHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	s, _ := getEconomyStoreAndCfg()
	if s == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ️ <b>Coins System</b> is currently offline.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	wallets, err := s.TopWallets(ctx, 10)
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, "⚠ Could not load top coin holders right now.", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}

	if len(wallets) == 0 {
		_, sendErr := c.SendMessage(m.ChatId, "🪙 <b>Global Coin Leaderboard</b>\n\n<pre>No coin balances recorded yet. Play Word Grid with /new!</pre>", &gotdbot.SendMessageOpts{
			ParseMode: "HTML",
			ReplyTo:   &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
		})
		return sendErr
	}

	medals := [3]string{"🥇", "🥈", "🥉"}
	var b strings.Builder
	b.WriteString("🏆 <b>Top Coin Holders</b>\n\n")
	for i, w := range wallets {
		prefix := "•"
		if i < 3 {
			prefix = medals[i]
		}
		name := economyDisplayName(c, w.UserID)
		fmt.Fprintf(&b, "%s <b>%s</b> — <code>%d</code> 🪙\n", prefix, html.EscapeString(name), w.Balance)
	}

	_, err = c.SendMessage(m.ChatId, b.String(), &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return err
}

func ecoInspectHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if !isDev(c, m) {
		_, err := c.SendMessage(m.ChatId, restrictedAccessCardHTML(), &gotdbot.SendMessageOpts{ParseMode: "HTML", ReplyMarkup: closeOnlyKeyboard()})
		return err
	}
	s, cfg := getEconomyStoreAndCfg()
	if s == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ️ Economy store unavailable.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}

	args := strings.Fields(Args(m))
	arg := ""
	if len(args) > 0 {
		arg = args[0]
	}
	uid := resolveTargetUserID(c, m, arg)
	if uid <= 0 && m.ReplyToMessageID() != 0 {
		if replied, err := getRepliedMessage(c, m); err == nil && replied != nil {
			uid = replied.SenderID()
		}
	}
	if uid <= 0 {
		_, err := c.SendMessage(m.ChatId, "Usage: <code>/eco_inspect &lt;user_id&gt;</code> (or reply to a user).", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	w, err := s.GetWallet(ctx, uid)
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, fmt.Sprintf("⚠ Inspect failed: <code>%s</code>", html.EscapeString(err.Error())), &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}
	entries, _ := s.GetLedger(ctx, uid, 10)

	var b strings.Builder
	fmt.Fprintf(&b, "🔍 <b>Wallet Inspect</b> · <code>%d</code>\n\n", uid)
	fmt.Fprintf(&b, "🪙 <b>Balance:</b> <code>%d</code>\n", w.Balance)
	fmt.Fprintf(&b, "📈 <b>Earned:</b> <code>%d</code> · 💸 <b>Spent:</b> <code>%d</code>\n", w.LifetimeEarned, w.LifetimeSpent)
	fmt.Fprintf(&b, "📅 <b>Daily (%s):</b> <code>%d / %d</code>\n", html.EscapeString(w.DailyDate), w.DailyEarned, cfg.DailyCoinCap)
	fmt.Fprintf(&b, "🧊 <b>Frozen:</b> <code>%v</code> (%s)\n", w.Frozen, html.EscapeString(w.FreezeReason))

	if len(entries) > 0 {
		b.WriteString("\n<b>Last 10 Ledger Entries:</b>\n<pre>")
		for i, e := range entries {
			if i > 0 {
				b.WriteByte('\n')
			}
			sign := "+"
			if e.Type == "debit" {
				sign = "-"
			}
			fmt.Fprintf(&b, "%s%d · %s · %s", sign, e.Amount, html.EscapeString(e.Reason), e.CreatedAt.UTC().Format("01-02 15:04"))
		}
		b.WriteString("</pre>")
	}

	_, err = c.SendMessage(m.ChatId, b.String(), &gotdbot.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyTo:               &gotdbot.InputMessageReplyToMessage{MessageId: m.Id},
	})
	return err
}

func ecoFreezeHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if !isDev(c, m) {
		_, err := c.SendMessage(m.ChatId, restrictedAccessCardHTML(), &gotdbot.SendMessageOpts{ParseMode: "HTML", ReplyMarkup: closeOnlyKeyboard()})
		return err
	}
	s, _ := getEconomyStoreAndCfg()
	if s == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ️ Economy store unavailable.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	parts := strings.Fields(Args(m))
	if len(parts) < 1 {
		_, err := c.SendMessage(m.ChatId, "Usage: <code>/eco_freeze &lt;user_id&gt; &lt;reason&gt;</code>", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	uid, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || uid <= 0 {
		_, sendErr := c.SendMessage(m.ChatId, "⚠ Invalid <code>user_id</code>.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}
	reason := strings.TrimSpace(strings.Join(parts[1:], " "))
	if reason == "" {
		reason = "admin_freeze"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.FreezeWallet(ctx, uid, reason); err != nil {
		_, sendErr := c.SendMessage(m.ChatId, fmt.Sprintf("⚠ Freeze failed: <code>%s</code>", html.EscapeString(err.Error())), &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}
	_, err = c.SendMessage(m.ChatId, fmt.Sprintf("🧊 Frozen wallet for <code>%d</code> (%s).", uid, html.EscapeString(reason)), &gotdbot.SendMessageOpts{ParseMode: "HTML"})
	return err
}

func ecoUnfreezeHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if !isDev(c, m) {
		_, err := c.SendMessage(m.ChatId, restrictedAccessCardHTML(), &gotdbot.SendMessageOpts{ParseMode: "HTML", ReplyMarkup: closeOnlyKeyboard()})
		return err
	}
	s, _ := getEconomyStoreAndCfg()
	if s == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ️ Economy store unavailable.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	parts := strings.Fields(Args(m))
	if len(parts) < 1 {
		_, err := c.SendMessage(m.ChatId, "Usage: <code>/eco_unfreeze &lt;user_id&gt;</code>", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	uid, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || uid <= 0 {
		_, sendErr := c.SendMessage(m.ChatId, "⚠ Invalid <code>user_id</code>.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.UnfreezeWallet(ctx, uid); err != nil {
		_, sendErr := c.SendMessage(m.ChatId, fmt.Sprintf("⚠ Unfreeze failed: <code>%s</code>", html.EscapeString(err.Error())), &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}
	_, err = c.SendMessage(m.ChatId, fmt.Sprintf("✅ Unfrozen wallet for <code>%d</code>.", uid), &gotdbot.SendMessageOpts{ParseMode: "HTML"})
	return err
}

func ecoAdjustHandler(c *gotdbot.Client, m *gotdbot.Message) error {
	if c == nil || m == nil {
		return nil
	}
	if !isDev(c, m) {
		_, err := c.SendMessage(m.ChatId, restrictedAccessCardHTML(), &gotdbot.SendMessageOpts{ParseMode: "HTML", ReplyMarkup: closeOnlyKeyboard()})
		return err
	}
	s, _ := getEconomyStoreAndCfg()
	if s == nil {
		_, err := c.SendMessage(m.ChatId, "ℹ️ Economy store unavailable.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	parts := strings.Fields(Args(m))
	if len(parts) < 2 {
		_, err := c.SendMessage(m.ChatId, "Usage: <code>/eco_adjust &lt;user_id&gt; &lt;+/-amount&gt; [reason]</code>", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return err
	}
	uid, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || uid <= 0 {
		_, sendErr := c.SendMessage(m.ChatId, "⚠ Invalid <code>user_id</code>.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}
	delta, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || delta == 0 {
		_, sendErr := c.SendMessage(m.ChatId, "⚠ Invalid non-zero <code>amount</code>.", &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}
	reason := strings.TrimSpace(strings.Join(parts[2:], " "))
	if reason == "" {
		reason = "admin_adjust"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	newBal, err := s.AdminAdjustWithID(ctx, fmt.Sprintf("admin_adjust:%d:%d", m.ChatId, m.Id), uid, delta, reason)
	if err != nil {
		_, sendErr := c.SendMessage(m.ChatId, fmt.Sprintf("⚠ Adjust failed: <code>%s</code>", html.EscapeString(err.Error())), &gotdbot.SendMessageOpts{ParseMode: "HTML"})
		return sendErr
	}
	_, err = c.SendMessage(m.ChatId, fmt.Sprintf("✅ Adjusted <code>%d</code> by <code>%+d</code> 🪙 (%s). New balance: <code>%d</code> 🪙.", uid, delta, html.EscapeString(reason), newBal), &gotdbot.SendMessageOpts{ParseMode: "HTML"})
	return err
}

func mintWordGridDailyReward(chatID, userID int64, dateIST string, coins int64) int64 {
	if userID <= 0 || coins <= 0 || dateIST == "" {
		return 0
	}
	s, cfg := getEconomyStoreAndCfg()
	if s == nil || !cfg.CoinsEnabled {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
	defer cancel()
	res, err := s.CreditRoundReward(ctx, economy.CreditRequest{
		RewardID:       fmt.Sprintf("daily_reward:%s:%d", dateIST, userID),
		UserID:         userID,
		ChatID:         chatID,
		GameID:         "daily-" + dateIST,
		RequestedCoins: coins,
	})
	if err != nil {
		slog.Warn("[Economy][Daily] Credit failed", "user_id", userID, "date_ist", dateIST, "error", err)
		return 0
	}
	if res.Credited > 0 {
		if tel := games.DefaultManager.Telemetry(); tel != nil {
			tel.Emit(games.EventCoinsMinted, chatID, userID, res.Credited)
		}
	}
	return res.Credited
}

func escrowDuelWager(duel *games.DuelSession) error {
	if duel == nil || duel.Wager <= 0 {
		return nil
	}
	if duel.EscrowID == "" {
		return fmt.Errorf("duel escrow attempt ID is required")
	}
	s, cfg := getEconomyStoreAndCfg()
	if !cfg.CoinsEnabled {
		return economy.ErrCoinsDisabled
	}
	if s == nil {
		return fmt.Errorf("economy store unavailable for wagered duels")
	}
	ctx, cancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
	defer cancel()

	w1, err := s.GetWallet(ctx, duel.ChallengerID)
	if err != nil || w1.Balance < duel.Wager {
		return fmt.Errorf("challenger lacks %d coins for wager", duel.Wager)
	}
	if w1.Frozen {
		return economy.ErrWalletFrozen
	}
	w2, err := s.GetWallet(ctx, duel.OpponentID)
	if err != nil || w2.Balance < duel.Wager {
		return fmt.Errorf("opponent lacks %d coins for wager", duel.Wager)
	}
	if w2.Frozen {
		return economy.ErrWalletFrozen
	}

	if _, err := s.Spend(ctx, economy.SpendRequest{
		RewardID: fmt.Sprintf("duel_wager:%s:%d", duel.EscrowID, duel.ChallengerID),
		UserID:   duel.ChallengerID,
		ChatID:   duel.ChatID,
		Amount:   duel.Wager,
		Reason:   "duel_wager",
	}); err != nil {
		return err
	}
	if _, err := s.Spend(ctx, economy.SpendRequest{
		RewardID: fmt.Sprintf("duel_wager:%s:%d", duel.EscrowID, duel.OpponentID),
		UserID:   duel.OpponentID,
		ChatID:   duel.ChatID,
		Amount:   duel.Wager,
		Reason:   "duel_wager",
	}); err != nil {
		// Roll back challenger escrow cleanly bypassing daily caps, queuing retry on transient failure.
		rbReq := economy.CreditRequest{
			RewardID:       fmt.Sprintf("duel_escrow_rollback:%s:%d", duel.EscrowID, duel.ChallengerID),
			UserID:         duel.ChallengerID,
			ChatID:         duel.ChatID,
			GameID:         duel.ID,
			RequestedCoins: duel.Wager,
			Reason:         "duel_escrow_rollback",
			BypassCaps:     true,
		}
		if res, rbErr := s.CreditRoundReward(ctx, rbReq); rbErr != nil || res.Frozen {
			enqueueEconomyRetry(rbReq)
		}
		return err
	}
	if tel := games.DefaultManager.Telemetry(); tel != nil {
		tel.Emit(games.EventCoinsSpent, duel.ChatID, duel.ChallengerID, duel.Wager)
		tel.Emit(games.EventCoinsSpent, duel.ChatID, duel.OpponentID, duel.Wager)
	}
	return nil
}

func rollbackDuelWager(duel *games.DuelSession) {
	if duel == nil || duel.Wager <= 0 || duel.EscrowID == "" {
		return
	}
	s, _ := getEconomyStoreAndCfg()
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
	defer cancel()
	for _, uid := range []int64{duel.ChallengerID, duel.OpponentID} {
		if uid <= 0 {
			continue
		}
		req := economy.CreditRequest{
			RewardID:       fmt.Sprintf("duel_escrow_rollback:%s:%d", duel.EscrowID, uid),
			UserID:         uid,
			ChatID:         duel.ChatID,
			GameID:         duel.ID,
			RequestedCoins: duel.Wager,
			Reason:         "duel_escrow_rollback",
			BypassCaps:     true,
		}
		if res, err := s.CreditRoundReward(ctx, req); err != nil || res.Frozen {
			enqueueEconomyRetry(req)
		}
	}
}

func refundWordGridHintCoins(chatID, userID int64, gameID string, hintNum int, amount int64) {
	if userID <= 0 || amount <= 0 || gameID == "" {
		return
	}
	s, _ := getEconomyStoreAndCfg()
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
	defer cancel()
	req := economy.CreditRequest{
		RewardID:       fmt.Sprintf("hint_refund:%s:%d:%d", gameID, userID, hintNum),
		UserID:         userID,
		ChatID:         chatID,
		GameID:         gameID,
		RequestedCoins: amount,
		Reason:         "wordgrid_hint_refund",
		BypassCaps:     true,
	}
	if res, err := s.CreditRoundReward(ctx, req); err != nil || res.Frozen {
		enqueueEconomyRetry(req)
	}
}

func settleDuelPayout(summary *games.DuelSummary) error {
	if summary == nil || summary.Wager <= 0 {
		return nil
	}
	s, _ := getEconomyStoreAndCfg()
	if s == nil {
		return fmt.Errorf("economy store unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), ecoSettleTimeout)
	defer cancel()

	if summary.IsDraw || summary.WinnerID <= 0 {
		var firstErr error
		for _, uid := range []int64{summary.ChallengerID, summary.OpponentID} {
			if uid <= 0 {
				continue
			}
			req := economy.CreditRequest{
				RewardID:       fmt.Sprintf("duel_refund:%s:%d", summary.DuelID, uid),
				UserID:         uid,
				ChatID:         summary.ChatID,
				GameID:         summary.DuelID,
				RequestedCoins: summary.Wager,
				Reason:         "duel_refund",
				BypassCaps:     true,
			}
			if res, err := s.CreditRoundReward(ctx, req); err != nil || res.Frozen {
				if err == nil {
					err = economy.ErrWalletFrozen
				}
				if firstErr == nil {
					firstErr = err
				}
				enqueueEconomyRetry(req)
			}
		}
		return firstErr
	}

	req := economy.CreditRequest{
		RewardID:       fmt.Sprintf("duel_payout:%s:%d", summary.DuelID, summary.WinnerID),
		UserID:         summary.WinnerID,
		ChatID:         summary.ChatID,
		GameID:         summary.DuelID,
		RequestedCoins: summary.Wager * 2,
		Reason:         "duel_payout",
		BypassCaps:     true,
	}
	res, err := s.CreditRoundReward(ctx, req)
	if err != nil || res.Frozen {
		if err == nil {
			err = economy.ErrWalletFrozen
		}
		slog.Warn("[Economy][Duel] Payout failed; enqueuing retry", "duel_id", summary.DuelID, "winner_id", summary.WinnerID, "error", err)
		enqueueEconomyRetry(req)
		return err
	}
	if res.Credited > 0 {
		if tel := games.DefaultManager.Telemetry(); tel != nil {
			tel.Emit(games.EventCoinsMinted, summary.ChatID, summary.WinnerID, res.Credited)
		}
	}
	return nil
}
