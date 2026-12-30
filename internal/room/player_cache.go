/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package room

import (
	"crypto/rand"
	"encoding/hex"
	"github.com/codera1ex/crispy-music/internal/utils"
	"math"
	"sync"
	"time"
)

type ChatMessage struct {
	ID            string `json:"id"`
	UserID        int64  `json:"userId"`
	Sender        string `json:"sender"`
	PhotoURL      string `json:"photoUrl,omitempty"`
	Text          string `json:"text"`
	Timestamp     int64  `json:"timestamp"` // epoch ms
	IsAdmin       bool   `json:"isAdmin"`
	Edited        bool   `json:"edited,omitempty"`
	EditedAt      int64  `json:"editedAt,omitempty"`
	ReplyToID     string `json:"replyToId,omitempty"`
	ReplyToSender string `json:"replyToSender,omitempty"`
}

// VCData contains the state associated with a chat.
type VCData struct {
	Queue              []*utils.PlayerCache
	emptyDrainToken    uint64
	Autoplay           bool
	RecommendationSeed string
	Recommendations    []utils.GetUrlTrack
	ChatHistory        []*ChatMessage
	LastSentTimes      map[int64]time.Time
	CooldownExpires    map[int64]time.Time
}

type ChatCacher struct {
	mu             sync.RWMutex
	chatCache      map[int64]*VCData
	nextEmptyDrain uint64
}

func newChatCacher() *ChatCacher {
	return &ChatCacher{
		chatCache: make(map[int64]*VCData),
	}
}

// getOrCreate returns the chat state, creating it when necessary.
func (c *ChatCacher) getOrCreate(chatID int64) *VCData {
	data, ok := c.chatCache[chatID]
	if !ok {
		data = &VCData{
			LastSentTimes:   make(map[int64]time.Time),
			CooldownExpires: make(map[int64]time.Time),
		}
		c.chatCache[chatID] = data
	} else if data.LastSentTimes == nil {
		data.LastSentTimes = make(map[int64]time.Time)
	}
	if data.CooldownExpires == nil {
		data.CooldownExpires = make(map[int64]time.Time)
	}
	return data
}

func enqueueCopy(song *utils.PlayerCache) *utils.PlayerCache {
	if song == nil {
		return nil
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic("queue identity entropy unavailable")
	}
	song.QueueEntryID = hex.EncodeToString(raw[:])
	return cloneTrack(song)
}

// AddSong appends a track to the end of the queue.
func (c *ChatCacher) AddSong(chatID int64, song *utils.PlayerCache) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	data := c.getOrCreate(chatID)
	if data.emptyDrainToken != 0 {
		return QueueAdmissionClosed
	}
	data.Queue = append(data.Queue, enqueueCopy(song))

	return len(data.Queue)
}

// AddSongs appends multiple tracks to the end of the queue.
func (c *ChatCacher) AddSongs(chatID int64, songs []*utils.PlayerCache) int {
	if len(songs) == 0 {
		return c.GetQueueLength(chatID)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	data := c.getOrCreate(chatID)
	if data.emptyDrainToken != 0 {
		return QueueAdmissionClosed
	}
	for _, song := range songs {
		data.Queue = append(data.Queue, enqueueCopy(song))
	}

	return len(data.Queue)
}

// AddSongToFront inserts a track immediately after the currently playing track.
//
// If the queue is empty, the track becomes the current track.
func (c *ChatCacher) AddSongToFront(chatID int64, song *utils.PlayerCache) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	data := c.getOrCreate(chatID)

	if data.emptyDrainToken != 0 {
		return QueueAdmissionClosed
	}
	if len(data.Queue) == 0 {
		data.Queue = append(data.Queue, enqueueCopy(song))
		return 1
	}

	data.Queue = append(data.Queue, nil)
	copy(data.Queue[2:], data.Queue[1:])
	data.Queue[1] = enqueueCopy(song)

	return len(data.Queue)
}

