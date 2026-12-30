/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"context"
	"errors"
	"fmt"
	"github.com/codera1ex/crispy-music/internal/assistant"
	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/session"
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/stream"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	td "github.com/AshokShau/gotdbot"
)

const downloadingCardHTML = "📥 <b>Preparing your track...</b>\n\n" +
	"<pre>Progress : Fetching...\n" +
	"Speed    : --\n" +
	"Eta      : --:--\n" +
	"Elapsed  : 0s</pre>"

func formatBytesRate(bps float64) string {
	switch {
	case bps >= 1024*1024:
		return fmt.Sprintf("%.2f MB/s", bps/(1024*1024))
	case bps >= 1024:
		return fmt.Sprintf("%.2f KB/s", bps/1024)
	default:
		return fmt.Sprintf("%.0f B/s", bps)
	}
}

func formatBytesSize(b int64) string {
	switch {
	case b >= 1024*1024:
		return fmt.Sprintf("%.2f MB", float64(b)/(1024*1024))
	case b >= 1024:
		return fmt.Sprintf("%.1f KB", float64(b)/1024)
	default:
		return fmt.Sprintf("%d B", b)
	}
}

func activeTrackFileSize(since time.Time) int64 {
	entries, err := os.ReadDir("downloads")
	if err != nil {
		return 0
	}
	var bestSize int64
	var bestMod time.Time
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if info, statErr := os.Stat(filepath.Join("downloads", e.Name())); statErr == nil {
			if info.ModTime().After(since.Add(-2*time.Second)) && info.ModTime().After(bestMod) {
				bestMod = info.ModTime()
				bestSize = info.Size()
			}
		}
	}
	return bestSize
}

func startDownloadProgress(c *td.Client, updater *td.Message, trackID string) func() {
	if c == nil || updater == nil || updater.Id == 0 {
		return func() {}
	}
	done := make(chan struct{})
	start := time.Now()
	go func() {
		ticker := time.NewTicker(1000 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				elapsed := time.Since(start)
				elapsedSec := int(elapsed.Seconds())
				size := activeTrackFileSize(start)
				progText := "Fetching..."
				speedText := "--"
				if size > 0 && elapsed.Seconds() > 0 {
					progText = formatBytesSize(size)
					speedText = formatBytesRate(float64(size) / elapsed.Seconds())
				}
				text := fmt.Sprintf("📥 <b>Preparing your track...</b>\n\n<pre>Progress : %s\nSpeed    : %s\nEta      : --:--\nElapsed  : %ds</pre>", progText, speedText, elapsedSec)
				_, _ = EditHTML(updater, c, text, &td.EditMessageTextOpts{ParseMode: "HTML"})
			}
		}
	}()
	stopped := false
	return func() {
		if !stopped {
			stopped = true
			close(done)
		}
	}
}

func replyOrEditHTML(c *td.Client, m, updater *td.Message, text string, markup td.ReplyMarkup) (*td.Message, error) {
	if updater != nil && updater.Id != 0 {
		edited, err := EditHTML(updater, c, text, &td.EditMessageTextOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
		if edited != nil {
			return edited, err
		}
		return updater, err
	}
	if m != nil && c != nil {
		return ReplyHTML(m, c, text, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           markup,
		})
	}
	return nil, nil
}

func playHandler(c *td.Client, m *td.Message) error {
	if !playMode(c, m) {
		return td.EndGroups
	}

	return finishCommand(func() error { return handlePlay(c, m, false) }, func() { deleteCmd(c, m) })
}

func fPlayHandler(c *td.Client, m *td.Message) error {
	if !adminModeWithDelete(c, m, false) {
		return td.EndGroups
	}

	return finishCommand(func() error { return handlePlay(c, m, true) }, func() { deleteCmd(c, m) })
}

