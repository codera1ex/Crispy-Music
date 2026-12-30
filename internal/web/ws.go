/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/stream"
	"github.com/codera1ex/crispy-music/internal/utils"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	td "github.com/AshokShau/gotdbot"
	tgwebapp "github.com/AshokShau/gotdbot/webapp"
	"golang.org/x/net/websocket"
)

type Client struct {
	mu               sync.RWMutex
	writeMu          sync.Mutex
	sendMu           sync.Mutex
	doneOnce         sync.Once
	shutdownOnce     sync.Once
	closed           bool
	Conn             *websocket.Conn
	RoomID           int64
	UserID           int64
	IsAdmin          bool
	IsAuth           bool
	CanControl       bool
	CanPlay          bool
	AllowsWriteToPM  bool
	InitData         *tgwebapp.WebAppInitData
	TelegramContext  TelegramWebAppContext
	outbox           chan string
	done             chan struct{}
	shutdown         chan struct{}
	requestID        string
	command          string
	sessionActive    bool
	sessionEnded     bool
	streamToken      string
	inviteVersion    uint64
	privateTalkOnly  bool
	lastHeartbeat    time.Time
	lastChatTyping   time.Time
	lastChatReaction time.Time
	cancelCleanup    func(int64)
}

// startWriter owns the connection's only writer. Bounded queues preserve event order
// and disconnect slow consumers instead of accumulating broadcast goroutines.
func (c *Client) startWriter() {
	c.outbox = make(chan string, 128)
	c.done = make(chan struct{})
	c.shutdown = make(chan struct{})
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				log.Error("WebSocket writer panicked", "error", recovered)
				if c.Conn != nil {
					_ = c.Conn.Close()
				}
			}
			c.markWriterClosed()
		}()
		for {
			select {
			case payload := <-c.outbox:
				if err := c.writeMessage(payload); err != nil {
					c.stopAccepting()
					if c.Conn != nil {
						_ = c.Conn.Close()
					}
					c.discardPendingMessages()
					return
				}
			case <-c.shutdown:
				// Close admission before draining messages accepted before shutdown.
				c.stopAccepting()
				for {
					select {
					case payload := <-c.outbox:
						if err := c.writeMessage(payload); err != nil {
							c.stopAccepting()
							if c.Conn != nil {
								_ = c.Conn.Close()
							}
							c.discardPendingMessages()
							return
						}
					default:
						return
					}
				}
			}
		}
	}()
}

func (c *Client) markWriterClosed() {
	c.sendMu.Lock()
	c.closed = true
	c.doneOnce.Do(func() { close(c.done) })
	c.sendMu.Unlock()
}

func (c *Client) stopAccepting() {
	c.sendMu.Lock()
	c.closed = true
	c.sendMu.Unlock()
}

func (c *Client) shutdownWriter() {
	c.sendMu.Lock()
	c.closed = true
	c.shutdownOnce.Do(func() { close(c.shutdown) })
	c.sendMu.Unlock()
}

func (c *Client) writeMessage(payload string) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.Conn == nil {
		return nil
	}
	if err := c.Conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	err := websocket.Message.Send(c.Conn, payload)
	_ = c.Conn.SetWriteDeadline(time.Time{})
	return err
}

func (c *Client) discardPendingMessages() {
	for {
		select {
		case <-c.outbox:
		default:
			return
		}
	}
}

func (c *Client) SendMessage(payload string) error {
	if c.outbox == nil {
		return c.writeMessage(payload)
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if c.closed {
		return errors.New("connection closed")
	}
	select {
	case c.outbox <- payload:
		return nil
	default:
		if c.Conn != nil {
			_ = c.Conn.Close()
		}
		return errors.New("client outbound queue is full")
	}
}

func (c *Client) GetInfo() (userID int64, isAdmin bool, canControl bool, canPlay bool, allowsWriteToPM bool, initData *tgwebapp.WebAppInitData) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.UserID, c.IsAdmin, c.CanControl, c.CanPlay, c.AllowsWriteToPM, c.InitData
}

func (c *Client) SetPermissions(permissions roomPermissions) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.IsAdmin = permissions.IsAdmin
	c.IsAuth = permissions.IsAuth
	c.CanControl = permissions.CanControl
	c.CanPlay = permissions.CanPlay
}

func (c *Client) refreshPermissions(bot *td.Client) roomPermissions {
	userID, _, _, _, _, data := c.GetInfo()
	permissions := resolveRoomPermissions(bot, c.RoomID, userID)
	// A validated partner session respects the room's playback and control permissions.
	if c.RoomID > 0 && c.RoomID != userID && data != nil {
		adminMode := utils.Everyone
		restrictedPlay := false
		if store.Instance != nil {
			adminMode = store.Instance.GetAdminMode(c.RoomID)
			restrictedPlay = store.Instance.GetPlayMode(c.RoomID)
		}
		permissions = permissionsForRole(false, false, adminMode, restrictedPlay)
	}
	c.SetPermissions(permissions)
	return permissions
}

func (c *Client) sendUserInfo() {
	c.mu.RLock()
	data := map[string]any{"userId": c.UserID, "isAdmin": c.IsAdmin, "isAuth": c.IsAuth,
		"canControl": c.CanControl, "canPlay": c.CanPlay, "allowsWriteToPM": c.AllowsWriteToPM,
		"streamToken": c.streamToken}
	data["limits"] = clientLimits()
	c.mu.RUnlock()
	if c.RoomID > 0 && data["userId"] == c.RoomID {
		data["partnerInvite"] = partnerInvites.details(c.RoomID)
	}
	payload, _ := json.Marshal(map[string]any{"event": "user_info", "data": data})
	_ = c.SendMessage(string(payload))
}

func (c *Client) SetUser(userID int64, initData *tgwebapp.WebAppInitData, allowsWrite bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.UserID = userID
	c.InitData = initData
	c.TelegramContext = telegramContext(initData)
	c.AllowsWriteToPM = allowsWrite
	c.lastHeartbeat = time.Now()
}

func (c *Client) touchHeartbeat() {
	c.mu.Lock()
	c.lastHeartbeat = time.Now()
	c.mu.Unlock()
}

func (c *Client) allowChatSignal(reaction bool, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	last, interval := &c.lastChatTyping, 500*time.Millisecond
	if reaction {
		last, interval = &c.lastChatReaction, time.Second
	}
	if !last.IsZero() && now.Sub(*last) < interval {
		return false
	}
	*last = now
	return true
}

func (c *Client) SetPrivateTalkOnly(only bool) {
	c.mu.Lock()
	c.privateTalkOnly = only
	c.mu.Unlock()
}

func (c *Client) isHeartbeatFresh(maxAge time.Duration, now time.Time) bool {
	c.mu.RLock()
	active := c.sessionActive && !c.sessionEnded
	privateOnly := c.privateTalkOnly
	hb := c.lastHeartbeat
	c.mu.RUnlock()
	if !active || privateOnly || hb.IsZero() {
		return false
	}
	return now.Sub(hb) <= maxAge
}

func (c *Client) GetTelegramContext() TelegramWebAppContext {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.TelegramContext
}

type ListenerInfo struct {
	UserID    int64  `json:"userId"`
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName,omitempty"`
	Username  string `json:"username,omitempty"`
	PhotoURL  string `json:"photoUrl,omitempty"`
	IsAdmin   bool   `json:"isAdmin"`
}

type Hub struct {
	mu             sync.RWMutex
	broadcastMu    sync.Mutex
	revision       uint64
	clients        map[int64][]*Client
	streamSessions map[string]*Client
}

var HubInstance = &Hub{
	clients:        make(map[int64][]*Client),
	streamSessions: make(map[string]*Client),
}