// MoveTrackToFront moves a track immediately after the currently playing track.
//
// The currently playing track at index 0 is never moved.
func (c *ChatCacher) MoveTrackToFront(chatID int64, trackID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	data, ok := c.chatCache[chatID]
	if !ok || len(data.Queue) < 2 {
		return false
	}

	queue := data.Queue

	index := -1
	for i := 1; i < len(queue); i++ {
		if queue[i] != nil && queue[i].TrackID == trackID {
			index = i
			break
		}
	}

	if index == -1 {
		return false
	}

	track := queue[index]
	copy(queue[2:index+1], queue[1:index])

	queue[1] = track

	return true
}

// GetPlayingTrack returns the currently playing track.
func (c *ChatCacher) GetPlayingTrack(chatID int64) *utils.PlayerCache {
	c.mu.RLock()
	defer c.mu.RUnlock()

	data, ok := c.chatCache[chatID]
	if !ok || len(data.Queue) == 0 {
		return nil
	}

	return cloneTrack(data.Queue[0])
}

// GetUpcomingTrack returns the next track in the queue.
func (c *ChatCacher) GetUpcomingTrack(chatID int64) *utils.PlayerCache {
	c.mu.RLock()
	defer c.mu.RUnlock()

	data, ok := c.chatCache[chatID]
	if !ok || len(data.Queue) < 2 {
		return nil
	}

	return cloneTrack(data.Queue[1])
}

// RemoveCurrentSong removes and returns the currently playing track.
func (c *ChatCacher) RemoveCurrentSong(chatID int64) *utils.PlayerCache {
	return c.RemoveCurrentSongIf(chatID, "")
}

func (c *ChatCacher) RemoveCurrentSongIf(chatID int64, expected string) *utils.PlayerCache {
	return c.removeCurrent(chatID, expected, "")
}
func (c *ChatCacher) RemoveCurrentEntry(chatID int64, expected string) *utils.PlayerCache {
	if expected == "" {
		return nil
	}
	return c.removeCurrent(chatID, "", expected)
}
func (c *ChatCacher) removeCurrent(chatID int64, expected, entry string) *utils.PlayerCache {
	c.mu.Lock()
	defer c.mu.Unlock()

	data, ok := c.chatCache[chatID]
	if !ok || len(data.Queue) == 0 {
		return nil
	}

	removed := data.Queue[0]
	if (expected != "" && (removed == nil || removed.TrackID != expected)) || (entry != "" && (removed == nil || removed.QueueEntryID != entry)) {
		return nil
	}

	queue := data.Queue
	queue[0] = nil
	data.Queue = queue[1:]

	return removed
}

// RemoveTrack removes the track at index.
//
// The queue order of all remaining tracks is preserved.
func (c *ChatCacher) RemoveTrack(chatID int64, index int) bool {
	return c.RemoveTrackIfID(chatID, index, "")
}

// RemoveTrackIfID checks the displayed identity while holding the queue lock.
func (c *ChatCacher) RemoveTrackIfID(chatID int64, index int, trackID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	data, ok := c.chatCache[chatID]
	if !ok || index < 0 || index >= len(data.Queue) {
		return false
	}
	if trackID != "" && (data.Queue[index] == nil || data.Queue[index].TrackID != trackID) {
		return false
	}

	queue := data.Queue

	copy(queue[index:], queue[index+1:])
	queue[len(queue)-1] = nil

	data.Queue = queue[:len(queue)-1]

	return true
}

// IsActive reports whether the chat currently has a track.
func (c *ChatCacher) IsActive(chatID int64) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	data, ok := c.chatCache[chatID]
	return ok && len(data.Queue) > 0
}

// GetAutoplay returns the autoplay state for the chat.
func (c *ChatCacher) GetAutoplay(chatID int64) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	data, ok := c.chatCache[chatID]
	return ok && data.Autoplay
}

