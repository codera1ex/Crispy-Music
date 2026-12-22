/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package stream

import (
	"github.com/codera1ex/crispy-music/internal/utils"
	"context"
	"strings"
)

// service defines a standard interface for interacting with various music services.
// This allows for a unified approach to handling different platforms like YouTube, Spotify, etc.
type service interface {
	// isValid determines if the service can handle the given query.
	isValid() bool
	// getInfo retrieves metadata for a track or playlist.
	getInfo() (*utils.PlatformTracks, error)
	// search queries the service for a track.
	search() (*utils.PlatformTracks, error)
	// getTrack fetches detailed information for a single track.
	getTrack() (*utils.TrackInfo, error)
	// downloadTrack handles the download of a track.
	downloadTrack(trackInfo *utils.TrackInfo, video bool) (string, error)
	// getRecommendations fetches recommended tracks for a given track URL.
	getRecommendations(ctx context.Context, url string) (*utils.PlatformTracks, error)
}

// DlWrapper provides a unified interface for music service interactions.
type DlWrapper struct {
	query   string
	service service
}

// NewDlWrapper selects the appropriate musicService based on the query format or configuration defaults.
func NewDlWrapper(query string) *DlWrapper {
	yt := newYouTubeData(query)
	api := newApiData(query)

	var chosen service
	if yt.isValid() {
		chosen = yt
	} else if api.isValid() {
		chosen = api
	} else {
		chosen = yt
	}

	return &DlWrapper{
		query:   strings.TrimSpace(query),
		service: chosen,
	}
}

// IsValid checks if the underlying service can handle the query.
func (d *DlWrapper) IsValid() bool {
	return d.service != nil && d.service.isValid()
}

// GetInfo retrieves metadata by delegating the call to the wrapped service with short-term TTL + singleflight caching.
func (d *DlWrapper) GetInfo() (*utils.PlatformTracks, error) {
	if d.query == "" {
		return d.service.getInfo()
	}
	val, err := lookupCache.do("info:"+d.query, func() (any, error) {
		return d.service.getInfo()
	})
	if err != nil || val == nil {
		return nil, err
	}
	return val.(*utils.PlatformTracks), nil
}

// Search performs a search by delegating the call to the wrapped service with short-term TTL + singleflight caching.
func (d *DlWrapper) Search() (*utils.PlatformTracks, error) {
	if d.query == "" {
		return d.service.search()
	}
	val, err := lookupCache.do("search:"+strings.ToLower(d.query), func() (any, error) {
		return d.service.search()
	})
	if err != nil || val == nil {
		return nil, err
	}
	return val.(*utils.PlatformTracks), nil
}

// GetTrack retrieves detailed track information by delegating the call to the wrapped service with short-term TTL + singleflight caching.
func (d *DlWrapper) GetTrack() (*utils.TrackInfo, error) {
	if d.query == "" {
		return d.service.getTrack()
	}
	val, err := lookupCache.do("track:"+d.query, func() (any, error) {
		return d.service.getTrack()
	})
	if err != nil || val == nil {
		return nil, err
	}
	return val.(*utils.TrackInfo), nil
}

// DownloadTrack downloads a track by delegating the call to the wrapped service.
// It returns the file path of the downloaded track or an error if the download fails.
type ctxDownloadService interface {
	downloadTrackCtx(ctx context.Context, trackInfo *utils.TrackInfo, video bool) (string, error)
}

func (d *DlWrapper) DownloadTrack(info *utils.TrackInfo, video bool) (string, error) {
	return d.service.downloadTrack(info, video)
}

// DownloadTrackCtx propagates cancellation across download tiers.
func (d *DlWrapper) DownloadTrackCtx(ctx context.Context, info *utils.TrackInfo, video bool) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if cs, ok := d.service.(ctxDownloadService); ok {
		return cs.downloadTrackCtx(ctx, info, video)
	}
	return d.service.downloadTrack(info, video)
}

// GetRecommendations retrieves recommended tracks by delegating the call to the wrapped service.
func (d *DlWrapper) GetRecommendations(ctx context.Context, url string) (*utils.PlatformTracks, error) {
	if d.service == nil {
		return nil, nil
	}
	return d.service.getRecommendations(ctx, url)
}