// claimSession changes membership under one lock. Opening more tabs does not
// evict the current session unless the user explicitly chooses to take over.
func (h *Hub) claimSession(c *Client, takeOver bool) ([]*Client, bool) {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return nil, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.streamSessions == nil {
		h.streamSessions = make(map[string]*Client)
	}
	c.mu.RLock()
	userID, ended, inviteVersion := c.UserID, c.sessionEnded, c.inviteVersion
	c.mu.RUnlock()
	if userID == 0 || ended {
		return nil, false
	}
	if c.RoomID > 0 && userID != c.RoomID && inviteVersion != partnerInvites.policyVersion(c.RoomID) {
		return nil, false
	}
	if slices.Contains(h.clients[c.RoomID], c) {
		return nil, true
	}
	var replaced []*Client
	for _, roomClients := range h.clients {
		for _, client := range roomClients {
			id, _, _, _, _, _ := client.GetInfo()
			if client != c && id == userID {
				if !takeOver {
					return nil, false
				}
				replaced = append(replaced, client)
			}
		}
	}
	for _, previous := range replaced {
		previous.mu.Lock()
		previous.sessionActive, previous.sessionEnded = false, true
		delete(h.streamSessions, previous.streamToken)
		previous.streamToken = ""
		previous.mu.Unlock()
		roomClients := slices.DeleteFunc(h.clients[previous.RoomID], func(client *Client) bool { return client == previous })
		if len(roomClients) == 0 {
			delete(h.clients, previous.RoomID)
		} else {
			h.clients[previous.RoomID] = roomClients
		}
	}
	c.mu.Lock()
	c.sessionActive = true
	c.streamToken = hex.EncodeToString(secret)
	c.mu.Unlock()
	h.clients[c.RoomID] = append(h.clients[c.RoomID], c)
	h.streamSessions[c.streamToken] = c
	return replaced, true
}

// Disconnect guests when the owner changes the room's access policy. The
// version check in claimSession also rejects joins racing with this change.
func (h *Hub) revokePartnerSessions(bot *td.Client, roomID int64) {
	h.mu.Lock()
	var revoked []*Client
	for _, c := range h.clients[roomID] {
		c.mu.Lock()
		if c.UserID != roomID {
			c.sessionActive, c.sessionEnded = false, true
			delete(h.streamSessions, c.streamToken)
			c.streamToken = ""
			revoked = append(revoked, c)
		}
		c.mu.Unlock()
	}
	h.mu.Unlock()
	for _, c := range revoked {
		if c.Conn != nil {
			_ = c.Conn.Close()
		}
		h.Unregister(bot, c)
	}
}

func (h *Hub) Register(bot *td.Client, c *Client, takeOver bool) bool {
	replaced, accepted := h.claimSession(c, takeOver)
	if !accepted {
		return false
	}
	for _, client := range replaced {
		payload, _ := json.Marshal(map[string]any{
			"event": "duplicate_session",
			"data":  "Listening switched to another tab or device. This session will stay disconnected.",
		})

		if client.Conn != nil {
			_ = client.writeMessage(string(payload))
			_ = client.Conn.Close()
		} else {
			_ = client.SendMessage(string(payload))
		}
		VCManagerInstance.LeaveVC(bot, client)
		Manager.CheckListenersCount(bot, client.RoomID)
		if client.RoomID != c.RoomID {
			h.BroadcastRoomState(bot, client.RoomID)
		}
	}
	Manager.CheckListenersCount(bot, c.RoomID)
	return true
}

func (h *Hub) Unregister(bot *td.Client, c *Client) bool {
	h.mu.Lock()

	roomClients, exists := h.clients[c.RoomID]
	if !exists {
		h.mu.Unlock()
		return false
	}

	removed := false
	for i, client := range roomClients {
		if client == c {
			removed = true
			c.mu.Lock()
			c.sessionActive = false
			delete(h.streamSessions, c.streamToken)
			c.streamToken = ""
			c.mu.Unlock()
			copy(roomClients[i:], roomClients[i+1:])
			roomClients[len(roomClients)-1] = nil
			h.clients[c.RoomID] = roomClients[:len(roomClients)-1]
			log.Info("[WebApp] Client left room", "roomId", c.RoomID, "userID", c.UserID)
			break
		}
	}

	if len(h.clients[c.RoomID]) == 0 {
		delete(h.clients, c.RoomID)
	}
	h.mu.Unlock()

	if !removed {
		return false
	}
	VCManagerInstance.LeaveVC(bot, c)
	Manager.CheckListenersCount(bot, c.RoomID)
	return true
}