// SetAutoplay updates the autoplay state for the chat.
func (c *ChatCacher) SetAutoplay(chatID int64, state bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	data := c.getOrCreate(chatID)
	data.Autoplay = state
}

func (c *ChatCacher) GetRecommendations(chatID int64, seed string, limit int) []utils.GetUrlTrack {
	c.mu.RLock()
	defer c.mu.RUnlock()
	data, ok := c.chatCache[chatID]
	if !ok || data.RecommendationSeed != seed || len(data.Recommendations) == 0 {
		return nil
	}
	return append([]utils.GetUrlTrack(nil), data.Recommendations[:min(limit, len(data.Recommendations))]...)
}

func (c *ChatCacher) SetRecommendations(chatID int64, seed string, tracks []utils.GetUrlTrack) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data := c.getOrCreate(chatID)
	data.RecommendationSeed = seed
	data.Recommendations = append([]utils.GetUrlTrack(nil), tracks...)
}

// ClearChat removes all in-memory state for a chat.
func (c *ChatCacher) ClearChat(chatID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.chatCache, chatID)
}

// ClearPlayback removes playback state while retaining room chat and rate limits.
func (c *ChatCacher) ClearPlayback(chatID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if data := c.chatCache[chatID]; data != nil {
		data.Queue = nil
		data.Autoplay = false
		data.RecommendationSeed = ""
		data.Recommendations = nil
	}
}

// QueueAdmissionClosed is returned without mutating a queue while its empty
// completion is awaiting confirmed teardown. Callers must not report queued.
const QueueAdmissionClosed = -1

// BeginEmptyDrain admits only a truly empty queue. All ordinary enqueues
// share this lock, so either the new item wins or the drain wins, never both.
func (c *ChatCacher) BeginEmptyDrain(chatID int64) (uint64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data := c.getOrCreate(chatID)
	if len(data.Queue) != 0 || data.emptyDrainToken != 0 {
		return 0, false
	}
	c.nextEmptyDrain++
	if c.nextEmptyDrain == 0 {
		c.nextEmptyDrain++
	}
	data.emptyDrainToken = c.nextEmptyDrain
	return data.emptyDrainToken, true
}

// EndEmptyDrain reopens only the exact admitted drain; late acknowledgements
// for an older token cannot reopen a subsequent drain.
func (c *ChatCacher) EndEmptyDrain(chatID int64, token uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	data := c.chatCache[chatID]
	if data == nil || token == 0 || data.emptyDrainToken != token {
		return false
	}
	data.emptyDrainToken = 0
	return true
}

// GetQueueLength returns the number of queued tracks.
func (c *ChatCacher) GetQueueLength(chatID int64) int {
	c.mu.RLock()
	defer c.mu.RUnlock()

	data, ok := c.chatCache[chatID]
	if !ok {
		return 0
	}

	return len(data.Queue)
}

// GetLoopCount returns the loop count of the currently playing track.
func (c *ChatCacher) GetLoopCount(chatID int64) int {
	c.mu.RLock()
	defer c.mu.RUnlock()

	data, ok := c.chatCache[chatID]
	if !ok || len(data.Queue) == 0 || data.Queue[0] == nil {
		return 0
	}

	return data.Queue[0].Loop
}

// SetLoopCount updates the loop count of the currently playing track.
func (c *ChatCacher) SetLoopCount(chatID int64, loop int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	data, ok := c.chatCache[chatID]
	if !ok || len(data.Queue) == 0 || data.Queue[0] == nil {
		return false
	}

	data.Queue[0].Loop = loop
	return true
}

// GetQueue returns independent track snapshots of the chat's queue.
func (c *ChatCacher) GetQueue(chatID int64) []*utils.PlayerCache {
	c.mu.RLock()
	defer c.mu.RUnlock()

	data, ok := c.chatCache[chatID]
	if !ok || len(data.Queue) == 0 {
		return nil
	}

	queue := make([]*utils.PlayerCache, len(data.Queue))
	for i, song := range data.Queue {
		queue[i] = cloneTrack(song)
	}

	return queue
}

