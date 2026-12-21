package bot

import (
	gotdbot "github.com/AshokShau/gotdbot"
	"fmt"
	"regexp"
	"strings"
)

// CustomEmojiIDs maps Unicode emojis (and same-type variants) to Telegram custom_emoji_id values.
var CustomEmojiIDs = map[string]string{
	// Sparkles / Star
	"✦":  "5348097378672975991",
	"✨":  "5994777444651898130",
	"🌟":  "5224596414415256150",

	// Warnings / Alerts
	"⚠️": "5994742986129281025",
	"⚠":  "5994742986129281025",

	// Coins & Checks
	"🪙":  "5256186332669035163",
	"✅":  "6120713655366455614",
	"✓":  "6120713655366455614",
	"✔️": "6120713655366455614",

	// Cross / Block / Stop
	"✕":  "5215273032553078755",
	"❌":  "6120660741369369103",
	"⛔":  "5188187560035234546",
	"🛑":  "5278578973595427038",
	"🚫":  "5278578973595427038",

	// Trophy / Timer / Music / Crown / Flame
	"🏆":  "5337166274587799243",
	"⏳":  "6194737030165959506",
	"⏱":  "5983150113483134607",
	"⏱️": "5983150113483134607",
	"🎵":  "5470135030393090150",
	"🔥":  "5463154755054349837",
	"👑":  "6120766436219555441",

	// Modes / Users / Media / Combat
	"🎭":  "5379917326785198359",
	"🔒":  "5231302159739395058",
	"🧩":  "5341522526772152940",
	"👤":  "6032693626394382504",
	"🎧":  "6041973732166078682",
	"🛡️": "5775887550262546277",
	"🛡":  "5775887550262546277",
	"⚔️": "5904542823167824187",
	"⚔":  "5904542823167824187",

	// Actions / UI / Status
	"🗑":  "5280937468986668044",
	"🗑️": "5280937468986668044",
	"⏭":  "5258508428212445001",
	"⏭️": "5258508428212445001",
	"🎮":  "5472026645659401564",
	"💡":  "6154657967317717391",
	"📅":  "6300808772323379140",
	"📊":  "5814355643892503100",
	"🧪":  "6120713986078937328",
	"🧊":  "5255881578969574929",
	"⚡":  "5400310501521504026",
	"👍":  "5330439909125660568",
	"👎":  "5462902520215002477",
	"💎":  "5393186409202863006",
	"🔴":  "5848290240627740402",
	"🟢":  "5848290240627740402",
}

var (
	tgEmojiTagRe   = regexp.MustCompile(`(?is)<tg-emoji\b[^>]*>.*?</tg-emoji>`)
	htmlTagTokenRe = regexp.MustCompile(`(?is)<[^>]+>`)
)

// ApplyCustomEmojis rewrites mapped Unicode emojis in HTML message text into
// <tg-emoji> tags while preserving existing <tg-emoji> blocks and HTML tags.
func ApplyCustomEmojis(htmlText string) string {
	if htmlText == "" || len(CustomEmojiIDs) == 0 {
		return htmlText
	}

	type pair struct {
		emoji string
		tag   string
	}
	pairs := make([]pair, 0, len(CustomEmojiIDs))
	for k, v := range CustomEmojiIDs {
		v = strings.TrimSpace(v)
		if k == "" || v == "" {
			continue
		}
		pairs = append(pairs, pair{
			emoji: k,
			tag:   fmt.Sprintf(`<tg-emoji emoji-id="%s">%s</tg-emoji>`, v, k),
		})
	}
	if len(pairs) == 0 {
		return htmlText
	}

	// Longest match first so variation selectors (e.g. ⚠️) match before base glyphs.
	for i := 0; i < len(pairs); i++ {
		for j := i + 1; j < len(pairs); j++ {
			if len([]rune(pairs[j].emoji)) > len([]rune(pairs[i].emoji)) {
				pairs[i], pairs[j] = pairs[j], pairs[i]
			}
		}
	}

	args := make([]string, 0, len(pairs)*2)
	for _, p := range pairs {
		args = append(args, p.emoji, p.tag)
	}
	replacer := strings.NewReplacer(args...)

	var tgPlaceholders []string
	protected := tgEmojiTagRe.ReplaceAllStringFunc(htmlText, func(match string) string {
		idx := len(tgPlaceholders)
		tgPlaceholders = append(tgPlaceholders, match)
		return fmt.Sprintf("@@TGEMOJI%d@@", idx)
	})

	var htmlPlaceholders []string
	protected = htmlTagTokenRe.ReplaceAllStringFunc(protected, func(match string) string {
		idx := len(htmlPlaceholders)
		htmlPlaceholders = append(htmlPlaceholders, match)
		return fmt.Sprintf("@@HTMLTAG%d@@", idx)
	})

	out := replacer.Replace(protected)

	for i, tag := range htmlPlaceholders {
		out = strings.ReplaceAll(out, fmt.Sprintf("@@HTMLTAG%d@@", i), tag)
	}
	for i, tag := range tgPlaceholders {
		out = strings.ReplaceAll(out, fmt.Sprintf("@@TGEMOJI%d@@", i), tag)
	}
	return out
}

// SendHTML applies mapped custom emojis to HTML message text and sends via gotdbot.Client.
// Keep inline keyboard button labels and callback alerts untouched.
func SendHTML(c *gotdbot.Client, chatID int64, text string, opts *gotdbot.SendMessageOpts) (*gotdbot.Message, error) {
	formatted := ApplyCustomEmojis(text)
	if opts == nil {
		opts = &gotdbot.SendMessageOpts{ParseMode: gotdbot.ParseModeHTML}
	} else {
		copyOpts := *opts
		if copyOpts.ParseMode == "" {
			copyOpts.ParseMode = gotdbot.ParseModeHTML
		}
		opts = &copyOpts
	}
	return c.SendMessage(chatID, formatted, opts)
}
