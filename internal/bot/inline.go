package bot

import (
	"fmt"
	"html"
	"strconv"
	"strings"
	"time"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"
	"github.com/codera1ex/crispy-music/internal/stream"
	"github.com/codera1ex/crispy-music/internal/utils"
	"github.com/codera1ex/crispy-music/internal/web"

	td "github.com/AshokShau/gotdbot"
)

var inlineTrackCache = room.NewCache[utils.GetUrlTrack](30 * time.Minute)

func getBotUsername(c *td.Client) string {
	bot := c.Me()
	if bot == nil || bot.Usernames == nil {
		return ""
	}
	return bot.Usernames.EditableUsername
}

func getWebAppURL(botUsername string, userID int64) string {
	return fmt.Sprintf("https://t.me/%s/web?startapp=%d", botUsername, userID)
}

func cleanTitle(title string) string {
	title = strings.TrimSpace(title)
	runes := []rune(title)
	if len(runes) > 34 {
		return string(runes[:34]) + "…"
	}
	return title
}

func cleanArtist(channel string) string {
	channel = strings.TrimSpace(channel)
	if channel == "" {
		return "Melody Studio"
	}
	runes := []rune(channel)
	if len(runes) > 24 {
		return string(runes[:24]) + "…"
	}
	return channel
}

func richPlayerRow(webAppURL string) string {
	return fmt.Sprintf(
		"<tg-button-row><tg-button type='url' url='%s' style='primary'>🎧 Open Melody Player</tg-button></tg-button-row>",
		html.EscapeString(webAppURL),
	)
}

func richQueueControls(trackID string, userID int64, webAppURL string) string {
	return fmt.Sprintf(
		"<tg-button-row><tg-button type='callback_data' data='inline_pnow:%s:%d' style='danger'>⚡ Play Now</tg-button><tg-button type='callback_data' data='inline_skip:%d:%s' style='primary'>⏭ Skip</tg-button></tg-button-row>%s",
		trackID,
		userID,
		userID,
		trackID,
		richPlayerRow(webAppURL),
	)
}

func richStartBotRow() string {
	return "<tg-button-row><tg-button type='callback_data' data='play_unblock' style='primary'>✨ Activate Melody Music</tg-button></tg-button-row>"
}

func inlineResultMarkup(trackID string, userID int64, webAppURL string) *td.ReplyMarkupInlineKeyboard {
	return &td.ReplyMarkupInlineKeyboard{
		Rows: [][]td.InlineKeyboardButton{
			{
				{
					Text: "🎧 Open Melody Player",
					Type: &td.InlineKeyboardButtonTypeUrl{
						Url: webAppURL,
					},
					Style: td.ButtonStylePrimary{},
				},
			},
			{
				{
					Text: "⚡ Play Now",
					Type: &td.InlineKeyboardButtonTypeCallback{
						Data: []byte(fmt.Sprintf("inline_pnow:%s:%d", trackID, userID)),
					},
					Style: td.ButtonStyleDanger{},
				},
				{
					Text: "⏭ Skip",
					Type: &td.InlineKeyboardButtonTypeCallback{
						Data: []byte(fmt.Sprintf("inline_skip:%d:%s", userID, trackID)),
					},
					Style: td.ButtonStylePrimary{},
				},
			},
		},
	}
}

func buildNowStreamingRich(title, artist, trackURL, duration, webAppURL string) string {
	if trackURL == "" {
		trackURL = webAppURL
	}

	return fmt.Sprintf(
		"<blockquote>✦ <b>MELODY MUSIC</b> · <code>LIVE</code><br/>🎵 <b><a href='%s'>%s</a></b><br/>👤 <i>%s</i> · ⏱ <code>%s</code></blockquote>%s",
		html.EscapeString(trackURL),
		html.EscapeString(cleanTitle(title)),
		html.EscapeString(cleanArtist(artist)),
		html.EscapeString(duration),
		richPlayerRow(webAppURL),
	)
}