func (c *ChatCacher) ReplaceUpcoming(chatID int64, tracks []*utils.PlayerCache) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	data, ok := c.chatCache[chatID]
	if !ok || len(data.Queue) == 0 || data.Queue[0] == nil {
		return false
	}

	queue := make([]*utils.PlayerCache, 1, len(tracks)+1)
	queue[0] = data.Queue[0]
	for _, track := range tracks {
		if track != nil {
			queue = append(queue, cloneTrack(track))
		}
	}
	data.Queue = queue
	return true
}

// GetActiveChats returns all chat IDs with at least one queued track.
func (c *ChatCacher) GetActiveChats() []int64 {
	c.mu.RLock()
	defer c.mu.RUnlock()

	active := make([]int64, 0)
	for chatID, data := range c.chatCache {
		if len(data.Queue) > 0 {
			active = append(active, chatID)
		}
	}

	return active
}

// GetTrackIfExists returns a queued track by its ID.
func (c *ChatCacher) GetTrackIfExists(chatID int64, trackID string) *utils.PlayerCache {
	c.mu.RLock()
	defer c.mu.RUnlock()

	data, ok := c.chatCache[chatID]
	if !ok {
		return nil
	}

	for _, track := range data.Queue {
		if track != nil && track.TrackID == trackID {
			return cloneTrack(track)
		}
	}

	return nil
}

// GetChatHistory returns a copy of the recent in-memory chat messages for the room.
func (c *ChatCacher) GetChatHistory(chatID int64) []*ChatMessage {
	c.mu.RLock()
	defer c.mu.RUnlock()

	data, ok := c.chatCache[chatID]
	if !ok || len(data.ChatHistory) == 0 {
		return nil
	}

	history := make([]*ChatMessage, len(data.ChatHistory))
	for i, msg := range data.ChatHistory {
		if msg != nil {
			copy := *msg
			history[i] = &copy
		}
	}
	return history
}

// AddChatMessage appends a message to in-memory history, trimming to max 50 recent messages.
func (c *ChatCacher) AddChatMessage(chatID int64, msg *ChatMessage) {
	if msg == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	data := c.getOrCreate(chatID)
	copy := *msg
	data.ChatHistory = append(data.ChatHistory, &copy)
	const maxMessages = 50
	if len(data.ChatHistory) > maxMessages {
		data.ChatHistory = data.ChatHistory[len(data.ChatHistory)-maxMessages:]
	}
}

// CheckAndSetCooldown checks if user is on rate-limit cooldown for chat messages.
// Returns allowed=true if message can be sent (updating last sent timestamp),
// or allowed=false and remainingSeconds if rate limited.
// EditChatMessage updates an existing chat message's text in memory if allowed.
func (c *ChatCacher) EditChatMessage(chatID int64, msgID string, actorUserID int64, isAdmin bool, newText string) (*ChatMessage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.chatCache[chatID]
	if !ok || len(data.ChatHistory) == 0 {
		return nil, false
	}
	for _, m := range data.ChatHistory {
		if m != nil && m.ID == msgID {
			if m.UserID != actorUserID && !isAdmin {
				return nil, false
			}
			m.Text = newText
			cp := *m
			return &cp, true
		}
	}
	return nil, false
}

// DeleteChatMessage removes a chat message from memory if allowed.
func (c *ChatCacher) DeleteChatMessage(chatID int64, msgID string, actorUserID int64, _ bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.chatCache[chatID]
	if !ok || len(data.ChatHistory) == 0 || actorUserID == 0 {
		return false
	}
	for i, msg := range data.ChatHistory {
		if msg != nil && msg.ID == msgID {
			if msg.UserID != actorUserID {
				return false
			}
			data.ChatHistory = append(data.ChatHistory[:i], data.ChatHistory[i+1:]...)
			return true
		}
	}
	return false
}

