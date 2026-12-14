/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"

	td "github.com/AshokShau/gotdbot"
)

// ForceSubChecker verifies whether userID satisfies the bot's Force-Sub requirement.
// Returns allowed=true when permitted (or when Force-Sub is disabled).
type ForceSubChecker func(bot *td.Client, userID int64) (allowed bool, channelTitle string, joinURL string)

var (
	forceSubCheckerMu sync.RWMutex
	forceSubChecker   ForceSubChecker
)

// RegisterForceSubChecker attaches the bot-layer Force-Sub verification callback.
func RegisterForceSubChecker(fn ForceSubChecker) {
	forceSubCheckerMu.Lock()
	forceSubChecker = fn
	forceSubCheckerMu.Unlock()
}

func checkForceSub(bot *td.Client, userID int64) (allowed bool, channelTitle, joinURL string) {
	if userID <= 0 || slices.Contains(config.DEVS, userID) {
		return true, "", ""
	}
	if store.Instance != nil && !store.Instance.GetForceSubSettings().Enabled {
		return true, "", ""
	}
	forceSubCheckerMu.RLock()
	checker := forceSubChecker
	forceSubCheckerMu.RUnlock()
	if checker == nil {
		return true, "", ""
	}
	return checker(bot, userID)
}

func isForceSubProtectedWSCommand(cmd string) bool {
	switch cmd {
	case "play", "enqueue", "play_collection", "play_up_next",
		"play_playlist", "enqueue_playlist",
		"create_playlist", "rename_playlist", "delete_playlist",
		"add_to_playlist", "remove_from_playlist",
		"vc_join", "chat_message",
		"pause", "resume", "skip", "stop", "seek", "remove", "clear_queue", "shuffle_queue", "loop", "autoplay":
		return true
	default:
		return false
	}
}

func forceSubPromptMessage(channelTitle string) string {
	if channelTitle == "" {
		channelTitle = "our updates channel"
	}
	return fmt.Sprintf("Join %s first to use room playback, chat, voice, and playlists.", channelTitle)
}

func sendForceSubWSError(c *Client, channelTitle, joinURL string) {
	c.mu.RLock()
	requestID, command := c.requestID, c.command
	c.mu.RUnlock()
	payload, _ := json.Marshal(map[string]any{
		"requestId": requestID,
		"command":   command,
		"event":     "error",
		"code":      "force_sub_required",
		"data": map[string]any{
			"message":      forceSubPromptMessage(channelTitle),
			"channelTitle": channelTitle,
			"joinUrl":      joinURL,
		},
	})
	_ = c.SendMessage(string(payload))
}

func writeForceSubHTTPError(w http.ResponseWriter, channelTitle, joinURL string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error":        forceSubPromptMessage(channelTitle),
		"code":         "force_sub_required",
		"channelTitle": channelTitle,
		"joinUrl":      joinURL,
	})
}
