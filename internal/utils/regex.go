/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package utils

import "regexp"

var (
	TelegramMessageRegex = regexp.MustCompile(`^https?://(?:www\.)?(?:t\.me|telegram\.me)/(?:([a-zA-Z0-9_]{4,})|c/(\d+))/(\d+)(?:\?.*)?$`)
	publicRe             = regexp.MustCompile(`^https?://(?:www\.)?(?:t\.me|telegram\.me)/([a-zA-Z0-9_]{4,})/(\d+)(?:\?.*)?$`)
	privateRe            = regexp.MustCompile(`^https?://(?:www\.)?(?:t\.me|telegram\.me)/c/(\d+)/(\d+)(?:\?.*)?$`)
)