func buildQueueRich(queuePos int, title, artist, trackURL, duration, trackID string, userID int64, webAppURL string) string {
	if trackURL == "" {
		trackURL = webAppURL
	}

	return fmt.Sprintf(
		"<blockquote>✦ <b>MELODY QUEUE</b> · <code>#%d</code><br/>🎶 <b><a href='%s'>%s</a></b><br/>👤 <i>%s</i> · ⏱ <code>%s</code><br/>📌 <i>Queued in your live session</i></blockquote>%s",
		queuePos,
		html.EscapeString(trackURL),
		html.EscapeString(cleanTitle(title)),
		html.EscapeString(cleanArtist(artist)),
		html.EscapeString(duration),
		richQueueControls(trackID, userID, webAppURL),
	)
}

func buildStatusCardRich(tag, title, subtitle, webAppURL string, showStart bool) string {
	buttons := ""
	if showStart {
		buttons += richStartBotRow()
	}
	if webAppURL != "" {
		buttons += richPlayerRow(webAppURL)
	}

	return fmt.Sprintf(
		"<blockquote>✦ <b>MELODY MUSIC</b> · <code>%s</code><br/>✨ <b>%s</b><br/><i>%s</i></blockquote>%s",
		html.EscapeString(tag),
		title,
		subtitle,
		buttons,
	)
}

func editInlineRichHTML(c *td.Client, inlineMsgID, richText string) error {
	if inlineMsgID == "" {
		return nil
	}
	return c.EditInlineRichMessageHTML(inlineMsgID, richText, nil)
}

func clearInlineReplyMarkup(c *td.Client, inlineMsgID string) {
	if inlineMsgID == "" {
		return
	}
	_ = c.EditInlineMessageReplyMarkup(inlineMsgID, nil)
}

func inlineQueryHandler(c *td.Client, u *td.UpdateNewInlineQuery) error {
	if u == nil {
		return nil
	}

	botUsername := getBotUsername(c)
	if botUsername == "" {
		return nil
	}

	query := strings.TrimSpace(u.Query)
	if query == "" {
		promptRich := buildStatusCardRich(
			"INLINE DECK",
			"Instant Track Search",
			fmt.Sprintf("Type <code>@%s song name</code> or paste a link to stream.", html.EscapeString(botUsername)),
			"",
			false,
		)
		return u.Answer(c, []td.InputInlineQueryResult{
			&td.InputInlineQueryResultArticle{
				Id:          "search_prompt",
				Title:       "✦ Search on Melody Music",
				Description: "Type any song, artist, or link to queue & play",
				InputMessageContent: &td.InputMessageRichMessage{
					Message: &td.InputRichMessage{
						Source: &td.RichMessageSourceHtml{Text: promptRich},
					},
				},
			},
		}, &td.AnswerInlineQueryOpts{IsPersonal: true, CacheTime: 1})
	}

	wrapper := stream.NewDlWrapper(query)
	searchResult, err := wrapper.Search()
	if err != nil || searchResult == nil || len(searchResult.Results) == 0 {
		noResultsRich := buildStatusCardRich(
			"NO MATCH",
			"No Tracks Found",
			fmt.Sprintf("Nothing matched <code>%s</code>. Try another title or link.", html.EscapeString(query)),
			"",
			false,
		)
		return u.Answer(c, []td.InputInlineQueryResult{
			&td.InputInlineQueryResultArticle{
				Id:          "no_results",
				Title:       "✦ No matching tracks found",
				Description: "Try a different song name, artist, or URL",
				InputMessageContent: &td.InputMessageRichMessage{
					Message: &td.InputRichMessage{
						Source: &td.RichMessageSourceHtml{Text: noResultsRich},
					},
				},
			},
		}, &td.AnswerInlineQueryOpts{IsPersonal: true, CacheTime: 1})
	}

	webAppURL := getWebAppURL(botUsername, u.SenderUserId)

	var results []td.InputInlineQueryResult
	for _, track := range searchResult.Results {
		if len(results) >= 15 {
			break
		}

		if track.Id == "" || track.Duration <= 0 {
			continue
		}
		if config.SongDurationLimit > 0 && track.Duration > config.SongDurationLimit {
			continue
		}

		durText := utils.SecToMin(track.Duration)
		artistText := cleanArtist(track.Channel)
		inlineTrackCache.Set(track.Id, track)
		richContent := buildNowStreamingRich(track.Title, artistText, track.Url, durText, webAppURL)

		results = append(results, &td.InputInlineQueryResultArticle{
			Id:           track.Id,
			Title:        fmt.Sprintf("🎵 %s", strings.TrimSpace(track.Title)),
			Description:  fmt.Sprintf("⏱ %s  •  %s", durText, artistText),
			ThumbnailUrl: track.Thumbnail,
			InputMessageContent: &td.InputMessageRichMessage{
				Message: &td.InputRichMessage{
					Source: &td.RichMessageSourceHtml{Text: richContent},
				},
			},
			ReplyMarkup: inlineResultMarkup(track.Id, u.SenderUserId, webAppURL),
		})
	}

	return u.Answer(c, results, &td.AnswerInlineQueryOpts{IsPersonal: true, CacheTime: 1})
}

