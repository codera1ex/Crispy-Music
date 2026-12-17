/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"fmt"
	"html"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	td "github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"
)

const adminAlertCooldown = 30 * time.Minute

type operationalAlert struct {
	Key     string
	Message string
}

type adminAlertState struct {
	mu       sync.Mutex
	lastSent map[string]time.Time
}

var defaultAdminAlerts = &adminAlertState{
	lastSent: make(map[string]time.Time),
}

var adminAlertSenderHook func(bot *td.Client, userID int64, htmlText string) error

func collectOperationalAlerts(bridgeUnreachable bool) []operationalAlert {
	var alerts []operationalAlert
	maint := GetMaintenanceState()
	if maint.Enabled {
		msg := "Maintenance flag is active"
		if maint.Reason != "" {
			msg += ": " + maint.Reason
		}
		alerts = append(alerts, operationalAlert{Key: "maintenance", Message: msg})
	}
	if store.Instance == nil {
		alerts = append(alerts, operationalAlert{Key: "db_uninitialized", Message: "Database store is not initialized"})
	}
	if strings.TrimSpace(config.VCBridgeURL) == "" {
		alerts = append(alerts, operationalAlert{Key: "vc_bridge_unconfigured", Message: "VC bridge URL is not configured"})
	} else if bridgeUnreachable {
		alerts = append(alerts, operationalAlert{Key: "vc_bridge_unreachable", Message: "VC bridge health check is unreachable"})
	}
	if len(config.GetCookiesPaths()) == 0 {
		alerts = append(alerts, operationalAlert{Key: "cookies_missing", Message: "No YouTube cookie files loaded"})
	}
	return alerts
}

func adminAlertRecipients() []int64 {
	var ids []int64
	if config.OwnerId > 0 {
		ids = append(ids, config.OwnerId)
	}
	for _, id := range config.DEVS {
		if id > 0 && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

func (s *adminAlertState) filterDue(alerts []operationalAlert, now time.Time) []operationalAlert {
	if len(alerts) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var due []operationalAlert
	for _, a := range alerts {
		if prev, ok := s.lastSent[a.Key]; ok && now.Sub(prev) < adminAlertCooldown {
			continue
		}
		s.lastSent[a.Key] = now
		due = append(due, a)
	}
	return due
}

func notifyAdminsOnAlerts(bot *td.Client, alerts []operationalAlert) {
	if len(alerts) == 0 {
		return
	}
	due := defaultAdminAlerts.filterDue(alerts, adminClock().UTC())
	if len(due) == 0 {
		return
	}
	recipients := adminAlertRecipients()
	if len(recipients) == 0 {
		return
	}

	var lines []string
	for _, a := range due {
		lines = append(lines, "• "+html.EscapeString(a.Message))
	}
	text := fmt.Sprintf("🔔 <b>Operational Alert</b>\n%s", strings.Join(lines, "\n"))

	adminControlHookMu.RLock()
	sender := adminAlertSenderHook
	adminControlHookMu.RUnlock()

	if bot == nil && sender == nil {
		return
	}

	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("[AdminAlerts] Recovered panic sending owner/sudo DM", "panic", r)
			}
		}()
		for _, uid := range recipients {
			if sender != nil {
				if err := sender(bot, uid, text); err != nil {
					slog.Warn("[AdminAlerts] Failed sending alert DM", "user_id", uid, "error", err)
				}
				continue
			}
			if _, err := bot.SendMessage(uid, text, &td.SendMessageOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
			}); err != nil {
				slog.Warn("[AdminAlerts] Failed sending alert DM", "user_id", uid, "error", err)
			}
		}
	}()
}
