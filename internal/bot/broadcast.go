/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/codera1ex/crispy-music/internal/store"

	td "github.com/AshokShau/gotdbot"
)

var (
	broadcastCancelFlag atomic.Bool
	broadcastInProgress atomic.Bool
)

type pendingBroadcast struct {
	Token             string
	RequesterID       int64
	Audience          string // "all", "users", "groups"
	AudienceLabel     string
	ModeLabel         string
	ForwardMode       bool
	PinMode           bool
	SourceChatID      int64
	SourceMessageID   int64
	SourceReplyMarkup td.ReplyMarkup
	InlineText        string
	Targets           []int64
	GroupSet          map[int64]bool
	ExpiresAt         time.Time
}

var (
	pendingBroadcastMu  sync.Mutex
	pendingBroadcastMap = make(map[string]*pendingBroadcast)
)

func newBroadcastToken() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%x", time.Now().UnixNano()&0xffffffff)
}

func savePendingBroadcast(p *pendingBroadcast) {
	pendingBroadcastMu.Lock()
	defer pendingBroadcastMu.Unlock()

	now := time.Now()
	for k, existing := range pendingBroadcastMap {
		if now.After(existing.ExpiresAt) {
			delete(pendingBroadcastMap, k)
		}
	}
	pendingBroadcastMap[p.Token] = p
}

func getPendingBroadcast(token string) (*pendingBroadcast, bool) {
	pendingBroadcastMu.Lock()
	defer pendingBroadcastMu.Unlock()

	p, ok := pendingBroadcastMap[token]
	if !ok {
		return nil, false
	}
	if time.Now().After(p.ExpiresAt) {
		delete(pendingBroadcastMap, token)
		return nil, false
	}
	return p, true
}

func deletePendingBroadcast(token string) (*pendingBroadcast, bool) {
	pendingBroadcastMu.Lock()
	defer pendingBroadcastMu.Unlock()

	p, ok := pendingBroadcastMap[token]
	if ok {
		delete(pendingBroadcastMap, token)
	}
	return p, ok
}

func getFloodWait(err error) int {
	if err == nil {
		return 0
	}

	type retryError interface {
		GetRetryAfter() int
	}

	if re, ok := err.(retryError); ok {
		return re.GetRetryAfter()
	}

	if tdErr, ok := err.(*td.Error); ok {
		return tdErr.GetRetryAfter()
	}

	if tdErr, ok := err.(td.Error); ok {
		return tdErr.GetRetryAfter()
	}

	return 0
}

// Classify only explicit authoritative departures as such. A receipt means the
// API accepted a message; it does not establish recipient delivery or reading.
type broadcastAccounting struct {
	accepted, departed, failed, unconfirmed int
}

func (a *broadcastAccounting) observe(chatID, msgID int64, err error) {
	if err == nil {
		if msgID == 0 {
			a.unconfirmed++
		} else {
			a.accepted++
		}
		return
	}
	var departed bool
	switch e := err.(type) {
	case *td.Error:
		departed = e != nil && authoritativeDeparture(chatID, e.Code, e.Message)
	case td.Error:
		departed = authoritativeDeparture(chatID, e.Code, e.Message)
	}
	if departed {
		a.departed++
	} else {
		a.failed++
	}
}

func (a broadcastAccounting) processed() int {
	return a.accepted + a.departed + a.failed + a.unconfirmed
}

func isHTMLParseError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "parse") || strings.Contains(msg, "entities") || strings.Contains(msg, "tag")
}

func buildBroadcastGuideHTML() string {
	return "📣 <b>ʙʀᴏᴀᴅᴄᴀsᴛ ᴇɴɢɪɴᴇ</b>\n\n" +
		"Reply to any message or pass inline text directly to broadcast with confirmation preview.\n\n" +
		"<pre>✦ ᴇxᴀᴍᴘʟᴇs &amp; ꜰʟᴀɢs\n" +
		"• /broadcast (reply to any message -> all chats)\n" +
		"• /broadcast Hello everyone!\n" +
		"• /broadcast -users (private users only)\n" +
		"• /broadcast -groups (groups only)\n" +
		"• /broadcast -fwd (forward instead of copy)\n" +
		"• /broadcast -groups -pin (pin silently in groups)</pre>"
}

