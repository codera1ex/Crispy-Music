/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"fmt"
	"html"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"

	td "github.com/AshokShau/gotdbot"
)

const (
	adminBannerFile     = "admin_bg.png"
	adminCmdsPerPage    = 4
	maxAdminCaptionRoom = 10
)

var adminCommandDocs = []helpCommandItem{
	{Usage: "/admin", Desc: "Open the interactive owner & sudo command center."},
	{Usage: "/stats", Desc: "Inspect live Go memory, CPU, goroutines, and database counts."},
	{Usage: "/av", Desc: "List active voice rooms, playing tracks, and queue lengths."},
	{Usage: "/logger [on|off]", Desc: "Toggle playback event logging to the configured log chat."},
	{Usage: "/fsub [@channel | on | off]", Desc: "Configure or toggle lightweight Force-Sub channel gate."},
	{Usage: "/broadcast [-users|-groups] [-fwd] [-pin]", Desc: "Deliver messages with confirmation preview and live progress."},
	{Usage: "/addsudo [reply | id | @user]", Desc: "Grant persistent sudo privileges (Owner only)."},
	{Usage: "/rmsudo [reply | id | @user]", Desc: "Revoke persistent sudo privileges (Owner only)."},
	{Usage: "/sudolist", Desc: "View the owner and all configured or added sudoers."},
}

func editAdminCard(c *td.Client, chatID, messageID int64, textHTML string, markup td.ReplyMarkup) error {
	_, capErr := c.EditMessageCaption(chatID, messageID, textHTML, &td.EditMessageCaptionOpts{
		ParseMode:   "HTML",
		ReplyMarkup: markup,
	})
	if capErr == nil || strings.Contains(strings.ToLower(capErr.Error()), "not modified") {
		return nil
	}

	_, textErr := c.EditMessageText(chatID, messageID, textHTML, &td.EditMessageTextOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	if textErr != nil && strings.Contains(strings.ToLower(textErr.Error()), "not modified") {
		return nil
	}
	return textErr
}

func queryAdminEntityCounts(c *td.Client) (users []int64, chats []int64) {
	if store.Instance == nil {
		return nil, nil
	}
	var botID int64
	if c != nil && c.Me() != nil {
		botID = c.Me().Id
	}
	rawChats, err := store.Instance.GetAllChats()
	if err != nil {
		slog.Warn("[AdminStats] Failed to fetch groups", "error", err)
	} else {
		chats = store.FilterUniqueGroupIDs(rawChats, botID)
	}
	rawUsers, err := store.Instance.GetAllUsers()
	if err != nil {
		slog.Warn("[AdminStats] Failed to fetch users", "error", err)
	} else {
		users = store.FilterUniqueUserIDs(rawUsers, botID)
	}
	return users, chats
}

func buildAdminHomeCard(c *td.Client) (string, td.ReplyMarkup) {
	botName, _ := botIdentity(c)
	users, chats := queryAdminEntityCounts(c)
	activeRooms := len(room.ChatCache.GetActiveChats())
	uptime := getFormattedDuration(time.Since(startTime))
	loggerOn := false
	fsubCfg := store.ForceSubSettings{Enabled: false}
	if store.Instance != nil {
		loggerOn = store.Instance.GetLoggerStatus()
		fsubCfg = store.Instance.GetForceSubSettings()
	}

	loggerText := "ᴏꜰꜰ"
	loggerBtn := "ʟᴏɢɢᴇʀ : ᴏꜰꜰ"
	if config.LoggerId == 0 {
		loggerText = "ᴜɴsᴇᴛ"
	} else if loggerOn {
		loggerText = "ᴏɴ"
		loggerBtn = "ʟᴏɢɢᴇʀ : ᴏɴ"
	}

	fsubText := "ᴏꜰꜰ"
	fsubBtn := "ꜰᴏʀᴄᴇ-sᴜʙ : ᴏꜰꜰ"
	if fsubCfg.Enabled {
		fsubBtn = "ꜰᴏʀᴄᴇ-sᴜʙ : ᴏɴ"
		target := strings.TrimSpace(fsubCfg.Channel)
		if target == "" {
			target = defaultForceSubTarget()
		}
		if target != "" {
			fsubText = fmt.Sprintf("ᴏɴ (%s)", html.EscapeString(target))
		} else {
			fsubText = "ᴏɴ"
		}
	}

	caption := fmt.Sprintf(
		"👑 <b>%s · ᴀᴅᴍɪɴ ᴄᴇɴᴛᴇʀ</b>\n\n"+
			"<blockquote>✦ <b>ᴜᴘᴛɪᴍᴇ :-</b> <code>%s</code>\n"+
			"✦ <b>ᴀᴄᴛɪᴠᴇ ʀᴏᴏᴍs :-</b> <code>%d</code>\n"+
			"✦ <b>ʀᴇɢɪsᴛᴇʀᴇᴅ ᴜsᴇʀs :-</b> <code>%d</code>\n"+
			"✦ <b>ʀᴇɢɪsᴛᴇʀᴇᴅ ɢʀᴏᴜᴘs :-</b> <code>%d</code>\n"+
			"✦ <b>ᴏᴡɴᴇʀ &amp; sᴜᴅᴏᴇʀs :-</b> <code>%d</code>\n"+
			"✦ <b>ʟᴏɢɢᴇʀ sᴛᴀᴛᴇ :-</b> <code>%s</code>\n"+
			"✦ <b>ꜰᴏʀᴄᴇ-sᴜʙ :-</b> <code>%s</code></blockquote>\n\n"+
			"Select a control module below.",
		botName,
		uptime,
		activeRooms,
		len(users),
		len(chats),
		totalDevCount(),
		loggerText,
		fsubText,
	)

	kb := &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text: "sʏsᴛᴇᴍ sᴛᴀᴛs",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_stats")},
				},
				{
					Text: "ᴀᴄᴛɪᴠᴇ ʀᴏᴏᴍs",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_rooms")},
				},
			},
			{
				{
					Text: "sᴜᴅᴏ ᴍᴀɴᴀɢᴇʀ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_sudo")},
				},
				{
					Text: "ʙʀᴏᴀᴅᴄᴀsᴛ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_bcast_help")},
				},
			},
			{
				{
					Text: loggerBtn,
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_logger")},
				},
				{
					Text: fsubBtn,
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_fsub")},
				},
			},
			{
				{
					Text: "ᴍᴀɪɴᴛᴇɴᴀɴᴄᴇ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_maint")},
				},
				{
					Text: "ᴄᴍᴅ ɢᴜɪᴅᴇ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_cmds:p1")},
				},
			},
			{
				{
					Text: "ʀᴇꜰʀᴇsʜ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_home")},
				},
				{
					Text: "ᴄʟᴏsᴇ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
				},
			},
		},
	}
	return caption, kb
}

