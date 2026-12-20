package bot

import (
	"fmt"
	"html"
	"strings"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/room"

	td "github.com/AshokShau/gotdbot"
)

func isGroupHelpAdmin(c *td.Client, m *td.Message) bool {
	if m == nil {
		return false
	}
	if isDev(c, m) {
		return true
	}
	if chatSender, ok := m.SenderId.(*td.MessageSenderChat); ok && chatSender.ChatId == m.ChatId {
		return true
	}
	userID := m.SenderID()
	if userID == 0 {
		return false
	}
	if c == nil {
		return false
	}
	member, err := room.GetUserAdmin(c, m.ChatId, userID, false)
	if err != nil || member == nil {
		return false
	}
	switch member.Status.(type) {
	case *td.ChatMemberStatusCreator, *td.ChatMemberStatusAdministrator:
		return true
	default:
		return false
	}
}

func helpHandler(c *td.Client, m *td.Message) error {
	if !m.IsPrivate() {
		deleteCmd(c, m)
		botName, botUsername := botIdentity(c)

		groupKey := "help_guser"
		categoryKey := "help_user"
		if isGroupHelpAdmin(c, m) {
			groupKey = "help_gadmin"
			categoryKey = "help_admin"
		}

		captionHTML, _, page, totalPages := renderCategoryPage(botName, helpCategories[categoryKey], 1)
		_, err := c.SendMessage(m.ChatId, captionHTML, &td.SendMessageOpts{
			ParseMode:             "HTML",
			DisableWebPagePreview: true,
			ReplyMarkup:           helpGroupCategoryKeyboard(groupKey, page, totalPages, botUsername),
		})
		return err
	}

	return sendHelpMainMenu(c, m.ChatId)
}

func sendMenuWidget(c *td.Client, m *td.Message, view string) error {
	username := c.Me().Usernames.EditableUsername
	if username == "" {
		return fmt.Errorf("bot username is unavailable")
	}
	name := html.EscapeString(c.Me().FirstName)
	if name == "" {
		name = "Crispy Music"
	}
	viewer := html.EscapeString(firstName(c, m))
	if viewer == "" {
		viewer = "there"
	}
	widget := strings.NewReplacer(
		"{{BOT}}", name,
		"{{VIEWER}}", viewer,
		"{{VIEW}}", view,
		"{{ADD_URL}}", "https://t.me/"+username+"?startgroup=true",
		"{{SUPPORT_URL}}", html.EscapeString(config.SupportGroup),
	).Replace(menuWidgetHTML)
	caption := "Crispy Music · Synchronized rooms in Telegram. Use /help for commands and /privacy for data use."
	_, err := m.ReplyWidget(c, widget, &td.SendWidgetOpts{
		Caption:      caption,
		Width:        0,
		Height:       0,
		AllowQueries: true,
	})
	return err
}

const menuFAQData = `<details class="faq-item"><summary class="faq-question">How do I start listening?</summary><p class="faq-answer">Add the bot to a group, send /play with a song or link, then use /player to join the room.</p></details><details class="faq-item"><summary class="faq-question">What music can I play?</summary><p class="faq-answer">Search for songs or use supported YouTube, Spotify, SoundCloud, and Telegram audio links.</p></details><details class="faq-item"><summary class="faq-question">Who can control playback?</summary><p class="faq-answer">The chat owner sets play permissions with /settings. Some controls require admin or authorized access.</p></details><details class="faq-item"><summary class="faq-question">Where can I read about privacy?</summary><p class="faq-answer">Send /privacy for data use, room visibility, and deletion requests.</p></details>`

func menuWidgetQueryHandler(c *td.Client, q *td.UpdateNewWidgetQuery) error {
	return q.Answer(c, menuFAQData)
}

