/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package main

import (
	"context"
	"github.com/codera1ex/crispy-music/internal/admin"
	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/bot"
	"github.com/codera1ex/crispy-music/internal/cleanup"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/disk"
	"github.com/codera1ex/crispy-music/internal/games/mafia"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/stream"
	"github.com/codera1ex/crispy-music/internal/web"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/AshokShau/gotdbot"
)

//go:generate go run github.com/AshokShau/gotdbot/scripts/tools

func main() {
	admin.InitLogging()
	if err := config.LoadEnv(); err != nil {
		panic(err)
	}
	downloadsDir, err := filepath.Abs(config.DownloadsDir)
	if err != nil {
		panic(err)
	}
	diskContext, stopDisk := context.WithCancel(context.Background())
	defer stopDisk()
	disk.RegisterActiveFilesProvider(func() []string {
		var paths []string
		for _, cid := range room.ChatCache.GetActiveChats() {
			for _, tr := range room.ChatCache.GetQueue(cid) {
				if tr != nil && tr.FilePath != "" {
					paths = append(paths, tr.FilePath)
				}
			}
		}
		return paths
	})
	disk.Start(diskContext, downloadsDir)

	if err := store.InitDatabase(); err != nil {
		panic("failed to connect database: " + err.Error())
	}
	admin.StartMetricsFlusher(diskContext, store.Instance.DB)
	defer admin.StopMetricsFlusher()

	sessionInitCtx, cancelSessionInit := context.WithTimeout(context.Background(), 10*time.Second)
	_, recovered, err := session.InitMongo(sessionInitCtx, store.Instance.DB, session.Config{
		StartingTTL: config.VCStartingLockTTL,
		LeaseTTL:    config.VCLockLeaseTTL,
	})
	cancelSessionInit()
	if err != nil {
		panic("failed to initialize session manager: " + err.Error())
	} else if recovered > 0 {
		slog.Info("[Session] Recovered stale playback locks from previous boot", "count", recovered)
	}

	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("[Assistant] Recovered panic in periodic recheck loop", "panic", r)
			}
		}()
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-diskContext.Done():
				return
			case <-ticker.C:
				recheckCtx, cancel := context.WithTimeout(diskContext, 30*time.Second)
				_ = assistant.DefaultPool().AutoRecheckExpired(recheckCtx)
				cancel()
			}
		}
	}()

	tdDir := "td"
	_ = os.Remove(tdDir)

	manager := gotdbot.NewClientManager("")
	clientConfig := gotdbot.DefaultClientConfig()
	clientConfig.AutoRetry = &gotdbot.AutoRetry{
		ChatNotFound: true,
		MaxFloodWait: 5 * time.Second,
	}

	clientConfig.UpdateWorkers = 8

	clientConfig.DatabaseDirectory = tdDir
	clientConfig.FilesDirectory = filepath.Join(downloadsDir, "main")
	client, err := manager.RegisterClient(config.ApiId, config.ApiHash, config.Token, clientConfig)
	if err != nil {
		panic("failed to register client: " + err.Error())
	}
	botEnabled := true
	inlineFeedbackRate := int32(1)
	inlinePlaceholder := "Search for a song or paste a URL"
	if err := client.SetMySettings(&gotdbot.SetMySettingsOpts{
		SupportsGuestQueries:           &botEnabled,
		SupportsInlineQueries:          &botEnabled,
		InlineQueryPlaceholder:         &inlinePlaceholder,
		InlineFeedbackShareDenominator: &inlineFeedbackRate,
		CanJoinGroups:                  &botEnabled,
	}); err != nil {
		client.Logger.Warnf("failed to configure bot settings: %s", err)
	}
	if err := bot.ConfigureCommandMenus(client); err != nil {
		panic("failed to configure command menus: " + err.Error())
	}

	if config.DlBotToken != "" {
		dlClientConfig := gotdbot.DefaultClientConfig()
		dlClientConfig.AutoRetry = &gotdbot.AutoRetry{
			ChatNotFound: true,
		}
		dlClientConfig.DatabaseDirectory = tdDir + "_dl"
		dlClientConfig.FilesDirectory = filepath.Join(downloadsDir, "dl")
		_ = os.Remove(dlClientConfig.DatabaseDirectory)

		dlClient, err := manager.RegisterClient(config.ApiId, config.ApiHash, config.DlBotToken, dlClientConfig)
		if err != nil {
			client.Logger.Warnf("failed to register dl client: %s", err.Error())
			stream.DlBot = client
		} else {
			stream.DlBot = dlClient
			dlClient.Logger.Infof("dl client registered")
		}
	}

	cleanupScheduler, stopCleanup := cleanup.Start(client)
	bot.LoadModules(client, cleanupScheduler.CancelChat)
	if config.LoggerId != 0 {
		if _, err := client.SendMessage(config.LoggerId, "The bot has started!", nil); err != nil {
			slog.Warn("[Boot] Failed to send startup message to LoggerId", "logger_id", config.LoggerId, "error", err)
		}
	}
	web.RegisterRoutes(client, cleanupScheduler.CancelChat)

	manager.Idle()
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelShutdown()
	if err := web.Shutdown(shutdownCtx); err != nil {
		slog.Warn("[Boot] Failed shutting down HTTP server cleanly", "error", err)
	}
	recoveryCtx, cancelRecovery := context.WithTimeout(context.Background(), 5*time.Second)
	recoveryErr := bot.StopGameEconomyRecovery(recoveryCtx)
	cancelRecovery()
	if recoveryErr != nil {
		slog.Warn("[Boot] economy recovery drain incomplete", "error", recoveryErr)
	}
	wordgridErr := bot.ShutdownWordGrid()
	if wordgridErr != nil {
		slog.Warn("[Boot] Word Grid snapshot drain incomplete", "error", wordgridErr)
	}
	mafia.DefaultManager.ShutdownAll()
	stopCleanup()
	admin.StopMetricsFlusher() // join the final flush before closing Mongo
	if store.Instance != nil && recoveryErr == nil && wordgridErr == nil {
		if err := store.Instance.Close(); err != nil {
			slog.Warn("[Boot] Failed closing database connection", "error", err)
		}
	}
	client.Logger.Info("The bot is shutting down...")
}
