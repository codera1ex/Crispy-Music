/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"github.com/codera1ex/crispy-music/internal/utils"
	"context"
	"errors"
	"fmt"
	"strings"
)

func GetRecommendations(ctx context.Context, targetURL string, limit int) ([]utils.GetUrlTrack, error) {
	if limit <= 0 {
		limit = 15
	}

	urlToUse := strings.TrimSpace(targetURL)
	if urlToUse == "" {
		return nil, errors.New("no track URL or query provided for recommendations")
	}

	seedID := ""
	if !strings.HasPrefix(strings.ToLower(urlToUse), "http://") && !strings.HasPrefix(strings.ToLower(urlToUse), "https://") {
		matches, err := searchYouTube(urlToUse, 1, ctx)
		if err != nil {
			return nil, fmt.Errorf("find recommendation seed: %w", err)
		}
		if len(matches) == 0 {
			return nil, errors.New("no matching track found for recommendations")
		}
		urlToUse = matches[0].Url
		seedID = matches[0].Id
	}

	wrapper := NewDlWrapper(urlToUse)
	recTracks, err := wrapper.GetRecommendations(ctx, urlToUse)
	if err != nil {
		return nil, err
	}
	if recTracks == nil || len(recTracks.Results) == 0 {
		return nil, errors.New("no recommendation tracks found")
	}

	if seedID == "" {
		seedID = extractVideoID(urlToUse)
	}
	uniqueTracks := filterVibeRecommendations(recTracks.Results, seedID, urlToUse, "", limit)

	if len(uniqueTracks) == 0 {
		return nil, errors.New("no unique recommendation tracks found")
	}

	return uniqueTracks, nil
}
