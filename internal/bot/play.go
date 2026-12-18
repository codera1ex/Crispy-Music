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
	"github.com/codera1ex/crispy-music/internal/store"
	"github.com/codera1ex/crispy-music/internal/stream"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"
	"log/slog"
	"strings"
	"time"

	td "github.com/AshokShau/gotdbot"
)

func playHandler(c *td.Client, m *td.Message) error {
	if !playMode(c, m) {
		return td.EndGroups
	}

	return handlePlay(c, m, false)
}

func fPlayHandler(c *td.Client, m *td.Message) error {
	if !adminMode(c, m) {
		return td.EndGroups
	}

	return handlePlay(c, m, true)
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
			_, err = m.ReplyText(c, "⚠ <b>Invalid Reply</b> · Unable to read the replied message.", replyOpts)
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
			_, err = m.ReplyText(c, "✕ <b>Playlist Not Found</b> · Check the playlist ID and try again.", replyOpts)
			return err
		}

		tracks := store.ConvertSongsToTracks(playlist.Songs)
		if len(tracks) == 0 {
			_, err = m.ReplyText(c, "✕ <b>Empty Playlist</b> · Add tracks before starting playback.", replyOpts)
			return err
		}

		updater, err := m.ReplyText(c, "🔎 <b>Loading playlist…</b>", replyOpts)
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
			_, err = m.ReplyText(c, "✕ <b>Invalid Link</b> · Unable to resolve that Telegram message link.", replyOpts)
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
					updater, sendErr := m.ReplyText(c, "🔎 <b>Loading profile tracks…</b>", replyOpts)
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

	updater, err := m.ReplyText(c, "🔎 <b>Searching…</b>", replyOpts)
	if err != nil {
		c.Logger.Warn("failed to send message", "error", err)
		return td.EndGroups
	}

	if isReply && isValidMedia(rMsg) {
		return handleMedia(c, m, updater, rMsg, chatID, force)
	}

	wrapper := stream.NewDlWrapper(input)
	if url != "" {
		if !wrapper.IsValid() {
			_, _ = updater.EditText(
				c,
				"✕ <b>Unsupported Link</b>\n"+
					"────────────────────\n"+
					"<b>Supported:</b> <code>YouTube</code> · <code>Spotify</code> · <code>JioSaavn</code> · <code>Apple Music</code>",
				&td.EditMessageTextOpts{ReplyMarkup: utils.SupportKeyboard(), ParseMode: "HTML", DisableWebPagePreview: true},
			)
			return td.EndGroups
		}

		trackInfo, err := wrapper.GetInfo()
		if err != nil {
			c.Logger.Warnf("play: failed to fetch track info chat_id=%d: %v", chatID, err)
			_, _ = updater.EditText(c, "⚠ <b>Lookup Failed</b> · Could not retrieve track details. Try again.", &td.EditMessageTextOpts{ParseMode: "HTML"})
			return td.EndGroups
		}

		if trackInfo.Results == nil || len(trackInfo.Results) == 0 {
			_, _ = updater.EditText(c, "✕ <b>No Tracks Found</b> · Try another link or search query.", &td.EditMessageTextOpts{ParseMode: "HTML"})
			return td.EndGroups
		}

		return handleUrl(c, m, updater, trackInfo, chatID, force)
	}

	return handleTextSearch(c, m, updater, wrapper, chatID, force)
}