func buildBroadcastProgressBar(done, total, width int) string {
	if width < 4 {
		width = 10
	}
	if total <= 0 {
		return strings.Repeat("─", width)
	}
	ratio := float64(done) / float64(total)
	if ratio < 0 {
		ratio = 0
	}
	if ratio > 1 {
		ratio = 1
	}
	pos := int(ratio * float64(width-1))
	var sb strings.Builder
	for i := 0; i < width; i++ {
		switch {
		case i < pos:
			sb.WriteString("━")
		case i == pos:
			sb.WriteString("●")
		default:
			sb.WriteString("─")
		}
	}
	return sb.String()
}

func broadcastPreviewKeyboard(token string) td.ReplyMarkup {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text: "sᴇɴᴅ ɴᴏᴡ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_bcast_go:" + token)},
				},
				{
					Text: "ᴄᴀɴᴄᴇʟ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_bcast_abort:" + token)},
				},
			},
		},
	}
}

func broadcastRunningKeyboard() td.ReplyMarkup {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text: "sᴛᴏᴘ ʙʀᴏᴀᴅᴄᴀsᴛ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_bcast_stop")},
				},
			},
		},
	}
}

func cancelBroadcastHandler(c *td.Client, m *td.Message) error {
	deleteCmd(c, m)
	if !isDev(c, m) {
		_, err := SendHTML(c, m.ChatId, restrictedAccessCardHTML(), &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return err
	}

	if !broadcastInProgress.Load() {
		_, err := SendHTML(c, m.ChatId, "ℹ️ <b>ɴᴏ ᴀᴄᴛɪᴠᴇ ʙʀᴏᴀᴅᴄᴀsᴛ</b>\n\n<pre>There is no broadcast currently running.</pre>", &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return err
	}

	broadcastCancelFlag.Store(true)
	_, err := SendHTML(c, m.ChatId, "🛑 <b>sᴛᴏᴘᴘɪɴɢ ʙʀᴏᴀᴅᴄᴀsᴛ</b>\n\n<pre>The running broadcast worker will halt after the current batch.</pre>", &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           closeOnlyKeyboard(),
	})
	return err
}

func parseBroadcastCommand(rawArgs string) (audience string, forwardMode bool, pinMode bool, inlineText string) {
	audience = "all"
	fields := strings.Fields(rawArgs)
	var textParts []string

	for _, f := range fields {
		switch strings.ToLower(f) {
		case "-users", "-user":
			audience = "users"
		case "-groups", "-chat", "-chats":
			audience = "groups"
		case "-both", "-all":
			audience = "all"
		case "-fwd":
			forwardMode = true
		case "-pin":
			pinMode = true
		default:
			textParts = append(textParts, f)
		}
	}

	inlineText = strings.TrimSpace(strings.Join(textParts, " "))
	return audience, forwardMode, pinMode, inlineText
}

func broadcastHandler(c *td.Client, m *td.Message) error {
	if !isDev(c, m) {
		_, err := SendHTML(c, m.ChatId, restrictedAccessCardHTML(), &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return err
	}

	if broadcastInProgress.Load() {
		_, err := SendHTML(c, m.ChatId, "⏳ <b>ʙʀᴏᴀᴅᴄᴀsᴛ ɪɴ ᴘʀᴏɢʀᴇss</b>\n\n<pre>Another broadcast is currently active. Stop it or wait for completion before starting a new one.</pre>", &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           sudoPanelBackKeyboard(),
		})
		return err
	}

	audience, forwardMode, pinMode, inlineText := parseBroadcastCommand(Args(m))

	var reply *td.Message
	if m.ReplyToMessageID() != 0 {
		r, err := m.GetRepliedMessage(c)
		if err == nil && r != nil {
			reply = r
		}
	}

	if reply == nil && inlineText == "" {
		deleteCmd(c, m)
		_, err := SendHTML(c, m.ChatId, buildBroadcastGuideHTML(), &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           sudoPanelBackKeyboard(),
		})
		return err
	}

	var botID int64
	if c != nil && c.Me() != nil {
		botID = c.Me().Id
	}
	rawChats, chatsErr := store.Instance.GetAllChats()
	rawUsers, usersErr := store.Instance.GetAllUsers()
	if !store.Instance.DirectoryAvailable() || chatsErr != nil || usersErr != nil {
		// Do not mistake a failed directory lookup for an empty/valid audience.
		_, err := SendHTML(c, m.ChatId, "Audience database unavailable or incomplete; nothing was sent.", nil)
		return err
	}
	chats := store.FilterUniqueGroupIDs(rawChats, botID)
	users := store.FilterUniqueUserIDs(rawUsers, botID)

	groupSet := make(map[int64]bool, len(chats))
	for _, id := range chats {
		if id != 0 {
			groupSet[id] = true
		}
	}

	seen := make(map[int64]bool)
	var targets []int64
	addTarget := func(id int64) {
		if id == 0 || seen[id] {
			return
		}
		seen[id] = true
		targets = append(targets, id)
	}

	var audienceLabel string
	switch audience {
	case "users":
		audienceLabel = "ᴜsᴇʀs ᴏɴʟʏ"
		for _, id := range users {
			addTarget(id)
		}
	case "groups":
		audienceLabel = "ɢʀᴏᴜᴘs ᴏɴʟʏ"
		for _, id := range chats {
			addTarget(id)
		}
	default:
		audienceLabel = "ᴀʟʟ ᴄʜᴀᴛs"
		for _, id := range chats {
			addTarget(id)
		}
		for _, id := range users {
			addTarget(id)
		}
	}

	if len(targets) == 0 {
		_, err := SendHTML(c, m.ChatId, "ℹ️ <b>ɴᴏ ʀᴇᴄɪᴘɪᴇɴᴛs ꜰᴏᴜɴᴅ</b>\n\n<pre>There are zero stored targets matching the selected audience.</pre>", &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return err
	}

	modeLabel := "ᴄᴏᴘʏ"
	sourceDesc := "Replied message (preserving media &amp; layout)"
	if reply != nil {
		if forwardMode {
			modeLabel = "ꜰᴏʀᴡᴀʀᴅ"
			sourceDesc = "Replied message (forwarded with original attribution)"
		}
	} else {
		modeLabel = "ɪɴʟɪɴᴇ ᴛᴇxᴛ"
		previewSnippet := html.EscapeString(truncate(inlineText, 120))
		sourceDesc = fmt.Sprintf("<code>%s</code>", previewSnippet)
	}

	pinLabel := "ᴏꜰꜰ"
	if pinMode {
		pinLabel = "ᴏɴ (ɢʀᴏᴜᴘs)"
	}

	token := newBroadcastToken()
	pending := &pendingBroadcast{
		Token:         token,
		RequesterID:   m.SenderID(),
		Audience:      audience,
		AudienceLabel: audienceLabel,
		ModeLabel:     modeLabel,
		ForwardMode:   reply != nil && forwardMode,
		PinMode:       pinMode,
		InlineText:    inlineText,
		Targets:       targets,
		GroupSet:      groupSet,
		ExpiresAt:     time.Now().Add(10 * time.Minute),
	}
	if reply != nil {
		pending.SourceChatID = reply.ChatId
		pending.SourceMessageID = reply.Id
		pending.SourceReplyMarkup = reply.ReplyMarkup
	}
	savePendingBroadcast(pending)

	previewHTML := fmt.Sprintf(
		"📣 <b>ʙʀᴏᴀᴅᴄᴀsᴛ ᴘʀᴇᴠɪᴇᴡ</b>\n\n"+
			"<pre>✦ ᴀᴜᴅɪᴇɴᴄᴇ :- %s\n"+
			"✦ ʀᴇᴄɪᴘɪᴇɴᴛs :- %d\n"+
			"✦ ᴍᴏᴅᴇ :- %s\n"+
			"✦ ᴘɪɴ :- %s\n"+
			"✦ ᴘᴀʏʟᴏᴀᴅ :- %s</pre>\n\n"+
			"Confirm below to start delivery, or cancel.",
		audienceLabel,
		len(targets),
		modeLabel,
		pinLabel,
		sourceDesc,
	)

	_, err := SendHTML(c, m.ChatId, previewHTML, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           broadcastPreviewKeyboard(token),
	})
	return err
}