func (c *ChatCacher) CheckAndSetCooldown(chatID int64, userID int64, enabled bool, cooldownSec int) (bool, float64) {
	if !enabled {
		return false, 0
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	data := c.getOrCreate(chatID)
	for expiredUser, expiresAt := range data.CooldownExpires {
		if !expiresAt.After(time.Now()) {
			delete(data.CooldownExpires, expiredUser)
			delete(data.LastSentTimes, expiredUser)
		}
	}

	if cooldownSec <= 0 {
		delete(data.LastSentTimes, userID)
		delete(data.CooldownExpires, userID)
		return true, 0
	}

	now := time.Now()
	if lastSent, ok := data.LastSentTimes[userID]; ok {
		elapsed := now.Sub(lastSent)
		cdDuration := time.Duration(cooldownSec) * time.Second
		if elapsed < cdDuration {
			remaining := (cdDuration - elapsed).Seconds()
			return false, math.Round(remaining*10) / 10
		}
	}

	data.LastSentTimes[userID] = now
	data.CooldownExpires[userID] = now.Add(time.Duration(cooldownSec) * time.Second)
	return true, 0
}

// PruneExpiredCooldowns bounds stale per-user cooldown state without changing
// any cooldown that is still active.
func (c *ChatCacher) PruneExpiredCooldowns(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, data := range c.chatCache {
		for userID, expiresAt := range data.CooldownExpires {
			if !expiresAt.After(now) {
				delete(data.CooldownExpires, userID)
				delete(data.LastSentTimes, userID)
			}
		}
	}
}

// ChatCache is the global chat-state cache.
var ChatCache = newChatCacher()

// cloneTrack keeps mutable downloader objects outside the cache's lock boundary.
func cloneTrack(track *utils.PlayerCache) *utils.PlayerCache {
	if track == nil {
		return nil
	}
	copy := *track
	return &copy
}

// UpdatePlayingMedia publishes a completed download only if that track still owns playback.
// A download finishing after skip/stop must never restart a superseded track.
func (c *ChatCacher) UpdatePlayingMedia(chatID int64, trackID, filePath string, duration int32) bool {
	return c.updatePlayingMedia(chatID, trackID, "", filePath, duration)
}
func (c *ChatCacher) UpdatePlayingEntryMedia(chatID int64, trackID, entry, filePath string, duration int32) bool {
	if entry == "" {
		return false
	}
	return c.updatePlayingMedia(chatID, trackID, entry, filePath, duration)
}
func (c *ChatCacher) updatePlayingMedia(chatID int64, trackID, entry, filePath string, duration int32) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.chatCache[chatID]
	if !ok || len(data.Queue) == 0 || data.Queue[0] == nil || data.Queue[0].TrackID != trackID || (entry != "" && data.Queue[0].QueueEntryID != entry) {
		return false
	}
	data.Queue[0].FilePath = filePath
	if duration > 0 {
		data.Queue[0].Duration = duration
	}
	return true
}

// UpdateQueuedMedia caches a pre-resolved file path and duration on any queued track matching trackID.
func (c *ChatCacher) UpdateQueuedMedia(chatID int64, trackID, filePath string, duration int32) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.chatCache[chatID]
	if !ok || trackID == "" || filePath == "" {
		return false
	}
	for _, item := range data.Queue {
		if item != nil && item.TrackID == trackID {
			item.FilePath = filePath
			if duration > 0 {
				item.Duration = duration
			}
			return true
		}
	}
	return false
}

func (c *ChatCacher) UpdatePlayingArtwork(chatID int64, trackID, thumbnail string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, ok := c.chatCache[chatID]
	if ok && len(data.Queue) > 0 && data.Queue[0] != nil && data.Queue[0].TrackID == trackID {
		data.Queue[0].Thumbnail = thumbnail
	}
}