func handlePlay(c *td.Client, m *td.Message, force bool) error {
	chatID := m.ChatId

	isReply := m.ReplyToMessageID() != 0
	args := Args(m)
	rMsg := m
	var err error
	if isReply {
		rMsg, err = getRepliedMessage(c, m)
		if err != nil {
			_, err = ReplyHTML(m, c, "⚠ <b>Invalid Reply</b> · Unable to read the replied message.", replyOpts)
			return err
		}
	}
	url := getUrl(rMsg)
	if isReply && args == "" && url == "" {
		args = rMsg.Text()
	}

	input := coalesce(url, args)

	if strings.HasPrefix(input, "tgpl_") {
		playlist, err := store.Instance.GetPlaylist(input)
		if err != nil {
			_, err = ReplyHTML(m, c, "✕ <b>Playlist Not Found</b> · Check the playlist ID and try again.", replyOpts)
			return err
		}

		tracks := store.ConvertSongsToTracks(playlist.Songs)
		if len(tracks) == 0 {
			_, err = ReplyHTML(m, c, "✕ <b>Empty Playlist</b> · Add tracks before starting playback.", replyOpts)
			return err
		}

		updater, err := ReplyHTML(m, c, "🔎 <b>Loading playlist…</b>", replyOpts)
		if err != nil {
			c.Logger.Warn("failed to send message", "error", err)
			return td.EndGroups
		}

		return handleMultipleTracks(c, m, updater, tracks, chatID, force)
	}

	if match := utils.TelegramMessageRegex.FindStringSubmatch(input); match != nil {
		rMsg, err = utils.GetMessage(c, input)
		if err != nil {
			c.Logger.Warn("failed to parse message", "error", err.Error())
			_, err = ReplyHTML(m, c, "✕ <b>Invalid Link</b> · Unable to resolve that Telegram message link.", replyOpts)
			return err
		}
	}

	if isValid := isValidMedia(rMsg); isValid {
		isReply = true
	}

	if url == "" && args == "" && (!isReply || !isValidMedia(rMsg)) {
		if !force && !isReply && !m.IsPrivate() && m.SenderID() > 0 && !room.ChatCache.IsActive(chatID) {
			if _, adminErr := room.GetUserAdmin(c, chatID, m.SenderID(), false); adminErr == nil {
				tracks := getProfileTracks(c, m.SenderID())
				if len(tracks) > 0 && !room.ChatCache.IsActive(chatID) {
					updater, sendErr := ReplyHTML(m, c, "🔎 <b>Loading profile tracks…</b>", replyOpts)
					if sendErr != nil {
						return sendErr
					}
					return handleMultipleTracks(c, m, updater, tracks, chatID, false)
				}
			}
		}
		_ = sendPlayGuideCard(c, m)
		return td.EndGroups
	}

	var updater *td.Message

	if isReply && isValidMedia(rMsg) {
		return handleMedia(c, m, updater, rMsg, chatID, force)
	}

	wrapper := stream.NewDlWrapper(input)
	if url != "" {
		if !wrapper.IsValid() {
			_, _ = replyOrEditHTML(
				c, m, updater,
				"✕ <b>Unsupported Link</b>\n"+
					"────────────────────\n"+
					"<b>Supported:</b> <code>YouTube</code> · <code>Spotify</code> · <code>JioSaavn</code> · <code>Apple Music</code>",
				utils.SupportKeyboard(),
			)
			return td.EndGroups
		}

		trackInfo, err := wrapper.GetInfo()
		if err != nil {
			c.Logger.Warnf("play: failed to fetch track info chat_id=%d: %v", chatID, err)
			_, _ = replyOrEditHTML(c, m, updater, "⚠ <b>Lookup Failed</b> · Could not retrieve track details. Try again.", nil)
			return td.EndGroups
		}

		if len(trackInfo.Results) == 0 {
			_, _ = replyOrEditHTML(c, m, updater, "✕ <b>No Tracks Found</b> · Try another link or search query.", nil)
			return td.EndGroups
		}

		return handleUrl(c, m, updater, trackInfo, chatID, force)
	}

	return handleTextSearch(c, m, updater, wrapper, chatID, force)
}

