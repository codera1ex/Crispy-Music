package bot

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/codera1ex/crispy-music/internal/economy"
	"github.com/codera1ex/crispy-music/internal/games"
	"github.com/codera1ex/crispy-music/internal/games/mafia"
)

func settleDailyCompletion(dm *games.DailyManager, att *games.DailyAttempt) (int64, error) {
	if dm == nil || att == nil {
		return 0, fmt.Errorf("daily completion unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := dm.ApplyDailyStats(ctx, att); err != nil {
		return 0, err
	}
	s, cfg := getEconomyStoreAndCfg()
	var coins int64
	if cfg.CoinsEnabled {
		if s == nil {
			return 0, economy.ErrCoinsDisabled
		}
		res, err := s.CreditRoundReward(ctx, economy.CreditRequest{
			RewardID: fmt.Sprintf("daily_reward:%s:%d", att.DateIST, att.UserID), UserID: att.UserID,
			ChatID: att.ChatID, GameID: "daily-" + att.DateIST, RequestedCoins: games.DailyBonusCoins,
		})
		if err != nil {
			return 0, err
		}
		if res.Frozen {
			return 0, economy.ErrWalletFrozen
		}
		coins = res.Credited
	}
	return coins, dm.MarkDailyEffectsDone(ctx, att)
}

func startGameEconomyRecovery() {
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			recoverGameEconomy()
			<-ticker.C
		}
	}()
}

func recoverGameEconomy() {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("[Game economy] Recovery panic", "panic", r)
		}
	}()
	s, _ := getEconomyStoreAndCfg()
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if jobs, err := s.OpenWorkflows(ctx, "mafia_buff"); err == nil {
		for _, job := range jobs {
			if _, err := mafia.ResumeBuffPurchase(ctx, s, getMafiaBuffStore(), job.ID); err != nil {
				slog.Warn("[Mafia] Purchase recovery deferred", "id", job.ID, "error", err)
			}
		}
	} else {
		slog.Warn("[Mafia] Purchase recovery scan failed", "error", err)
	}
	if dm := getDailyManager(); dm != nil {
		atts, err := dm.PendingDailyCompletions(ctx)
		if err != nil {
			slog.Warn("[Daily] Recovery scan failed", "error", err)
		}
		for _, att := range atts {
			if _, err := settleDailyCompletion(dm, &att); err != nil {
				slog.Warn("[Daily] Completion recovery deferred", "user_id", att.UserID, "date", att.DateIST, "error", err)
			}
		}
	}
	recoverDuelWorkflows(ctx, s)
}