func (h *Hub) hasStreamSession(roomID int64, token string) bool {
	if len(token) != 64 {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	client := h.streamSessions[token]
	return client != nil && client.RoomID == roomID
}

func (h *Hub) GetListeners(roomID int64) []ListenerInfo {
	h.mu.RLock()
	clients := make([]*Client, len(h.clients[roomID]))
	copy(clients, h.clients[roomID])
	h.mu.RUnlock()

	seen := make(map[int64]bool)
	listeners := make([]ListenerInfo, 0, len(clients))

	for _, client := range clients {
		userID, isAdmin, _, _, _, initData := client.GetInfo()
		if userID != 0 {
			if seen[userID] {
				continue
			}
			seen[userID] = true

			info := ListenerInfo{
				UserID:  userID,
				IsAdmin: isAdmin,
			}
			if initData != nil && initData.User != nil {
				u := initData.User
				info.FirstName = u.FirstName
				info.LastName = u.LastName
				info.Username = u.Username
				info.PhotoURL = u.PhotoURL
			}
			if info.FirstName == "" {
				info.FirstName = "Listener"
			}
			listeners = append(listeners, info)
		} else {
			listeners = append(listeners, ListenerInfo{
				UserID:    0,
				FirstName: "Anonymous Listener",
				IsAdmin:   false,
			})
		}
	}

	return listeners
}

// CountActiveMusicListeners returns the number of connected Mini App music listeners in roomID
// that have sent a fresh heartbeat within activeWebListenerHeartbeatWindow.
func (h *Hub) CountActiveMusicListeners(roomID int64) int {
	if h == nil {
		return 0
	}
	maxAge := activeWebListenerHeartbeatWindow
	if maxAge <= 0 {
		maxAge = 45 * time.Second
	}
	now := time.Now()
	h.mu.RLock()
	clients := make([]*Client, len(h.clients[roomID]))
	copy(clients, h.clients[roomID])
	h.mu.RUnlock()

	count := 0
	for _, client := range clients {
		if client != nil && client.isHeartbeatFresh(maxAge, now) {
			count++
		}
	}
	return count
}

// HasActiveMusicListeners reports whether at least one connected Mini App client in roomID
// has sent a fresh heartbeat within maxAge.
func (h *Hub) HasActiveMusicListeners(roomID int64, maxAge time.Duration) bool {
	if maxAge <= 0 {
		maxAge = 45 * time.Second
	}
	now := time.Now()
	h.mu.RLock()
	clients := make([]*Client, len(h.clients[roomID]))
	copy(clients, h.clients[roomID])
	h.mu.RUnlock()

	for _, client := range clients {
		if client != nil && client.isHeartbeatFresh(maxAge, now) {
			return true
		}
	}
	return false
}

func (h *Hub) BroadcastRoomState(c *td.Client, roomID int64) {
	h.broadcastMu.Lock()
	defer h.broadcastMu.Unlock()
	state := Manager.GetRoomStateData(c, roomID)
	h.revision++
	state.Revision = h.revision
	state.VC.Revision = h.revision
	msg := EventMessage{
		Event: "room_state",
		Data:  state,
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		log.Error("[WebApp] Error marshaling room state", "error", err)
		return
	}

	h.mu.RLock()
	clients := make([]*Client, len(h.clients[roomID]))
	copy(clients, h.clients[roomID])
	h.mu.RUnlock()

	for _, client := range clients {
		if client == nil {
			continue
		}
		_ = client.SendMessage(string(payload))
	}
}

// BroadcastChatSettings refreshes every connected user's authority as well as
// the settings snapshot when Telegram or web-app settings change.
func (h *Hub) BroadcastChatSettings(bot *td.Client, roomID int64) {
	h.mu.RLock()
	clients := append([]*Client(nil), h.clients[roomID]...)
	h.mu.RUnlock()
	if len(clients) == 0 {
		return
	}
	for _, client := range clients {
		if client == nil {
			continue
		}
		client.refreshPermissions(bot)
		client.sendUserInfo()
	}
	h.BroadcastRoomState(bot, roomID)
}

func (h *Hub) BroadcastRoomMessage(roomID int64, payload string) {
	h.mu.RLock()
	clients := make([]*Client, len(h.clients[roomID]))
	copy(clients, h.clients[roomID])
	h.mu.RUnlock()

	for _, client := range clients {
		if client == nil {
			continue
		}
		_ = client.SendMessage(payload)
	}
}

type ClientMessage struct {
	Type              string       `json:"type"`
	RequestID         string       `json:"requestId,omitempty"`
	RoomID            string       `json:"roomId"`
	InitData          string       `json:"initData"`
	TakeOver          bool         `json:"takeOver,omitempty"`
	PrivateTalkOnly   bool         `json:"privateTalkOnly,omitempty"`
	Password          string       `json:"password,omitempty"`
	PositionSeconds   float64      `json:"positionSeconds"`
	ClientTime        int64        `json:"clientTime"`
	Query             string       `json:"query,omitempty"`
	Track             *TrackData   `json:"track,omitempty"`
	Tracks            []*TrackData `json:"tracks,omitempty"`
	Force             bool         `json:"force,omitempty"`
	Count             int          `json:"count,omitempty"`
	Index             int          `json:"index,omitempty"`
	PlaylistID        string       `json:"playlistId,omitempty"`
	PlaylistName      string       `json:"playlistName,omitempty"`
	TrackID           string       `json:"trackId,omitempty"`
	MessageID         string       `json:"messageId,omitempty"`
	Text              string       `json:"text,omitempty"`
	ChatEnabled       *bool        `json:"chatEnabled,omitempty"`
	ChatCooldown      *int         `json:"chatCooldown,omitempty"`
	RestrictedPlay    *bool        `json:"restrictedPlay,omitempty"`
	AdminMode         *string      `json:"adminMode,omitempty"`
	CmdDelete         *bool        `json:"cmdDelete,omitempty"`
	AutoDelete        *bool        `json:"autoDelete,omitempty"`
	AutoDeleteMinutes *int         `json:"autoDeleteMinutes,omitempty"`
	Enabled           *bool        `json:"enabled,omitempty"`
	Autoplay          *bool        `json:"autoplay,omitempty"`
	PublicAccess      *bool        `json:"publicAccess,omitempty"`
	SDP               string       `json:"sdp,omitempty"`
	Candidate         string       `json:"candidate,omitempty"`
	Muted             bool         `json:"muted,omitempty"`
	Speaking          bool         `json:"speaking,omitempty"`
	TargetUserID      int64        `json:"targetUserId,omitempty"`
}

func getClientUserName(c *Client) string {
	_, _, _, _, _, initData := c.GetInfo()
	if initData != nil && initData.User != nil {
		u := initData.User
		name := strings.TrimSpace(u.FirstName + " " + u.LastName)
		if name != "" {
			return name
		}
		if u.Username != "" {
			return "@" + u.Username
		}
	}
	return "Web User"
}

func playerCacheFromTrack(track *TrackData, user string) *utils.PlayerCache {
	url := track.URL
	if url == "" {
		url = "https://www.youtube.com/watch?v=" + track.ID
	}
	platform := track.Platform
	if platform == "" {
		platform = utils.YouTube
	}
	return &utils.PlayerCache{URL: url, Name: track.Title, User: user, Thumbnail: track.Thumbnail, TrackID: track.ID, Duration: track.Duration, Channel: track.Artist, Platform: platform}
}

func collectionTracks(tracks []*TrackData, user string) []*utils.PlayerCache {
	result := make([]*utils.PlayerCache, 0, len(tracks))
	for _, track := range tracks {
		result = append(result, playerCacheFromTrack(track, user))
	}
	return result
}

func sendError(c *Client, errMsg string) {
	sendErrorCode(c, errMsg, "")
}

func sendErrorCode(c *Client, errMsg, code string) {
	c.mu.RLock()
	requestID, command := c.requestID, c.command
	c.mu.RUnlock()
	errPayload := map[string]any{
		"requestId": requestID,
		"command":   command,
		"event":     "error",
		"data":      errMsg,
	}
	if code != "" {
		errPayload["code"] = code
	}

	payload, _ := json.Marshal(errPayload)
	_ = c.SendMessage(string(payload))
}

func handleWebSocket(bot *td.Client, ws *websocket.Conn, cancelCleanup func(int64)) {
	defer ws.Close()

	req := ws.Request()
	roomStr := req.URL.Query().Get("room")
	roomID, _ := strconv.ParseInt(roomStr, 10, 64)
	if roomID == 0 {
		return
	}

	client := &Client{
		cancelCleanup: cancelCleanup,
		Conn:          ws,
		RoomID:        roomID,
	}

	client.startWriter()
	defer func() {
		client.shutdownWriter()
		if HubInstance.Unregister(bot, client) {
			HubInstance.BroadcastRoomState(bot, client.RoomID)
		}
	}()

	ws.MaxPayloadBytes = 128 * 1024
	_ = ws.SetReadDeadline(time.Now().Add(15 * time.Second))

	for {
		var msgStr string
		err := websocket.Message.Receive(ws, &msgStr)
		if err != nil {
			break
		}
		_ = ws.SetReadDeadline(time.Now().Add(60 * time.Second))

		msg, parseErr := decodeClientMessage(msgStr)
		if parseErr != nil {
			sendInvalidClientMessage(client, msgStr)
			continue
		}

		handleClientMessage(bot, client, msg)
	}
}

func handleClientMessage(bot *td.Client, client *Client, msg ClientMessage) {
	client.mu.Lock()
	if client.sessionEnded {
		client.mu.Unlock()
		sendErrorCode(client, "This session was replaced. Rejoin before sending room commands.", "session_in_use")
		return
	}
	active := client.sessionActive
	client.requestID, client.command = msg.RequestID, msg.Type
	client.mu.Unlock()
	defer func() {
		if msg.RequestID != "" {
			payload, _ := json.Marshal(map[string]any{"event": "ack", "requestId": msg.RequestID, "command": msg.Type})
			_ = client.SendMessage(string(payload))
		}
	}()
	if msg.Type != "join" && msg.Type != "ping" {
		userID, _, _, _, _, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram authentication required.")
			return
		}
		if !active {
			sendErrorCode(client, "Choose Use this session before sending room commands.", "session_in_use")
			return
		}
		if isForceSubProtectedWSCommand(msg.Type) {
			if allowed, channelTitle, joinURL := checkForceSub(bot, userID); !allowed {
				sendForceSubWSError(client, channelTitle, joinURL)
				return
			}
		}
		if isMusicControlWSCommand(msg.Type) {
			if blocked, _ := IsMiniAppMusicBlocked(client.RoomID); blocked {
				sendErrorCode(client, "Voice Chat owns this room; Mini App playback waits for confirmed cleanup.", "vc_assistant_active")
				HubInstance.BroadcastRoomState(bot, client.RoomID)
				return
			}
		}
		// Resolve current authority before acting on privileged commands. Joined
		// production clients always have verified Telegram initData.
		_, _, _, _, _, identity := client.GetInfo()
		if identity != nil && (isMusicControlWSCommand(msg.Type) || slices.Contains([]string{
			"chat_settings", "chat_edit", "chat_delete", "vc_join", "vc_admin_mute", "vc_admin_set_join_muted",
		}, msg.Type)) {
			client.refreshPermissions(bot)
		}
	}
	if err := validateClientMessage(msg); err != nil {
		sendError(client, err.Error())
		return
	}
	if msg.Type != "join" && msg.Type != "ping" {
		client.mu.RLock()
		active = client.sessionActive && !client.sessionEnded
		client.mu.RUnlock()
		if !active {
			sendErrorCode(client, "This session was replaced. Rejoin before sending room commands.", "session_in_use")
			return
		}
	}
	switch msg.Type {
	case "join":
		if !initializeTelegramSession(client, msg, telegramRoomAccess{chatInstance: store.Instance.GetTelegramChatInstance, invites: partnerInvites}) {
			return
		}
		client.SetPrivateTalkOnly(msg.PrivateTalkOnly)

		userID, _, _, _, allowsWriteToPM, _ := client.GetInfo()

		permissions := client.refreshPermissions(bot)

		if !HubInstance.Register(bot, client, msg.TakeOver) {
			sendErrorCode(client, "You’re already connected in another tab or device. Choose Use this session to switch here.", "session_in_use")
			return
		}

		log.Info("[WebApp] Client joined room", "roomId", client.RoomID, "userID", userID, "isAdmin", permissions.IsAdmin, "allowsWriteToPM", allowsWriteToPM)
		if store.Instance != nil {
			if userID > 0 && (bot == nil || bot.Me() == nil || userID != bot.Me().Id) {
				go func(uid int64) { _ = store.Instance.AddUser(uid) }(userID)
			}
			if client.RoomID < 0 {
				go func(rid int64) { _ = store.Instance.AddChat(rid) }(client.RoomID)
			}
		}
		client.sendUserInfo()

		history := room.ChatCache.GetChatHistory(client.RoomID)
		if history == nil {
			history = []*room.ChatMessage{}
		}
		historyMsg := map[string]any{
			"event": "chat_history",
			"data": map[string]any{
				"messages": history,
			},
		}
		payload, _ := json.Marshal(historyMsg)
		_ = client.SendMessage(string(payload))

		HubInstance.BroadcastRoomState(bot, client.RoomID)
		VCManagerInstance.BroadcastVCState(bot, client.RoomID)
		EnsureVCUnmutedForActiveListeners(bot, client.RoomID)
		go sendBotProfile(bot, client)

	case "create_partner_invite", "set_partner_password", "set_partner_public_access":
		userID, _, _, _, _, _ := client.GetInfo()
		if client.RoomID <= 0 || client.RoomID != userID {
			sendError(client, "Only the PM room owner can invite a partner.")
			return
		}
		if bot == nil || bot.Me() == nil {
			sendError(client, "Invite sharing is unavailable. Try again.")
			return
		}
		username, _ := publicBotProfile(bot.Me())["username"].(string)
		if username == "" {
			sendError(client, "Invite sharing is unavailable. Try again.")
			return
		}
		if msg.Type == "set_partner_password" {
			if err := partnerInvites.setPassword(client.RoomID, msg.Password); err != nil {
				sendError(client, err.Error())
				return
			}
		}
		if msg.Type == "set_partner_public_access" && msg.PublicAccess != nil {
			partnerInvites.setPublicAccess(client.RoomID, *msg.PublicAccess)
		}
		if msg.Type == "set_partner_password" || (msg.Type == "set_partner_public_access" && msg.PublicAccess != nil) {
			HubInstance.revokePartnerSessions(bot, client.RoomID)
		}
		settings := partnerInvites.details(client.RoomID)
		settings["url"] = "https://t.me/" + username + "/web?startapp=" + strconv.FormatInt(client.RoomID, 10)
		payload, _ := json.Marshal(map[string]any{"event": "partner_invite_created", "requestId": msg.RequestID,
			"data": settings})
		_ = client.SendMessage(string(payload))

	case "vc_join":
		VCManagerInstance.JoinVC(bot, client)

	case "vc_leave":
		VCManagerInstance.LeaveVC(bot, client)

	case "vc_offer":
		VCManagerInstance.HandleClientOffer(bot, client, msg.SDP)

	case "vc_answer":
		VCManagerInstance.HandleClientAnswer(client, msg.SDP)

	case "vc_candidate":
		VCManagerInstance.HandleCandidate(client, msg.Candidate)

	case "vc_mute_self":
		VCManagerInstance.SetSelfMute(bot, client, msg.Muted)

	case "vc_speaking":
		VCManagerInstance.SetSpeaking(bot, client, msg.Speaking)

	case "vc_admin_mute":
		VCManagerInstance.AdminMuteUser(bot, client, msg.TargetUserID, msg.Muted)

	case "vc_admin_set_join_muted":
		VCManagerInstance.AdminSetJoinMuted(bot, client, msg.Muted)

	case "get_vc_state":
		VCManagerInstance.BroadcastVCState(bot, client.RoomID)

	case "write_access_granted":
		client.mu.Lock()
		client.AllowsWriteToPM = true
		if client.InitData != nil && client.InitData.User != nil {
			client.InitData.User.AllowsWriteToPM = true
		}
		userID := client.UserID
		log.Info("[WebApp] Bot write permission granted for user", "userID", userID)
		client.mu.Unlock()
		client.sendUserInfo()

	case "sync":
		client.touchHeartbeat()
		state := Manager.GetRoomStateData(bot, client.RoomID)
		payload, _ := json.Marshal(EventMessage{Event: "room_state", Data: state})
		_ = client.SendMessage(string(payload))

	case "ping":
		client.touchHeartbeat()
		client.mu.RLock()
		joined := client.sessionActive && !client.sessionEnded
		client.mu.RUnlock()
		if joined {
			EnsureVCUnmutedForActiveListeners(bot, client.RoomID)
		}
		pong := map[string]any{
			"event": "pong",
			"data": map[string]any{
				"clientTime": msg.ClientTime,
				"serverTime": time.Now().UnixMilli(),
			},
		}
		payload, _ := json.Marshal(pong)
		_ = client.SendMessage(string(payload))

	case "search":
		query := strings.TrimSpace(msg.Query)
		if query == "" {
			return
		}
		if len([]rune(query)) > maxSearchLength {
			sendError(client, "Searches can contain up to 200 characters.")
			return
		}
		wrapper := stream.NewDlWrapper(query)
		res, err := wrapper.Search()
		var tracks []*TrackData
		if err == nil && res != nil && len(res.Results) > 0 {
			for _, t := range res.Results {
				if !allowedTrackDuration(t.Duration) {
					continue
				}
				tracks = append(tracks, &TrackData{
					ID:        t.Id,
					Title:     t.Title,
					Artist:    t.Channel,
					Duration:  t.Duration,
					Thumbnail: t.Thumbnail,
					Platform:  t.Platform,
					URL:       t.Url,
				})
			}
		}
		searchResp := map[string]any{
			"event": "search_results",
			"data": map[string]any{
				"query":   query,
				"results": tracks,
			},
		}
		payload, _ := json.Marshal(searchResp)
		_ = client.SendMessage(string(payload))

	case "mix", "recommendations":
		targetURL := strings.TrimSpace(msg.Query)
		if msg.Track != nil && msg.Track.Platform == utils.Telegram {
			targetURL = strings.TrimSpace(msg.Track.Title + " " + msg.Track.Artist)
		} else if msg.Track != nil && msg.Track.URL != "" {
			targetURL = msg.Track.URL
		} else if targetURL == "" {
			playing := room.ChatCache.GetPlayingTrack(client.RoomID)
			if playing != nil {
				targetURL = playing.URL
				if playing.Platform == utils.Telegram {
					targetURL = strings.TrimSpace(playing.Name + " " + playing.Channel)
				}
			}
		}

		if targetURL == "" {
			sendError(client, "No current playing track or URL provided for recommendations.")
			return
		}

		limit := 10
		if msg.Count > 0 && msg.Count <= maxRecommendationTracks {
			limit = msg.Count
		}

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		recTracks, err := roomRecommendations(ctx, client.RoomID, targetURL, limit)
		cancel()

		playingTrack := room.ChatCache.GetPlayingTrack(client.RoomID)
		activeRoom := Manager.getOrCreate(bot, client.RoomID)
		activeRoom.mu.Lock()
		activeAutoplaySeed := room.ChatCache.GetAutoplay(client.RoomID) && playingTrack != nil && playingTrack.User == utils.AutoPlay && recommendationSeed(activeRoom.autoplaySeed) == targetURL
		activeRoom.mu.Unlock()
		playingID := ""
		if playingTrack != nil {
			playingID = playingTrack.TrackID
		}

		var tracks []*TrackData
		if err == nil && len(recTracks) > 0 {
			for _, t := range recTracks {
				if !allowedTrackDuration(t.Duration) {
					continue
				}
				if (t.Url != "" && t.Url == targetURL) || (t.Id == playingID && !activeAutoplaySeed) {
					continue
				}
				tracks = append(tracks, &TrackData{
					ID:        t.Id,
					Title:     t.Title,
					Artist:    t.Channel,
					Duration:  t.Duration,
					Thumbnail: t.Thumbnail,
					Platform:  t.Platform,
					URL:       t.Url,
				})
			}
		}

		recError := ""
		if err != nil {
			recError = "Recommendations are unavailable. Try again."
		}
		recResp := map[string]any{
			"event":     "recommendations_results",
			"requestId": msg.RequestID,
			"data": map[string]any{
				"error":   recError,
				"query":   targetURL,
				"results": tracks,
			},
		}
		payload, _ := json.Marshal(recResp)
		_ = client.SendMessage(string(payload))

	case "play", "enqueue", "play_collection":
		if msg.Type == "play_collection" {
			msg.Tracks = playableCollectionTracks(msg.Tracks)
			if len(msg.Tracks) == 0 {
				sendError(client, "No playable tracks in this collection.")
				return
			}
			msg.Force = true
			msg.Track = msg.Tracks[0]
		}
		userID, _, canControl, canPlay, allowsWriteToPM, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram authentication required to play music.")
			return
		}
		if !allowsWriteToPM {
			sendErrorCode(client, "Allow bot messages to enable playback. Use Allow messages in the warning above.", "write_access_required")
			return
		}

		if msg.Force {
			if !canControl {
				sendError(client, "Permission required to force play in this chat.")
				return
			}
		} else {
			if !canPlay {
				sendError(client, "Play mode is enabled. Permission required to play music in this chat.")
				return
			}
		}

		var saveCache *utils.PlayerCache
		if msg.Track != nil && msg.Track.ID != "" {
			if _track := room.ChatCache.GetTrackIfExists(client.RoomID, msg.Track.ID); _track != nil {
				if msg.Type == "play_collection" {
					current := room.ChatCache.GetPlayingTrack(client.RoomID)
					if current != nil && current.TrackID == msg.Track.ID {
						SetPlaybackSequence(bot, client.RoomID, collectionTracks(msg.Tracks[1:], getClientUserName(client)), true)
						if bot != nil {
							HubInstance.BroadcastRoomState(bot, client.RoomID)
						}
						return
					}
				}
				sendError(client, "Track is already in queue or playing.")
				return
			}
			if msg.Track.Duration > config.SongDurationLimit {
				sendError(client, fmt.Sprintf("Sorry, song exceeds max duration of %d minutes.", config.SongDurationLimit/60))
				return
			}
			saveCache = playerCacheFromTrack(msg.Track, getClientUserName(client))
		} else if msg.PlaylistID != "" && msg.TrackID != "" {
			pl, err := store.Instance.GetPlaylist(msg.PlaylistID)
			if err != nil || pl == nil {
				sendError(client, "Playlist not found.")
				return
			}
			if pl.UserID != userID {
				sendError(client, "You do not own this playlist.")
				return
			}
			var found *store.Song
			for _, s := range pl.Songs {
				if s.TrackID == msg.TrackID {
					found = &s
					break
				}
			}
			if found == nil {
				sendError(client, "Song not found in playlist.")
				return
			}
			if found.Platform != utils.Telegram && !stream.ValidPlaybackURL(found.Platform, found.URL) {
				sendError(client, "Unsupported track source.")
				return
			}
			if _track := room.ChatCache.GetTrackIfExists(client.RoomID, found.TrackID); _track != nil {
				sendError(client, "Track is already in queue or playing.")
				return
			}
			if found.Duration > config.SongDurationLimit {
				sendError(client, fmt.Sprintf("Sorry, song exceeds max duration of %d minutes.", config.SongDurationLimit/60))
				return
			}
			saveCache = &utils.PlayerCache{
				URL:       found.URL,
				Name:      found.Name,
				Channel:   found.Artist,
				Thumbnail: found.Thumbnail,
				User:      getClientUserName(client),
				TrackID:   found.TrackID,
				Duration:  found.Duration,
				Platform:  found.Platform,
			}
		} else if msg.Query != "" {
			wrapper := stream.NewDlWrapper(msg.Query)
			searchResult, err := wrapper.Search()
			if err != nil || searchResult == nil || len(searchResult.Results) == 0 {
				sendError(client, "No results found for query.")
				return
			}
			song := searchResult.Results[0]
			if !stream.ValidPlaybackURL(song.Platform, song.Url) {
				sendError(client, "Unsupported track source.")
				return
			}
			if _track := room.ChatCache.GetTrackIfExists(client.RoomID, song.Id); _track != nil {
				sendError(client, "Track is already in queue or playing.")
				return
			}
			if song.Duration > config.SongDurationLimit {
				sendError(client, fmt.Sprintf("Sorry, song exceeds max duration of %d minutes.", config.SongDurationLimit/60))
				return
			}
			saveCache = &utils.PlayerCache{
				URL:       song.Url,
				Name:      song.Title,
				User:      getClientUserName(client),
				Thumbnail: song.Thumbnail,
				TrackID:   song.Id,
				Duration:  song.Duration,
				Channel:   song.Channel,
				Views:     song.Views,
				Platform:  song.Platform,
			}
		} else {
			sendError(client, "Invalid track or query provided.")
			return
		}

		if msg.Force {
			var nextTracks []*utils.PlayerCache
			if msg.Type == "play_collection" {
				nextTracks = collectionTracks(msg.Tracks[1:], getClientUserName(client))
			}
			qLen := room.ChatCache.AddSongToFront(client.RoomID, saveCache)
			if qLen == room.QueueAdmissionClosed {
				sendError(client, "Previous playback cleanup pending; track not added. Retry after cleanup.")
				return
			}
			SetPlaybackSequence(bot, client.RoomID, nextTracks, msg.Type == "play_collection")
			if qLen > 1 {
				_ = PlayNext(bot, client.RoomID)
			} else {
				go func() { _ = playTrack(bot, client.RoomID, saveCache) }()
			}
		} else {
			qLen := room.ChatCache.AddSong(client.RoomID, saveCache)
			if qLen == room.QueueAdmissionClosed {
				sendError(client, "Previous playback cleanup pending; track not added. Retry after cleanup.")
				return
			}
			if qLen == 1 {
				go func() { _ = playTrack(bot, client.RoomID, saveCache) }()
			} else {
				PrewarmQueued(bot, client.RoomID)
			}
		}

		HubInstance.BroadcastRoomState(bot, client.RoomID)

	case "seek":
		userID, _, canControl, _, allowsWriteToPM, _ := client.GetInfo()
		if userID == 0 || !allowsWriteToPM {
			sendErrorCode(client, "Allow bot messages to control playback. Use Allow messages in the warning above.", "write_access_required")
			return
		}
		if !canControl {
			sendError(client, "Permission required to seek")
			return
		}
		if !room.ChatCache.IsActive(client.RoomID) {
			sendError(client, "There is no active playback.")
			return
		}
		track := room.ChatCache.GetPlayingTrack(client.RoomID)
		if math.IsNaN(msg.PositionSeconds) || math.IsInf(msg.PositionSeconds, 0) || msg.PositionSeconds < 0 || track == nil || (track.Duration > 0 && msg.PositionSeconds > float64(track.Duration)) {
			sendError(client, "Choose a playback position within the track duration.")
			return
		}
		if _, err := Manager.SeekRoom(bot, client.RoomID, msg.PositionSeconds); err != nil {
			sendError(client, "Unable to seek playback. Check that a track is playing and the position is valid.")
		}

	case "pause":
		userID, _, canControl, _, allowsWriteToPM, _ := client.GetInfo()
		if userID == 0 || !allowsWriteToPM {
			sendErrorCode(client, "Allow bot messages to control playback. Use Allow messages in the warning above.", "write_access_required")
			return
		}
		if !canControl {
			sendError(client, "Permission required to pause")
			return
		}
		if !room.ChatCache.IsActive(client.RoomID) {
			sendError(client, "There is no active playback.")
			return
		}
		if _, err := Manager.Pause(bot, client.RoomID); err != nil {
			sendError(client, "Unable to pause playback. Check that a track is playing.")
		}

	case "resume":
		userID, _, canControl, _, allowsWriteToPM, _ := client.GetInfo()
		if userID == 0 || !allowsWriteToPM {
			sendErrorCode(client, "Allow bot messages to control playback. Use Allow messages in the warning above.", "write_access_required")
			return
		}
		if !canControl {
			sendError(client, "Permission required to resume")
			return
		}
		if !room.ChatCache.IsActive(client.RoomID) {
			sendError(client, "There is no active playback.")
			return
		}
		if _, err := Manager.Resume(bot, client.RoomID); err != nil {
			sendError(client, "Unable to resume playback. Check that a track is paused.")
		}

	case "skip":
		userID, _, canControl, _, allowsWriteToPM, _ := client.GetInfo()
		if userID == 0 || !allowsWriteToPM {
			sendErrorCode(client, "Allow bot messages to control playback. Use Allow messages in the warning above.", "write_access_required")
			return
		}
		if !canControl {
			sendError(client, "Permission required to change track")
			return
		}
		_ = PlayNext(bot, client.RoomID)

	case "play_up_next":
		userID, _, canControl, _, allowsWriteToPM, _ := client.GetInfo()
		if userID == 0 || !allowsWriteToPM || !canControl {
			sendError(client, "Permission required to change track.")
			return
		}
		activeRoom := Manager.getOrCreate(bot, client.RoomID)
		if !activeRoom.selectUpNext(client.RoomID, msg.Index, msg.TrackID) {
			sendError(client, "Up next changed. Try again.")
			return
		}
		_ = PlayNext(bot, client.RoomID)

	case "track_end":
		// Track completion is owned by the server timer or authenticated bridge.
		sendError(client, "Playback completion is managed by the server.")

	case "stop":
		userID, _, canControl, _, allowsWriteToPM, _ := client.GetInfo()
		if userID == 0 || !allowsWriteToPM {
			sendErrorCode(client, "Allow bot messages to control playback. Use Allow messages in the warning above.", "write_access_required")
			return
		}
		if !canControl {
			sendError(client, "Permission required to stop")
			return
		}
		Manager.Stop(bot, client.RoomID)

	case "loop":
		userID, isAdmin, _, _, allowsWriteToPM, _ := client.GetInfo()
		if userID == 0 || !allowsWriteToPM {
			sendErrorCode(client, "Allow bot messages to control playback. Use Allow messages in the warning above.", "write_access_required")
			return
		}
		if !isAdmin {
			sendError(client, "Admin permission required to change repeat settings.")
			return
		}
		if msg.Count < 0 || msg.Count > 10 {
			sendError(client, "Loop count must be between 0 and 10.")
			return
		}
		room.ChatCache.SetLoopCount(client.RoomID, msg.Count)
		HubInstance.BroadcastRoomState(bot, client.RoomID)

	case "autoplay":
		userID, isAdmin, _, _, _, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram authentication required.")
			return
		}
		if !isAdmin {
			sendError(client, "Admin permission required to change autoplay settings.")
			return
		}
		if client.RoomID < 0 && !slices.Contains(config.DEVS, userID) && (store.Instance == nil || !store.Instance.IsAdmin(client.RoomID, userID)) {
			if err := room.SettingsAccess(bot, client.RoomID, userID, "main"); err != nil {
				sendError(client, err.Error())
				return
			}
		}
		if !room.ChatCache.IsActive(client.RoomID) {
			sendError(client, "Bot is not streaming.")
			return
		}
		nextAutoplay := !room.ChatCache.GetAutoplay(client.RoomID)
		if msg.Enabled != nil {
			nextAutoplay = *msg.Enabled
		} else if msg.Autoplay != nil {
			nextAutoplay = *msg.Autoplay
		}
		setAutoplay(bot, client.RoomID, nextAutoplay)
		HubInstance.BroadcastRoomState(bot, client.RoomID)

	case "remove":
		_, _, canControl, _, _, _ := client.GetInfo()
		if !canControl {
			sendError(client, "Permission required to remove tracks from queue.")
			return
		}
		if !Manager.getOrCreate(bot, client.RoomID).removeUpNext(client.RoomID, msg.Index, msg.TrackID) {
			sendError(client, "Up next changed. Try again.")
			return
		}
		HubInstance.BroadcastRoomState(bot, client.RoomID)

	case "clear_queue":
		_, _, canControl, _, _, _ := client.GetInfo()
		if !canControl {
			sendError(client, "Permission required to clear queue.")
			return
		}
		Manager.getOrCreate(bot, client.RoomID).clearUpNext(client.RoomID)
		HubInstance.BroadcastRoomState(bot, client.RoomID)

	case "shuffle_queue":
		_, _, canControl, _, _, _ := client.GetInfo()
		if !canControl {
			sendError(client, "Permission required to shuffle queue.")
			return
		}
		if !Manager.getOrCreate(bot, client.RoomID).shuffleUpNext(client.RoomID) {
			sendError(client, "Add at least two tracks to shuffle Up next.")
			return
		}
		HubInstance.BroadcastRoomState(bot, client.RoomID)

	case "get_playlists":
		userID, _, _, _, _, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram login required to access playlists.")
			return
		}
		playlists, err := store.Instance.GetUserPlaylists(userID)
		if err != nil {
			sendError(client, "Failed to fetch playlists: "+err.Error())
			return
		}
		resp := map[string]any{
			"event": "user_playlists",
			"data": map[string]any{
				"playlists": playlists,
			},
		}
		payload, _ := json.Marshal(resp)
		_ = client.SendMessage(string(payload))

	case "rename_playlist":
		userID, _, _, _, _, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram login required to rename playlists.")
			return
		}
		if msg.PlaylistID == "" {
			sendError(client, "Playlist ID required.")
			return
		}
		newName := strings.TrimSpace(msg.PlaylistName)
		if newName == "" {
			sendError(client, "Playlist name cannot be empty.")
			return
		}
		if len([]rune(newName)) > maxPlaylistNameLength {
			sendError(client, "Playlist names can contain up to 40 characters.")
			return
		}
		pl, err := store.Instance.GetPlaylist(msg.PlaylistID)
		if err != nil || pl == nil {
			sendError(client, "Playlist not found.")
			return
		}
		if pl.UserID != userID {
			sendError(client, "You do not own this playlist.")
			return
		}
		if err := store.Instance.RenamePlaylist(msg.PlaylistID, newName, userID); err != nil {
			sendError(client, "Failed to rename playlist: "+err.Error())
			return
		}
		updatedList, refreshErr := store.Instance.GetUserPlaylists(userID)
		if refreshErr != nil {
			sendError(client, "Rename completed; playlist list refresh failed. Reload the list.")
			return
		}
		resp := map[string]any{
			"event": "playlist_renamed",
			"data": map[string]any{
				"playlistId": msg.PlaylistID,
				"name":       newName,
				"playlists":  updatedList,
			},
		}
		payload, _ := json.Marshal(resp)
		_ = client.SendMessage(string(payload))

	case "create_playlist":
		userID, _, _, _, _, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram login required to create playlists.")
			return
		}
		name := strings.TrimSpace(msg.PlaylistName)
		if name == "" {
			sendError(client, "Playlist name cannot be empty.")
			return
		}
		if len([]rune(name)) > maxPlaylistNameLength {
			sendError(client, "Playlist names can contain up to 40 characters.")
			return
		}
		playlists, err := store.Instance.GetUserPlaylists(userID)
		if err == nil && len(playlists) >= maxPlaylists {
			sendError(client, "You have reached the limit of 10 playlists.")
			return
		}
		plID, err := store.Instance.CreatePlaylist(name, userID)
		if err != nil {
			sendError(client, "Failed to create playlist: "+err.Error())
			return
		}
		updatedList, _ := store.Instance.GetUserPlaylists(userID)
		resp := map[string]any{
			"event": "playlist_created",
			"data": map[string]any{
				"playlistId": plID,
				"name":       name,
				"playlists":  updatedList,
			},
		}
		payload, _ := json.Marshal(resp)
		_ = client.SendMessage(string(payload))

	case "delete_playlist":
		userID, _, _, _, _, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram login required to delete playlists.")
			return
		}
		if msg.PlaylistID == "" {
			sendError(client, "Playlist ID required.")
			return
		}
		pl, err := store.Instance.GetPlaylist(msg.PlaylistID)
		if err != nil || pl == nil {
			sendError(client, "Playlist not found.")
			return
		}
		if pl.UserID != userID {
			sendError(client, "You do not own this playlist.")
			return
		}
		if err := store.Instance.DeletePlaylist(msg.PlaylistID, userID); err != nil {
			sendError(client, "Failed to delete playlist: "+err.Error())
			return
		}
		updatedList, refreshErr := store.Instance.GetUserPlaylists(userID)
		if refreshErr != nil {
			sendError(client, "Delete completed; playlist list refresh failed. Reload the list.")
			return
		}
		resp := map[string]any{
			"event": "playlist_deleted",
			"data": map[string]any{
				"playlistId": msg.PlaylistID,
				"playlists":  updatedList,
			},
		}
		payload, _ := json.Marshal(resp)
		_ = client.SendMessage(string(payload))

	case "add_to_playlist":
		userID, _, _, _, _, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram login required to add to playlist.")
			return
		}

		var song store.Song
		if msg.Track != nil && msg.Track.ID != "" {
			url := msg.Track.URL
			if url == "" {
				sendError(client, "Track URL cannot be empty.")
				return
			}
			platform := msg.Track.Platform
			if platform == "" {
				sendError(client, "Track Platform cannot be empty.")
				return
			}
			song = store.Song{
				URL:       url,
				Name:      msg.Track.Title,
				Artist:    msg.Track.Artist,
				Thumbnail: msg.Track.Thumbnail,
				TrackID:   msg.Track.ID,
				Duration:  msg.Track.Duration,
				Platform:  platform,
			}
		} else {
			playing := room.ChatCache.GetPlayingTrack(client.RoomID)
			if playing == nil {
				sendError(client, "No active track playing to add to playlist.")
				return
			}
			song = store.Song{
				URL:       playing.URL,
				Name:      playing.Name,
				Artist:    playing.Channel,
				Thumbnail: playing.Thumbnail,
				TrackID:   playing.TrackID,
				Duration:  playing.Duration,
				Platform:  playing.Platform,
			}
		}

		playlists, err := store.Instance.GetUserPlaylists(userID)
		if err != nil {
			sendError(client, "Error fetching playlists.")
			return
		}

		var targetID string
		if msg.PlaylistID != "" {
			pl, err := store.Instance.GetPlaylist(msg.PlaylistID)
			if err != nil || pl == nil {
				sendError(client, "Playlist not found.")
				return
			}
			if pl.UserID != userID {
				sendError(client, "You do not own this playlist.")
				return
			}
			targetID = msg.PlaylistID
		} else {
			if len(playlists) == 0 {
				targetID, err = store.Instance.CreatePlaylist("My Playlist", userID)
				if err != nil {
					sendError(client, "Failed to create default playlist.")
					return
				}
			} else {
				targetID = playlists[0].ID
			}
		}

		if err := store.Instance.AddSongToPlaylist(targetID, song, userID); err != nil {
			sendError(client, "Failed to add song to playlist.")
			return
		}

		pl, _ := store.Instance.GetPlaylist(targetID)
		updatedList, _ := store.Instance.GetUserPlaylists(userID)

		resp := map[string]any{
			"event": "song_added_to_playlist",
			"data": map[string]any{
				"playlistId": targetID,
				"song":       song,
				"playlist":   pl,
				"playlists":  updatedList,
			},
		}
		payload, _ := json.Marshal(resp)
		_ = client.SendMessage(string(payload))

	case "remove_from_playlist":
		userID, _, _, _, _, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram login required to modify playlists.")
			return
		}
		if msg.PlaylistID == "" || msg.TrackID == "" {
			sendError(client, "Playlist ID and Track ID are required.")
			return
		}
		pl, err := store.Instance.GetPlaylist(msg.PlaylistID)
		if err != nil || pl == nil {
			sendError(client, "Playlist not found.")
			return
		}
		if pl.UserID != userID {
			sendError(client, "You do not own this playlist.")
			return
		}
		if err := store.Instance.RemoveSongFromPlaylist(msg.PlaylistID, msg.TrackID, userID); err != nil {
			sendError(client, "Failed to remove song: "+err.Error())
			return
		}
		pl, _ = store.Instance.GetPlaylist(msg.PlaylistID)
		updatedList, _ := store.Instance.GetUserPlaylists(userID)
		resp := map[string]any{
			"event": "song_removed_from_playlist",
			"data": map[string]any{
				"playlistId": msg.PlaylistID,
				"trackId":    msg.TrackID,
				"playlist":   pl,
				"playlists":  updatedList,
			},
		}
		payload, _ := json.Marshal(resp)
		_ = client.SendMessage(string(payload))

	case "play_playlist", "enqueue_playlist":
		userID, _, canControl, canPlay, allowsWriteToPM, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram authentication required to play music.")
			return
		}
		if !allowsWriteToPM {
			sendErrorCode(client, "Allow bot messages to enable playback. Use Allow messages in the warning above.", "write_access_required")
			return
		}

		if msg.Type == "play_playlist" {
			if !canControl {
				sendError(client, "Permission required to force play in this chat.")
				return
			}
		} else {
			if !canPlay {
				sendError(client, "Play mode is restricted in this chat.")
				return
			}
		}

		if msg.PlaylistID == "" {
			sendError(client, "Playlist ID required.")
			return
		}

		pl, err := store.Instance.GetPlaylist(msg.PlaylistID)
		if err != nil || pl == nil || len(pl.Songs) == 0 {
			sendError(client, "Playlist not found or empty.")
			return
		}
		if pl.UserID != userID {
			sendError(client, "You do not own this playlist.")
			return
		}

		var selected []*utils.PlayerCache
		for _, song := range pl.Songs {
			if len(selected) >= maxCollectionTracks {
				break
			}
			if _track := room.ChatCache.GetTrackIfExists(client.RoomID, song.TrackID); _track != nil {
				continue
			}
			if song.TrackID == "" || song.Duration > config.SongDurationLimit || (song.Platform != utils.Telegram && !stream.ValidPlaybackURL(song.Platform, song.URL)) {
				continue
			}
			selected = append(selected, &utils.PlayerCache{
				URL:       song.URL,
				Name:      song.Name,
				Channel:   song.Artist,
				Thumbnail: song.Thumbnail,
				User:      getClientUserName(client),
				TrackID:   song.TrackID,
				Duration:  song.Duration,
				Platform:  song.Platform,
			})
		}
		if len(selected) == 0 {
			sendError(client, "No playable tracks from this playlist could be added.")
			return
		}
		if msg.Type == "play_playlist" {
			qLen := room.ChatCache.AddSongToFront(client.RoomID, selected[0])
			if qLen == room.QueueAdmissionClosed {
				sendError(client, "Previous playback cleanup pending; playlist not added. Retry after cleanup.")
				return
			}
			SetPlaybackSequence(bot, client.RoomID, selected[1:], true)
			if qLen > 1 {
				_ = PlayNext(bot, client.RoomID)
			} else {
				go func() { _ = playTrack(bot, client.RoomID, selected[0]) }()
			}
		} else {
			for _, track := range selected {
				qLen := room.ChatCache.AddSong(client.RoomID, track)
				if qLen == room.QueueAdmissionClosed {
					sendError(client, "Previous playback cleanup pending; remaining tracks not added. Retry after cleanup.")
					return
				}
				if qLen == 1 {
					go func() { _ = playTrack(bot, client.RoomID, track) }()
				}
			}
			PrewarmQueued(bot, client.RoomID)
		}
		HubInstance.BroadcastRoomState(bot, client.RoomID)

	case "get_chat_settings":
		client.refreshPermissions(bot)
		client.sendUserInfo()
		HubInstance.BroadcastRoomState(bot, client.RoomID)

	case "chat_settings":
		userID, isAdmin, _, _, _, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram authentication required to change chat settings.")
			return
		}
		if !isAdmin {
			sendError(client, "Admin permission required to change chat settings.")
			return
		}
		if client.RoomID < 0 {
			if err := room.SettingsAccess(bot, client.RoomID, userID, "main"); err != nil {
				sendError(client, err.Error())
				return
			}

			chat, err := bot.GetChat(client.RoomID)
			if err != nil || !utils.IsGroup(chat) {
				sendError(client, "These settings are available only in groups.")
				return
			}
		}
		if err := updateChatSettings(bot, client.RoomID, userID, msg, store.Instance, client.cancelCleanup); err != nil {
			sendError(client, err.Error())
			return
		}
		HubInstance.BroadcastChatSettings(bot, client.RoomID)
		payload, _ := json.Marshal(map[string]any{"event": "chat_settings_saved", "requestId": msg.RequestID, "command": msg.Type})
		_ = client.SendMessage(string(payload))

	case "get_chat_history":
		history := room.ChatCache.GetChatHistory(client.RoomID)
		if history == nil {
			history = []*room.ChatMessage{}
		}
		resp := map[string]any{
			"event": "chat_history",
			"data": map[string]any{
				"messages": history,
			},
		}
		payload, _ := json.Marshal(resp)
		_ = client.SendMessage(string(payload))

	case "chat_message":
		userID, isAdmin, _, _, _, initData := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram authentication required to send chat messages.")
			return
		}
		chatEnabled := store.Instance.GetChatEnabled(client.RoomID)
		if !chatEnabled {
			sendError(client, "Chat is currently disabled in this room.")
			return
		}
		text := strings.TrimSpace(msg.Text)
		if text == "" {
			return
		}
		if len([]rune(text)) > maxChatMessageLength {
			sendError(client, "Message is too long — 500 characters maximum.")
			return
		}

		chatCooldown := store.Instance.GetChatCooldown(client.RoomID)
		allowed, remSec := room.ChatCache.CheckAndSetCooldown(client.RoomID, userID, chatEnabled, chatCooldown)
		if !allowed {
			errResp := map[string]any{
				"event": "chat_error",
				"data": map[string]any{
					"message":          fmt.Sprintf("Slow down! Please wait %.1fs before sending another message.", remSec),
					"remainingSeconds": remSec,
				},
			}
			payload, _ := json.Marshal(errResp)
			_ = client.SendMessage(string(payload))
			return
		}

		senderName := getClientUserName(client)
		var photoURL string
		if initData != nil && initData.User != nil {
			photoURL = initData.User.PhotoURL
		}

		msgObj := &room.ChatMessage{
			ID:        fmt.Sprintf("msg_%d_%d", time.Now().UnixNano(), userID),
			UserID:    userID,
			Sender:    senderName,
			PhotoURL:  photoURL,
			Text:      text,
			Timestamp: time.Now().UnixMilli(),
			IsAdmin:   isAdmin,
		}

		room.ChatCache.AddChatMessage(client.RoomID, msgObj)

		bcMsg := map[string]any{
			"event": "chat_message",
			"data":  msgObj,
		}
		payload, _ := json.Marshal(bcMsg)
		HubInstance.BroadcastRoomMessage(client.RoomID, string(payload))

	case "chat_edit":
		userID, isAdmin, _, _, _, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram authentication required to edit messages.")
			return
		}
		msgID := strings.TrimSpace(msg.MessageID)
		text := strings.TrimSpace(msg.Text)
		if msgID == "" || text == "" {
			return
		}
		if len([]rune(text)) > maxChatMessageLength {
			sendError(client, "Message is too long — 500 characters maximum.")
			return
		}
		updated, ok := room.ChatCache.EditChatMessage(client.RoomID, msgID, userID, isAdmin, text)
		if !ok {
			sendError(client, "Cannot edit this message.")
			return
		}
		payload, _ := json.Marshal(map[string]any{
			"event": "chat_message_edited",
			"data":  updated,
		})
		HubInstance.BroadcastRoomMessage(client.RoomID, string(payload))

	case "chat_typing":
		userID, _, _, _, _, _ := client.GetInfo()
		if userID == 0 || store.Instance == nil || !store.Instance.GetChatEnabled(client.RoomID) || !client.allowChatSignal(false, time.Now()) {
			return
		}
		senderName := getClientUserName(client)
		payload, _ := json.Marshal(map[string]any{
			"event": "chat_typing",
			"data":  map[string]any{"userId": userID, "sender": senderName},
		})
		HubInstance.BroadcastRoomMessage(client.RoomID, string(payload))

	case "chat_reaction":
		userID, _, _, _, _, _ := client.GetInfo()
		if userID == 0 || store.Instance == nil || !store.Instance.GetChatEnabled(client.RoomID) {
			return
		}
		emoji := strings.TrimSpace(msg.Text)
		msgID := strings.TrimSpace(msg.MessageID)
		if msgID == "" || len(msgID) > 128 || emoji == "" || len([]rune(emoji)) > 8 || !client.allowChatSignal(true, time.Now()) {
			return
		}
		senderName := getClientUserName(client)
		payload, _ := json.Marshal(map[string]any{
			"event": "chat_reaction",
			"data":  map[string]any{"id": msgID, "emoji": emoji, "userId": userID, "sender": senderName},
		})
		HubInstance.BroadcastRoomMessage(client.RoomID, string(payload))

	case "chat_delete":
		userID, isAdmin, _, _, _, _ := client.GetInfo()
		if userID == 0 {
			sendError(client, "Telegram authentication required to delete messages.")
			return
		}
		msgID := strings.TrimSpace(msg.MessageID)
		if msgID == "" {
			return
		}
		if !room.ChatCache.DeleteChatMessage(client.RoomID, msgID, userID, isAdmin) {
			sendError(client, "Cannot delete this message.")
			return
		}
		payload, _ := json.Marshal(map[string]any{
			"event": "chat_message_deleted",
			"data":  map[string]any{"id": msgID, "sender": "", "userId": userID},
		})
		HubInstance.BroadcastRoomMessage(client.RoomID, string(payload))
	}
}

func isMusicControlWSCommand(msgType string) bool {
	switch msgType {
	case "play", "enqueue", "play_collection", "play_playlist", "enqueue_playlist",
		"pause", "resume", "seek", "skip", "play_up_next", "track_end", "stop",
		"loop", "autoplay", "remove", "clear_queue", "shuffle_queue":
		return true
	default:
		return false
	}
}
