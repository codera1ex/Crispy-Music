/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"time"

	"github.com/codera1ex/crispy-music/internal/admin"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/stream"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"

	"github.com/AshokShau/gotdbot"
	"github.com/AshokShau/gotdbot/filters/callbackquery"
)

var startTime = time.Now()

func LoadModules(c *gotdbot.Client, cancelCleanup func(int64)) {
	if c != nil && c.Me() != nil && store.Instance != nil {
		if err := store.Instance.BindDirectoryBot(c.Me().Id); err != nil {
			c.Logger.Warn("Directory membership identity unavailable")
		}
	}
	register := func(name string, handler func(*gotdbot.Client, *gotdbot.Message) error) {
		c.OnCommand(name, observeSelectedCommand(name, handler))
	}

	register("reload", reloadAdminCacheHandler)
	register("authList", authListHandler)
	register("auths", authListHandler)
	register("auth", addAuthHandler)
	register("addAuth", addAuthHandler)
	register("removeAuth", removeAuthHandler)
	register("rmAuth", removeAuthHandler)
	register("broadcast", broadcastHandler)
	register("gCast", broadcastHandler)
	register("stop_gcast", cancelBroadcastHandler)
	register("stop_broadcast", cancelBroadcastHandler)
	register("av", activeVcHandler)
	register("activevc", activeVcHandler)
	register("logger", loggerHandler)
	register("privacy", privacyHandler)
	register("loop", loopHandler)
	register("pause", pauseHandler)
	register("resume", resumeHandler)
	register("cplist", createPlaylistHandler)
	register("createplaylist", createPlaylistHandler)
	register("deleteplaylist", deletePlaylistHandler)
	register("queue", queueHandler)
	register("seek", seekHandler)
	register("sh", shellCommand)
	register("skip", skipHandler)
	register("stop", stopHandler)
	register("end", stopHandler)
	register("start", startHandler)
	register("help", helpHandler)
	register("admin", adminPanelHandler)
	register("fsub", forceSubCommandHandler)
	register("forcesub", forceSubCommandHandler)
	register("addsudo", addSudoHandler)
	register("rmsudo", rmSudoHandler)
	register("delsudo", rmSudoHandler)
	register("sudolist", sudoListHandler)
	register("sudos", sudoListHandler)
	register("ping", pingHandler)
	register("play", playHandler)
	register("p", playHandler)
	register("playing", playingHandler)
	register("fplay", fPlayHandler)
	register("fp", fPlayHandler)
	register("remove", removeHandler)
	register("settings", settingsHandler)
	register("player", webAppCommandHandler)
	register("addtoplaylist", addToPlaylistHandler)
	register("addtoplist", addToPlaylistHandler)
	register("removefromplaylist", removeFromPlaylistHandler)
	register("rmplist", removeFromPlaylistHandler)
	register("plistinfo", playlistInfoHandler)
	register("playlistinfo", playlistInfoHandler)
	register("myplaylists", myPlaylistsHandler)
	register("myplist", myPlaylistsHandler)
	register("stats", statsHandler)
	register("new", newWordGridHandler)
	register("grid", gridCommandHandler)
	register("endgame", endWordGridHandler)
	register("daily", dailyChallengeHandler)
	register("enddaily", endDailyHandler)
	register("leaderboard", leaderboardHandler)
	register("top", leaderboardHandler)
	register("duel", duelHandler)
	register("accept", acceptDuelHandler)
	register("badges", badgesHandler)
	register("wordgrid", wordGridGuideHandler)
	register("hint", hintHandler)
	register("define", defineWordHandler)
	register("mystats", myStatsHandler)
	register("scorecard", scorecardHandler)
	register("gridquiet", toggleWordGridQuietHandler)
	register("wgquiet", toggleWordGridQuietHandler)
	register("wgsettings", wgSettingsHandler)
	register("balance", balanceHandler)
	register("coins", balanceHandler)
	register("wallet", balanceHandler)
	register("topcoins", topCoinsHandler)
	register("rich", topCoinsHandler)
	register("eco_inspect", ecoInspectHandler)
	register("eco_freeze", ecoFreezeHandler)
	register("eco_unfreeze", ecoUnfreezeHandler)
	register("eco_adjust", ecoAdjustHandler)
	register("mafia", mafiaHandler)
	register("join", mafiaJoinHandler)
	register("startgame", mafiaStartGameHandler)
	register("status", mafiaStatusHandler)
	register("cancel", mafiaCancelHandler)
	register("leave", mafiaLeaveHandler)
	register("profile", mafiaProfileHandler)

	web.RegisterNowPlayingNotifier(func(client *gotdbot.Client, reply *gotdbot.Message, chatID int64, song *utils.PlayerCache) error {
		admin.DefaultMetrics.RecordSongPlayed()
		return sendNowPlayingCard(client, reply, chatID, song)
	})
	web.RegisterAutoplayNotifier(syncNowPlayingAutoplayMarkup)
	web.RegisterQueueCompleteNotifier(sendQueueCompleteCard)
	web.RegisterForceSubChecker(checkWebForceSub)
	stream.RegisterCookieExpiryNotifier(func(cookieFile, reason string) { sendCookieExpiryAlert(c, cookieFile, reason) })

	c.AddUpdateNewMessageHandlerGroup(recordIncomingMessageActivity, nil, -1)
	c.AddUpdateNewMessageHandlerGroup(handleWordGridGuess, nil, 0)
	c.AddUpdateMessageContentHandlerGroup(syncUpdatedCacheChannelMessage, nil, -1)
	c.AddUpdateNewCallbackQueryHandlerGroup(recordTelegramChatContext, nil, -1)
	c.OnUpdateNewCallbackQuery(webAppVerifyCallbackHandler, callbackquery.Prefix("webapp_verify"))
	c.OnUpdateNewCallbackQuery(startCallbackHandler, callbackquery.Prefix("start_"))
	c.OnUpdateNewCallbackQuery(adminCallbackHandler, callbackquery.Prefix("admin_"))
	c.OnUpdateNewCallbackQuery(forceSubCallbackHandler, callbackquery.Prefix("fsub_"))
	c.OnUpdateNewCallbackQuery(helpCallbackHandler, callbackquery.Prefix("help_"))
	c.OnUpdateNewCallbackQuery(wordGridCallbackHandler, callbackquery.Prefix("wg_"))
	c.OnUpdateNewCallbackQuery(wgSettingsCallbackHandler, callbackquery.Prefix("wgs:"))
	c.OnUpdateNewCallbackQuery(mafiaCallbackHandler, callbackquery.Prefix("mafia:"))
	c.OnUpdateNewCallbackQuery(playingTimelineCallbackHandler, callbackquery.Prefix("playing_"))
	c.OnUpdateNewCallbackQuery(playCallbackHandler, callbackquery.Prefix("play_"))
	c.OnUpdateNewCallbackQuery(playlistCallbackHandler, callbackquery.Prefix("playlist_"))
	c.OnUpdateNewCallbackQuery(func(client *gotdbot.Client, cb *gotdbot.UpdateNewCallbackQuery) error {
		return settingsCallbackHandler(client, cb, cancelCleanup)
	}, callbackquery.Prefix("settings_"))

	c.OnUpdateChatMember(handleParticipant, nil)
	c.OnUpdateMessageSendFailed(handleMembershipSendFailure, nil)
	c.OnUpdateNewChatJoinRequest(handleJoinRequest, nil)
	c.OnUpdateNewGuestQuery(guestHandler, nil)
	c.OnUpdateNewInlineQuery(inlineQueryHandler, nil)
	c.OnUpdateNewWidgetQuery(menuWidgetQueryHandler, func(q *gotdbot.UpdateNewWidgetQuery) bool {
		return string(q.Data) == "menu:faq"
	})
	c.OnUpdateNewChosenInlineResult(chosenInlineResultHandler, nil)
	c.OnUpdateNewInlineCallbackQuery(inlineCallbackHandler, nil)

	initEconomy(c)
	initWordGridPersistenceAndNotify(c)
	startGameEconomyRecovery()
	c.Logger.Debug("Handlers loaded successfully")
}