func buildSystemStatsHTML(c *td.Client) string {
	botName, _ := botIdentity(c)
	stats := gatherAppStats()
	users, chats := queryAdminEntityCounts(c)
	activeChats := room.ChatCache.GetActiveChats()

	queuedTotal := 0
	for _, cid := range activeChats {
		queuedTotal += room.ChatCache.GetQueueLength(cid)
	}

	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	allocMem := humanBytes(ms.Alloc)
	sysMem := humanBytes(ms.Sys)

	return fmt.Sprintf(
		"📊 <b>%s · sʏsᴛᴇᴍ sᴛᴀᴛs</b>\n\n"+
			"<blockquote><b>✦ ɢᴏ ʀᴜɴᴛɪᴍᴇ &amp; ʜᴀʀᴅᴡᴀʀᴇ</b>\n"+
			"• <b>ᴍᴇᴍᴏʀʏ (ᴀʟʟᴏᴄ / sʏs) :-</b> <code>%s / %s</code>\n"+
			"• <b>ɢᴏʀᴏᴜᴛɪɴᴇs :-</b> <code>%d</code>\n"+
			"• <b>ᴄᴘᴜ :-</b> <code>%s (%d cores)</code>\n"+
			"• <b>sʏsᴛᴇᴍ ʀᴀᴍ :-</b> <code>%s / %s</code>\n"+
			"• <b>ᴅɪsᴋ :-</b> <code>%s / %s</code>\n"+
			"• <b>ᴜᴘᴛɪᴍᴇ :-</b> <code>%s</code>\n\n"+
			"<b>✦ ᴅᴀᴛᴀʙᴀsᴇ &amp; sᴛʀᴇᴀᴍs</b>\n"+
			"• <b>ᴅʙ ᴜsᴇʀs :-</b> <code>%d</code>\n"+
			"• <b>ᴅʙ ɢʀᴏᴜᴘs :-</b> <code>%d</code>\n"+
			"• <b>ᴀᴄᴛɪᴠᴇ sᴛʀᴇᴀᴍs :-</b> <code>%d</code>\n"+
			"• <b>ǫᴜᴇᴜᴇᴅ ᴛʀᴀᴄᴋs :-</b> <code>%d</code></blockquote>",
		botName,
		allocMem, sysMem,
		stats.Goroutines,
		stats.SystemCPU, stats.CPUCores,
		stats.SystemMemUsed, stats.SystemMemTotal,
		stats.DiskUsed, stats.DiskTotal,
		stats.Uptime,
		len(users),
		len(chats),
		len(activeChats),
		queuedTotal,
	)
}

