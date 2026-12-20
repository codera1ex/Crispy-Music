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
		"<pre>This command is restricted strictly to the configured bot owner.</pre>"
}

func restrictedAccessCardHTML() string {
	return "⛔ <b>ʀᴇsᴛʀɪᴄᴛᴇᴅ ᴀᴄᴄᴇss</b>\n\n" +
		"<pre>This panel is restricted to the bot owner and authorized sudo developers.</pre>"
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
			"<pre>Reply to a user or provide a user ID, mention, or username to grant sudo access.\n" +
			"✦ /addsudo 123456789\n" +
			"✦ /addsudo @username</pre>"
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
				"<pre>%s is already the configured bot owner and holds full system access.</pre>",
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
				"<pre>✦ ᴜsᴇʀ :- %s\n"+
				"✦ ɪᴅ :- %d\n"+
				"✦ sᴏᴜʀᴄᴇ :- [ENV]\n"+
				"This user is already configured as a permanent sudo developer.</pre>",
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
				"<pre>✦ ᴜsᴇʀ :- %s\n"+
				"✦ ɪᴅ :- %d\n"+
				"✦ sᴏᴜʀᴄᴇ :- [DB/ADDED]\n"+
				"This user already has sudo access.</pre>",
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
				"<pre>Could not persist sudoer to %s.</pre>",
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
			"<pre>✦ ᴜsᴇʀ :- %s\n"+
			"✦ ɪᴅ :- %d\n"+
			"✦ sᴏᴜʀᴄᴇ :- [DB/ADDED]\n"+
			"✦ ɢʀᴀɴᴛᴇᴅ ʙʏ :- %s\n"+
			"User now has access to admin telemetry, room controls, and broadcast tools.</pre>",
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
			"<pre>Reply to a user or provide a user ID, mention, or username to revoke sudo access.\n" +
			"✦ /rmsudo 123456789\n" +
			"✦ /delsudo @username</pre>"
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
				"<pre>%s is the configured bot owner and cannot be removed from sudo access.</pre>",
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
				"<pre>✦ ᴜsᴇʀ :- %s\n"+
				"✦ ɪᴅ :- %d\n"+
				"✦ sᴏᴜʀᴄᴇ :- [ENV]\n"+
				"Remove this ID from DEVS in environment configuration to revoke access.</pre>",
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
				"<pre>%s (%d) is not currently a sudo user.</pre>",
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
				"<pre>Could not update %s while removing %s.</pre>",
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
			"<pre>✦ ᴜsᴇʀ :- %s\n"+
			"✦ ɪᴅ :- %d\n"+
			"✦ ʀᴇᴠᴏᴋᴇᴅ ʙʏ :- %s\n"+
			"Sudo privileges have been removed.</pre>",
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
	sb.WriteString("<pre>")

	if config.OwnerId != 0 {
		ownerName := resolveUserDisplayName(c, config.OwnerId)
		sb.WriteString(fmt.Sprintf("👑 ᴏᴡɴᴇʀ :- %s · %d\n", formatUserMention(config.OwnerId, ownerName), config.OwnerId))
	} else {
		sb.WriteString("👑 ᴏᴡɴᴇʀ :- Not configured\n")
	}

	if len(envDevs) == 0 && len(dbSudos) == 0 {
		sb.WriteString("\nNo additional sudoers configured.")
	} else {
		totalSudos := len(envDevs) + len(dbSudos)
		sb.WriteString(fmt.Sprintf("\n✦ sᴜᴅᴏᴇʀs (%d) :-\n", totalSudos))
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
			sb.WriteString(fmt.Sprintf("%d. %s · %s\n", i+1, formatUserMention(all[i].id, name), all[i].tag))
		}
		if len(all) > maxShow {
			sb.WriteString(fmt.Sprintf("...and %d more sudoers.\n", len(all)-maxShow))
		}
	}
	sb.WriteString("</pre>")

	if includeUsage {
		sb.WriteString("\n\n<pre>✦ ǫᴜɪᴄᴋ ᴄᴏᴍᴍᴀɴᴅs\n")
		sb.WriteString("• /addsudo [reply | id | @user]\n")
		sb.WriteString("• /rmsudo [reply | id | @user]</pre>")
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
