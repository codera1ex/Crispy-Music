package bot

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/codera1ex/crispy-music/internal/economy"
	"github.com/codera1ex/crispy-music/internal/games"
	"github.com/codera1ex/crispy-music/internal/games/mafia"
)

func settleDailyCompletion(dm *games.DailyManager, att *games.DailyAttempt) (int64, error) {
	return settleDailyCompletionCtx(context.Background(), dm, att)
}
func settleDailyCompletionCtx(parent context.Context, dm *games.DailyManager, att *games.DailyAttempt) (int64, error) {
	if dm == nil || att == nil {
		return 0, fmt.Errorf("daily completion unavailable")
	}
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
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

var recoveryLifecycle struct {
	sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

func runEconomyRecovery(ctx context.Context, interval time.Duration, work func(context.Context)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		work(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
func startGameEconomyRecovery() {
	recoveryLifecycle.Lock()
	defer recoveryLifecycle.Unlock()
	if recoveryLifecycle.done != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	recoveryLifecycle.cancel = cancel
	recoveryLifecycle.done = done
	go func() { defer close(done); runEconomyRecovery(ctx, 30*time.Second, recoverGameEconomy) }()
}
func StopGameEconomyRecovery(ctx context.Context) error {
	recoveryLifecycle.Lock()
	cancel, done := recoveryLifecycle.cancel, recoveryLifecycle.done
	recoveryLifecycle.Unlock()
	if done == nil {
		return nil
	}
	cancel()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func recoverGameEconomy(parent context.Context) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("[Game economy] Recovery panic", "panic", r)
		}
	}()
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	if ms, ok := getMafiaBuffStore().(interface{ RecoverMatchOutcomes(context.Context) error }); ok {
		if err := ms.RecoverMatchOutcomes(ctx); err != nil {
			slog.Warn("[Mafia] Match stats recovery deferred", "error", err)
		}
	}
	s, _ := getEconomyStoreAndCfg()
	if s == nil || ctx.Err() != nil {
		return
	}
	if jobs, err := s.OpenWorkflows(ctx, "mafia_buff"); err == nil {
		for _, job := range jobs {
			if ctx.Err() != nil {
				return
			}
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
			if ctx.Err() != nil {
				return
			}
			if _, err := settleDailyCompletionCtx(ctx, dm, &att); err != nil {
				slog.Warn("[Daily] Completion recovery deferred", "user_id", att.UserID, "date", att.DateIST, "error", err)
			}
		}
	}
	recoverDuelWorkflows(ctx, s)
}