func handleMedia(c *td.Client, m *td.Message, updater *td.Message, dlMsg *td.Message, chatId int64, force bool) error {
	file, fileName := getFile(dlMsg)
	if file == nil {
		_, err := replyOrEditHTML(c, m, updater, "✕ <b>No Playable Media</b> · Reply to an audio or video file.", nil)
		return err
	}

	if file.Size > config.MaxFileSize {
		_, err := replyOrEditHTML(c, m, updater, fmt.Sprintf("⚠ <b>File Too Large</b> · Limit is <code>%d MB</code>.", config.MaxFileSize/(1024*1024)), nil)
		if err != nil {
			c.Logger.Warn("Edit message failed", "error", err)
		}
		return nil
	}

	fileId := dlMsg.RemoteFileID()
	if _track := room.ChatCache.GetTrackIfExists(chatId, fileId); _track != nil {
		_, err := replyOrEditHTML(c, m, updater, "▸ <b>Already Queued</b> · This track is already in the room.", nil)
		return err
	}

	dur := dlMsg.RemoteDuration()
	var linkURL string
	link, err := dlMsg.GetLink(c)
	if err != nil {
		c.Logger.Warn("Failed to get file link", "error", err)
	} else if link != nil {
		linkURL = link.Link
	}

	var thumbnail *td.Thumbnail
	var mini *td.Minithumbnail
	var artist string
	switch media := dlMsg.Content.(type) {
	case *td.MessageAudio:
		if media.Audio != nil {
			thumbnail, mini = media.Audio.AlbumCoverThumbnail, media.Audio.AlbumCoverMinithumbnail
			artist = media.Audio.Performer
			if strings.TrimSpace(fileName) == "" {
				fileName = media.Audio.FileName
			}
		}
	case *td.MessageVideo:
		if media.Video != nil {
			thumbnail, mini = media.Video.Thumbnail, media.Video.Minithumbnail
		}
	case *td.MessageVideoNote:
		if media.VideoNote != nil {
			thumbnail, mini = media.VideoNote.Thumbnail, media.VideoNote.Minithumbnail
		}
	case *td.MessageDocument:
		if media.Document != nil {
			thumbnail, mini = media.Document.Thumbnail, media.Document.Minithumbnail
		}
	}

	saveCache := utils.PlayerCache{
		URL: linkURL, Name: fileName, User: firstName(c, m), TrackID: fileId,
		Duration: dur, Platform: utils.Telegram, Channel: artist, Thumbnail: web.TelegramThumbnail(thumbnail, mini),
	}
	recordTrackRequester(chatId, saveCache.TrackID, m.SenderID())

	if proceed, prepErr := web.PrepareGroupCommandPlay(c, updater, chatId, saveCache.Name); !proceed || prepErr != nil {
		if prepErr != nil {
			_, replyErr := replyOrEditHTML(c, m, updater, formatPlayPreparationError(prepErr), nil)
			return replyErr
		}
		return nil
	}

	if queued, err := enqueueTrack(c, updater, chatId, &saveCache, force); queued {
		if errors.Is(err, session.ErrVCCleanupPending) {
			_, err = replyOrEditHTML(c, m, updater, formatPlayPreparationError(err), nil)
		}
		return err
	}

	updater, _ = replyOrEditHTML(c, m, updater, downloadingCardHTML, nil)
	stopProg1 := startDownloadProgress(c, updater, fileId)
	filePath, err := stream.DlCachedTrack(&saveCache, c, dlMsg)
	stopProg1()
	if err != nil {
		c.Logger.Errorf("play: Telegram media download failed chat_id=%d file_id=%s: %v", chatId, fileId, err)
		if advErr := web.AdvanceFailedEntry(c, chatId, &saveCache); advErr != nil {
			slog.Warn("[Playback] Unable to advance failed track", "chat_id", chatId, "error", advErr)
		}
		_, err = replyOrEditHTML(c, m, updater, "⚠ <b>Download Failed</b> · Please try again later.", nil)
		return err
	}

	if dur == 0 {
		dur = utils.GetMediaDuration(filePath)
		saveCache.Duration = dur
	}

	saveCache.FilePath = filePath

	return startResolvedPlayback(c, m, updater, chatId, &saveCache, force)
}

func extractSearchQueryFromCommand(text string) string {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "/") {
		return trimmed
	}
	idx := strings.IndexAny(trimmed, " \t\r\n")
	if idx < 0 {
		return ""
	}
	return strings.TrimSpace(trimmed[idx+1:])
}