func chosenInlineResultHandler(c *td.Client, u *td.UpdateNewChosenInlineResult) error {
	if u == nil {
		return nil
	}

	c.Logger.Debug("Chosen inline result received", "userId", u.SenderUserId, "resultId", u.ResultId, "inlineMessageId", u.InlineMessageId)
	if u.ResultId == "" || u.ResultId == "share-track" || strings.HasPrefix(u.ResultId, "share:") || u.SenderUserId == 0 {
		return nil
	}

	return handleInlinePlay(c, u.InlineMessageId, u.SenderUserId, u.ResultId)
}

func inlineCallbackHandler(c *td.Client, cb *td.UpdateNewInlineCallbackQuery) error {
	if cb == nil || cb.SenderUserId == 0 {
		return nil
	}

	data := cb.DataString()
	if strings.Contains(data, "play_unblock") {
		botUsername := getBotUsername(c)
		_ = cb.Answer(c, "", &td.CallbackAnswerOpts{Url: fmt.Sprintf("https://t.me/%s?start=true", botUsername)})
		return nil
	}

	if !room.ChatCache.IsActive(cb.SenderUserId) {
		_ = cb.Answer(c, "No active playback in your session.", &td.CallbackAnswerOpts{ShowAlert: false})
		return nil
	}

	switch {
	case strings.HasPrefix(data, "inline_pnow:"):
		parts := strings.Split(data, ":")
		if len(parts) < 3 {
			return nil
		}

		trackID := parts[1]
		ownerID, _ := strconv.ParseInt(parts[2], 10, 64)
		if ownerID == 0 {
			ownerID = cb.SenderUserId
		}

		if cb.SenderUserId != ownerID {
			_ = cb.Answer(c, "Only the session owner can control playback.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}

		botUsername := getBotUsername(c)
		webAppURL := getWebAppURL(botUsername, ownerID)

		if current := room.ChatCache.GetPlayingTrack(ownerID); current != nil && current.TrackID == trackID {
			_ = cb.Answer(c, "Already playing in your session.", nil)
			return nil
		}

		moved := false
		var matchedTrack *utils.PlayerCache
		for _, track := range room.ChatCache.GetQueue(ownerID) {
			if track != nil && track.TrackID == trackID {
				moved = room.ChatCache.MoveTrackToFront(ownerID, track.TrackID)
				matchedTrack = track
				break
			}
		}

		if !moved {
			_ = cb.Answer(c, "Track is preparing or not in queue.", nil)
			return nil
		}

		_ = cb.Answer(c, "⚡ Playing now…", nil)

		if err := web.PlayNext(c, ownerID); err != nil {
			c.Logger.Warn("Failed to play track now", "error", err)
			return nil
		}

		if cb.InlineMessageId != "" {
			newRich := buildNowStreamingRich(matchedTrack.Name, "", matchedTrack.URL, utils.SecToMin(matchedTrack.Duration), webAppURL)
			if err := editInlineRichHTML(c, cb.InlineMessageId, newRich); err != nil {
				c.Logger.Warn("Failed to edit inline rich HTML", "error", err)
			}
		}
		return nil

	case strings.HasPrefix(data, "inline_skip:"):
		parts := strings.Split(data, ":")
		if len(parts) < 2 {
			return nil
		}

		ownerID, _ := strconv.ParseInt(parts[1], 10, 64)
		if ownerID == 0 {
			ownerID = cb.SenderUserId
		}

		if cb.SenderUserId != ownerID {
			_ = cb.Answer(c, "Only the session owner can control playback.", &td.CallbackAnswerOpts{ShowAlert: true})
			return nil
		}

		_ = cb.Answer(c, "⏭ Skipping…", nil)

		if err := web.PlayNext(c, ownerID); err != nil {
			c.Logger.Warn("Failed to skip track", "error", err)
			return nil
		}

		if cb.InlineMessageId != "" {
			if nowPlaying := room.ChatCache.GetPlayingTrack(ownerID); nowPlaying != nil {
				botUsername := getBotUsername(c)
				webAppURL := getWebAppURL(botUsername, ownerID)
				newRich := buildNowStreamingRich(nowPlaying.Name, "", nowPlaying.URL, utils.SecToMin(nowPlaying.Duration), webAppURL)
				if err := editInlineRichHTML(c, cb.InlineMessageId, newRich); err != nil {
					c.Logger.Warn("Failed to edit inline rich HTML", "error", err)
				}
			}
		}
		return nil

	case strings.HasPrefix(data, "inline_play:"):
		trackID := strings.TrimPrefix(data, "inline_play:")
		if idx := strings.Index(trackID, ":"); idx != -1 {
			trackID = trackID[idx+1:]
		}

		if err := cb.Answer(c, "🎵 Starting playback…", nil); err != nil {
			c.Logger.Warn("Failed to answer callback query", "error", err)
		}

		return handleInlinePlay(c, cb.InlineMessageId, cb.SenderUserId, trackID)
	}

	return nil
}

func handleInlinePlay(c *td.Client, inlineMsgID string, userID int64, trackID string) error {
	botUsername := getBotUsername(c)
	if botUsername == "" {
		return nil
	}
	webAppURL := getWebAppURL(botUsername, userID)

	c.Logger.Debug("handleInlinePlay started", "userId", userID, "trackID", trackID, "inlineMsgID", inlineMsgID)

	updater, err := c.SendMessage(userID, "✦ <b>MELODY MUSIC</b> · <i>Syncing your queue &amp; playback…</i>", &td.SendMessageOpts{
		ParseMode:             "HTML",
		DisableWebPagePreview: true,
	})

	if err != nil {
		c.Logger.Warn("Failed to send PM to user", "userId", userID, "error", err)
		if inlineMsgID != "" {
			startBotRich := buildStatusCardRich(
				"ACTIVATE BOT",
				"Start Private Chat First",
				fmt.Sprintf("Open <a href='https://t.me/%s?start=true'>@%s</a> once to unlock instant inline queue &amp; streaming.", html.EscapeString(botUsername), html.EscapeString(botUsername)),
				"",
				true,
			)

			if editErr := editInlineRichHTML(c, inlineMsgID, startBotRich); editErr != nil {
				c.Logger.Warn("Failed to edit inline start bot message", "error", editErr, "inlineMsgID", inlineMsgID)
			}
		} else {
			c.Logger.Warn("Cannot edit inline start bot message: inlineMsgID is empty", "userId", userID)
		}

		return nil
	}

	clearInlineReplyMarkup(c, inlineMsgID)

	go func() {
		track, ok := inlineTrackCache.Get(trackID)
		if !ok {
			wrapper := stream.NewDlWrapper(trackID)
			if info, err := wrapper.GetInfo(); err == nil && len(info.Results) > 0 {
				track = info.Results[0]
			} else if searchRes, err := wrapper.Search(); err == nil && len(searchRes.Results) > 0 {
				track = searchRes.Results[0]
			} else {
				if _, editErr := updater.EditText(c, "Track not found.", nil); editErr != nil {
					c.Logger.Warn("Failed to edit PM text", "error", editErr)
				}

				if inlineMsgID != "" {
					notFoundRich := buildStatusCardRich("UNAVAILABLE", "Track Not Found", "Could not fetch this track. Try another search.", "", false)
					if editErr := editInlineRichHTML(c, inlineMsgID, notFoundRich); editErr != nil {
						c.Logger.Warn("Failed to edit inline message", "error", editErr)
					}
				}
				return
			}
		}

		if config.SongDurationLimit > 0 && track.Duration > config.SongDurationLimit {
			if _, editErr := updater.EditText(c, fmt.Sprintf("Sorry, track exceeds max duration of %d minutes.", config.SongDurationLimit/60), nil); editErr != nil {
				c.Logger.Warn("Failed to edit PM text", "error", editErr)
			}
			if inlineMsgID != "" {
				limitRich := buildStatusCardRich(
					"DURATION LIMIT",
					fmt.Sprintf("Max Limit: %d Minutes", config.SongDurationLimit/60),
					"Pick a shorter track to queue or stream.",
					webAppURL,
					false,
				)
				if editErr := editInlineRichHTML(c, inlineMsgID, limitRich); editErr != nil {
					c.Logger.Warn("Failed to edit inline message", "error", editErr)
				}
			}
			return
		}

		if _track := room.ChatCache.GetTrackIfExists(userID, track.Id); _track != nil {
			if _, editErr := updater.EditText(c, "Track already in queue or playing.", nil); editErr != nil {
				c.Logger.Warn("Failed to edit PM text", "error", editErr)
			}

			if inlineMsgID != "" {
				existRich := buildStatusCardRich(
					"IN QUEUE",
					"Already in Your Queue",
					"Open the player to manage or jump to this track.",
					webAppURL,
					false,
				)
				if editErr := editInlineRichHTML(c, inlineMsgID, existRich); editErr != nil {
					c.Logger.Warn("Failed to edit inline message", "error", editErr)
				}
			}
			return
		}

		userMsg := &td.Message{
			ChatId:   userID,
			SenderId: &td.MessageSenderUser{UserId: userID},
		}

		if err = handleSingleTrack(c, userMsg, updater, track, "", userID, false); err != nil {
			c.Logger.Warn("Failed to play inline track", "error", err)
			if inlineMsgID != "" {
				failRich := buildStatusCardRich("PLAYBACK ERROR", "Could Not Start Track", "Please try again or pick another song.", "", false)
				if editErr := editInlineRichHTML(c, inlineMsgID, failRich); editErr != nil {
					c.Logger.Warn("Failed to edit inline message", "error", editErr)
				}
			}
			return
		}

		if inlineMsgID == "" {
			return
		}

		qLen := room.ChatCache.GetQueueLength(userID)
		if qLen > 1 {
			queueRich := buildQueueRich(qLen, track.Title, track.Channel, track.Url, utils.SecToMin(track.Duration), track.Id, userID, webAppURL)
			if editErr := editInlineRichHTML(c, inlineMsgID, queueRich); editErr != nil {
				c.Logger.Warn("Failed to edit inline queue message", "error", editErr)
			}
		} else {
			nowRich := buildNowStreamingRich(track.Title, track.Channel, track.Url, utils.SecToMin(track.Duration), webAppURL)
			if editErr := editInlineRichHTML(c, inlineMsgID, nowRich); editErr != nil {
				c.Logger.Warn("Failed to edit inline now-streaming message", "error", editErr)
			}
		}
	}()

	return nil
}