func handleMedia(c *td.Client, m *td.Message, updater *td.Message, dlMsg *td.Message, chatId int64, force bool) error {
	file, fileName := getFile(dlMsg)
	if file == nil {
		_, err := updater.EditText(c, "✕ <b>No Playable Media</b> · Reply to an audio or video file.", &td.EditMessageTextOpts{ParseMode: "HTML"})
		return err
	}

	if file.Size > config.MaxFileSize {
		_, err := updater.EditText(c, fmt.Sprintf("⚠ <b>File Too Large</b> · Limit is <code>%d MB</code>.", config.MaxFileSize/(1024*1024)), &td.EditMessageTextOpts{ParseMode: "HTML"})
		if err != nil {
			c.Logger.Warn("Edit message failed", "error", err)
		}
		return nil
	}

	fileId := dlMsg.RemoteFileID()
	if _track := room.ChatCache.GetTrackIfExists(chatId, fileId); _track != nil {
		_, err := updater.EditText(c, "▸ <b>Already Queued</b> · This track is already in the room.", &td.EditMessageTextOpts{ParseMode: "HTML"})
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
		return prepErr
	}

	if queued, err := enqueueTrack(c, updater, chatId, &saveCache, force); queued {
		return err
	}

	filePath, err := stream.DlCachedTrack(&saveCache, c, dlMsg)
	if err != nil {
		c.Logger.Errorf("play: Telegram media download failed chat_id=%d file_id=%s: %v", chatId, fileId, err)
		room.ChatCache.RemoveCurrentSong(chatId)
		_, err = updater.EditText(c, "⚠ <b>Download Failed</b> · Please try again later.", &td.EditMessageTextOpts{ParseMode: "HTML"})
		return err
	}

	if dur == 0 {
		dur = utils.GetMediaDuration(filePath)
		saveCache.Duration = dur
	}

	saveCache.FilePath = filePath

	return startResolvedPlayback(c, m, updater, chatId, &saveCache, force)
}

func handleTextSearch(c *td.Client, m *td.Message, updater *td.Message, wrapper *stream.DlWrapper, chatId int64, force bool) error {
	rawQuery := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(m.Text(), "/play"), "/fplay"))
	if idx := strings.IndexByte(rawQuery, ' '); idx >= 0 && strings.HasPrefix(rawQuery, "@") {
		rawQuery = strings.TrimSpace(rawQuery[idx+1:])
	}
	normKey := store.NormalizeSearchQueryKey(rawQuery)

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
			slog.Info("[PlayResolve]",
				"chat_id", chatId,
				"raw_query", rawQuery,
				"norm_key", normKey,
				"cache_hit", true,
				"cache_index_key", rec.TrackKey,
				"file_path", stream.LookupLocalHotCache(&utils.PlayerCache{TrackID: song.Id}),
				"provider", string(song.Platform),
				"track_id", song.Id,
				"resolved_title", song.Title,
				"duration_sec", song.Duration,
				"stream_source", "query_index",
			)
			if _track := room.ChatCache.GetTrackIfExists(chatId, song.Id); _track != nil {
				_, err := updater.EditText(c, "▸ <b>Already Queued</b> · This track is already in the room.", &td.EditMessageTextOpts{ParseMode: "HTML"})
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
		_, err = updater.EditText(c, "⚠ <b>Search Failed</b> · Please try again later.", &td.EditMessageTextOpts{ParseMode: "HTML"})
		return err
	}

	if searchResult == nil || len(searchResult.Results) == 0 {
		_, err = updater.EditText(c, "✕ <b>No Results</b> · Try a different song title or link.", &td.EditMessageTextOpts{ParseMode: "HTML"})
		return err
	}

	var song utils.GetUrlTrack
	matched := false
	for _, cand := range searchResult.Results {
		if store.IsQueryMatchValid(rawQuery, cand.Title, cand.Channel, cand.Duration) {
			song = cand
			matched = true
			break
		}
	}
	if !matched {
		slog.Warn("[PlayResolve]",
			"chat_id", chatId,
			"raw_query", rawQuery,
			"norm_key", normKey,
			"cache_hit", false,
			"cache_index_key", "",
			"file_path", "",
			"provider", "upstream",
			"track_id", searchResult.Results[0].Id,
			"resolved_title", searchResult.Results[0].Title,
			"duration_sec", searchResult.Results[0].Duration,
			"stream_source", "rejected_mismatch",
		)
		_, err = updater.EditText(c, "✕ <b>No Matching Results</b> · Could not find a matching track for that query.", &td.EditMessageTextOpts{ParseMode: "HTML"})
		return err
	}

	if store.Instance != nil && rawQuery != "" && song.Id != "" {
		_ = store.Instance.SaveQueryTrackMapping(context.Background(), rawQuery, song.Id, song.Title, song.Channel, song.Duration, song.Thumbnail, string(song.Platform))
	}
	slog.Info("[PlayResolve]",
		"chat_id", chatId,
		"raw_query", rawQuery,
		"norm_key", normKey,
		"cache_hit", false,
		"cache_index_key", store.NormalizeTrackKey(song.Id, song.Title, song.Channel),
		"file_path", stream.LookupLocalHotCache(&utils.PlayerCache{TrackID: song.Id}),
		"provider", string(song.Platform),
		"track_id", song.Id,
		"resolved_title", song.Title,
		"duration_sec", song.Duration,
		"stream_source", "upstream_search",
	)
	if _track := room.ChatCache.GetTrackIfExists(chatId, song.Id); _track != nil {
		_, err := updater.EditText(c, "▸ <b>Already Queued</b> · This track is already in the room.", &td.EditMessageTextOpts{ParseMode: "HTML"})
		return err
	}

	return handleSingleTrack(c, m, updater, song, "", chatId, force)
}

