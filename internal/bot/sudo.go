/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/codera1ex/crispy-music/internal/config"

	td "github.com/AshokShau/gotdbot"
)

var sudoStorePath = filepath.Join("data", "sudoers.json")

type sudoStoreData struct {
	Sudoers []int64 `json:"sudoers"`
}

var (
	sudoMu         sync.RWMutex
	runtimeSudoSet = make(map[int64]struct{})
)

func init() {
	loadSudoersFromDisk()
}

func loadSudoersFromDisk() {
	sudoMu.Lock()
	defer sudoMu.Unlock()

	raw, err := os.ReadFile(sudoStorePath)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Printf("[sudo] failed to read %s: %v", sudoStorePath, err)
		}
		return
	}

	var data sudoStoreData
	if err := json.Unmarshal(raw, &data); err != nil {
		log.Printf("[sudo] failed to parse %s: %v", sudoStorePath, err)
		return
	}

	loaded := make(map[int64]struct{}, len(data.Sudoers))
	for _, id := range data.Sudoers {
		if id > 0 {
			loaded[id] = struct{}{}
		}
	}
	runtimeSudoSet = loaded
}

func saveSudoersLocked() error {
	dir := filepath.Dir(sudoStorePath)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	list := make([]int64, 0, len(runtimeSudoSet))
	for id := range runtimeSudoSet {
		if id > 0 {
			list = append(list, id)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })

	payload, err := json.MarshalIndent(sudoStoreData{Sudoers: list}, "", "  ")
	if err != nil {
		return err
	}

	tmpFile, err := os.CreateTemp(dir, "sudoers-*.json.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()

	if _, err := tmpFile.Write(payload); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}

	if err := os.Rename(tmpPath, sudoStorePath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func isOwnerUserID(userID int64) bool {
	return config.OwnerId != 0 && userID == config.OwnerId
}

func isOwner(_ *td.Client, m *td.Message) bool {
	if m == nil {
		return false
	}
	return isOwnerUserID(m.SenderID())
}

func isEnvLockedDev(userID int64) bool {
	if userID <= 0 || isOwnerUserID(userID) {
		return false
	}
	for _, dev := range config.DEVS {
		if dev == userID {
			return true
		}
	}
	return false
}

func isRuntimeSudo(userID int64) bool {
	if userID <= 0 {
		return false
	}
	sudoMu.RLock()
	_, ok := runtimeSudoSet[userID]
	sudoMu.RUnlock()
	return ok
}

func isDevUserID(userID int64) bool {
	if userID <= 0 {
		return false
	}
	return isOwnerUserID(userID) || isEnvLockedDev(userID) || isRuntimeSudo(userID)
}

func sudoListEntries() (envDevs []int64, dbSudos []int64) {
	seen := make(map[int64]struct{})
	if config.OwnerId != 0 {
		seen[config.OwnerId] = struct{}{}
	}

	for _, id := range config.DEVS {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		envDevs = append(envDevs, id)
	}
	sort.Slice(envDevs, func(i, j int) bool { return envDevs[i] < envDevs[j] })

	sudoMu.RLock()
	for id := range runtimeSudoSet {
		if id <= 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		dbSudos = append(dbSudos, id)
	}
	sudoMu.RUnlock()
	sort.Slice(dbSudos, func(i, j int) bool { return dbSudos[i] < dbSudos[j] })
	return envDevs, dbSudos
}

func totalDevCount() int {
	envDevs, dbSudos := sudoListEntries()
	count := len(envDevs) + len(dbSudos)
	if config.OwnerId != 0 {
		count++
	}
	return count
}

func ownerOnlyCardHTML() string {
	return "⛔ <b>ᴏᴡɴᴇʀ ᴏɴʟʏ</b>\n\n" +
		"<blockquote>This command is restricted strictly to the configured bot owner.</blockquote>"
}

func restrictedAccessCardHTML() string {
	return "⛔ <b>ʀᴇsᴛʀɪᴄᴛᴇᴅ ᴀᴄᴄᴇss</b>\n\n" +
		"<blockquote>This panel is restricted to the bot owner and authorized sudo developers.</blockquote>"
}

func addSudoHandler(c *td.Client, m *td.Message) error {
	deleteCmd(c, m)
	if !isOwner(c, m) {
		_, err := c.SendMessage(m.ChatId, ownerOnlyCardHTML(), &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return err
	}

	targetID, targetName, err := resolveTargetUserAllowSelf(c, m)
	if err != nil {
		text := "🛡️ <b>ᴀᴅᴅ sᴜᴅᴏᴇʀ</b>\n\n" +
			"<blockquote>Reply to a user or provide a user ID, mention, or username to grant sudo access.\n\n" +
			"✦ <code>/addsudo 123456789</code>\n" +
			"✦ <code>/addsudo @username</code></blockquote>"
		_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return sendErr
	}

	targetMention := formatUserMention(targetID, targetName)
	actorMention := formatUserMention(m.SenderID(), resolveUserDisplayName(c, m.SenderID()))

	if isOwnerUserID(targetID) {
		text := fmt.Sprintf(
			"👑 <b>ᴏᴡɴᴇʀ ᴘʀɪᴠɪʟᴇɢᴇs</b>\n\n"+
				"<blockquote>%s is already the configured bot owner and holds full system access.</blockquote>",
			targetMention,
		)
		_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return sendErr
	}

	if isEnvLockedDev(targetID) {
		text := fmt.Sprintf(
			"🛡️ <b>ᴀʟʀᴇᴀᴅʏ sᴜᴅᴏ</b>\n\n"+
				"<blockquote>✦ <b>ᴜsᴇʀ :-</b> %s\n"+
				"✦ <b>ɪᴅ :-</b> <code>%d</code>\n"+
				"✦ <b>sᴏᴜʀᴄᴇ :-</b> <code>[ENV]</code>\n\n"+
				"This user is already configured as a permanent sudo developer.</blockquote>",
			targetMention, targetID,
		)
		_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return sendErr
	}

	sudoMu.Lock()
	_, already := runtimeSudoSet[targetID]
	if !already {
		runtimeSudoSet[targetID] = struct{}{}
		err = saveSudoersLocked()
		if err != nil {
			delete(runtimeSudoSet, targetID)
		}
	}
	sudoMu.Unlock()

	if already {
		text := fmt.Sprintf(
			"🛡️ <b>ᴀʟʀᴇᴀᴅʏ sᴜᴅᴏ</b>\n\n"+
				"<blockquote>✦ <b>ᴜsᴇʀ :-</b> %s\n"+
				"✦ <b>ɪᴅ :-</b> <code>%d</code>\n"+
				"✦ <b>sᴏᴜʀᴄᴇ :-</b> <code>[DB/ADDED]</code>\n\n"+
				"This user already has sudo access.</blockquote>",
			targetMention, targetID,
		)
		_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return sendErr
	}

	if err != nil {
		text := fmt.Sprintf(
			"⚠️ <b>sᴜᴅᴏ sᴀᴠᴇ ꜰᴀɪʟᴇᴅ</b>\n\n"+
				"<blockquote>Could not persist sudoer to <code>%s</code>.</blockquote>",
			sudoStorePath,
		)
		_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return sendErr
	}

	text := fmt.Sprintf(
		"✅ <b>sᴜᴅᴏ ɢʀᴀɴᴛᴇᴅ</b>\n\n"+
			"<blockquote>✦ <b>ᴜsᴇʀ :-</b> %s\n"+
			"✦ <b>ɪᴅ :-</b> <code>%d</code>\n"+
			"✦ <b>sᴏᴜʀᴄᴇ :-</b> <code>[DB/ADDED]</code>\n"+
			"✦ <b>ɢʀᴀɴᴛᴇᴅ ʙʏ :-</b> %s\n\n"+
			"User now has access to admin telemetry, room controls, and broadcast tools.</blockquote>",
		targetMention, targetID, actorMention,
	)
	_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           closeOnlyKeyboard(),
	})
	return sendErr
}

func rmSudoHandler(c *td.Client, m *td.Message) error {
	deleteCmd(c, m)
	if !isOwner(c, m) {
		_, err := c.SendMessage(m.ChatId, ownerOnlyCardHTML(), &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return err
	}

	targetID, targetName, err := resolveTargetUserAllowSelf(c, m)
	if err != nil {
		text := "🛡️ <b>ʀᴇᴍᴏᴠᴇ sᴜᴅᴏᴇʀ</b>\n\n" +
			"<blockquote>Reply to a user or provide a user ID, mention, or username to revoke sudo access.\n\n" +
			"✦ <code>/rmsudo 123456789</code>\n" +
			"✦ <code>/delsudo @username</code></blockquote>"
		_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return sendErr
	}

	targetMention := formatUserMention(targetID, targetName)
	actorMention := formatUserMention(m.SenderID(), resolveUserDisplayName(c, m.SenderID()))

	if isOwnerUserID(targetID) {
		text := fmt.Sprintf(
			"🔒 <b>ᴘʀᴏᴛᴇᴄᴛᴇᴅ ᴀᴄᴄᴏᴜɴᴛ</b>\n\n"+
				"<blockquote>%s is the configured bot owner and cannot be removed from sudo access.</blockquote>",
			targetMention,
		)
		_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return sendErr
	}

	if isEnvLockedDev(targetID) {
		text := fmt.Sprintf(
			"🔒 <b>ᴇɴᴠ-ʟᴏᴄᴋᴇᴅ sᴜᴅᴏᴇʀ</b>\n\n"+
				"<blockquote>✦ <b>ᴜsᴇʀ :-</b> %s\n"+
				"✦ <b>ɪᴅ :-</b> <code>%d</code>\n"+
				"✦ <b>sᴏᴜʀᴄᴇ :-</b> <code>[ENV]</code>\n\n"+
				"Remove this ID from <code>DEVS</code> in environment configuration to revoke access.</blockquote>",
			targetMention, targetID,
		)
		_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return sendErr
	}

	sudoMu.Lock()
	_, exists := runtimeSudoSet[targetID]
	if exists {
		delete(runtimeSudoSet, targetID)
		err = saveSudoersLocked()
		if err != nil {
			runtimeSudoSet[targetID] = struct{}{}
		}
	}
	sudoMu.Unlock()

	if !exists {
		text := fmt.Sprintf(
			"ℹ️ <b>ɴᴏᴛ ɪɴ sᴜᴅᴏ ʟɪsᴛ</b>\n\n"+
				"<blockquote>%s (<code>%d</code>) is not currently a sudo user.</blockquote>",
			targetMention, targetID,
		)
		_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return sendErr
	}

	if err != nil {
		text := fmt.Sprintf(
			"⚠️ <b>sᴜᴅᴏ sᴀᴠᴇ ꜰᴀɪʟᴇᴅ</b>\n\n"+
				"<blockquote>Could not update <code>%s</code> while removing %s.</blockquote>",
			sudoStorePath, targetMention,
		)
		_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return sendErr
	}

	text := fmt.Sprintf(
		"🗑️ <b>sᴜᴅᴏ ʀᴇᴠᴏᴋᴇᴅ</b>\n\n"+
			"<blockquote>✦ <b>ᴜsᴇʀ :-</b> %s\n"+
			"✦ <b>ɪᴅ :-</b> <code>%d</code>\n"+
			"✦ <b>ʀᴇᴠᴏᴋᴇᴅ ʙʏ :-</b> %s\n\n"+
			"Sudo privileges have been removed.</blockquote>",
		targetMention, targetID, actorMention,
	)
	_, sendErr := c.SendMessage(m.ChatId, text, &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           closeOnlyKeyboard(),
	})
	return sendErr
}

func buildSudoManagerHTML(c *td.Client, includeUsage bool) string {
	envDevs, dbSudos := sudoListEntries()

	var sb strings.Builder
	sb.WriteString("🛡️ <b>sᴜᴅᴏ ᴀɴᴅ ᴏᴡɴᴇʀ ʀᴏsᴛᴇʀ</b>\n\n")
	sb.WriteString("<blockquote>")

	if config.OwnerId != 0 {
		ownerName := resolveUserDisplayName(c, config.OwnerId)
		sb.WriteString(fmt.Sprintf("👑 <b>ᴏᴡɴᴇʀ :-</b> %s · <code>%d</code>\n", formatUserMention(config.OwnerId, ownerName), config.OwnerId))
	} else {
		sb.WriteString("👑 <b>ᴏᴡɴᴇʀ :-</b> Not configured\n")
	}

	if len(envDevs) == 0 && len(dbSudos) == 0 {
		sb.WriteString("\nNo additional sudoers configured.")
	} else {
		totalSudos := len(envDevs) + len(dbSudos)
		sb.WriteString(fmt.Sprintf("\n✦ <b>sᴜᴅᴏᴇʀs (%d) :-</b>\n", totalSudos))
		type rosterEntry struct {
			id  int64
			tag string
		}
		all := make([]rosterEntry, 0, totalSudos)
		for _, id := range envDevs {
			all = append(all, rosterEntry{id: id, tag: "[ENV]"})
		}
		for _, id := range dbSudos {
			all = append(all, rosterEntry{id: id, tag: "[DB/ADDED]"})
		}
		maxShow := len(all)
		if includeUsage && maxShow > 10 {
			maxShow = 10
		}
		for i := 0; i < maxShow; i++ {
			name := resolveUserDisplayName(c, all[i].id)
			sb.WriteString(fmt.Sprintf("<b>%d.</b> %s · <code>%s</code>\n", i+1, formatUserMention(all[i].id, name), all[i].tag))
		}
		if len(all) > maxShow {
			sb.WriteString(fmt.Sprintf("...and %d more sudoers.\n", len(all)-maxShow))
		}
	}
	sb.WriteString("</blockquote>")

	if includeUsage {
		sb.WriteString("\n\n<blockquote><b>✦ ǫᴜɪᴄᴋ ᴄᴏᴍᴍᴀɴᴅs</b>\n")
		sb.WriteString("• <code>/addsudo [reply | id | @user]</code>\n")
		sb.WriteString("• <code>/rmsudo [reply | id | @user]</code></blockquote>")
	}

	return strings.TrimSpace(sb.String())
}

func sudoPanelBackKeyboard() td.ReplyMarkup {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text: "ᴀᴅᴍɪɴ ᴘᴀɴᴇʟ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("admin_home")},
				},
				{
					Text: "ᴄʟᴏsᴇ",
					Type: &td.InlineKeyboardButtonTypeCallback{Data: []byte("play_close")},
				},
			},
		},
	}
}

func sudoListHandler(c *td.Client, m *td.Message) error {
	deleteCmd(c, m)
	if !isDev(c, m) {
		_, err := c.SendMessage(m.ChatId, restrictedAccessCardHTML(), &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           closeOnlyKeyboard(),
		})
		return err
	}

	_, err := c.SendMessage(m.ChatId, buildSudoManagerHTML(c, false), &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
		ReplyMarkup:           sudoPanelBackKeyboard(),
	})
	return err
}