func adminBackCloseKeyboard(refreshData string) td.ReplyMarkup {
	var rows [][]td.InlineKeyboardButton
	if refreshData != "" {
		rows = append(rows, []td.InlineKeyboardButton{
			{
				Text: "ʀᴇꜰʀᴇsʜ",
				Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte(refreshData)},
			},
		})
	}
	rows = append(rows, []td.InlineKeyboardButton{
		{
			Text: "ʙᴀᴄᴋ",
			Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_home")},
		},
		{
			Text: "ᴄʟᴏsᴇ",
			Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
		},
	})
	return &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

func buildActiveRoomsHTML(c *td.Client) (string, int) {
	activeChats := room.ChatCache.GetActiveChats()
	total := len(activeChats)

	if total == 0 {
		return "🎧 <b>ᴀᴄᴛɪᴠᴇ ᴠᴏɪᴄᴇ ʀᴏᴏᴍs</b>\n\n" +
			"<blockquote>🔇 No voice rooms are currently active.</blockquote>", 0
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🎧 <b>ᴀᴄᴛɪᴠᴇ ᴠᴏɪᴄᴇ ʀᴏᴏᴍs (%d)</b>\n\n<blockquote>", total))

	limit := total
	if limit > maxAdminCaptionRoom {
		limit = maxAdminCaptionRoom
	}

	shown := 0
	for i := 0; i < limit; i++ {
		cid := activeChats[i]
		qLen := room.ChatCache.GetQueueLength(cid)
		track := room.ChatCache.GetPlayingTrack(cid)
		statusLabel := "ᴘʟᴀʏɪɴɢ"
		if web.Manager.GetRoomStateData(c, cid).Playback.Status == "paused" {
			statusLabel = "ᴘᴀᴜsᴇᴅ"
		}

		trackLine := "Idle"
		if track != nil {
			title := html.EscapeString(truncate(track.Name, 30))
			dur := utils.SecToMin(track.Duration)
			trackLine = fmt.Sprintf("%s (<code>%s</code>)", title, dur)
		}

		entry := fmt.Sprintf("<b>%d.</b> <code>%d</code> · <code>%s</code> · q:<code>%d</code>\n└ %s\n",
			i+1, cid, statusLabel, qLen, trackLine)

		if sb.Len()+len(entry)+48 > 940 {
			break
		}
		sb.WriteString(entry)
		shown++
	}

	if total > shown {
		sb.WriteString(fmt.Sprintf("\n...and %d more active rooms.", total-shown))
	}
	sb.WriteString("</blockquote>")
	return sb.String(), total
}

func adminRoomsKeyboard(activeCount int) td.ReplyMarkup {
	var rows [][]td.InlineKeyboardButton
	if activeCount > 0 {
		rows = append(rows, []td.InlineKeyboardButton{
			{
				Text: "sᴛᴏᴘ ᴀʟʟ ʀᴏᴏᴍs",
				Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_rooms_stopall")},
			},
			{
				Text: "ʀᴇꜰʀᴇsʜ",
				Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_rooms")},
			},
		})
	} else {
		rows = append(rows, []td.InlineKeyboardButton{
			{
				Text: "ʀᴇꜰʀᴇsʜ",
				Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_rooms")},
			},
		})
	}
	rows = append(rows, []td.InlineKeyboardButton{
		{
			Text: "ʙᴀᴄᴋ",
			Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_home")},
		},
		{
			Text: "ᴄʟᴏsᴇ",
			Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
		},
	})
	return &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

type cacheScanResult struct {
	TempFiles  int
	TempBytes  int64
	ThumbFiles int
	ThumbBytes int64
	Removed    int
	FreedBytes int64
}

func scanDownloadCache(clean bool) cacheScanResult {
	var res cacheScanResult
	root := config.DownloadsDir
	if root == "" {
		return res
	}

	thumbsDir := filepath.Clean(filepath.Join(root, "thumbs"))
	cutoff := time.Now().Add(-2 * time.Minute)

	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d == nil || d.IsDir() {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			return nil
		}

		cleanPath := filepath.Clean(path)
		if cleanPath == thumbsDir || strings.HasPrefix(cleanPath, thumbsDir+string(filepath.Separator)) {
			res.ThumbFiles++
			res.ThumbBytes += info.Size()
			return nil
		}

		if clean && info.ModTime().Before(cutoff) {
			if rmErr := os.Remove(cleanPath); rmErr == nil {
				res.Removed++
				res.FreedBytes += info.Size()
				return nil
			}
		}

		res.TempFiles++
		res.TempBytes += info.Size()
		return nil
	})

	if clean {
		// Clean empty subdirectories outside thumbs/ without deleting downloads root itself.
		if entries, err := os.ReadDir(root); err == nil {
			for _, entry := range entries {
				if !entry.IsDir() || strings.EqualFold(entry.Name(), "thumbs") {
					continue
				}
				subPath := filepath.Join(root, entry.Name())
				if subEntries, readErr := os.ReadDir(subPath); readErr == nil && len(subEntries) == 0 {
					_ = os.Remove(subPath)
				}
			}
		}
		runtime.GC()
	}

	return res
}