const menuWidgetHTML = `<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"><style>
:root{color-scheme:dark light;font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;font-size:14px}
*{box-sizing:border-box}html,body{width:100%;max-width:100%;margin:0}body{padding:8px;background:#09090b;color:#f4f4f5;line-height:1.35;overflow:hidden}
.shell{width:100%;min-width:0;padding:14px;border:1px solid rgba(255,255,255,.1);border-radius:18px;background:#111116;box-shadow:0 12px 36px rgba(139,92,246,.12)}
.head{display:flex;align-items:center;gap:10px;min-width:0;margin-bottom:12px}.head>div:last-child{min-width:0}.mark{width:38px;height:38px;flex:none;border-radius:12px;background:linear-gradient(135deg,#8b5cf6,#6366f1);color:#fff;display:grid;place-items:center;font-size:19px;box-shadow:0 4px 14px rgba(139,92,246,.35)}.title{overflow:hidden;text-overflow:ellipsis;white-space:nowrap;font-weight:700;font-size:16px;letter-spacing:-.02em}.sub,.hint,.eyebrow{color:#a1a1aa;font-size:12px}.sub{overflow:hidden;text-overflow:ellipsis;white-space:nowrap}.hint,.eyebrow{letter-spacing:.07em;text-transform:uppercase;font-weight:700}.hero{font-size:19px;font-weight:700;letter-spacing:-.03em;line-height:1.18;margin:5px 0 6px}.lead{color:#a1a1aa;font-size:13px;line-height:1.4;margin:0 0 12px}.eyebrow{margin:0 0 5px}
.tabs{display:flex;gap:4px;background:#09090b;border:1px solid rgba(255,255,255,.07);border-radius:12px;padding:4px;margin-bottom:14px}.tab{flex:1;min-width:0;min-height:36px;background:transparent;border:0;border-radius:10px;color:#a1a1aa;font-family:inherit;font-size:13px;font-weight:650}.tab.active{background:rgba(139,92,246,.2);color:#c4b5fd}
.grid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:8px}.tile,.action,.category{border:1px solid rgba(255,255,255,.09);background:#18181f;color:#f4f4f5;border-radius:12px;font-family:inherit}.tile{display:block;width:100%;min-width:0;min-height:90px;padding:9px;text-align:left;overflow:hidden}.icon{width:29px;height:29px;display:grid;place-items:center;margin-bottom:7px;border-radius:9px;background:rgba(139,92,246,.2);color:#c4b5fd;font-size:17px}.tile:nth-child(2) .icon{background:rgba(6,182,212,.18);color:#67e8f9}.tile:nth-child(3) .icon{background:rgba(99,102,241,.22);color:#a5b4fc}.tile:nth-child(4) .icon{background:rgba(217,70,239,.18);color:#f0abfc}.tile strong,.tile small{display:block;overflow-wrap:anywhere}.tile strong{font-size:12px;line-height:1.2}.tile small{font-size:11px;color:#a1a1aa;margin-top:2px;line-height:1.2}
.action{display:grid;place-items:center;min-width:0;min-height:42px;text-align:center;text-decoration:none;padding:8px;margin-top:8px;font-size:12px;font-weight:650;line-height:1.2}.primary{background:linear-gradient(135deg,#8b5cf6,#6d28d9);border-color:rgba(139,92,246,.5);color:#fff;font-size:13px}.actions{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:8px}
#categories{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:8px}.category{display:block;width:100%;min-width:0;min-height:72px;padding:9px;text-align:left;overflow:hidden}.cat-icon{width:28px;height:28px;display:grid;place-items:center;margin-bottom:7px;border-radius:9px;background:#8b5cf6;color:#fff;font-size:15px}.category:nth-child(2) .cat-icon{background:#06b6d4}.category:nth-child(3) .cat-icon{background:#a855f7}.category:nth-child(4) .cat-icon{background:#6366f1}.category:nth-child(5) .cat-icon{background:#0ea5e9}.category:nth-child(6) .cat-icon{background:#ec4899}.category strong{display:block;font-size:12px;line-height:1.2}.commands{display:none}.commands.active{display:block}.row{display:flex;width:100%;gap:8px;padding:9px 0;text-align:left;background:transparent;color:inherit;border:0;border-bottom:1px solid rgba(255,255,255,.08);font-family:inherit;cursor:pointer}.row:last-child{border-bottom:0}.row:active{background:rgba(139,92,246,.14)}.copy-hint{font-size:11px;color:#a1a1aa;margin:0 0 4px}.cmd{color:#c4b5fd;font-weight:700;min-width:0;width:39%;flex:none;font-size:11px;overflow-wrap:anywhere}.desc{color:#f4f4f5;font-size:11px;line-height:1.25;min-width:0}.back{background:transparent;color:#c4b5fd;border:0;padding:5px 0 9px;font-family:inherit;font-size:12px;font-weight:650}.faq-item{background:#18181f;border:1px solid rgba(255,255,255,.09);border-radius:12px;margin:7px 0}.faq-question{display:block;width:100%;padding:11px;text-align:left;color:inherit;font:inherit;font-weight:650;cursor:pointer}.faq-question:before{content:"▸";color:#c4b5fd;margin-right:8px}.faq-item[open] .faq-question:before{content:"▾"}.faq-answer{display:none;margin:0;padding:0 11px 11px;color:#a1a1aa;font-size:12px;line-height:1.4}.faq-item[open] .faq-answer{display:block}.panel{display:none}.panel.active{display:block}.panel.detail>.eyebrow,.panel.detail>.hero,.panel.detail>.lead,.panel.detail>.actions{display:none}button{cursor:pointer}button:active,.action:active{opacity:.8}@media(max-width:280px){#categories{grid-template-columns:1fr}.category{min-height:60px}.cat-icon{float:left;margin:0 9px 0 0}}
@media(prefers-color-scheme:light){body{background:#f4f4f8;color:#18181b}.shell{background:#ffffff;border-color:#e4e4e7;box-shadow:0 8px 24px rgba(139,92,246,.08)}.sub,.hint,.eyebrow,.lead,.tile small{color:#52525b}.tabs{background:#f4f4f8;border-color:#e4e4e7}.tab{color:#52525b}.tab.active{background:rgba(139,92,246,.14);color:#6d28d9}.tile,.action,.category,.faq-item{background:#fafafa;border-color:#e4e4e7;color:#18181b}.faq-answer{color:#52525b}.faq-question:before{color:#6d28d9}.primary{background:linear-gradient(135deg,#8b5cf6,#6d28d9);border-color:#7c3aed;color:#fff}.icon{background:rgba(139,92,246,.14);color:#6d28d9}.row{border-color:#e4e4e7}.cmd,.back{color:#6d28d9}.desc{color:#27272a}}
</style></head><body><main class="shell"><header class="head"><div class="mark">♫</div><div><div class="title">{{BOT}}</div><div class="sub">Music together, right in Telegram</div></div></header><nav class="tabs"><button class="tab" data-tab="home">Start</button><button class="tab" data-tab="help">Commands</button><button class="tab" data-tab="faq">FAQ</button></nav>
<section class="panel" id="home"><div class="hint">HELLO, {{VIEWER}}</div><h1 class="hero">Your group, your soundtrack.</h1><p class="lead">Add the bot to a group, share a song, and listen in sync in the Web Player.</p><div class="grid"><button class="tile" data-open-category="listen"><span class="icon">▶</span><span><strong>Play anything</strong><small>/play song or link</small></span></button><button class="tile" data-open-category="queue"><span class="icon">▤</span><span><strong>Queue together</strong><small>/queue to see what's next</small></span></button><button class="tile" data-open-category="general"><span class="icon">◎</span><span><strong>Open the room</strong><small>/player in your group</small></span></button><button class="tile" data-open-category="playlist"><span class="icon">♡</span><span><strong>Keep favorites</strong><small>Personal playlists</small></span></button></div><a class="action primary" href="{{ADD_URL}}">＋ Add to a group</a><div class="actions"><button class="action" data-tab="help">Explore commands</button><a class="action" href="{{SUPPORT_URL}}">Get support</a></div></section>
<section class="panel" id="help"><div class="eyebrow">COMMAND GUIDE</div><h1 class="hero">Find your next move.</h1><p class="lead">Tap a section for commands and what they do.</p><div id="categories"><button class="category" data-category="listen"><span class="cat-icon" aria-hidden="true">▶</span><strong>Play &amp; control</strong></button><button class="category" data-category="queue"><span class="cat-icon" aria-hidden="true">▤</span><strong>Queue</strong></button><button class="category" data-category="playlist"><span class="cat-icon" aria-hidden="true">♡</span><strong>Your playlists</strong></button><button class="category" data-category="room"><span class="cat-icon" aria-hidden="true">⚙</span><strong>Room &amp; access</strong></button><button class="category" data-category="general"><span class="cat-icon" aria-hidden="true">◎</span><strong>General &amp; support</strong></button><button class="category" data-category="developer"><span class="cat-icon" aria-hidden="true">⌘</span><strong>Developer</strong></button></div><div class="commands" id="command-list"><button class="back" id="back">← All sections</button><div class="eyebrow" id="section-title"></div><p class="copy-hint" id="copy-hint">Tap a command to copy it</p><div id="rows"></div></div></section><section class="panel" id="faq"><h1 class="hero">Quick answers.</h1><div id="faq-list" class="faq-list"></div></section></main><script>
const groups={listen:{title:'Play & control',items:[['/play song','Play a song or link.'],['/fplay song','Play next, ahead of the queue.'],['/pause','Pause playback.'],['/resume','Resume playback.'],['/seek seconds','Jump to a position.'],['/stop','Stop and clear the room.']]},queue:{title:'Queue',items:[['/queue','See upcoming tracks.'],['/skip','Skip the current track.'],['/remove index','Remove a queued track.'],['/loop 0–10','Repeat the current track.']]},playlist:{title:'Your playlists',items:[['/createplaylist','Create a playlist.'],['/deleteplaylist','Delete a playlist.'],['/addtoplaylist','Save a track.'],['/removefromplaylist','Remove a saved track.'],['/playlistinfo','View playlist details.'],['/myplaylists','List your playlists.']]},room:{title:'Room & access',items:[['/settings','Manage room settings; chat owner.'],['/auth','Authorize a user; admin.'],['/removeAuth','Remove authorization; admin.'],['/auths','List authorized users; admin.'],['/reload','Refresh admin cache; admin.']]},general:{title:'General & support',items:[['/player','Open the Web Player.'],['/start','Show the welcome card.'],['/help','Show this guide.'],['/ping','Check bot response and uptime.'],['/privacy','Read data use and deletion details.']]},developer:{title:'Developer',items:[['/stats','Bot and hosting statistics.'],['/av','Active voice and video chats.'],['/logger','Logging configuration.']]}};
let faqLoaded=false;function loadFAQ(){if(faqLoaded)return;const box=document.getElementById('faq-list');box.textContent='Loading answers…';if(typeof TelegramWidget.request!=='function'){box.textContent='FAQ needs a newer Telegram client.';return}TelegramWidget.request('menu:faq').then(a=>{if(!a.result)throw Error('empty FAQ');box.innerHTML=a.result;faqLoaded=true}).catch(()=>box.textContent='Answers unavailable. Try again, or use Start → Get support.')}function tab(name){document.querySelectorAll('.panel').forEach(e=>e.classList.toggle('active',e.id===name));document.querySelectorAll('.tab').forEach(e=>e.classList.toggle('active',e.dataset.tab===name));if(name==='faq')loadFAQ()}document.querySelectorAll('[data-tab]').forEach(e=>e.addEventListener('click',()=>tab(e.dataset.tab)));
document.querySelectorAll('[data-open-category]').forEach(e=>e.addEventListener('click',()=>{tab('help');document.querySelector('[data-category="'+e.dataset.openCategory+'"]').click()}));document.querySelectorAll('[data-category]').forEach(e=>e.addEventListener('click',()=>{const g=groups[e.dataset.category];document.getElementById('section-title').textContent=g.title;const rows=document.getElementById('rows');rows.textContent='';g.items.forEach(([command,description])=>{const row=document.createElement('button');row.type='button';row.className='row';row.setAttribute('aria-label','Copy '+command.split(' ')[0]);const a=document.createElement('span');a.className='cmd';a.textContent=command+'  ⧉';const b=document.createElement('span');b.className='desc';b.textContent=description;row.append(a,b);row.addEventListener('click',()=>{if(typeof TelegramWidget.copyText==='function')TelegramWidget.copyText(command.split(' ')[0])});rows.append(row)});document.getElementById('categories').style.display='none';document.getElementById('command-list').classList.add('active');document.getElementById('help').classList.add('detail')}));document.getElementById('back').addEventListener('click',()=>{document.getElementById('categories').style.display='';document.getElementById('command-list').classList.remove('active');document.getElementById('help').classList.remove('detail')});tab('{{VIEW}}');if(typeof TelegramWidget.copyText!=='function')document.getElementById('copy-hint').textContent='Copy requires a newer Telegram client';TelegramWidget.ready();
</script></body></html>`