func handleUrl(c *td.Client, m *td.Message, updater *td.Message, trackInfo *utils.PlatformTracks, chatId int64, force bool) error {
	if len(trackInfo.Results) == 1 {
		track := trackInfo.Results[0]
		if _track := room.ChatCache.GetTrackIfExists(chatId, track.Id); _track != nil {
			_, err := updater.EditText(c, "▸ <b>Already Queued</b> · This track is already in the room.", &td.EditMessageTextOpts{ParseMode: "HTML"})
			return err
		}
		return handleSingleTrack(c, m, updater, track, "", chatId, force)
	}

	return handleMultipleTracks(c, m, updater, trackInfo.Results, chatId, force)
}

func handleSingleTrack(c *td.Client, m *td.Message, updater *td.Message, song utils.GetUrlTrack, filePath string, chatId int64, force bool) error {
	if song.Duration > config.SongDurationLimit {
		_, err := updater.EditText(c, fmt.Sprintf("⚠ <b>Duration Limit</b> · Tracks must be under <code>%d min</code>.", config.SongDurationLimit/60), &td.EditMessageTextOpts{ParseMode: "HTML"})
		return err
	}

	saveCache := utils.PlayerCache{
		URL: song.Url, Name: song.Title, User: firstName(c, m), FilePath: filePath,
		Thumbnail: song.Thumbnail, TrackID: song.Id, Duration: song.Duration, Channel: song.Channel, Views: song.Views,
		Platform: song.Platform,
	}
	recordTrackRequester(chatId, saveCache.TrackID, m.SenderID())

	if proceed, prepErr := web.PrepareGroupCommandPlay(c, updater, chatId, saveCache.Name); !proceed || prepErr != nil {
		return prepErr
	}

	if queued, err := enqueueTrack(c, updater, chatId, &saveCache, force); queued {
		return err
	}

	if saveCache.FilePath == "" {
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
		if err != nil {
			c.Logger.Errorf("play: track download failed chat_id=%d platform=%s track_id=%s: %v", chatId, song.Platform, song.Id, err)
			room.ChatCache.RemoveCurrentSong(chatId)
			_, err = updater.EditText(c, "⚠ <b>Download Failed</b> · Please try again later.", &td.EditMessageTextOpts{ParseMode: "HTML"})
			return err
		}

		saveCache.FilePath = dlResult
	}

	return startResolvedPlayback(c, m, updater, chatId, &saveCache, force)
}