func formatMB(bytes int64) string {
	return fmt.Sprintf("%.2f MB", float64(bytes)/(1024*1024))
}

func buildMaintenanceCard(cleaned bool, res cacheScanResult) (string, td.ReplyMarkup) {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)

	header := "🧹 <b>ᴄᴀᴄʜᴇ &amp; ᴍᴀɪɴᴛᴇɴᴀɴᴄᴇ</b>"
	statusLine := "Scan temporary downloads and trigger Go memory cleanup safely. Thumbnail cache in <code>thumbs/</code> is preserved."
	if cleaned {
		header = "✅ <b>ᴄᴀᴄʜᴇ ᴄʟᴇᴀɴᴇᴅ</b>"
		statusLine = fmt.Sprintf(
			"Removed <code>%d</code> stale temp files (<code>%s</code> freed) and triggered <code>runtime.GC()</code>.",
			res.Removed, formatMB(res.FreedBytes),
		)
	}

	caption := fmt.Sprintf(
		"%s\n\n"+
			"<blockquote>✦ <b>ᴛᴇᴍᴘ ᴍᴇᴅɪᴀ :-</b> <code>%d files (%s)</code>\n"+
			"✦ <b>ᴛʜᴜᴍʙɴᴀɪʟs :-</b> <code>%d files (%s)</code>\n"+
			"✦ <b>ʀᴜɴᴛɪᴍᴇ ʜᴇᴀᴘ :-</b> <code>%s</code>\n"+
			"✦ <b>ɢᴏʀᴏᴜᴛɪɴᴇs :-</b> <code>%d</code></blockquote>\n\n"+
			"%s",
		header,
		res.TempFiles, formatMB(res.TempBytes),
		res.ThumbFiles, formatMB(res.ThumbBytes),
		humanBytes(ms.HeapAlloc),
		runtime.NumGoroutine(),
		statusLine,
	)

	kb := &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text: "ᴄʟᴇᴀɴ ᴄᴀᴄʜᴇ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_maint_clean")},
				},
				{
					Text: "ʀᴇꜰʀᴇsʜ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_maint")},
				},
			},
			{
				{
					Text: "ʙᴀᴄᴋ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_home")},
				},
				{
					Text: "ᴄʟᴏsᴇ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
				},
			},
		},
	}
	return caption, kb
}

