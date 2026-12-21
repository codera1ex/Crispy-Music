package bot

import (
	"fmt"
	"regexp"
	"strings"

	gotdbot "github.com/AshokShau/gotdbot"
)

// CustomEmojiIDs maps Unicode emojis (and same-type variants) to Telegram custom_emoji_id values.
var CustomEmojiIDs = map[string]string{
	// Sparkles / Star
	"✨":  "5890925363067886150",

	// Warnings / Alerts
	"⚠️": "5994742986129281025",
	"⚠":  "5316554554735607106",

	// Coins & Checks
	"🪙":  "5904462880941545555",
	"✅":  "5774022692642492953",
	"✔️": "5774022692642492953",

	// Cross / Block / Stop
	"❌":  "5316660455744223443",
	"🚫":  "5316660455744223443",
	"⛔":  "5319112319429523945",
	"🛑":  "5319112319429523945",

	// Trophy / Timer / Music / Crown / Flame
	"🏆":  "6087127285989641668",
	"⏳":  "5891211339170326418",
	"⏱":  "5936170807716745162",
	"⏱️": "5936170807716745162",
	"🎵":  "5938473438468378529",
	"🔥":  "5316924123786524990",
	"👑":  "6041904995509473388",

	// Modes / Users / Media / Combat
	"🎭":  "6032625495328165724",
	"🔒":  "6037249452824072506",
	"🧩":  "5837069325034331827",
	"👤":  "6035084557378654059",
	"🎧":  "6041973732166078682",
	"🛡️": "6030445631921721471",
	"🛡":  "6030445631921721471",
	"⚔️": "5408935401442267103",
	"⚔":  "5408935401442267103",

	// Actions / UI / Status
	"🗑":  "6039522349517115015",
	"🗑️": "6039522349517115015",
	"⏭":  "5769248574499983619",
	"⏭️": "5769248574499983619",
	"🎮":  "5938413566624272793",
	"💡":  "5767288287001580715",
	"📅":  "5890937706803894250",
	"📊":  "5936143551854285132",
	"🧪":  "5316570171236694774",
	"🧊":  "5316599316884766402",
	"⚡":  "5881806211195605908",
	"👍":  "6041720006973067267",
	"👎":  "6051145132315517231",
	"📖":  "6116027330650444400",
	"💎":  "6039389158286300079",
	"🔴":  "5042042652019655612",
	"🟢":  "6084897373329296142",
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

// EditHTML applies mapped custom emojis to HTML message edits while preserving
// inline keyboard buttons and callback alerts.
func EditHTML(msg *gotdbot.Message, c *gotdbot.Client, text string, opts *gotdbot.EditMessageTextOpts) (*gotdbot.Message, error) {
	formatted := ApplyCustomEmojis(text)
	if opts == nil {
		opts = &gotdbot.EditMessageTextOpts{ParseMode: gotdbot.ParseModeHTML}
	} else {
		copyOpts := *opts
		if copyOpts.ParseMode == "" {
			copyOpts.ParseMode = gotdbot.ParseModeHTML
		}
		opts = &copyOpts
	}
	return msg.EditText(c, formatted, opts)
}

// ApplyEmojiCaption rewrites mapped custom emojis for photo/animation captions.
func ApplyEmojiCaption(caption string) string {
	return ApplyCustomEmojis(caption)
}

// ReplyHTML applies mapped custom emojis to HTML reply text while preserving
// inline keyboard buttons and callback alerts.
func ReplyHTML(m *gotdbot.Message, c *gotdbot.Client, text string, opts *gotdbot.SendMessageOpts) (*gotdbot.Message, error) {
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
	return m.ReplyText(c, formatted, opts)
}

// EditChatHTML applies mapped custom emojis to direct client EditMessageText calls.
func EditChatHTML(c *gotdbot.Client, chatID int64, messageID int64, text string, opts *gotdbot.EditMessageTextOpts) (*gotdbot.Message, error) {
	formatted := ApplyCustomEmojis(text)
	if opts == nil {
		opts = &gotdbot.EditMessageTextOpts{ParseMode: gotdbot.ParseModeHTML}
	} else {
		copyOpts := *opts
		if copyOpts.ParseMode == "" {
			copyOpts.ParseMode = gotdbot.ParseModeHTML
		}
		opts = &copyOpts
	}
	return c.EditMessageText(chatID, messageID, formatted, opts)
}
