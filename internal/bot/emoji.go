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
	"🎵":  "5388821717407782971",
	"🔥":  "5316924123786524990",
	"👑":  "6041904995509473388",

	// Modes / Users / Media / Combat
	"🎭":  "5379917326785198359",
	"🔒":  "6037249452824072506",
	"🧩":  "5837069325034331827",
	"👤":  "6035084557378654059",
	"🎧":  "6041973732166078682",
	"🛡️": "5348129380474306311",
	"🛡":  "5348129380474306311",
	"⚔️": "5408935401442267103",
	"⚔":  "5408935401442267103",

	// Actions / UI / Status
	"🗑":  "6039522349517115015",
	"🗑️": "6039522349517115015",
	"⏭":  "5769248574499983619",
	"⏭️": "5769248574499983619",
	"🎮":  "4972415571384599106",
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

	// Batch 2 (Settings, Media, Mafia & Economy)
	"⚙️":  "5258096772776991776",
	"⚙":   "5258096772776991776",
	"🎶":  "5938473438468378529",
	"🔇":  "5890838600433536921",
	"🏷️":  "5836690092306992715",
	"🏷":   "5836690092306992715",
	"🚀":  "5258332798409783582",
	"🔄":  "5346269127059196142",
	"⚖️":  "5400250414929041085",
	"⚖":   "5400250414929041085",
	"🌍":  "5363817109300200686",
	"🌙":  "6042057724546520078",
	"🏅":  "5195111279244619776",
	"🎖️":  "5411418485244832622",
	"🎖":   "5411418485244832622",
	"🏦":  "5264895611517300926",
	"🏥":  "5220228746207831231",
	"💣":  "6185694367366255153",
	"💬":  "5819022220348886685",
	"🔍":  "5431420628978641216",

	// Batch 3 (Mafia, WordGrid & Admin)
	"🔫":  "6120482173809070536",
	"🔵":  "5427181942934088912",
	"🕊️":  "5309926458125203145",
	"🕊":   "5309926458125203145",
	"🕵️":  "5429571366384842791",
	"🕵":   "5429571366384842791",
	"🎛️":  "4967490064234840998",
	"🎛":   "4967490064234840998",
	"🗳️":  "5291765725784981665",
	"🗳":   "5291765725784981665",
	"🚗":  "5233638613358486264",
	"🤡":  "5474320652116716605",
	"🧑":  "6188206545277291962",
	"🦅":  "5199474772743835366",
	"🧹":  "5202215043483050555",
	"🖼️":  "5927169041595634481",
	"🖼":   "5927169041595634481",

	// Batch 4 (Playback Controls & Alerts)
	"▶️":  "5314479922322884034",
	"▶":   "5314479922322884034",
	"⏸️":  "5264727218734524899",
	"⏸":   "5264727218734524899",
	"👀":  "5233246225146332642",
	"🚨":  "5248979399021185028",
	"🫠":  "5445350865776941647",

	// Symbols mapped with valid Unicode emoji fallbacks
	"✦":  "6041905768603586641",
	"✓":  "5774022692642492953",
	"»":  "5274112486780463602",

	// Batch 5 (WordGrid Categories, Medals, Audio & UI)
	"🔀":  "6030657343744644592",
	"🔐":  "5472308992514464048",
	"📄":  "5359778044745622115",
	"✉️":  "5433811242135331842",
	"✉":   "5433811242135331842",
	"🔓":  "6034962180875490251",
	"✈️":  "6235497970612051495",
	"✈":   "6235497970612051495",
	"🤝":  "6048774632490671372",
	"🥇":  "5280735858926822987",
	"🥈":  "5283195573812340110",
	"🥉":  "5282750778409233531",
	"☀️":  "5258391463368105059",
	"☀":   "5258391463368105059",
	"⚽":  "6042069608721027027",
	"🌐":  "5776233299424843260",
	"🌿":  "5316784421385287192",
	"🍕":  "6293817278530063863",
	"🎤":  "6168184331161310426",
	"🎚️":  "5771449289972650710",
	"🎚":   "5771449289972650710",
	"🎨":  "5814690801665446789",
	"🎬":  "5937999673510858217",
	"🧭":  "6032949275732742941",
	"🏠":  "5465226866321268133",
	"🏰":  "5429403746696189687",
	"🐾":  "5994514442329526313",
	"👥":  "6032609071373226027",
	"💋":  "5262962824694488594",
	"💤":  "5316854201718947305",
	"💰":  "5902206159095339799",
	"📈":  "5938539885907415367",
	"📚":  "5463193955220855841",
	"📢":  "6039422865189638057",
	"🔊":  "5890997763331591703",
	"🔎":  "6032850693348399258",
	"🔑":  "6118344813398986544",
	"🔔":  "5316773525053258010",
	"📋":  "5766994197705921104",
	"😴":  "5116477497571017377",
	// Help section headers
	"💿": "5404334529395585385",

}

var (
	tgEmojiTagRe   = regexp.MustCompile(`(?is)<tg-emoji\b[^>]*>.*?</tg-emoji>|<pre\b[^>]*>.*?</pre>|<code\b[^>]*>.*?</code>`)
	customEmojiFallbacks = map[string]string{
		"✦": "✨",
		"✓": "✅",
		"»": "⏩",
	}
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
			tag:   fmt.Sprintf(`<tg-emoji emoji-id="%s">%s</tg-emoji>`, v, func() string {
				if fb, ok := customEmojiFallbacks[k]; ok {
					return fb
				}
				return k
			}()),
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