func handleTextSearch(c *td.Client, m *td.Message, updater *td.Message, wrapper *stream.DlWrapper, chatId int64, force bool) error {
	rawQuery := extractSearchQueryFromCommand(m.Text())

	if stream.IsMoodPlaylistQuery(rawQuery) {
		tMood := time.Now()
		moodTracks, moodErr := stream.SearchMoodPlaylist(context.Background(), rawQuery, 9, int(config.SongDurationLimit))
		slog.Info("[PlaybackTiming]", "chat_id", chatId, "search_ms", time.Since(tMood).Milliseconds(), "source", "mood_playlist", "tracks", len(moodTracks))
		if moodErr == nil && len(moodTracks) >= 2 {
			var nextPrepared []*utils.PlayerCache
			for _, tr := range moodTracks[1:] {
				platform := tr.Platform
				if platform == "" {
					platform = utils.YouTube
				}
				nextPrepared = append(nextPrepared, &utils.PlayerCache{
					Name: tr.Title, TrackID: tr.Id, Duration: tr.Duration,
					Thumbnail: tr.Thumbnail, User: utils.AutoPlay, Platform: platform,
					URL: tr.Url, Channel: tr.Channel, Views: tr.Views,
				})
			}
			return handleSingleTrack(c, m, updater, moodTracks[0], "", chatId, force, func(gen uint64) {
				web.SetMoodSequenceIfPlaying(c, chatId, moodTracks[0].Id, gen, nextPrepared)
			})
		}
	}

	if store.Instance != nil && rawQuery != "" {
		if rec, qErr := store.Instance.GetQueryTrackMapping(context.Background(), rawQuery); qErr == nil && rec != nil && rec.FileID != "" {
			platform := rec.Platform
			if platform == "" {
				platform = utils.YouTube
			}
			song := utils.GetUrlTrack{
				Id:        rec.FileID,
				Title:     rec.Title,
				Channel:   rec.Artist,
				Duration:  rec.DurationSec,
				Thumbnail: rec.Thumbnail,
				Platform:  platform,
				Url:       "https://www.youtube.com/watch?v=" + rec.FileID,
			}
			slog.Info("[PlaybackTiming]", "chat_id", chatId, "search_ms", 0, "source", "query_index", "track_id", song.Id)
			if _track := room.ChatCache.GetTrackIfExists(chatId, song.Id); _track != nil {
				_, err := replyOrEditHTML(c, m, updater, "▸ <b>Already Queued</b> · This track is already in the room.", nil)
				return err
			}
			return handleSingleTrack(c, m, updater, song, "", chatId, force)
		}
	}

	tSearch := time.Now()
	searchResult, err := wrapper.Search()
	slog.Info("[PlaybackTiming]", "chat_id", chatId, "search_ms", time.Since(tSearch).Milliseconds(), "source", "upstream")
	if err != nil {
		c.Logger.Warnf("play: search failed chat_id=%d: %v", chatId, err)
		_, err = replyOrEditHTML(c, m, updater, "⚠ <b>Search Failed</b> · Please try again later.", nil)
		return err
	}

	if len(searchResult.Results) == 0 {
		_, err = replyOrEditHTML(c, m, updater, "✕ <b>No Results</b> · Try a different song title or link.", nil)
		return err
	}

	song := searchResult.Results[0]
	slog.Info("[Play] Selected search track", "chat_id", chatId, "query", rawQuery, "track_id", song.Id, "title", song.Title, "artist", song.Channel)
	if store.Instance != nil && rawQuery != "" && song.Id != "" {
		_ = store.Instance.SaveQueryTrackMapping(context.Background(), rawQuery, song.Id, song.Title, song.Channel, song.Duration, song.Thumbnail, string(song.Platform))
	}
	if _track := room.ChatCache.GetTrackIfExists(chatId, song.Id); _track != nil {
		_, err := replyOrEditHTML(c, m, updater, "▸ <b>Already Queued</b> · This track is already in the room.", nil)
		return err
	}

	return handleSingleTrack(c, m, updater, song, "", chatId, force)
}

func handleUrl(c *td.Client, m *td.Message, updater *td.Message, trackInfo *utils.PlatformTracks, chatId int64, force bool) error {
	if len(trackInfo.Results) == 1 {
		track := trackInfo.Results[0]
		if _track := room.ChatCache.GetTrackIfExists(chatId, track.Id); _track != nil {
			_, err := replyOrEditHTML(c, m, updater, "▸ <b>Already Queued</b> · This track is already in the room.", nil)
			return err
		}
		return handleSingleTrack(c, m, updater, track, "", chatId, force)
	}

	return handleMultipleTracks(c, m, updater, trackInfo.Results, chatId, force)
}