func buildAdminCmdsCard(page int) (string, td.ReplyMarkup) {
	total := len(adminCommandDocs)
	totalPages := (total + adminCmdsPerPage - 1) / adminCmdsPerPage
	if totalPages < 1 {
		totalPages = 1
	}
	if page < 1 {
		page = 1
	}
	if page > totalPages {
		page = totalPages
	}

	start := (page - 1) * adminCmdsPerPage
	end := start + adminCmdsPerPage
	if end > total {
		end = total
	}

	items := make([]helpCommandItem, 0, end-start)
	for _, item := range adminCommandDocs[start:end] {
		items = append(items, helpCommandItem{Usage: item.Usage, Desc: item.Desc})
	}
	caption := formatHelpTreePanel(
		"📚",
		fmt.Sprintf("Owner & Sudo Commands (%d/%d)", page, totalPages),
		"Restricted administrative and diagnostic commands.",
		items,
	)

	var rows [][]td.InlineKeyboardButton
	if totalPages > 1 {
		prevPage := page - 1
		if prevPage < 1 {
			prevPage = totalPages
		}
		nextPage := page + 1
		if nextPage > totalPages {
			nextPage = 1
		}
		rows = append(rows, []td.InlineKeyboardButton{
			{
				Text: "‹ ᴘʀᴇᴠ",
				Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte(fmt.Sprintf("admin_cmds:p%d", prevPage))},
			},
			{
				Text: fmt.Sprintf("%d/%d", page, totalPages),
				Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_noop")},
			},
			{
				Text: "ɴᴇxᴛ ›",
				Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte(fmt.Sprintf("admin_cmds:p%d", nextPage))},
			},
		})
	}
	rows = append(rows, []td.InlineKeyboardButton{
		{
			Text: "ʙᴀᴄᴋ",
			Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_home")},
		},
		{
			Text: "ᴄʟᴏsᴇ",
			Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
		},
	})

	return caption, &td.ReplyMarkupInlineKeyboard{Rows: rows}
}

func resolveAdminBannerFile() string {
	candidates := []string{
		adminBannerFile,
		"admin_bg.png.png",
		"admin_bg.jpg",
		"admin_bg.jpeg",
		"admin_bg.webp",
	}
	for _, name := range candidates {
		path := filepath.Join(bannersDir, name)
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			return ensureSingleAnimatedBanner(name)
		}
	}
	return ""
}

func resolveAdminWebAppURL() string {
	if raw := strings.TrimSpace(config.AdminWebAppURL); raw != "" {
		return strings.TrimRight(raw, "/")
	}
	if raw := strings.TrimSpace(config.WebAppURL); raw != "" {
		return strings.TrimRight(raw, "/") + "/admin"
	}
	return ""
}

func adminPanelHandler(c *td.Client, m *td.Message) error {
	if m == nil {
		return nil
	}
	senderID := m.SenderID()
	if senderID == 0 && m.IsPrivate() {
		senderID = m.ChatId
	}
	role, ok := web.ResolveAdminRole(senderID)
	if !ok {
		return nil
	}
	deleteCmd(c, m)

	roleLabel := "Sudo"
	if role == web.AdminRoleOwner {
		roleLabel = "Owner"
	}

	adminURL := resolveAdminWebAppURL()
	text := fmt.Sprintf(
		"🛡️ <b>Admin Control Center</b>\n"+
			"✦ <b>Role:</b> <code>%s</code>\n"+
			"✦ <b>Mode:</b> <code>Read-Only (Phase 1)</code>",
		roleLabel,
	)

	var markup td.ReplyMarkup
	if adminURL != "" {
		markup = &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{
					{
						Text:  "Open Admin Panel",
						Type:  &td.InlineKeyboardButtonTypeWebApp{Url: adminURL},
						Style: td.ButtonStylePrimary{},
					},
				},
			},
		}
	} else {
		text += "\n\n⚠️ <code>ADMIN_WEBAPP_URL</code> is not configured."
	}

	_, err := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           markup,
	})
	return err
}

