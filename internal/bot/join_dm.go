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

const (
	joinDMEmojiTimer = `<tg-emoji emoji-id="5936170807716745162">⏱️</tg-emoji>`
	joinDMEmojiAlert = `<tg-emoji emoji-id="5316554554735607106">⚠️</tg-emoji>`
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

func buildJoinDMCard(brand, name, group string, isRequest bool) string {
	statusLine := fmt.Sprintf("You're now part of <b><i>%s</i></b>.", group)
	if isRequest {
		statusLine = fmt.Sprintf("Your join request for <b><i>%s</i></b> is received.", group)
	}

	preBody := fmt.Sprintf(
		"%s\n"+
			"────────────────────────\n"+
			"🎧 Studio-grade VC audio\n"+
			"⚡ Zero-lag queue & web player\n"+
			"🎮 Built-in group games",
		strings.ToUpper(brand),
	)

	return fmt.Sprintf(
		"%s <b>ᴡᴇʟᴄᴏᴍᴇ, <i>%s</i></b>\n"+
			"%s\n\n"+
			"<pre>%s</pre>\n\n"+
			"%s <i>Tap Activate Now below to verify &amp; unlock every feature.</i>",
		joinDMEmojiTimer,
		name,
		statusLine,
		preBody,
		joinDMEmojiAlert,
	)
}

func buildVerifySuccessCard(brand string) string {
	preBody := "QUICK START\n" +
		"────────────────────────\n" +
		"/play   - Stream music in VC\n" +
		"/player - Open live Web Player\n" +
		"/help   - Explore music & games"

	return fmt.Sprintf(
		"%s <b>ᴀᴄᴄᴇss ᴀᴄᴛɪᴠᴀᴛᴇᴅ</b>\n"+
			"You're verified for <b>%s</b>.\n\n"+
			"<pre>%s</pre>\n\n"+
			"<i>Head back to your GC and drop your first track.</i>",
		joinDMEmojiTimer,
		brand,
		preBody,
	)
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

	botName, botUsername := botIdentity(c)
	brand := html.EscapeString(strings.TrimSpace(botName))
	if brand == "" {
		brand = "Crispy Music"
	}

	msg := buildVerifySuccessCard(brand)
	opts := &td.SendMessageOpts{ParseMode: "HTML"}
	username := strings.TrimPrefix(strings.TrimSpace(botUsername), "@")
	if username != "" {
		opts.ReplyMarkup = &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{
					{
						Text: "➕ Add to Your GC",
						Type: &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?startgroup=true", username)},
					},
					{
						Text: "🎧 Commands",
						Type: &td.InlineKeyboardButtonTypeUrl{Url: fmt.Sprintf("https://t.me/%s?start=help", username)},
					},
				},
			},
		}
	}
	_, err = c.SendMessage(m.ChatId, msg, opts)
	return err
}

func (m *joinDMManager) deliver(_ context.Context, c *td.Client, job joinDMJob) {
	botName, botUsername := botIdentity(c)
	username := strings.TrimPrefix(strings.TrimSpace(botUsername), "@")
	if username == "" {
		username = strings.TrimPrefix(strings.TrimSpace(os.Getenv("BOT_USERNAME")), "@")
	}
	if username == "" {
		return
	}

	brand := html.EscapeString(strings.TrimSpace(botName))
	if brand == "" {
		brand = "Crispy Music"
	}

	name := "Listener"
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

	text := buildJoinDMCard(brand, name, group, job.isRequest)
	verifyURL := fmt.Sprintf("https://t.me/%s?start=verify_%d", username, job.chatID)
	addGroupURL := fmt.Sprintf("https://t.me/%s?startgroup=true", username)

	opts := &td.SendMessageOpts{
		ParseMode: "HTML",
		ReplyMarkup: &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{
					{
						Text: "⚡ Activate Now",
						Type: &td.InlineKeyboardButtonTypeUrl{Url: verifyURL},
					},
				},
				{
					{
						Text: "➕ Add to Your GC",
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