func handleSingleTrack(c *td.Client, m *td.Message, updater *td.Message, song utils.GetUrlTrack, filePath string, chatId int64, force bool, onStarted ...func(uint64)) error {
	if song.Duration > config.SongDurationLimit {
		_, err := replyOrEditHTML(c, m, updater, fmt.Sprintf("⚠ <b>Duration Limit</b> · Tracks must be under <code>%d min</code>.", config.SongDurationLimit/60), nil)
		return err
	}

	saveCache := utils.PlayerCache{
		URL: song.Url, Name: song.Title, User: firstName(c, m), FilePath: filePath,
		Thumbnail: song.Thumbnail, TrackID: song.Id, Duration: song.Duration, Channel: song.Channel, Views: song.Views,
		Platform: song.Platform,
	}
	recordTrackRequester(chatId, saveCache.TrackID, m.SenderID())

	if proceed, prepErr := web.PrepareGroupCommandPlay(c, updater, chatId, saveCache.Name); !proceed || prepErr != nil {
		if prepErr != nil {
			_, replyErr := replyOrEditHTML(c, m, updater, formatPlayPreparationError(prepErr), nil)
			return replyErr
		}
		return nil
	}

	if queued, err := enqueueTrack(c, updater, chatId, &saveCache, force); queued {
		if errors.Is(err, session.ErrVCCleanupPending) {
			_, err = replyOrEditHTML(c, m, updater, formatPlayPreparationError(err), nil)
		}
		return err
	}

	if saveCache.FilePath == "" {
		updater, _ = replyOrEditHTML(c, m, updater, downloadingCardHTML, nil)
		stopProg2 := startDownloadProgress(c, updater, song.Id)
		pool := assistant.DefaultPool()
		var (
			dlResult string
			err      error
		)
		if chatId < 0 && pool.HasAssistants() && pool.Driver() != nil {
			go web.PrewarmVCAssistantForChat(c, chatId)
			dlResult, err = stream.DlCachedTrackForVC(&saveCache, c, nil)
		} else {
			dlResult, err = stream.DlCachedTrack(&saveCache, c, nil)
		}
		stopProg2()
		if err != nil {
			c.Logger.Errorf("play: track download failed chat_id=%d platform=%s track_id=%s: %v", chatId, song.Platform, song.Id, err)
			if advErr := web.AdvanceFailedEntry(c, chatId, &saveCache); advErr != nil {
				slog.Warn("[Playback] Unable to advance failed track", "chat_id", chatId, "error", advErr)
			}
			_, err = replyOrEditHTML(c, m, updater, "⚠ <b>Download Failed</b> · Please try again later.", nil)
			return err
		}

		saveCache.FilePath = dlResult
	}

	return startResolvedPlayback(c, m, updater, chatId, &saveCache, force, onStarted...)
}

func startResolvedPlayback(c *td.Client, m *td.Message, updater *td.Message, chatId int64, saveCache *utils.PlayerCache, force bool, onStarted ...func(uint64)) error {
	if chatId >= 0 {
		return web.PlayTrackWithMessage(c, updater, chatId, saveCache, onStarted...)
	}
	var senderID int64
	if m != nil {
		senderID = m.SenderID()
	}
	res, err := web.StartGroupVCPlayback(c, updater, chatId, saveCache, senderID, force, onStarted...)
	if err != nil {
		c.Logger.Warnf("play: VC playback start failed chat_id=%d: %v", chatId, err)
		if !web.NonTerminalStartError(err) {
			if advErr := web.AdvanceFailedEntry(c, chatId, saveCache); advErr != nil {
				slog.Warn("[Playback] Unable to advance failed track", "chat_id", chatId, "error", advErr)
			}
		}
		msgText := formatVCStartError(err)
		if updater != nil && updater.Id != 0 {
			_, _ = EditHTML(updater, c, msgText, &td.EditMessageTextOpts{ParseMode: "HTML", DisableWebPagePreview: true, ReplyMarkup: closeOnlyKeyboard()})
		} else {
			_, _ = SendHTML(c, chatId, msgText, &td.SendMessageOpts{ParseMode: "HTML", DisableWebPagePreview: true, ReplyMarkup: closeOnlyKeyboard()})
		}
		return nil
	}
	_ = res
	return nil
}

