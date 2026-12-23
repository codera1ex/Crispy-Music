package bot

import (
	"context"
	"fmt"
	"html"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	td "github.com/AshokShau/gotdbot"
)

type joinDMJob struct {
	chatID    int64
	userID    int64
	isRequest bool
}

type joinDMManager struct {
	mu       sync.Mutex
	seen     map[string]time.Time
	verified map[string]time.Time
	queue    chan joinDMJob
	once     sync.Once
	ttl      time.Duration
	interval time.Duration
}

var joinDM = &joinDMManager{
	seen:     make(map[string]time.Time),
	verified: make(map[string]time.Time),
	queue:    make(chan joinDMJob, 256),
	ttl:      24 * time.Hour,
	interval: 1200 * time.Millisecond,
}

func joinDMFlagEnabled(envKey string, defaultVal bool) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(envKey)))
	if v == "" {
		return defaultVal
	}
	return v == "1" || v == "true" || v == "yes"
}

func (m *joinDMManager) ensureWorker(c *td.Client) {
	m.once.Do(func() {
		go func() {
			ticker := time.NewTicker(m.interval)
			defer ticker.Stop()
			for job := range m.queue {
				<-ticker.C
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				m.deliver(ctx, c, job)
				cancel()
			}
		}()
	})
}

func (m *joinDMManager) allowOnce(chatID, userID int64) bool {
	if chatID >= 0 || userID <= 0 {
		return false
	}
	key := fmt.Sprintf("%d:%d", chatID, userID)
	now := time.Now()

	m.mu.Lock()
	defer m.mu.Unlock()

	for k, exp := range m.seen {
		if now.After(exp) {
			delete(m.seen, k)
		}
	}
	if exp, ok := m.seen[key]; ok && now.Before(exp) {
		return false
	}
	m.seen[key] = now.Add(m.ttl)
	return true
}

func maybeEnqueueJoinDM(c *td.Client, chatID, userID int64, isRequest bool) {
	if c == nil || chatID >= 0 || userID <= 0 {
		return
	}
	if isRequest && !joinDMFlagEnabled("JOIN_DM_ON_REQUEST", true) {
		return
	}
	if !isRequest && !joinDMFlagEnabled("JOIN_DM_ON_MEMBER_JOIN", true) {
		return
	}
	if !joinDM.allowOnce(chatID, userID) {
		return
	}
	joinDM.ensureWorker(c)
	select {
	case joinDM.queue <- joinDMJob{
		chatID:    chatID,
		userID:    userID,
		isRequest: isRequest,
	}:
	default:
		slog.Debug("[JoinDM] queue full, skipping DM", "chat_id", chatID, "user_id", userID)
	}
}

func handleJoinRequest(c *td.Client, u *td.UpdateNewChatJoinRequest) error {
	if c == nil || u == nil || u.Request == nil {
		return td.EndGroups
	}
	maybeEnqueueJoinDM(c, u.ChatId, u.Request.UserId, true)
	return td.EndGroups
}

func isJoinedMemberTransition(oldStatus, newStatus td.ChatMemberStatus) bool {
	wasIn := !isStatus[*td.ChatMemberStatusLeft](oldStatus) && !isStatus[*td.ChatMemberStatusBanned](oldStatus)
	nowIn := !isStatus[*td.ChatMemberStatusLeft](newStatus) && !isStatus[*td.ChatMemberStatusBanned](newStatus)
	return !wasIn && nowIn
}

func markJoinVerified(userID, chatID int64) {
	if userID <= 0 {
		return
	}
	now := time.Now()
	joinDM.mu.Lock()
	defer joinDM.mu.Unlock()
	for k, exp := range joinDM.verified {
		if now.After(exp) {
			delete(joinDM.verified, k)
		}
	}
	joinDM.verified[fmt.Sprintf("%d:%d", chatID, userID)] = now.Add(30 * 24 * time.Hour)
}

func handleVerifyDeepLink(c *td.Client, m *td.Message, payload string) error {
	rawID := strings.TrimPrefix(strings.TrimSpace(payload), "verify_")
	chatID, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil {
		chatID = 0
	}
	userID := m.SenderID()
	if userID == 0 {
		userID = m.ChatId
	}
	markJoinVerified(userID, chatID)

	_, botUsername := botIdentity(c)
	msg := "<b>Verified.</b> Crispy Music is ready for your group voice chat.\n\nUse <code>/play song_name</code> in your GC to start."
	opts := &td.SendMessageOpts{ParseMode: "HTML"}
	if botUsername != "" {
		addGroupURL := fmt.Sprintf("https://t.me/%s?startgroup=true", strings.TrimPrefix(botUsername, "@"))
		opts.ReplyMarkup = &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{
					{
						Text: "Add to Your GC",
						Type: &td.InlineKeyboardButtonTypeUrl{Url: addGroupURL},
					},
				},
			},
		}
	}
	_, err = c.SendMessage(m.ChatId, msg, opts)
	return err
}

func (m *joinDMManager) deliver(_ context.Context, c *td.Client, job joinDMJob) {
	_, botUsername := botIdentity(c)
	username := strings.TrimPrefix(strings.TrimSpace(botUsername), "@")
	if username == "" {
		username = strings.TrimPrefix(strings.TrimSpace(os.Getenv("BOT_USERNAME")), "@")
	}
	if username == "" {
		return
	}

	name := "there"
	if u, err := c.GetUser(job.userID); err == nil && u != nil {
		if _, isBot := u.Type.(*td.UserTypeBot); isBot {
			return
		}
		if fn := strings.TrimSpace(u.FirstName); fn != "" {
			name = html.EscapeString(fn)
		}
	}

	group := "this private group"
	if ch, err := c.GetChat(job.chatID); err == nil && ch != nil {
		if sgType, ok := ch.Type.(*td.ChatTypeSupergroup); ok && sgType.IsChannel {
			return
		}
		if t := strings.TrimSpace(ch.Title); t != "" {
			group = html.EscapeString(t)
		}
	}

	statusLine := fmt.Sprintf("You're now part of <i>%s</i>.", group)
	if job.isRequest {
		statusLine = fmt.Sprintf("Your join request for <i>%s</i> is received.", group)
	}

	text := fmt.Sprintf(
		"✦ <b>Welcome, %s</b>\n%s\n\n"+
			"<blockquote><b>Crispy Music</b>\n"+
			"Studio-grade audio in your group voice chat. Queue, games, and instant controls in one tap.</blockquote>\n\n"+
			"Activate the bot below to verify and unlock every feature.",
		name, statusLine,
	)

	verifyURL := fmt.Sprintf("https://t.me/%s?start=verify_%d", username, job.chatID)
	addGroupURL := fmt.Sprintf("https://t.me/%s?startgroup=true", username)

	opts := &td.SendMessageOpts{
		ParseMode: "HTML",
		ReplyMarkup: &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{
					{
						Text: "▶ Activate Music Bot",
						Type: &td.InlineKeyboardButtonTypeUrl{Url: verifyURL},
					},
				},
				{
					{
						Text: "Add to Your GC",
						Type: &td.InlineKeyboardButtonTypeUrl{Url: addGroupURL},
					},
				},
			},
		},
	}

	if _, err := c.SendMessage(job.userID, text, opts); err != nil {
		slog.Debug("[JoinDM] skipped/failed DM", "chat_id", job.chatID, "user_id", job.userID, "error", err)
	}
}