func executeBroadcastWorker(c *td.Client, chatID, messageID int64, p *pendingBroadcast) {
	defer broadcastInProgress.Store(false)

	total := len(p.Targets)
	var accounting broadcastAccounting
	startedAt := time.Now()
	lastEdit := startedAt
	stopped := false

	renderProgress := func(done int) string {
		bar := buildBroadcastProgressBar(done, total, 10)
		pct := 0
		if total > 0 {
			pct = (done * 100) / total
		}
		return fmt.Sprintf(
			"🚀 <b>ʙʀᴏᴀᴅᴄᴀsᴛ ɪɴ ᴘʀᴏɢʀᴇss</b>\n\n"+
				"<pre>%s %d%%\n"+
				"✦ ᴘʀᴏᴄᴇssᴇᴅ :- %d / %d\n"+
				"✦ Accepted by API :- %d\n"+
				"✦ Other outcomes :- %d</pre>",
			bar, pct, done, total, accounting.accepted, accounting.departed+accounting.failed+accounting.unconfirmed,
		)
	}

	for _, targetID := range p.Targets {
		if broadcastCancelFlag.Load() {
			stopped = true
			break
		}

		var sentMsgID int64
		var errSend error
		attempted := false

		for attempt := 0; attempt < 3; attempt++ {
			if broadcastCancelFlag.Load() {
				stopped = true
				break
			}

			attempted = true
			sentMsgID, errSend = sendBroadcastPayload(c, targetID, p)
			if errSend == nil {
				break
			}

			waitSec := getFloodWait(errSend)
			if waitSec > 0 && attempt < 2 {
				sleepRemaining := time.Duration(waitSec+1) * time.Second
				deadline := time.Now().Add(sleepRemaining)
				for time.Now().Before(deadline) {
					if broadcastCancelFlag.Load() {
						stopped = true
						break
					}
					time.Sleep(250 * time.Millisecond)
				}
				if stopped {
					break
				}
				continue
			}
			break
		}

		if !attempted {
			break
		}

		accounting.observe(targetID, sentMsgID, errSend)
		if stopped {
			break
		}
		if errSend == nil {
			if p.PinMode && p.GroupSet[targetID] && sentMsgID != 0 {
				_ = c.PinChatMessage(targetID, sentMsgID, &td.PinChatMessageOpts{
					DisableNotification: true,
				})
			}
		}

		if time.Since(lastEdit) >= 3*time.Second {
			_, _ = c.EditMessageText(chatID, messageID, renderProgress(accounting.processed()), &td.EditMessageTextOpts{
				ParseMode:             "HTML",
				DisableWebPagePreview: true,
				ReplyMarkup:           broadcastRunningKeyboard(),
			})
			lastEdit = time.Now()
		}

		time.Sleep(45 * time.Millisecond)
	}

	elapsed := time.Since(startedAt).Round(time.Second)
	statusHeading := "✅ <b>ʙʀᴏᴀᴅᴄᴀsᴛ ᴄᴏᴍᴘʟᴇᴛᴇᴅ</b>"
	if stopped {
		statusHeading = "🛑 <b>ʙʀᴏᴀᴅᴄᴀsᴛ sᴛᴏᴘᴘᴇᴅ</b>"
	}

	summaryHTML := fmt.Sprintf(
		"%s\n\n"+
			"<pre>✦ ᴀᴜᴅɪᴇɴᴄᴇ :- %s\n"+
			"✦ ᴛᴏᴛᴀʟ :- %d\n"+
			"✦ Accepted by API :- %d\n"+
			"✦ Confirmed departure :- %d\n"+
			"✦ Other failed :- %d\n"+
			"✦ No receipt :- %d\n"+
			"✦ Not attempted :- %d\n"+
			"✦ ᴅᴜʀᴀᴛɪᴏɴ :- %s</pre>",
		statusHeading,
		p.AudienceLabel,
		total,
		accounting.accepted,
		accounting.departed,
		accounting.failed,
		accounting.unconfirmed,
		total-accounting.processed(),
		elapsed.String(),
	)

	_, _ = c.EditMessageText(chatID, messageID, summaryHTML, &td.EditMessageTextOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           sudoPanelBackKeyboard(),
	})
}