func formatPlayPreparationError(err error) string {
	if errors.Is(err, session.ErrVCCleanupPending) {
		return "⚠ <b>Voice chat cleanup pending</b>\nPrevious voice transport has not been confirmed stopped. This request was not added to the queue. Admin recovery is required."
	}
	return "⚠ <b>Playback state unavailable</b>\nThis request was not added to the queue. Please wait for recovery."
}

func formatVCStartError(err error) string {
	switch {
	case errors.Is(err, assistant.ErrAllAssistantsRestricted):
		return "🚫 <b>ᴀssɪsᴛᴀɴᴛ ʀᴇsᴛʀɪᴄᴛᴇᴅ</b>\n\n<pre>All Voice Chat assistants are currently restricted in this group.\nUnban the assistant and let an admin run /reload to recheck.</pre>"
	case errors.Is(err, assistant.ErrNoAssistantsConfigured), errors.Is(err, assistant.ErrBridgeNotConfigured):
		return "⚠ <b>ᴠᴄ ᴀssɪsᴛᴀɴᴛ ᴜɴᴄᴏɴꜰɪɢᴜʀᴇᴅ</b>\n\n<pre>Voice Chat assistant bridge or sessions are not configured yet.</pre>"
	default:
		ce := assistant.ClassifyError(err)
		upperMsg := strings.ToUpper(err.Error())
		if strings.Contains(upperMsg, "VC_BANNED") || strings.Contains(upperMsg, "ASSISTANT_BANNED") || strings.Contains(upperMsg, "USER_BANNED") {
			return "🚫 <b>ᴀssɪsᴛᴀɴᴛ ʙᴀɴɴᴇᴅ</b>\n\n<pre>The Voice Chat assistant is banned in this group.\nAdmins: please unban the assistant to resume Voice Chat playback, or open the Mini App room to listen.</pre>"
		}
		if strings.Contains(upperMsg, "CHANNEL_INVALID") || strings.Contains(upperMsg, "PEER_ID_INVALID") || strings.Contains(upperMsg, "USER_NOT_PARTICIPANT") {
			return "⚠ <b>ɢʀᴏᴜᴘ ɴᴏᴛ ʀᴇᴀᴄʜᴀʙʟᴇ ʙʏ ᴀssɪsᴛᴀɴᴛ</b>\n\n<pre>The Voice Chat assistant could not access this group.\nMake sure the assistant account is added to the group and try /play again.</pre>"
		}
		if strings.Contains(upperMsg, "TELEGRAM_SERVER_ERROR") || strings.Contains(upperMsg, "TELEGRAMSERVERERROR") {
			return "⏳ <b>ᴛᴇᴍᴘᴏʀᴀʀʏ ᴠᴄ ᴇʀʀᴏʀ</b>\n\n<pre>Telegram Voice Chat returned a temporary internal error. Please try /play again in a few seconds.</pre>"
		}
		if ce.Kind == assistant.ErrKindTransient {
			return "⏳ <b>ᴛᴇᴍᴘᴏʀᴀʀʏ ᴠᴄ ᴇʀʀᴏʀ</b>\n\n<pre>Voice Chat connection timed out or hit a rate limit. Please try /play again shortly.</pre>"
		}
		return "⚠ <b>ᴜɴᴀʙʟᴇ ᴛᴏ sᴛᴀʀᴛ ᴠᴏɪᴄᴇ ᴄʜᴀᴛ</b>\n\n<pre>Could not start Voice Chat playback right now. Try again shortly.</pre>"
	}
}