func startResolvedPlayback(c *td.Client, m *td.Message, updater *td.Message, chatId int64, saveCache *utils.PlayerCache, force bool) error {
	if chatId >= 0 {
		return web.PlayTrackWithMessage(c, updater, chatId, saveCache)
	}
	var senderID int64
	if m != nil {
		senderID = m.SenderID()
	}
	res, err := web.StartGroupVCPlayback(c, updater, chatId, saveCache, senderID, force)
	if err != nil {
		c.Logger.Warnf("play: VC playback start failed chat_id=%d: %v", chatId, err)
		room.ChatCache.RemoveCurrentSong(chatId)
		msgText := formatVCStartError(err)
		if updater != nil && updater.Id != 0 {
			_, _ = updater.EditText(c, msgText, &td.EditMessageTextOpts{ParseMode: "HTML", DisableWebPagePreview: true, ReplyMarkup: closeOnlyKeyboard()})
		} else {
			_, _ = c.SendMessage(chatId, msgText, &td.SendMessageOpts{ParseMode: "HTML", DisableWebPagePreview: true, ReplyMarkup: closeOnlyKeyboard()})
		}
		return nil
	}
	_ = res
	return nil
}

func formatVCStartError(err error) string {
	switch {
	case errors.Is(err, assistant.ErrAllAssistantsRestricted):
		return "🚫 <b>ᴀssɪsᴛᴀɴᴛ ʀᴇsᴛʀɪᴄᴛᴇᴅ</b>\n\n<blockquote>All Voice Chat assistants are currently restricted in this group.\nUnban the assistant and let an admin run <code>/reload</code> to recheck.</blockquote>"
	case errors.Is(err, assistant.ErrNoAssistantsConfigured), errors.Is(err, assistant.ErrBridgeNotConfigured):
		return "⚠ <b>ᴠᴄ ᴀssɪsᴛᴀɴᴛ ᴜɴᴄᴏɴꜰɪɢᴜʀᴇᴅ</b>\n\n<blockquote>Voice Chat assistant bridge or sessions are not configured yet.</blockquote>"
	default:
		ce := assistant.ClassifyError(err)
		upperMsg := strings.ToUpper(err.Error())
		if strings.Contains(upperMsg, "VC_BANNED") || strings.Contains(upperMsg, "ASSISTANT_BANNED") || strings.Contains(upperMsg, "USER_BANNED") {
			return "🚫 <b>ᴀssɪsᴛᴀɴᴛ ʙᴀɴɴᴇᴅ</b>\n\n<blockquote>The Voice Chat assistant is banned in this group.\nAdmins: please unban the assistant to resume Voice Chat playback, or open the Mini App room to listen.</blockquote>"
		}
		if strings.Contains(upperMsg, "CHANNEL_INVALID") || strings.Contains(upperMsg, "PEER_ID_INVALID") || strings.Contains(upperMsg, "USER_NOT_PARTICIPANT") {
			return "⚠ <b>ɢʀᴏᴜᴘ ɴᴏᴛ ʀᴇᴀᴄʜᴀʙʟᴇ ʙʏ ᴀssɪsᴛᴀɴᴛ</b>\n\n<blockquote>The Voice Chat assistant could not access this group.\nMake sure the assistant account is added to the group and try <code>/play</code> again.</blockquote>"
		}
		if ce.Kind == assistant.ErrKindTransient {
			if ce.Code == "FLOOD_WAIT" || ce.RetryAfter > 0 {
				return "⏳ <b>ᴠᴄ ʀᴀᴛᴇ ʟɪᴍɪᴛ</b>\n\n<blockquote>Telegram rate-limited Voice Chat actions. Please wait a moment and try <code>/play</code> again.</blockquote>"
			}
			if ce.Code == "TIMEOUT" || strings.Contains(ce.Code, "TIMEOUT") || errors.Is(err, context.DeadlineExceeded) {
				return "⏳ <b>ᴠᴄ ᴄᴏɴɴᴇᴄᴛɪᴏɴ ᴛɪᴍᴇᴏᴜᴛ</b>\n\n<blockquote>Voice Chat connection timed out while starting playback. Please try <code>/play</code> again shortly.</blockquote>"
			}
			return "⏳ <b>ᴛᴇᴍᴘᴏʀᴀʀʏ ᴠᴄ ᴇʀʀᴏʀ</b>\n\n<blockquote>Temporary Voice Chat connection error. Please try <code>/play</code> again shortly.</blockquote>"
		}
		return "⚠ <b>ᴜɴᴀʙʟᴇ ᴛᴏ sᴛᴀʀᴛ ᴠᴏɪᴄᴇ ᴄʜᴀᴛ</b>\n\n<blockquote>Could not start Voice Chat playback right now. Try again shortly.</blockquote>"
	}
}