func adminCallbackHandler(c *td.Client, cb *td.UpdateNewCallbackQuery) error {
	data := cb.DataString()
	if !isDevUserID(cb.SenderUserId) {
		_ = cb.Answer(c, "Owner & sudo developer access only.", &td.CallbackAnswerOpts{ShowAlert: true})
		return nil
	}

	if data == "admin_noop" {
		_ = cb.Answer(c, "", nil)
		return nil
	}

	if strings.HasPrefix(data, "admin_bcast_go:") {
		token := strings.TrimPrefix(data, "admin_bcast_go:")
		p, ok := getPendingBroadcast(token)
		if !ok {
			_ = cb.Answer(c, "Broadcast preview expired. Run /broadcast again.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if p.RequesterID != cb.SenderUserId {
			_ = cb.Answer(c, "Only the initiating developer can confirm this broadcast.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if !broadcastInProgress.CompareAndSwap(false, true) {
			_ = cb.Answer(c, "Another broadcast is already in progress.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}

		deletePendingBroadcast(token)
		broadcastCancelFlag.Store(false)
		_ = cb.Answer(c, "Broadcast started.", nil)

		initialHTML := fmt.Sprintf(
			"🚀 <b>ʙʀᴏᴀᴅᴄᴀsᴛ ɪɴ ᴘʀᴏɢʀᴇss</b>\n\n"+
				"<blockquote><code>%s</code> <code>0%%</code>\n\n"+
				"✦ <b>ᴘʀᴏᴄᴇssᴇᴅ :-</b> <code>0 / %d</code>\n"+
				"✦ <b>ᴅᴇʟɪᴠᴇʀᴇᴅ :-</b> <code>0</code>\n"+
				"✦ <b>ʙʟᴏᴄᴋᴇᴅ / ꜰᴀɪʟᴇᴅ :-</b> <code>0</code></blockquote>",
			buildBroadcastProgressBar(0, len(p.Targets), 10),
			len(p.Targets),
		)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, initialHTML, broadcastRunningKeyboard())
		go executeBroadcastWorker(c, cb.ChatId, cb.MessageId, p)
		return nil
	}

	if strings.HasPrefix(data, "admin_bcast_abort:") {
		token := strings.TrimPrefix(data, "admin_bcast_abort:")
		p, ok := getPendingBroadcast(token)
		if !ok {
			_ = cb.Answer(c, "Broadcast preview already expired.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		if p.RequesterID != cb.SenderUserId {
			_ = cb.Answer(c, "Only the initiating developer can cancel this broadcast.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		deletePendingBroadcast(token)
		_ = cb.Answer(c, "Broadcast cancelled.", nil)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId,
			"❎ <b>ʙʀᴏᴀᴅᴄᴀsᴛ ᴄᴀɴᴄᴇʟʟᴇᴅ</b>\n\n<blockquote>Delivery was aborted before sending any messages.</blockquote>",
			sudoPanelBackKeyboard(),
		)
		return nil
	}

	if data == "admin_bcast_stop" {
		if !broadcastInProgress.Load() {
			_ = cb.Answer(c, "No broadcast is running.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		broadcastCancelFlag.Store(true)
		_ = cb.Answer(c, "Stopping broadcast...", nil)
		return nil
	}

	switch {
	case data == "admin_home":
		_ = cb.Answer(c, "Admin Center", nil)
		caption, kb := buildAdminHomeCard(c)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, caption, kb)

	case data == "admin_stats":
		_ = cb.Answer(c, "System Stats", nil)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, buildSystemStatsHTML(c), adminBackCloseKeyboard("admin_stats"))

	case data == "admin_rooms":
		_ = cb.Answer(c, "Active Rooms", nil)
		caption, count := buildActiveRoomsHTML(c)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, caption, adminRoomsKeyboard(count))

	case data == "admin_rooms_stopall":
		activeChats := room.ChatCache.GetActiveChats()
		if len(activeChats) == 0 {
			_ = cb.Answer(c, "No active rooms to stop.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		_ = cb.Answer(c, "Confirm Stop All", nil)
		warnHTML := fmt.Sprintf(
			"⚠️ <b>ᴄᴏɴꜰɪʀᴍ sᴛᴏᴘ ᴀʟʟ ʀᴏᴏᴍs</b>\n\n"+
				"<blockquote>This will immediately terminate playback and clear queues across all <code>%d</code> active voice rooms.</blockquote>",
			len(activeChats),
		)
		confirmKB := &td.ReplyMarkupInlineKeyboard{
			Rows: [][]td.InlineKeyboardButton{
				{
					{
						Text: "ᴄᴏɴꜰɪʀᴍ sᴛᴏᴘ ᴀʟʟ",
						Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_rooms_stopall_go")},
					},
					{
						Text: "ᴄᴀɴᴄᴇʟ",
						Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_rooms")},
					},
				},
			},
		}
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, warnHTML, confirmKB)

	case data == "admin_rooms_stopall_go":
		activeChats := room.ChatCache.GetActiveChats()
		stopped := 0
		for _, cid := range activeChats {
			web.StopPlayback(c, cid)
			stopped++
		}
		_ = cb.Answer(c, fmt.Sprintf("Stopped %d room(s).", stopped), nil)
		doneHTML := fmt.Sprintf(
			"⏹ <b>ᴀʟʟ ʀᴏᴏᴍs sᴛᴏᴘᴘᴇᴅ</b>\n\n"+
				"<blockquote>Terminated playback in <code>%d</code> active voice room(s).</blockquote>",
			stopped,
		)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, doneHTML, adminBackCloseKeyboard(""))

	case data == "admin_sudo":
		_ = cb.Answer(c, "Sudo Manager", nil)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, buildSudoManagerHTML(c, true), adminBackCloseKeyboard("admin_sudo"))

	case data == "admin_bcast_help":
		_ = cb.Answer(c, "Broadcast Guide", nil)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, buildBroadcastGuideHTML(), adminBackCloseKeyboard(""))

	case data == "admin_logger":
		if config.LoggerId == 0 {
			_ = cb.Answer(c, "Set LOGGER_ID in environment configuration first.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}
		nextState := !store.Instance.GetLoggerStatus()
		_ = store.Instance.SetLoggerStatus(nextState)
		if nextState {
			_ = cb.Answer(c, "Logger Enabled", nil)
		} else {
			_ = cb.Answer(c, "Logger Disabled", nil)
		}
		caption, kb := buildAdminHomeCard(c)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, caption, kb)

	case data == "admin_fsub":
		_ = cb.Answer(c, "Force-Sub Settings", nil)
		cfg := store.Instance.GetForceSubSettings()
		caption, kb := buildForceSubAdminCard(c, cfg, "")
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, caption, kb)

	case data == "admin_fsub_toggle":
		cfg := store.Instance.GetForceSubSettings()
		notice := ""
		if cfg.Enabled {
			cfg.Enabled = false
			if err := store.Instance.SetForceSubSettings(cfg); err != nil {
				_ = cb.Answer(c, "Failed to update Force-Sub.", &td.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
			_ = cb.Answer(c, "Force-Sub Disabled", nil)
			notice = "✅ Force-Sub is now <code>ᴏꜰꜰ</code>."
		} else {
			target := strings.TrimSpace(cfg.Channel)
			if target == "" {
				target = defaultForceSubTarget()
			}
			if target == "" {
				_ = cb.Answer(c, "Set a channel first with /fsub @channel", &td.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
			resolved, err := resolveForceSubTarget(c, target)
			if err != nil {
				_ = cb.Answer(c, "Unable to resolve Force-Sub channel.", &td.CallbackAnswerOpts{ShowAlert: true})
				notice = fmt.Sprintf("⚠️ %s", html.EscapeString(err.Error()))
				caption, kb := buildForceSubAdminCard(c, cfg, notice)
				_ = editAdminCard(c, cb.ChatId, cb.MessageId, caption, kb)
				return nil
			}
			resolved.Enabled = true
			cfg = resolved
			if err := store.Instance.SetForceSubSettings(cfg); err != nil {
				_ = cb.Answer(c, "Failed to save Force-Sub config.", &td.CallbackAnswerOpts{ShowAlert: true})
				return nil
			}
			_ = cb.Answer(c, "Force-Sub Enabled", nil)
			notice = "✅ Force-Sub is now <code>ᴏɴ</code>."
		}
		caption, kb := buildForceSubAdminCard(c, cfg, notice)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, caption, kb)

	case data == "admin_maint":
		_ = cb.Answer(c, "Maintenance", nil)
		res := scanDownloadCache(false)
		caption, kb := buildMaintenanceCard(false, res)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, caption, kb)

	case data == "admin_maint_clean":
		res := scanDownloadCache(true)
		_ = cb.Answer(c, fmt.Sprintf("Cleaned %d files (%s)", res.Removed, formatMB(res.FreedBytes)), nil)
		caption, kb := buildMaintenanceCard(true, res)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, caption, kb)

	case data == "admin_cmds" || strings.HasPrefix(data, "admin_cmds:p"):
		page := 1
		if strings.HasPrefix(data, "admin_cmds:p") {
			if p, err := strconv.Atoi(strings.TrimPrefix(data, "admin_cmds:p")); err == nil && p > 0 {
				page = p
			}
		}
		_ = cb.Answer(c, fmt.Sprintf("Page %d", page), nil)
		caption, kb := buildAdminCmdsCard(page)
		_ = editAdminCard(c, cb.ChatId, cb.MessageId, caption, kb)

	default:
		_ = cb.Answer(c, "", nil)
	}

	return nil
}