func handleMultipleTracks(c *td.Client, m *td.Message, updater *td.Message, tracks []utils.GetUrlTrack, chatId int64, force bool) error {
	if len(tracks) == 0 {
		_, err := replyOrEditHTML(c, m, updater, "✕ <b>No Tracks Found</b>", nil)
		return err
	}

	var tracksToAdd []*utils.PlayerCache

	for _, track := range tracks {
		if track.Duration > config.SongDurationLimit {
			continue
		}

		saveCache := &utils.PlayerCache{
			Name: track.Title, TrackID: track.Id, Duration: track.Duration,
			Thumbnail: track.Thumbnail, User: firstName(c, m), Platform: track.Platform,
			URL: track.Url, Channel: track.Channel, Views: track.Views,
		}
		recordTrackRequester(chatId, saveCache.TrackID, m.SenderID())
		tracksToAdd = append(tracksToAdd, saveCache)
	}

	if len(tracksToAdd) == 0 {
		_, err := replyOrEditHTML(c, m, updater, fmt.Sprintf("⚠ <b>All Tracks Skipped</b> · Max track length is <code>%d min</code>.", config.SongDurationLimit/60), nil)
		return err
	}

	if proceed, prepErr := web.PrepareGroupCommandPlay(c, updater, chatId, tracksToAdd[0].Name); !proceed || prepErr != nil {
		if prepErr != nil {
			_, replyErr := replyOrEditHTML(c, m, updater, formatPlayPreparationError(prepErr), nil)
			return replyErr
		}
		return nil
	}

	var startLen int

	if force {
		qLenAfter := room.ChatCache.AddSongToFront(chatId, tracksToAdd[0])
		if qLenAfter == room.QueueAdmissionClosed {
			_, err := replyOrEditHTML(c, m, updater, formatPlayPreparationError(session.ErrVCCleanupPending), nil)
			return err
		}
		web.SetPlaybackSequence(c, chatId, tracksToAdd[1:], true)
		startLen = qLenAfter - 1
		if startLen > 0 {
			if err := web.PlayNext(c, chatId); err != nil {
				return err
			}
			if updater != nil && updater.Id != 0 {
				_ = c.DeleteMessages(chatId, []int64{updater.Id}, &td.DeleteMessagesOpts{Revoke: true})
			}
			web.HubInstance.BroadcastRoomState(c, chatId)
			return nil
		}
	} else {
		qLenAfter := room.ChatCache.AddSongs(chatId, tracksToAdd)
		if qLenAfter == room.QueueAdmissionClosed {
			_, err := replyOrEditHTML(c, m, updater, formatPlayPreparationError(session.ErrVCCleanupPending), nil)
			return err
		}
		startLen = qLenAfter - len(tracksToAdd)
	}

	if startLen == 0 {
		firstTrack := tracksToAdd[0]
		return startResolvedPlayback(c, m, updater, chatId, firstTrack, force)
	}
	web.PrewarmQueued(c, chatId)

	var totalDuration int32
	for _, track := range tracksToAdd {
		totalDuration += track.Duration
	}

	web.HubInstance.BroadcastRoomState(c, chatId)
	return sendQueuedTrackCard(c, updater, chatId, tracksToAdd[0], startLen+1, len(tracksToAdd)-1, totalDuration)
}

func enqueueTrack(c *td.Client, updater *td.Message, chatId int64, saveCache *utils.PlayerCache, force bool) (bool, error) {
	wasActive := !force && web.IsRoomPlaybackActiveOrTransitioning(chatId)

	var qLen int
	if force {
		qLen = room.ChatCache.AddSongToFront(chatId, saveCache)
		if qLen == room.QueueAdmissionClosed {
			return true, session.ErrVCCleanupPending
		}
		web.SetPlaybackSequence(c, chatId, nil, false)
	} else {
		qLen = room.ChatCache.AddSong(chatId, saveCache)
		if qLen == room.QueueAdmissionClosed {
			return true, session.ErrVCCleanupPending
		}
		web.PrewarmQueued(c, chatId)
	}

	web.HubInstance.BroadcastRoomState(c, chatId)

	if qLen > 1 || wasActive {
		if force {
			if err := web.PlayNext(c, chatId); err != nil {
				return true, err
			}
			if updater != nil && updater.Id != 0 {
				_ = c.DeleteMessages(chatId, []int64{updater.Id}, &td.DeleteMessagesOpts{Revoke: true})
			}
			return true, nil
		}
		return true, sendQueuedTrackCard(c, updater, chatId, saveCache, qLen, 0, saveCache.Duration)
	}

	return false, nil
}