func handleMultipleTracks(c *td.Client, m *td.Message, updater *td.Message, tracks []utils.GetUrlTrack, chatId int64, force bool) error {
	if len(tracks) == 0 {
		_, err := updater.EditText(c, "✕ <b>No Tracks Found</b>", &td.EditMessageTextOpts{ParseMode: "HTML"})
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
		_, err := updater.EditText(c, fmt.Sprintf("⚠ <b>All Tracks Skipped</b> · Max track length is <code>%d min</code>.", config.SongDurationLimit/60), &td.EditMessageTextOpts{ParseMode: "HTML"})
		return err
	}

	if proceed, prepErr := web.PrepareGroupCommandPlay(c, updater, chatId, tracksToAdd[0].Name); !proceed || prepErr != nil {
		return prepErr
	}

	var startLen int

	if force {
		web.SetPlaybackSequence(c, chatId, tracksToAdd[1:], true)
		qLenAfter := room.ChatCache.AddSongToFront(chatId, tracksToAdd[0])
		startLen = qLenAfter - 1
		if startLen > 0 {
			if err := web.PlayNext(c, chatId); err != nil {
				return err
			}
			if updater.Id != 0 {
				_ = c.DeleteMessages(chatId, []int64{updater.Id}, &td.DeleteMessagesOpts{Revoke: true})
			}
			web.HubInstance.BroadcastRoomState(c, chatId)
			return nil
		}
	} else {
		qLenAfter := room.ChatCache.AddSongs(chatId, tracksToAdd)
		startLen = qLenAfter - len(tracksToAdd)
	}

	if startLen == 0 {
		firstTrack := tracksToAdd[0]
		return startResolvedPlayback(c, m, updater, chatId, firstTrack, force)
	}

	var totalDuration int32
	for _, track := range tracksToAdd {
		totalDuration += track.Duration
	}

	web.HubInstance.BroadcastRoomState(c, chatId)
	return sendQueuedTrackCard(c, updater, chatId, tracksToAdd[0], startLen+1, len(tracksToAdd)-1, totalDuration)
}

func enqueueTrack(c *td.Client, updater *td.Message, chatId int64, saveCache *utils.PlayerCache, force bool) (bool, error) {
	var qLen int
	if force {
		web.SetPlaybackSequence(c, chatId, nil, false)
		qLen = room.ChatCache.AddSongToFront(chatId, saveCache)
	} else {
		qLen = room.ChatCache.AddSong(chatId, saveCache)
	}

	web.HubInstance.BroadcastRoomState(c, chatId)

	if qLen > 1 {
		if force {
			if err := web.PlayNext(c, chatId); err != nil {
				return true, err
			}
			if updater.Id != 0 {
				_ = c.DeleteMessages(chatId, []int64{updater.Id}, &td.DeleteMessagesOpts{Revoke: true})
			}
			return true, nil
		}
		return true, sendQueuedTrackCard(c, updater, chatId, saveCache, qLen, 0, saveCache.Duration)
	}

	return false, nil
}