func sendBroadcastPayload(c *td.Client, targetChatID int64, p *pendingBroadcast) (int64, error) {
	if p.SourceChatID != 0 && p.SourceMessageID != 0 {
		if p.ForwardMode {
			fwd, err := c.ForwardMessages(targetChatID, p.SourceChatID, []int64{p.SourceMessageID}, nil)
			if err != nil {
				return 0, err
			}
			if fwd != nil && len(fwd.Messages) > 0 && fwd.Messages[0].Id != 0 {
				return fwd.Messages[0].Id, nil
			}
			return 0, nil
		}

		var opts *td.CopyMessageOpts
		if p.SourceReplyMarkup != nil {
			opts = &td.CopyMessageOpts{ReplyMarkup: p.SourceReplyMarkup}
		}
		copied, err := c.CopyMessage(targetChatID, p.SourceChatID, p.SourceMessageID, opts)
		if err != nil {
			return 0, err
		}
		if copied != nil {
			return copied.Id, nil
		}
		return 0, nil
	}

	msg, err := SendHTML(c, targetChatID, p.InlineText, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	})
	if err != nil && isHTMLParseError(err) {
		msg, err = SendHTML(c, targetChatID, p.InlineText, &td.SendMessageOpts{
			DisableWebPagePreview: true,
		})
	}
	if err != nil {
		return 0, err
	}
	if msg != nil {
		return msg.Id, nil
	}
	return 0, nil
}
