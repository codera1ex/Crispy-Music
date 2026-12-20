/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"html"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

var htmlTagRe = regexp.MustCompile(`<[^>]+>`)

func plainCaptionLen(s string) int {
	plain := html.UnescapeString(htmlTagRe.ReplaceAllString(s, ""))
	return utf8.RuneCountInString(plain)
}

func TestHelpCaptionsUnder1024AndDynamicBotName(t *testing.T) {
	const botName = "Melody Music"

	panels := map[string]string{
		"main":           helpMainCaption(botName),
		"games":          func() string { c, _ := buildGamesHelpCard(botName); return c }(),
		"wordgrid":       func() string { c, _ := buildWordGridHelpCard(botName); return c }(),
		"wordgrid_rules": buildWordGridHelpRulesCard(botName),
		"mafia":          func() string { c, _ := buildMafiaHelpCard(botName); return c }(),
		"mafia_rules":    buildMafiaRulesCard(botName),
		"owner_sudo":     func() string { c, _ := buildAdminCmdsCard(botName, 1); return c }(),
	}

	for key, def := range helpCategories {
		capHTML, _, _, totalPages := renderCategoryPage(botName, def, 1)
		if totalPages != 1 {
			t.Fatalf("expected single page for %s, got totalPages=%d", key, totalPages)
		}
		panels[key] = capHTML
	}

	for name, text := range panels {
		if !utf8.ValidString(text) {
			t.Fatalf("panel %s contains invalid UTF-8", name)
		}
		if !strings.Contains(text, botName) || strings.Contains(text, "Crispy Music") {
			t.Fatalf("panel %s did not use dynamic botName=%q: %s", name, botName, text)
		}
		if !strings.Contains(text, "<pre>") || !strings.Contains(text, "</pre>") {
			t.Fatalf("panel %s expected plain <pre>...</pre> block: %s", name, text)
		}
		if strings.Contains(text, "<blockquote>") || strings.Contains(text, "<code>") {
			t.Fatalf("panel %s should not contain <blockquote> or <code> tags: %s", name, text)
		}
		if n := plainCaptionLen(text); n >= 1024 {
			t.Fatalf("panel %s exceeds 1024 plain chars (%d): %s", name, n, text)
		}
	}
}
