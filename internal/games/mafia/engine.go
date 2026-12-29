/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package mafia

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const MaxDetectiveShots = 2

// Phase represents the current stage of a Mafia game room.
type Phase string

const (
	PhaseRegistration Phase = "registration"
	PhaseNight        Phase = "night"
	PhaseMorning      Phase = "morning"
	PhaseDay          Phase = "day"
	PhaseVote         Phase = "vote"
	PhaseDefense      Phase = "defense"
	PhaseJudgement    Phase = "judgement"
	PhaseKamikaze     Phase = "kamikaze"
	PhaseEnded        Phase = "ended"
)

// Verdict represents a judgement vote option.
type Verdict string

const (
	VerdictGuilty   Verdict = "guilty"
	VerdictInnocent Verdict = "innocent"
)

var (
	ErrGameAlreadyActive = errors.New("a Mafia game is already active in this chat")
	ErrNoActiveGame      = errors.New("no active Mafia game in this chat")
	ErrNotRegistration   = errors.New("registration is closed")
	ErrAlreadyJoined     = errors.New("you have already joined this game")
	ErrAlreadyInRoom     = errors.New("leave or finish your current Mafia game before joining another")
	ErrStaleCallback     = errors.New("this game round has ended")
	ErrRoomFull          = errors.New("the game room is full")
	ErrNotEnoughPlayers  = errors.New("not enough players to start")
	ErrUnauthorized      = errors.New("only the game starter or a group admin can perform this action")
	ErrInvalidPhase      = errors.New("action is not valid in the current phase")
	ErrPlayerNotAlive    = errors.New("only alive players can perform this action")
	ErrInvalidTarget     = errors.New("invalid target player")
	ErrCannotVoteSelf    = errors.New("the accused cannot vote on their own judgement")
	ErrNotInGame         = errors.New("you are not in this Mafia game")
)

// InlineButton represents a platform-agnostic inline keyboard button.
type InlineButton struct {
	Text         string
	CallbackData string
	URL          string
}

// InlineKeyboard represents a platform-agnostic inline keyboard markup.
type InlineKeyboard struct {
	Rows [][]InlineButton
}

// Dispatcher handles outbound group messages, DMs, and lifecycle callbacks.
type Dispatcher interface {
	SendGroupMessage(chatID int64, htmlText string, keyboard *InlineKeyboard)
	SendDM(userID int64, htmlText string, keyboard *InlineKeyboard) error
	OnGameEnded(chatID int64, playerIDs []int64)
}

// NightMuteHandler is an optional Dispatcher extension for muting/unmuting group chat at Night.
type NightMuteHandler interface {
	OnNightMute(chatID int64)
	OnNightUnmute(chatID int64)
}

// NotifyMeHandler is an optional Dispatcher extension for sending "Notify Me for Next Game" DMs.
type NotifyMeHandler interface {
	OnNotifyMePrompt(chatID int64, userIDs []int64)
}

// GameResult describes the outcome of a finished or cancelled Mafia game.
type GameResult struct {
	GameID           string
	ChatID           int64
	Cancelled        bool
	PlayerCount      int
	WinnerTeam       Team
	WinnerName       string
	WinnerIDs        []int64
	StatsPersistence string // durable, durable_pending, unconfirmed, local_only, not_applicable
}

// Config controls room limits and phase durations.
type Config struct {
	MinPlayers            int
	MaxPlayers            int
	RegistrationDuration  time.Duration
	StartDelay            time.Duration
	MorningDuration       time.Duration
	NightDuration         time.Duration
	DayDuration           time.Duration
	VoteDuration          time.Duration
	DefenseDuration       time.Duration
	JudgementDuration     time.Duration
	KamikazeDuration      time.Duration
	ShowRolesOnDeath      bool
	BuffsEnabled          bool
	DetectiveShootEnabled bool
}

// DefaultConfig returns production Mafia timings and limits.
func DefaultConfig() Config {
	return Config{
		MinPlayers:           4,
		MaxPlayers:           12,
		RegistrationDuration: 60 * time.Second,
		StartDelay:           5 * time.Second,
		MorningDuration:      4 * time.Second,
		NightDuration:        60 * time.Second,
		DayDuration:          120 * time.Second,
		VoteDuration:         30 * time.Second,
		DefenseDuration:      30 * time.Second,
		JudgementDuration:    30 * time.Second,
		KamikazeDuration:     20 * time.Second,
		ShowRolesOnDeath:     true,
		BuffsEnabled:         true,
	}
}

// Player represents a participant in a Mafia game.
type Player struct {
	ID                 int64
	Name               string
	Username           string
	Alive              bool
	Role               Role
	Team               Team
	TargetID           int64
	BlockedBy          int64
	HealedBy           int64
	ProtectedBy        int64
	HasShield          bool
	HasFakeID          bool
	LuckyEscapeUsed    bool
	DetectiveShotsUsed int
}

// NightAction records a player's submitted night action.
type NightAction struct {
	Action         ActionType
	TargetID       int64
	SecondTargetID int64
}

// RoomSnapshot is a read-only view of a GameRoom's state.
type RoomSnapshot struct {
	ChatID      int64
	StarterID   int64
	Phase       Phase
	Round       int
	Players     []Player
	AliveCount  int
	TimeLeft    time.Duration
	NominatedID int64
	WinnerTeam  Team
	WinnerName  string
	MinPlayers  int
	MaxPlayers  int
}

type outboundGroupMsg struct {
	text     string
	keyboard *InlineKeyboard
}

type outboundDM struct {
	userID   int64
	userName string
	text     string
	keyboard *InlineKeyboard
}

// GameRoom encapsulates the isolated state machine for a single chat_id.
type GameRoom struct {
	mu          sync.RWMutex
	gameID      string
	chatID      int64
	starterID   int64
	botUsername string
	cfg         Config
	dispatcher  Dispatcher
	onGameEnded func(GameResult)
	buffStore   BuffStore

	ctx    context.Context
	cancel context.CancelFunc

	phase           Phase
	round           int
	players         map[int64]*Player
	playerOrder     []int64
	nightActions    map[int64]NightAction
	nightFlavorSent map[Role]bool
	journalistPick  map[int64]int64   // journalist userID -> first picked targetID
	votes           map[int64]int64   // voterID -> targetID (0 = skip)
	defenseVotes    map[int64]Verdict // voterID -> guilty/innocent
	nominatedID     int64
	kamikazeID      int64
	luckyRNG        func() float64
	notifySent      map[int64]bool
	statsRecorded   bool

	winnerTeam Team
	winnerName string

	timer        *time.Timer
	timerGen     uint64
	phaseEndTime time.Time
	endedOnce    sync.Once
}

var gameIDCounter atomic.Uint64

// NewGameRoom creates a new Mafia room in registration phase.
func NewGameRoom(chatID, starterID int64, botUsername string, cfg Config, dispatcher Dispatcher) *GameRoom {
	if cfg.MinPlayers <= 0 {
		cfg.MinPlayers = 4
	}
	if cfg.MaxPlayers <= 0 {
		cfg.MaxPlayers = 12
	}
	if cfg.KamikazeDuration <= 0 {
		cfg.KamikazeDuration = 20 * time.Second
	}
	seq := gameIDCounter.Add(1)
	ctx, cancel := context.WithCancel(context.Background())
	return &GameRoom{
		gameID:          fmt.Sprintf("%d-%d-%d", chatID, time.Now().Unix(), seq),
		chatID:          chatID,
		starterID:       starterID,
		botUsername:     botUsername,
		cfg:             cfg,
		dispatcher:      dispatcher,
		ctx:             ctx,
		cancel:          cancel,
		phase:           PhaseRegistration,
		players:         make(map[int64]*Player),
		nightActions:    make(map[int64]NightAction),
		nightFlavorSent: make(map[Role]bool),
		journalistPick:  make(map[int64]int64),
		votes:           make(map[int64]int64),
		defenseVotes:    make(map[int64]Verdict),
		notifySent:      make(map[int64]bool),
		luckyRNG:        rand.Float64,
	}
}

// SetLuckyRNG overrides the RNG used for Lucky's 50% survival check (for deterministic tests).
func (r *GameRoom) SetLuckyRNG(fn func() float64) {
	r.mu.Lock()
	if fn == nil {
		r.luckyRNG = rand.Float64
	} else {
		r.luckyRNG = fn
	}
	r.mu.Unlock()
}

// CallbackNonce binds mutable Telegram controls to this game and phase round.
func (r *GameRoom) CallbackNonce() string {
	if r == nil {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", r.gameID, r.round)))
	return hex.EncodeToString(sum[:6])
}

// ValidCallbackNonce reports whether a callback still belongs to this game round.
func (r *GameRoom) ValidCallbackNonce(nonce string) bool {
	return nonce != "" && r.CallbackNonce() == nonce
}

func (r *GameRoom) callbackNonceLocked() string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", r.gameID, r.round)))
	return hex.EncodeToString(sum[:6])
}

// SetOnGameEnded registers a callback invoked once when the room finishes or is cancelled.
func (r *GameRoom) SetOnGameEnded(fn func(GameResult)) {
	r.mu.Lock()
	r.onGameEnded = fn
	r.mu.Unlock()
}

// SetBuffStore attaches a persistent BuffStore for player buffs and match stats.
func (r *GameRoom) SetBuffStore(store BuffStore) {
	r.mu.Lock()
	r.buffStore = store
	r.mu.Unlock()
}

// ApplyGroupSettings updates room config while still in registration phase.
func (r *GameRoom) ApplyGroupSettings(gs GroupSettings) {
	r.mu.Lock()
	if r.phase == PhaseRegistration {
		r.cfg = gs.ApplyToConfig(r.cfg)
	}
	r.mu.Unlock()
}

// BeginRegistration announces registration in the group and starts the registration timer.
func (r *GameRoom) BeginRegistration() {
	r.mu.Lock()
	if r.phase != PhaseRegistration {
		r.mu.Unlock()
		return
	}
	r.scheduleTimerLocked(r.cfg.RegistrationDuration, func() {
		r.onRegistrationTimeout()
	})
	msg := r.buildRegistrationTextLocked()
	kb := r.buildRegistrationKeyboardLocked()
	r.mu.Unlock()

	r.sendGroup(msg, kb)
}

func (r *GameRoom) onRegistrationTimeout() {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase != PhaseRegistration {
		r.mu.Unlock()
		return
	}
	if len(r.players) >= r.cfg.MinPlayers {
		r.mu.Unlock()
		_ = r.Start(r.starterID, true)
		return
	}
	r.phase = PhaseEnded
	r.stopTimerLocked()
	playerIDs := r.allPlayerIDsLocked()
	result := r.buildResultLocked(true, nil)
	r.mu.Unlock()

	r.sendGroup("⏱ <b>Registration closed</b> — not enough players joined to start the game.", nil)
	r.finishCleanup(result, playerIDs)
}

// Join adds a player during the registration phase.
func (r *GameRoom) Join(userID int64, name, username string) (int, error) {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return 0, ErrNoActiveGame
	}
	if r.phase != PhaseRegistration {
		r.mu.Unlock()
		return 0, ErrNotRegistration
	}
	if _, exists := r.players[userID]; exists {
		r.mu.Unlock()
		return 0, ErrAlreadyJoined
	}
	if len(r.players) >= r.cfg.MaxPlayers {
		r.mu.Unlock()
		return 0, ErrRoomFull
	}

	displayName := strings.TrimSpace(name)
	if displayName == "" {
		displayName = fmt.Sprintf("Player %d", userID)
	}
	r.players[userID] = &Player{
		ID:       userID,
		Name:     displayName,
		Username: username,
		Alive:    true,
	}
	r.playerOrder = append(r.playerOrder, userID)
	count := len(r.players)
	r.mu.Unlock()
	return count, nil
}

// Leave removes a player from registration or forfeits an alive player in an active game.
func (r *GameRoom) Leave(userID int64) (string, error) {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return "", ErrNoActiveGame
	}
	p, exists := r.players[userID]
	if !exists {
		r.mu.Unlock()
		return "", ErrNotInGame
	}

	if r.phase == PhaseRegistration {
		name := p.Name
		delete(r.players, userID)
		filtered := make([]int64, 0, len(r.playerOrder))
		for _, id := range r.playerOrder {
			if id != userID {
				filtered = append(filtered, id)
			}
		}
		r.playerOrder = filtered
		count := len(r.players)
		r.mu.Unlock()
		r.sendGroup(fmt.Sprintf("🚪 <b>ᴍᴀꜰɪᴀ · ᴘʟᴀʏᴇʀ ʟᴇꜰᴛ</b>\n\n<pre>✦ Player : %s\n✦ Lobby  : %d player(s)</pre>", html.EscapeString(name), count), nil)
		return "You left the Mafia lobby.", nil
	}

	if r.phase == PhaseKamikaze && userID == r.kamikazeID {
		r.stopTimerLocked()
		r.kamikazeID = 0
		name := p.Name
		var dms []outboundDM
		r.promoteDonLocked(&dms)
		r.promoteSergeantLocked(&dms)
		ended, winMsg, result, playerIDs := r.checkWinLocked()
		r.mu.Unlock()

		r.deliverDMsWithFallback(dms)
		r.sendGroup(fmt.Sprintf("🚪 <b>%s</b> left during Kamikaze revenge.", html.EscapeString(name)), nil)
		if ended {
			r.sendGroup(winMsg, nil)
			r.finishCleanup(result, playerIDs)
			return "You left the Mafia match.", nil
		}
		r.StartNight()
		return "You left the Mafia match.", nil
	}

	if !p.Alive {
		r.mu.Unlock()
		return "", ErrPlayerNotAlive
	}

	p.Alive = false
	name := p.Name
	info := GetRoleInfo(p.Role)
	var dms []outboundDM
	r.promoteDonLocked(&dms)
	r.promoteSergeantLocked(&dms)
	ended, winMsg, result, playerIDs := r.checkWinLocked()
	r.mu.Unlock()

	r.deliverDMsWithFallback(dms)
	r.sendGroup(fmt.Sprintf("🚪 <b>%s</b> left the match. They were a %s <b>%s</b>.", html.EscapeString(name), info.Emoji, html.EscapeString(string(p.Role))), nil)
	if ended {
		r.sendGroup(winMsg, nil)
		r.finishCleanup(result, playerIDs)
	}
	return "You left the Mafia match.", nil
}

// Start transitions the room from registration to active play, distributes roles, and schedules Day 1.
func (r *GameRoom) Start(actorID int64, isAdmin bool) error {
	r.mu.RLock()
	bs := r.buffStore
	buffsEnabled := r.cfg.BuffsEnabled
	ids := append([]int64(nil), r.playerOrder...)
	r.mu.RUnlock()

	var inventories map[int64]Inventory
	if buffsEnabled && bs != nil && len(ids) > 0 {
		inventories = make(map[int64]Inventory, len(ids))
		bctx, bcancel := context.WithTimeout(context.Background(), 5*time.Second)
		for _, uid := range ids {
			if inv, err := bs.GetInventory(bctx, uid); err == nil {
				inventories[uid] = inv
			}
		}
		bcancel()
	}

	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return ErrNoActiveGame
	}
	if r.phase != PhaseRegistration {
		r.mu.Unlock()
		return ErrInvalidPhase
	}
	if actorID != r.starterID && !isAdmin {
		r.mu.Unlock()
		return ErrUnauthorized
	}
	if len(r.players) < r.cfg.MinPlayers {
		r.mu.Unlock()
		return ErrNotEnoughPlayers
	}

	r.stopTimerLocked()
	r.phase = PhaseMorning
	r.round = 1
	consumedBuffs := r.distributeRolesLocked(inventories)

	dms := r.buildRoleDMsLocked()
	startMsg := fmt.Sprintf(
		"🎭 <b>Mafia Game Started</b>\n\n"+
			"<pre>Roles have been sent via DM. Day 1 begins in %ds.</pre>\n\n"+
			"👥 <b>Players:</b> %d",
		max(1, int(r.cfg.StartDelay.Seconds())),
		len(r.players),
	)

	r.scheduleTimerLocked(r.cfg.StartDelay, func() {
		r.startDay()
	})
	r.mu.Unlock()

	r.flushBuffConsumptions(bs, consumedBuffs)
	r.sendGroup(startMsg, nil)
	r.deliverDMsWithFallback(dms)
	return nil
}

// Cancel terminates the game immediately and cleans up all timers and context.
func (r *GameRoom) Cancel(actorID int64, isAdmin bool) error {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return ErrNoActiveGame
	}
	if actorID != r.starterID && !isAdmin {
		r.mu.Unlock()
		return ErrUnauthorized
	}
	r.phase = PhaseEnded
	r.stopTimerLocked()
	playerIDs := r.allPlayerIDsLocked()
	result := r.buildResultLocked(true, nil)
	r.mu.Unlock()

	r.sendGroup("🛑 <b>Mafia game cancelled.</b>", nil)
	r.finishCleanup(result, playerIDs)
	return nil
}

// Shutdown cancels the room without requiring authorization (used on bot shutdown).
func (r *GameRoom) Shutdown() {
	r.mu.Lock()
	if r.phase == PhaseEnded {
		r.mu.Unlock()
		return
	}
	r.phase = PhaseEnded
	r.stopTimerLocked()
	playerIDs := r.allPlayerIDsLocked()
	result := r.buildResultLocked(true, nil)
	r.mu.Unlock()

	r.finishCleanup(result, playerIDs)
}

// Snapshot returns a thread-safe copy of the room state.
func (r *GameRoom) Snapshot() RoomSnapshot {
	r.mu.RLock()
	defer r.mu.RUnlock()

	players := make([]Player, 0, len(r.playerOrder))
	alive := 0
	for _, id := range r.playerOrder {
		if p, ok := r.players[id]; ok {
			players = append(players, *p)
			if p.Alive {
				alive++
			}
		}
	}
	var timeLeft time.Duration
	if !r.phaseEndTime.IsZero() {
		if rem := time.Until(r.phaseEndTime); rem > 0 {
			timeLeft = rem
		}
	}
	return RoomSnapshot{
		ChatID:      r.chatID,
		StarterID:   r.starterID,
		Phase:       r.phase,
		Round:       r.round,
		Players:     players,
		AliveCount:  alive,
		TimeLeft:    timeLeft,
		NominatedID: r.nominatedID,
		WinnerTeam:  r.winnerTeam,
		WinnerName:  r.winnerName,
		MinPlayers:  r.cfg.MinPlayers,
		MaxPlayers:  r.cfg.MaxPlayers,
	}
}

// StatusHTML returns an English HTML status card for /status.
func (r *GameRoom) StatusHTML() string {
	snap := r.Snapshot()
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🎭 <b>ᴍᴀꜰɪᴀ sᴛᴀᴛᴜs · ʀᴏᴜɴᴅ %d</b>\n\n<pre>", snap.Round))
	sb.WriteString(fmt.Sprintf("✦ Phase   : %s", html.EscapeString(string(snap.Phase))))
	if snap.TimeLeft > 0 && snap.Phase != PhaseEnded {
		sb.WriteString(fmt.Sprintf(" (%ds)", int(snap.TimeLeft.Seconds())))
	}
	sb.WriteString(fmt.Sprintf("\n✦ Players : %d / %d alive", snap.AliveCount, len(snap.Players)))
	if len(snap.Players) == 0 {
		sb.WriteString("\nNo players joined yet.")
	} else {
		sb.WriteString("\n")
		for _, p := range snap.Players {
			icon := "🟢"
			if !p.Alive {
				icon = "💀"
			}
			sb.WriteString(fmt.Sprintf("\n%s %s", icon, html.EscapeString(p.Name)))
		}
	}
	sb.WriteString("</pre>")
	return sb.String()
}

// ================= ROLE DISTRIBUTION =================

type buffConsumeReq struct {
	userID int64
	buff   BuffType
}

func (r *GameRoom) flushBuffConsumptions(bs BuffStore, reqs []buffConsumeReq) {
	if bs == nil || len(reqs) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, req := range reqs {
		_, _ = bs.ConsumeBuff(ctx, req.userID, req.buff)
	}
}

func (r *GameRoom) distributeRolesLocked(inventories map[int64]Inventory) []buffConsumeReq {
	pool := GetRolesPool(len(r.playerOrder))
	wantsActiveRole := make(map[int64]bool, len(r.playerOrder))

	if r.cfg.BuffsEnabled && len(inventories) > 0 {
		for _, uid := range r.playerOrder {
			p := r.players[uid]
			if p == nil {
				continue
			}
			inv, ok := inventories[uid]
			if !ok {
				continue
			}
			if inv.Protection > 0 {
				p.HasShield = true
			}
			if inv.FakeID > 0 {
				p.HasFakeID = true
			}
			if inv.ActiveRole > 0 {
				wantsActiveRole[uid] = true
			}
		}
	}

	var activePool []Role
	var townPool []Role
	for _, role := range pool {
		if role != RoleTown {
			activePool = append(activePool, role)
		} else {
			townPool = append(townPool, role)
		}
	}
	rand.Shuffle(len(activePool), func(i, j int) {
		activePool[i], activePool[j] = activePool[j], activePool[i]
	})
	rand.Shuffle(len(townPool), func(i, j int) {
		townPool[i], townPool[j] = townPool[j], townPool[i]
	})

	var consumed []buffConsumeReq
	assigned := make(map[int64]bool, len(r.playerOrder))
	if len(wantsActiveRole) > 0 && len(activePool) > 0 {
		boosted := make([]int64, 0, len(wantsActiveRole))
		for _, uid := range r.playerOrder {
			if wantsActiveRole[uid] {
				boosted = append(boosted, uid)
			}
		}
		rand.Shuffle(len(boosted), func(i, j int) {
			boosted[i], boosted[j] = boosted[j], boosted[i]
		})
		for _, uid := range boosted {
			if len(activePool) == 0 {
				break
			}
			role := activePool[0]
			activePool = activePool[1:]
			p := r.players[uid]
			p.Role = role
			p.Team = GetTeam(role)
			assigned[uid] = true
			consumed = append(consumed, buffConsumeReq{userID: uid, buff: BuffActiveRole})
		}
	}

	remainingPool := make([]Role, 0, len(activePool)+len(townPool))
	remainingPool = append(remainingPool, activePool...)
	remainingPool = append(remainingPool, townPool...)
	rand.Shuffle(len(remainingPool), func(i, j int) {
		remainingPool[i], remainingPool[j] = remainingPool[j], remainingPool[i]
	})

	rIdx := 0
	for _, uid := range r.playerOrder {
		if assigned[uid] {
			continue
		}
		p := r.players[uid]
		role := remainingPool[rIdx]
		rIdx++
		p.Role = role
		p.Team = GetTeam(role)
	}
	return consumed
}

func (r *GameRoom) buildRoleDMsLocked() []outboundDM {
	type mafiaMember struct {
		id   int64
		name string
		role Role
	}
	var mafiaTeam []mafiaMember
	for _, uid := range r.playerOrder {
		p := r.players[uid]
		if p.Team == TeamMafia {
			mafiaTeam = append(mafiaTeam, mafiaMember{id: p.ID, name: p.Name, role: p.Role})
		}
	}

	dms := make([]outboundDM, 0, len(r.playerOrder))
	for _, uid := range r.playerOrder {
		p := r.players[uid]
		info := GetRoleInfo(p.Role)
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("%s <b>%s</b> · <i>%s</i>\n\n", info.Emoji, html.EscapeString(string(p.Role)), html.EscapeString(teamDisplayName(p.Team))))
		sb.WriteString(fmt.Sprintf("<pre>%s</pre>", html.EscapeString(info.Description)))

		if p.Team == TeamMafia && len(mafiaTeam) > 1 {
			sb.WriteString("\n\n🤝 <b>Mafia Allies</b>\n<pre>")
			for _, ally := range mafiaTeam {
				if ally.id == p.ID {
					continue
				}
				allyInfo := GetRoleInfo(ally.role)
				sb.WriteString(fmt.Sprintf("• %s (%s %s)\n", html.EscapeString(ally.name), allyInfo.Emoji, html.EscapeString(string(ally.role))))
			}
			sb.WriteString("</pre>")
		}

		dms = append(dms, outboundDM{
			userID:   p.ID,
			userName: p.Name,
			text:     sb.String(),
		})
	}
	return dms
}

// ================= PHASE TRANSITIONS =================

func (r *GameRoom) startDay() {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return
	}
	if r.round == 0 {
		r.round = 1
	}
	r.phase = PhaseDay
	clear(r.votes)
	clear(r.defenseVotes)
	r.nominatedID = 0

	msg := fmt.Sprintf(
		"☀️ <b>Day %d</b>\n\n"+
			"<pre>Discuss who you suspect. Voting opens in %ds.</pre>",
		r.round,
		max(1, int(r.cfg.DayDuration.Seconds())),
	)
	r.scheduleTimerLocked(r.cfg.DayDuration, func() {
		r.startVote()
	})
	r.mu.Unlock()

	r.sendGroup(msg, nil)
}

func (r *GameRoom) startVote() {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return
	}
	r.phase = PhaseVote
	clear(r.votes)

	voteDur := r.effectiveVoteDurationLocked()
	var kb *InlineKeyboard
	if cleanUser := strings.TrimPrefix(strings.TrimSpace(r.botUsername), "@"); cleanUser != "" {
		kb = &InlineKeyboard{
			Rows: [][]InlineButton{
				{
					{Text: "ᴠᴏᴛᴇ", URL: fmt.Sprintf("https://t.me/%s", cleanUser)},
				},
			},
		}
	}
	msg := fmt.Sprintf(
		"🗳 <b>Day %d — Mob Justice</b>\n\n"+
			"<pre>It's mob justice time! Vote for the most suspicious player in DM. Voting lasts %ds.</pre>",
		r.round,
		max(1, int(voteDur.Seconds())),
	)
	voteDMs := r.buildVoteDMsLocked(voteDur)
	r.scheduleTimerLocked(voteDur, func() {
		r.EndVote()
	})
	r.mu.Unlock()

	r.sendGroup(msg, kb)
	r.deliverDMsWithFallback(voteDMs)
}

// EndVote tallies daytime votes and transitions to defense, night, or ended.
func (r *GameRoom) EndVote() {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase != PhaseVote {
		r.mu.Unlock()
		return
	}
	r.stopTimerLocked()

	counts := make(map[int64]int)
	for voterID, targetID := range r.votes {
		if targetID != 0 {
			weight := 1
			if voter := r.players[voterID]; voter != nil && voter.Alive && voter.Role == RoleMayor {
				weight = 2
			}
			counts[targetID] += weight
		}
	}

	if len(counts) == 0 {
		r.mu.Unlock()
		r.sendGroup("💤 Nobody was nominated for trial. Night falls...", nil)
		r.StartNight()
		return
	}

	maxVotes := 0
	var topCandidates []int64
	for targetID, cnt := range counts {
		if cnt > maxVotes {
			maxVotes = cnt
			topCandidates = []int64{targetID}
		} else if cnt == maxVotes {
			topCandidates = append(topCandidates, targetID)
		}
	}

	if len(topCandidates) > 1 {
		r.mu.Unlock()
		r.sendGroup(fmt.Sprintf("⚖️ <b>Tie vote</b> between %d candidates (%d votes each). Nobody is executed.", len(topCandidates), maxVotes), nil)
		r.StartNight()
		return
	}

	nominatedID := topCandidates[0]
	r.nominatedID = nominatedID
	nominated := r.players[nominatedID]

	// Lawyer sacrifice check
	for _, uid := range r.playerOrder {
		p := r.players[uid]
		if p.Role == RoleLawyer && p.Alive && p.TargetID == nominatedID {
			p.Alive = false
			msg := fmt.Sprintf("⚖️ <b>%s (Lawyer)</b> sacrificed themselves to save <b>%s</b> from execution!", html.EscapeString(p.Name), html.EscapeString(nominated.Name))
			ended, winMsg, result, playerIDs := r.checkWinLocked()
			r.mu.Unlock()

			r.sendGroup(msg, nil)
			if ended {
				r.sendGroup(winMsg, nil)
				r.finishCleanup(result, playerIDs)
				return
			}
			r.StartNight()
			return
		}
	}

	r.phase = PhaseDefense
	defDur := r.effectiveDefenseDurationLocked()
	defMsg := fmt.Sprintf(
		"🎙 <b>Defense — %s</b>\n\n"+
			"<pre>Nominated with %d vote(s). You have %ds to plead your case.</pre>",
		html.EscapeString(nominated.Name),
		maxVotes,
		max(1, int(defDur.Seconds())),
	)
	r.scheduleTimerLocked(defDur, func() {
		r.StartJudgement()
	})
	r.mu.Unlock()

	r.sendGroup(defMsg, nil)
}

// StartJudgement opens guilty/innocent voting for the nominated player.
func (r *GameRoom) StartJudgement() {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase != PhaseDefense {
		r.mu.Unlock()
		return
	}
	r.phase = PhaseJudgement
	clear(r.defenseVotes)

	nominated := r.players[r.nominatedID]
	nomName := "Unknown"
	if nominated != nil {
		nomName = nominated.Name
	}

	msg := fmt.Sprintf(
		"⚖️ <b>Lynch Confirmation — %s</b>\n\n"+
			"<pre>Are you sure about lynching %s? (%ds)</pre>",
		html.EscapeString(nomName),
		html.EscapeString(nomName),
		max(1, int(r.cfg.JudgementDuration.Seconds())),
	)
	kb := &InlineKeyboard{
		Rows: [][]InlineButton{
			{
				{Text: "👍 0", CallbackData: "mafia:def:" + r.callbackNonceLocked() + ":guilty"},
				{Text: "👎 0", CallbackData: "mafia:def:" + r.callbackNonceLocked() + ":innocent"},
			},
		},
	}
	r.scheduleTimerLocked(r.cfg.JudgementDuration, func() {
		r.EndJudgement()
	})
	r.mu.Unlock()

	r.sendGroup(msg, kb)
}

// EndJudgement resolves the guilty/innocent vote and transitions to ended or night.
func (r *GameRoom) EndJudgement() {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase != PhaseJudgement {
		r.mu.Unlock()
		return
	}
	r.stopTimerLocked()

	guilty := 0
	innocent := 0
	for voterID, v := range r.defenseVotes {
		weight := 1
		if voter := r.players[voterID]; voter != nil && voter.Alive && voter.Role == RoleMayor {
			weight = 2
		}
		if v == VerdictGuilty {
			guilty += weight
		} else if v == VerdictInnocent {
			innocent += weight
		}
	}

	nominated := r.players[r.nominatedID]
	pollMsg := fmt.Sprintf("📊 <b>Poll results:</b> %d 👍 | %d 👎", guilty, innocent)
	var resultMsg string
	var notifyIDs []int64
	lynched := false
	if nominated != nil && guilty > innocent {
		nominated.Alive = false
		lynched = true
		notifyIDs = r.claimNotifyTargetsLocked(nominated.ID)
		info := GetRoleInfo(nominated.Role)
		if nominated.Role == RoleSuicide {
			resultMsg = fmt.Sprintf(
				"🔥 <b>%s</b> was lynched!\n\n<pre>%s was a %s %s — and is thrilled to get what they wanted while the townsfolk watch in shock!</pre>",
				html.EscapeString(nominated.Name),
				html.EscapeString(nominated.Name),
				info.Emoji,
				html.EscapeString(string(nominated.Role)),
			)
		} else {
			resultMsg = fmt.Sprintf(
				"🔥 <b>%s</b> was lynched!\n\n<pre>%s was a %s %s.</pre>",
				html.EscapeString(nominated.Name),
				html.EscapeString(nominated.Name),
				info.Emoji,
				html.EscapeString(string(nominated.Role)),
			)
		}
	} else if nominated != nil {
		resultMsg = fmt.Sprintf(
			"🕊 <b>Spared: %s</b>\n\n<pre>The town decided not to lynch %s.</pre>",
			html.EscapeString(nominated.Name),
			html.EscapeString(nominated.Name),
		)
	}

	if lynched && nominated.Role == RoleSuicide {
		winMsg, result, playerIDs := r.triggerSuicideWinLocked(nominated)
		r.mu.Unlock()
		r.sendGroup(pollMsg, nil)
		if resultMsg != "" {
			r.sendGroup(resultMsg, nil)
		}
		r.sendGroup(winMsg, nil)
		r.finishCleanup(result, playerIDs)
		return
	}

	if lynched && nominated.Role == RoleKamikaze && r.aliveCountLocked() > 0 {
		r.phase = PhaseKamikaze
		r.kamikazeID = nominated.ID
		dmText, dmKB := r.buildKamikazeDM(nominated.ID)
		kamikazeMsg := fmt.Sprintf(
			"💣 <b>%s was the Kamikaze!</b>\n\n<pre>They have %ds to drag one alive player down with them...</pre>",
			html.EscapeString(nominated.Name),
			max(1, int(r.cfg.KamikazeDuration.Seconds())),
		)
		r.scheduleTimerLocked(r.cfg.KamikazeDuration, func() {
			r.ResolveKamikazeTimeout()
		})
		r.mu.Unlock()

		r.sendGroup(pollMsg, nil)
		if resultMsg != "" {
			r.sendGroup(resultMsg, nil)
		}
		r.sendGroup(kamikazeMsg, nil)
		r.deliverDMsWithFallback([]outboundDM{{
			userID:   nominated.ID,
			userName: nominated.Name,
			text:     dmText,
			keyboard: dmKB,
		}})
		return
	}

	var dms []outboundDM
	r.promoteDonLocked(&dms)
	r.promoteSergeantLocked(&dms)
	ended, winMsg, result, playerIDs := r.checkWinLocked()
	r.mu.Unlock()

	r.sendGroup(pollMsg, nil)
	if resultMsg != "" {
		r.sendGroup(resultMsg, nil)
	}
	r.promptNotifyMe(notifyIDs)
	r.deliverDMsWithFallback(dms)
	if ended {
		r.sendGroup(winMsg, nil)
		r.finishCleanup(result, playerIDs)
		return
	}
	r.StartNight()
}

// StartNight transitions into the night phase and sends DM action prompts.
func (r *GameRoom) StartNight() {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return
	}
	r.phase = PhaseNight
	clear(r.nightActions)
	clear(r.nightFlavorSent)
	clear(r.journalistPick)
	for _, p := range r.players {
		p.TargetID = 0
		p.BlockedBy = 0
		p.HealedBy = 0
		p.ProtectedBy = 0
	}

	dms := r.buildNightActionDMsLocked()
	groupMsg := fmt.Sprintf(
		"🌙 <b>Night %d</b>\n\n"+
			"<pre>The town sleeps. Active roles, check your DMs (%ds).</pre>",
		r.round,
		max(1, int(r.cfg.NightDuration.Seconds())),
	)
	r.scheduleTimerLocked(r.cfg.NightDuration, func() {
		r.EndNight()
	})
	r.mu.Unlock()

	r.sendGroup(groupMsg, nil)
	if nm, ok := r.dispatcher.(NightMuteHandler); ok {
		nm.OnNightMute(r.chatID)
	}
	r.deliverDMsWithFallback(dms)
}

func (r *GameRoom) buildNightActionDMsLocked() []outboundDM {
	var alive []*Player
	for _, uid := range r.playerOrder {
		if p := r.players[uid]; p != nil && p.Alive {
			alive = append(alive, p)
		}
	}

	dms := make([]outboundDM, 0, len(alive))
	nonce := r.callbackNonceLocked()
	for _, p := range alive {
		info := GetRoleInfo(p.Role)
		if p.Role == RoleJournalist {
			text, kb := r.buildJournalistPromptLocked(p.ID, 0)
			dms = append(dms, outboundDM{
				userID:   p.ID,
				userName: p.Name,
				text:     text,
				keyboard: kb,
			})
			continue
		}
		if p.Role == RoleKamikaze {
			dms = append(dms, outboundDM{
				userID:   p.ID,
				userName: p.Name,
				text:     fmt.Sprintf("😴 <b>Night %d</b>\n\nYou are <b>%s</b>. Sleep tight!", r.round, html.EscapeString(string(p.Role))),
			})
			continue
		}
		if p.Role == RoleDetective && r.cfg.DetectiveShootEnabled && p.DetectiveShotsUsed < MaxDetectiveShots {
			text, kb := r.buildDetectivePromptLocked(p, false)
			dms = append(dms, outboundDM{
				userID:   p.ID,
				userName: p.Name,
				text:     text,
				keyboard: kb,
			})
			continue
		}
		code := ActionCodeForRole(p.Role)
		if code == "" {
			dms = append(dms, outboundDM{
				userID:   p.ID,
				userName: p.Name,
				text:     fmt.Sprintf("😴 <b>Night %d</b>\n\nYou are <b>%s</b>. Sleep tight!", r.round, html.EscapeString(string(p.Role))),
			})
			continue
		}

		var rows [][]InlineButton
		var currentRow []InlineButton
		for _, target := range alive {
			// Doctor may heal self; others target other alive players
			if target.ID == p.ID && p.Role != RoleDoctor {
				continue
			}
			currentRow = append(currentRow, InlineButton{
				Text:         target.Name,
				CallbackData: fmt.Sprintf("mafia:act:%s:%s:%d", nonce, code, target.ID),
			})
			if len(currentRow) == 2 {
				rows = append(rows, currentRow)
				currentRow = nil
			}
		}
		if len(currentRow) > 0 {
			rows = append(rows, currentRow)
		}
		rows = append(rows, []InlineButton{
			{
				Text:         "ꜱᴋɪᴘ",
				CallbackData: fmt.Sprintf("mafia:act:%s:%s:0", nonce, code),
			},
		})

		dms = append(dms, outboundDM{
			userID:   p.ID,
			userName: p.Name,
			text: fmt.Sprintf(
				"%s <b>Night %d — %s</b>\n\n<pre>Choose a player to %s:</pre>",
				info.Emoji, r.round, html.EscapeString(string(p.Role)), html.EscapeString(info.ActionVerb),
			),
			keyboard: &InlineKeyboard{Rows: rows},
		})
	}
	return dms
}

// EndNight resolves all night actions in deterministic order:
// Escort Block -> Lawyer Cover / Fake ID -> Detective / Sergeant / Witness / Journalist checks ->
// Mafia/Don & Maniac attacks -> Doctor Heal / Bodyguard Redirect / Lucky Save / Protection Buff ->
// Death Announcements -> Win Check -> Don Succession & Sergeant Promotion.
func (r *GameRoom) EndNight() {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase != PhaseNight {
		r.mu.Unlock()
		return
	}
	r.stopTimerLocked()

	blocked := make(map[int64]bool)
	healed := make(map[int64]bool)
	killed := make(map[int64]bool)
	deathReasons := make(map[int64]string)
	var dms []outboundDM

	// 1. Escort (blocker)
	for _, uid := range r.playerOrder {
		actor := r.players[uid]
		if actor == nil || !actor.Alive || actor.Role != RoleEscort {
			continue
		}
		act, ok := r.nightActions[uid]
		if !ok || act.TargetID == 0 {
			continue
		}
		target := r.players[act.TargetID]
		if target != nil && target.Alive {
			blocked[target.ID] = true
			target.BlockedBy = actor.ID
			if target.Role == RoleManiac {
				actor.Alive = false
				killed[actor.ID] = true
				deathReasons[actor.ID] = "Visited the Maniac"
			}
		}
	}

	// 2. Mafia target tally (Mafia + Don, unblocked)
	mafiaVotes := make(map[int64]int)
	var donTarget int64
	for _, uid := range r.playerOrder {
		actor := r.players[uid]
		if actor == nil || !actor.Alive || actor.Team != TeamMafia || blocked[uid] {
			continue
		}
		act, ok := r.nightActions[uid]
		if !ok || act.TargetID == 0 {
			continue
		}
		mafiaVotes[act.TargetID]++
		if actor.Role == RoleDon {
			donTarget = act.TargetID
		}
	}

	var mafiaVictim int64
	if len(mafiaVotes) > 0 {
		maxV := 0
		var tied []int64
		for tid, cnt := range mafiaVotes {
			if cnt > maxV {
				maxV = cnt
				tied = []int64{tid}
			} else if cnt == maxV {
				tied = append(tied, tid)
			}
		}
		sort.Slice(tied, func(i, j int) bool { return tied[i] < tied[j] })
		mafiaVictim = tied[0]
		if donTarget != 0 {
			for _, tid := range tied {
				if tid == donTarget {
					mafiaVictim = donTarget
					break
				}
			}
		}
	}

	// 3. Doctor heal
	for _, uid := range r.playerOrder {
		actor := r.players[uid]
		if actor == nil || !actor.Alive || actor.Role != RoleDoctor || blocked[uid] {
			continue
		}
		act, ok := r.nightActions[uid]
		if !ok || act.TargetID == 0 {
			continue
		}
		healed[act.TargetID] = true
		if target := r.players[act.TargetID]; target != nil {
			target.HealedBy = actor.ID
		}
	}

	// 4. Bodyguard sacrifice
	bodyguardSaved := false
	for _, uid := range r.playerOrder {
		actor := r.players[uid]
		if actor == nil || !actor.Alive || actor.Role != RoleBodyguard || blocked[uid] {
			continue
		}
		act, ok := r.nightActions[uid]
		if !ok || act.TargetID == 0 {
			continue
		}
		if target := r.players[act.TargetID]; target != nil {
			target.ProtectedBy = actor.ID
		}
		if act.TargetID == mafiaVictim && mafiaVictim != 0 {
			actor.Alive = false
			killed[actor.ID] = true
			deathReasons[actor.ID] = "Died protecting their ward"
			bodyguardSaved = true
		}
	}

	// 5. Maniac kill
	var maniacVictim int64
	for _, uid := range r.playerOrder {
		actor := r.players[uid]
		if actor == nil || !actor.Alive || actor.Role != RoleManiac || blocked[uid] {
			continue
		}
		act, ok := r.nightActions[uid]
		if !ok || act.TargetID == 0 || killed[act.TargetID] {
			continue
		}
		maniacVictim = act.TargetID
	}

	// 5b. Detective Shoot (if enabled and not blocked)
	var detShotVictim int64
	if r.cfg.DetectiveShootEnabled {
		for _, uid := range r.playerOrder {
			actor := r.players[uid]
			if actor == nil || !actor.Alive || actor.Role != RoleDetective || blocked[uid] {
				continue
			}
			act, ok := r.nightActions[uid]
			if !ok || act.Action != ActionDetectiveShoot || act.TargetID == 0 || actor.DetectiveShotsUsed >= MaxDetectiveShots {
				continue
			}
			actor.DetectiveShotsUsed++
			detShotVictim = act.TargetID
			break
		}
	}

	// 6. Resolve deaths (Doctor Heal -> Lucky 50% -> Protection Buff -> Death)
	doctorSaved := false
	luckySaved := false
	shieldSaved := false
	var pendingConsumes []buffConsumeReq
	if mafiaVictim != 0 && !killed[mafiaVictim] && !bodyguardSaved {
		if healed[mafiaVictim] {
			doctorSaved = true
		} else if victim := r.players[mafiaVictim]; victim != nil {
			if r.tryLuckySaveLocked(victim, &dms) {
				luckySaved = true
			} else if r.cfg.BuffsEnabled && victim.HasShield && r.consumeShieldLocked(victim, &dms, &pendingConsumes) {
				shieldSaved = true
			} else {
				victim.Alive = false
				killed[mafiaVictim] = true
				deathReasons[mafiaVictim] = "Killed by the Mafia"
			}
		}
	}
	if maniacVictim != 0 && !killed[maniacVictim] {
		if healed[maniacVictim] {
			doctorSaved = true
		} else if victim := r.players[maniacVictim]; victim != nil {
			if r.tryLuckySaveLocked(victim, &dms) {
				luckySaved = true
			} else if r.cfg.BuffsEnabled && victim.HasShield && r.consumeShieldLocked(victim, &dms, &pendingConsumes) {
				shieldSaved = true
			} else {
				victim.Alive = false
				killed[maniacVictim] = true
				deathReasons[maniacVictim] = "Killed by the Maniac"
			}
		}
	}
	if detShotVictim != 0 && !killed[detShotVictim] {
		if healed[detShotVictim] {
			doctorSaved = true
		} else if victim := r.players[detShotVictim]; victim != nil {
			if r.tryLuckySaveLocked(victim, &dms) {
				luckySaved = true
			} else if r.cfg.BuffsEnabled && victim.HasShield && r.consumeShieldLocked(victim, &dms, &pendingConsumes) {
				shieldSaved = true
			} else {
				victim.Alive = false
				killed[detShotVictim] = true
				deathReasons[detShotVictim] = "Shot by the Detective"
			}
		}
	}

	// 7. Lawyer cover + Detective / Sergeant / Journalist / Don checks + Witness visitors
	lawyerCovered := make(map[int64]bool)
	for _, uid := range r.playerOrder {
		actor := r.players[uid]
		if actor != nil && actor.Role == RoleLawyer && actor.Alive && !blocked[uid] {
			if act, ok := r.nightActions[uid]; ok && act.TargetID != 0 {
				actor.TargetID = act.TargetID
				lawyerCovered[act.TargetID] = true
			}
		}
	}

	for _, uid := range r.playerOrder {
		actor := r.players[uid]
		if actor == nil {
			continue
		}
		if actor.Role == RoleDetective && !blocked[uid] {
			if act, ok := r.nightActions[uid]; ok && act.Action == ActionDetectiveCheck && act.TargetID != 0 {
				if target := r.players[act.TargetID]; target != nil {
					res := "🟢 Innocent"
					if r.effectiveAlignmentLocked(target, lawyerCovered, &pendingConsumes) == TeamMafia {
						res = "🔴 MAFIA!"
					}
					dms = append(dms, outboundDM{
						userID:   actor.ID,
						userName: actor.Name,
						text:     fmt.Sprintf("🕵️‍♂️ Investigation result for <b>%s</b>: %s", html.EscapeString(target.Name), res),
					})
					for _, sid := range r.playerOrder {
						if s := r.players[sid]; s != nil && s.Alive && s.Role == RoleSergeant {
							dms = append(dms, outboundDM{
								userID:   s.ID,
								userName: s.Name,
								text:     fmt.Sprintf("🎖️ <b>Sergeant Intel</b> — Investigation result for <b>%s</b>: %s", html.EscapeString(target.Name), res),
							})
						}
					}
				}
			}
		}
		if actor.Role == RoleJournalist && !blocked[uid] {
			if act, ok := r.nightActions[uid]; ok && act.TargetID != 0 && act.SecondTargetID != 0 && act.TargetID != act.SecondTargetID {
				p1 := r.players[act.TargetID]
				p2 := r.players[act.SecondTargetID]
				if p1 != nil && p2 != nil {
					t1, t2 := r.compareJournalistTargetsLocked(p1, p2, lawyerCovered, &pendingConsumes)
					verdict := "🔴 <b>Different teams</b>"
					if t1 == t2 {
						verdict = "🟢 <b>Same team</b>"
					}
					dms = append(dms, outboundDM{
						userID:   actor.ID,
						userName: actor.Name,
						text: fmt.Sprintf(
							"📰 <b>Journalist Comparison:</b>\n<b>%s</b> &amp; <b>%s</b> — %s",
							html.EscapeString(p1.Name),
							html.EscapeString(p2.Name),
							verdict,
						),
					})
				}
			}
		}
		if actor.Role == RoleDon && !blocked[uid] {
			if act, ok := r.nightActions[uid]; ok && act.TargetID != 0 {
				if target := r.players[act.TargetID]; target != nil {
					res := "❌ Not the Detective."
					if target.Role == RoleDetective {
						res = "✅ Detective!"
					}
					dms = append(dms, outboundDM{
						userID:   actor.ID,
						userName: actor.Name,
						text:     fmt.Sprintf("👑 <b>%s</b> — %s", html.EscapeString(target.Name), res),
					})
				}
			}
		}
		if actor.Role == RoleVagrant && actor.Alive {
			var visitors []string
			for _, vid := range r.playerOrder {
				if vid == uid {
					continue
				}
				if act, ok := r.nightActions[vid]; ok && (act.TargetID == uid || act.SecondTargetID == uid) {
					if v := r.players[vid]; v != nil {
						visitors = append(visitors, html.EscapeString(v.Name))
					}
				}
			}
			if len(visitors) > 0 {
				dms = append(dms, outboundDM{
					userID:   actor.ID,
					userName: actor.Name,
					text:     fmt.Sprintf("🧙‍♂️ <b>Night Visitors:</b>\n%s", strings.Join(visitors, "\n")),
				})
			}
		}
	}

	// Build morning report
	var morningSB strings.Builder
	morningSB.WriteString(fmt.Sprintf("🌅 <b>Morning — Round %d</b>\n\n<pre>", r.round))
	if len(killed) == 0 {
		morningSB.WriteString("✨ Everyone survived the night.")
	} else {
		morningSB.WriteString("💀 Night Casualties\n")
		for _, uid := range r.playerOrder {
			if !killed[uid] {
				continue
			}
			p := r.players[uid]
			info := GetRoleInfo(p.Role)
			morningSB.WriteString(fmt.Sprintf(
				"• %s was a %s %s — %s\n",
				html.EscapeString(p.Name),
				info.Emoji,
				html.EscapeString(string(p.Role)),
				html.EscapeString(deathReasons[uid]),
			))
		}
	}
	morningSB.WriteString("</pre>")
	if doctorSaved {
		morningSB.WriteString("\n\n🏥 <i>The Doctor saved someone's life last night.</i>")
	}
	if bodyguardSaved {
		morningSB.WriteString("\n\n🛡️ <i>A Bodyguard intercepted a lethal attack last night.</i>")
	}
	if luckySaved {
		morningSB.WriteString("\n\n🍀 <i>Someone narrowly escaped death last night!</i>")
	}
	if shieldSaved {
		morningSB.WriteString("\n\n🛡 <i>A mysterious shield shattered in the dark, absorbing a lethal blow.</i>")
	}

	ended, winMsg, result, playerIDs := r.checkWinLocked()
	if !ended {
		r.promoteDonLocked(&dms)
		r.promoteSergeantLocked(&dms)
		r.phase = PhaseMorning
		r.round++
		r.scheduleTimerLocked(r.cfg.MorningDuration, func() {
			r.startDay()
		})
	}
	var killedIDs []int64
	for uid := range killed {
		killedIDs = append(killedIDs, uid)
	}
	notifyIDs := r.claimNotifyTargetsLocked(killedIDs...)
	bs := r.buffStore
	r.mu.Unlock()

	r.flushBuffConsumptions(bs, pendingConsumes)
	if nm, ok := r.dispatcher.(NightMuteHandler); ok {
		nm.OnNightUnmute(r.chatID)
	}
	r.promptNotifyMe(notifyIDs)
	r.deliverDMsWithFallback(dms)
	r.sendGroup(morningSB.String(), nil)
	if ended {
		r.sendGroup(winMsg, nil)
		r.finishCleanup(result, playerIDs)
	}
}

// ================= PLAYER ACTIONS =================

// SubmitNightAction records a player's night action.
func (r *GameRoom) SubmitNightAction(userID int64, role Role, targetID int64) (string, error) {
	return r.submitNightAction("", userID, role, targetID)
}

func (r *GameRoom) SubmitNightActionForRound(nonce string, userID int64, role Role, targetID int64) (string, error) {
	return r.submitNightAction(nonce, userID, role, targetID)
}

func (r *GameRoom) submitNightAction(nonce string, userID int64, role Role, targetID int64) (string, error) {
	r.mu.Lock()
	if nonce != "" && r.callbackNonceLocked() != nonce {
		r.mu.Unlock()
		return "", ErrStaleCallback
	}
	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return "", ErrNoActiveGame
	}
	if r.phase != PhaseNight {
		r.mu.Unlock()
		return "", ErrInvalidPhase
	}
	actor, ok := r.players[userID]
	if !ok || !actor.Alive {
		r.mu.Unlock()
		return "", ErrPlayerNotAlive
	}
	if actor.Role != role {
		r.mu.Unlock()
		return "", ErrUnauthorized
	}

	info := GetRoleInfo(role)
	if info.Action == "" {
		r.mu.Unlock()
		return "", ErrInvalidPhase
	}

	if targetID == 0 {
		r.nightActions[userID] = NightAction{Action: info.Action, TargetID: 0}
		r.mu.Unlock()
		return "🚫 Night action skipped.", nil
	}

	target, ok := r.players[targetID]
	if !ok || !target.Alive {
		r.mu.Unlock()
		return "", ErrInvalidTarget
	}
	if targetID == userID && role != RoleDoctor {
		r.mu.Unlock()
		return "", ErrInvalidTarget
	}

	r.nightActions[userID] = NightAction{Action: info.Action, TargetID: targetID}
	flavor := r.claimNightFlavorLocked(role, info.Action)
	confirm := fmt.Sprintf("✅ You chose to %s <b>%s</b>.", info.ActionVerb, html.EscapeString(target.Name))
	r.mu.Unlock()

	if flavor != "" {
		r.sendGroup(flavor, nil)
	}
	return confirm, nil
}

// SubmitVote records a daytime vote (targetID == 0 means skip).
func (r *GameRoom) SubmitVote(voterID, targetID int64) (string, error) {
	return r.submitVote("", voterID, targetID)
}

func (r *GameRoom) SubmitVoteForRound(nonce string, voterID, targetID int64) (string, error) {
	return r.submitVote(nonce, voterID, targetID)
}

func (r *GameRoom) submitVote(nonce string, voterID, targetID int64) (string, error) {
	r.mu.Lock()
	if nonce != "" && r.callbackNonceLocked() != nonce {
		r.mu.Unlock()
		return "", ErrStaleCallback
	}
	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return "", ErrNoActiveGame
	}
	if r.phase != PhaseVote {
		r.mu.Unlock()
		return "", ErrInvalidPhase
	}
	voter, ok := r.players[voterID]
	if !ok || !voter.Alive {
		r.mu.Unlock()
		return "", ErrPlayerNotAlive
	}
	if voterID == r.nominatedID {
		r.mu.Unlock()
		return "", ErrCannotVoteSelf
	}

	if targetID == 0 {
		r.votes[voterID] = 0
		msg := fmt.Sprintf("⏭ <b>%s</b> skipped voting.", html.EscapeString(voter.Name))
		r.mu.Unlock()
		r.sendGroup(msg, nil)
		return "Vote skipped.", nil
	}

	target, ok := r.players[targetID]
	if !ok || !target.Alive {
		r.mu.Unlock()
		return "", ErrInvalidTarget
	}

	r.votes[voterID] = targetID
	msg := fmt.Sprintf("🗳 <b>%s</b> voted for <b>%s</b>.", html.EscapeString(voter.Name), html.EscapeString(target.Name))
	r.mu.Unlock()

	r.sendGroup(msg, nil)
	return fmt.Sprintf("Voted for %s.", target.Name), nil
}

// SubmitDefenceVote records a guilty/innocent verdict during Judgement.
func (r *GameRoom) SubmitDefenceVote(voterID int64, verdict Verdict) (string, error) {
	return r.submitDefenceVote("", voterID, verdict)
}

func (r *GameRoom) SubmitDefenceVoteForRound(nonce string, voterID int64, verdict Verdict) (string, error) {
	return r.submitDefenceVote(nonce, voterID, verdict)
}

func (r *GameRoom) submitDefenceVote(nonce string, voterID int64, verdict Verdict) (string, error) {
	r.mu.Lock()
	if nonce != "" && r.callbackNonceLocked() != nonce {
		r.mu.Unlock()
		return "", ErrStaleCallback
	}
	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return "", ErrNoActiveGame
	}
	if r.phase != PhaseJudgement {
		r.mu.Unlock()
		return "", ErrInvalidPhase
	}
	voter, ok := r.players[voterID]
	if !ok || !voter.Alive {
		r.mu.Unlock()
		return "", ErrPlayerNotAlive
	}
	if voterID == r.nominatedID {
		r.mu.Unlock()
		return "", ErrCannotVoteSelf
	}

	r.defenseVotes[voterID] = verdict
	label := "👎 No"
	if verdict == VerdictGuilty {
		label = "👍 Yes"
	}
	eligibleVoters := 0
	for _, uid := range r.playerOrder {
		if p := r.players[uid]; p != nil && p.Alive && p.ID != r.nominatedID {
			eligibleVoters++
		}
	}
	allVoted := eligibleVoters > 0 && len(r.defenseVotes) >= eligibleVoters
	r.mu.Unlock()

	if allVoted {
		r.EndJudgement()
	}
	return fmt.Sprintf("Vote recorded: %s", label), nil
}

// DefenceCounts returns the current 👍 (yes) and 👎 (no) counts in PhaseJudgement.
func (r *GameRoom) DefenceCounts() (yes int, no int) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for voterID, v := range r.defenseVotes {
		weight := 1
		if voter := r.players[voterID]; voter != nil && voter.Alive && voter.Role == RoleMayor {
			weight = 2
		}
		if v == VerdictGuilty {
			yes += weight
		} else if v == VerdictInnocent {
			no += weight
		}
	}
	return yes, no
}

// ================= WIN CONDITIONS & HELPERS =================

func (r *GameRoom) checkWinLocked() (bool, string, GameResult, []int64) {
	var alive []*Player
	var mafiaAlive, civilianAlive, maniacAlive int
	for _, uid := range r.playerOrder {
		p := r.players[uid]
		if p == nil || !p.Alive {
			continue
		}
		alive = append(alive, p)
		switch p.Team {
		case TeamMafia:
			mafiaAlive++
		case TeamNeutral:
			if p.Role == RoleManiac {
				maniacAlive++
			}
		default:
			civilianAlive++
		}
	}

	var winnerTeam Team
	var winnerName string
	var winners []*Player

	switch {
	case maniacAlive == 1 && len(alive) == 1:
		winnerTeam = TeamNeutral
		winnerName = "Maniac"
		for _, p := range alive {
			if p.Team == TeamNeutral {
				winners = append(winners, p)
			}
		}
	case mafiaAlive >= civilianAlive && mafiaAlive > 0:
		winnerTeam = TeamMafia
		winnerName = "Mafia"
		for _, p := range alive {
			if p.Team == TeamMafia {
				winners = append(winners, p)
			}
		}
	case mafiaAlive == 0 && maniacAlive == 0:
		winnerTeam = TeamCivilian
		winnerName = "Town"
		for _, p := range alive {
			if p.Team == TeamCivilian {
				winners = append(winners, p)
			}
		}
	default:
		return false, "", GameResult{}, nil
	}

	r.phase = PhaseEnded
	r.winnerTeam = winnerTeam
	r.winnerName = winnerName
	r.stopTimerLocked()

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("🏆 <b>Game Over — %s Wins</b>\n\n", html.EscapeString(winnerName)))
	if len(winners) > 0 {
		sb.WriteString("<b>Winners</b>\n<pre>")
		for _, w := range winners {
			info := GetRoleInfo(w.Role)
			sb.WriteString(fmt.Sprintf("• %s (%s %s)\n", html.EscapeString(w.Name), info.Emoji, html.EscapeString(string(w.Role))))
		}
		sb.WriteString("</pre>\n\n")
	}

	sb.WriteString("<b>All Roles</b>\n<pre>")
	for _, uid := range r.playerOrder {
		p := r.players[uid]
		info := GetRoleInfo(p.Role)
		status := "🟢"
		if !p.Alive {
			status = "💀"
		}
		sb.WriteString(fmt.Sprintf("%s %s — %s %s\n", status, html.EscapeString(p.Name), info.Emoji, html.EscapeString(string(p.Role))))
	}
	sb.WriteString("</pre>")

	winnerIDs := make([]int64, 0, len(winners))
	for _, w := range winners {
		winnerIDs = append(winnerIDs, w.ID)
	}
	result := r.buildResultLocked(false, winnerIDs)
	return true, sb.String(), result, r.allPlayerIDsLocked()
}

func (r *GameRoom) buildResultLocked(cancelled bool, winnerIDs []int64) GameResult {
	return GameResult{
		GameID:      r.gameID,
		ChatID:      r.chatID,
		Cancelled:   cancelled,
		PlayerCount: len(r.playerOrder),
		WinnerTeam:  r.winnerTeam,
		WinnerName:  r.winnerName,
		WinnerIDs:   winnerIDs,
	}
}

func (r *GameRoom) aliveCountLocked() int {
	count := 0
	for _, uid := range r.playerOrder {
		if p := r.players[uid]; p != nil && p.Alive {
			count++
		}
	}
	return count
}

func (r *GameRoom) effectiveVoteDurationLocked() time.Duration {
	return scaleSmallGroupDuration(r.cfg.VoteDuration, r.aliveCountLocked())
}

func (r *GameRoom) effectiveDefenseDurationLocked() time.Duration {
	return scaleSmallGroupDuration(r.cfg.DefenseDuration, r.aliveCountLocked())
}

func scaleSmallGroupDuration(base time.Duration, aliveCount int) time.Duration {
	if aliveCount > 0 && aliveCount <= 6 {
		scaled := base * 2 / 3
		if scaled <= 0 {
			return base
		}
		return scaled
	}
	return base
}

func (r *GameRoom) scheduleTimerLocked(d time.Duration, fn func()) {
	r.stopTimerLocked()
	if d <= 0 {
		d = time.Millisecond
	}
	r.timerGen++
	gen := r.timerGen
	r.phaseEndTime = time.Now().Add(d)
	r.timer = time.AfterFunc(d, func() {
		r.mu.RLock()
		valid := r.ctx.Err() == nil && r.timerGen == gen && r.phase != PhaseEnded
		r.mu.RUnlock()
		if valid {
			fn()
		}
	})
}

func (r *GameRoom) stopTimerLocked() {
	if r.timer != nil {
		r.timer.Stop()
		r.timer = nil
	}
	r.phaseEndTime = time.Time{}
}

func (r *GameRoom) allPlayerIDsLocked() []int64 {
	ids := make([]int64, 0, len(r.playerOrder))
	ids = append(ids, r.playerOrder...)
	return ids
}

// RegistrationLobbyHTML returns the current registration lobby card HTML including joined players.
func (r *GameRoom) RegistrationLobbyHTML() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.buildRegistrationTextLocked()
}

func (r *GameRoom) RegistrationText() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buildRegistrationTextLocked()
}

func (r *GameRoom) buildRegistrationTextLocked() string {
	var listSB strings.Builder
	if len(r.playerOrder) == 0 {
		listSB.WriteString("No players joined yet.")
	} else {
		for _, uid := range r.playerOrder {
			if p := r.players[uid]; p != nil {
				listSB.WriteString(fmt.Sprintf("• %s\n", html.EscapeString(p.Name)))
			}
		}
	}
	return fmt.Sprintf(
		"🎭 <b>Mafia — Registration Open</b>\n\n"+
			"<pre>Tap Join Game to enter via bot DM.\n%s</pre>\n\n"+
			"👥 <b>Players:</b> %d / %d (min %d)\n"+
			"⏱ <b>Auto-start:</b> %ds",
		strings.TrimRight(listSB.String(), "\n"),
		len(r.players), r.cfg.MaxPlayers, r.cfg.MinPlayers, max(1, int(r.cfg.RegistrationDuration.Seconds())),
	)
}

func (r *GameRoom) buildRegistrationKeyboardLocked() *InlineKeyboard {
	joinBtn := InlineButton{Text: "ᴊᴏɪɴ ɢᴀᴍᴇ", CallbackData: "mafia:join"}
	if cleanUser := strings.TrimPrefix(strings.TrimSpace(r.botUsername), "@"); cleanUser != "" {
		joinBtn = InlineButton{
			Text: "ᴊᴏɪɴ ɢᴀᴍᴇ",
			URL:  fmt.Sprintf("https://t.me/%s?start=mafia_join_%d", cleanUser, r.chatID),
		}
	}
	return &InlineKeyboard{
		Rows: [][]InlineButton{
			{
				joinBtn,
				{Text: "ꜱᴛᴀʀᴛ ɢᴀᴍᴇ", CallbackData: "mafia:start"},
			},
		},
	}
}

func (r *GameRoom) buildVoteDMsLocked(voteDur time.Duration) []outboundDM {
	nonce := r.callbackNonceLocked()
	var alive []*Player
	for _, uid := range r.playerOrder {
		if p := r.players[uid]; p != nil && p.Alive {
			alive = append(alive, p)
		}
	}
	dms := make([]outboundDM, 0, len(alive))
	for _, voter := range alive {
		var rows [][]InlineButton
		var currentRow []InlineButton
		for _, target := range alive {
			if target.ID == voter.ID {
				continue
			}
			currentRow = append(currentRow, InlineButton{
				Text:         target.Name,
				CallbackData: fmt.Sprintf("mafia:vote:%s:%d", nonce, target.ID),
			})
			if len(currentRow) == 2 {
				rows = append(rows, currentRow)
				currentRow = nil
			}
		}
		if len(currentRow) > 0 {
			rows = append(rows, currentRow)
		}
		rows = append(rows, []InlineButton{
			{Text: "ꜱᴋɪᴘ", CallbackData: "mafia:skip:" + nonce},
		})
		dms = append(dms, outboundDM{
			userID:   voter.ID,
			userName: voter.Name,
			text: fmt.Sprintf(
				"🗳 <b>Day %d — Mob Justice</b>\n\n<pre>Choose the most suspicious player to lynch (%ds):</pre>",
				r.round,
				max(1, int(voteDur.Seconds())),
			),
			keyboard: &InlineKeyboard{Rows: rows},
		})
	}
	return dms
}

func (r *GameRoom) buildVoteKeyboardLocked() *InlineKeyboard {
	nonce := r.callbackNonceLocked()
	var rows [][]InlineButton
	var currentRow []InlineButton
	for _, uid := range r.playerOrder {
		p := r.players[uid]
		if p == nil || !p.Alive {
			continue
		}
		currentRow = append(currentRow, InlineButton{
			Text:         p.Name,
			CallbackData: fmt.Sprintf("mafia:vote:%s:%d", nonce, p.ID),
		})
		if len(currentRow) == 2 {
			rows = append(rows, currentRow)
			currentRow = nil
		}
	}
	if len(currentRow) > 0 {
		rows = append(rows, currentRow)
	}
	rows = append(rows, []InlineButton{
		{Text: "ꜱᴋɪᴘ", CallbackData: "mafia:skip:" + nonce},
	})
	return &InlineKeyboard{Rows: rows}
}

func (r *GameRoom) sendGroup(text string, kb *InlineKeyboard) {
	if r.dispatcher != nil {
		r.dispatcher.SendGroupMessage(r.chatID, text, kb)
	}
}

func (r *GameRoom) deliverDMsWithFallback(dms []outboundDM) {
	if r.dispatcher == nil || len(dms) == 0 {
		return
	}
	var failed []string
	for _, dm := range dms {
		if err := r.dispatcher.SendDM(dm.userID, dm.text, dm.keyboard); err != nil {
			failed = append(failed, fmt.Sprintf(`<a href="tg://user?id=%d">%s</a>`, dm.userID, html.EscapeString(dm.userName)))
		}
	}
	if len(failed) > 0 {
		hint := "Please open a private chat with me and send <code>/start</code> so I can deliver your role and night actions."
		var kb *InlineKeyboard
		if r.botUsername != "" {
			cleanUser := strings.TrimPrefix(r.botUsername, "@")
			hint = fmt.Sprintf("Please tap @%s and press <b>Start</b> so I can deliver your role and night actions.", html.EscapeString(cleanUser))
			kb = &InlineKeyboard{
				Rows: [][]InlineButton{
					{
						{Text: "ᴏᴘᴇɴ ʙᴏᴛ ᴅᴍ", URL: fmt.Sprintf("https://t.me/%s?start=mafia", cleanUser)},
					},
				},
			}
		}
		r.sendGroup(fmt.Sprintf("⚠️ <b>Could not DM:</b> %s\n%s", strings.Join(failed, ", "), hint), kb)
	}
}

func (r *GameRoom) consumeShieldLocked(victim *Player, dms *[]outboundDM, pending *[]buffConsumeReq) bool {
	if victim == nil || !victim.HasShield {
		return false
	}
	victim.HasShield = false
	*pending = append(*pending, buffConsumeReq{userID: victim.ID, buff: BuffProtection})
	*dms = append(*dms, outboundDM{
		userID:   victim.ID,
		userName: victim.Name,
		text:     "🛡 <b>Your Protection Shield shattered!</b>\nIt absorbed a lethal attack tonight and kept you alive.",
	})
	return true
}

func (r *GameRoom) consumeFakeIDLocked(target *Player, pending *[]buffConsumeReq) bool {
	if target == nil || !target.HasFakeID {
		return false
	}
	target.HasFakeID = false
	*pending = append(*pending, buffConsumeReq{userID: target.ID, buff: BuffFakeID})
	return true
}

func (r *GameRoom) finishCleanup(result GameResult, playerIDs []int64) {
	r.endedOnce.Do(func() {
		r.cancel()
		if nm, ok := r.dispatcher.(NightMuteHandler); ok {
			nm.OnNightUnmute(r.chatID)
		}
		if !result.Cancelled {
			r.mu.Lock()
			winnerSet := make(map[int64]bool, len(result.WinnerIDs))
			for _, wid := range result.WinnerIDs {
				winnerSet[wid] = true
			}
			var loserIDs []int64
			for _, uid := range r.playerOrder {
				if !winnerSet[uid] {
					loserIDs = append(loserIDs, uid)
				}
			}
			notifyIDs := r.claimNotifyTargetsLocked(loserIDs...)
			r.mu.Unlock()
			r.promptNotifyMe(notifyIDs)
		}
		result.StatsPersistence = "not_applicable"
		if !result.Cancelled && r.buffStore != nil {
			result.StatsPersistence = "unconfirmed"
			r.mu.Lock()
			alreadyRecorded := r.statsRecorded
			var outcomes []PlayerMatchOutcome
			if !alreadyRecorded {
				// Mark only after the durable outcome is acknowledged.
				winnerSet := make(map[int64]bool, len(result.WinnerIDs))
				for _, wid := range result.WinnerIDs {
					winnerSet[wid] = true
				}
				outcomes = make([]PlayerMatchOutcome, 0, len(r.playerOrder))
				for _, uid := range r.playerOrder {
					if p := r.players[uid]; p != nil {
						outcomes = append(outcomes, PlayerMatchOutcome{
							UserID:   p.ID,
							Won:      winnerSet[p.ID],
							Survived: p.Alive,
						})
					}
				}
			}
			r.mu.Unlock()
			if len(outcomes) > 0 {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				err := r.buffStore.RecordMatchOutcome(ctx, result.GameID, outcomes)
				cancel()
				if err != nil {
					if errors.Is(err, ErrOutcomeDurablePending) {
						result.StatsPersistence = "durable_pending"
						r.sendGroup("Match statistics are saved for recovery; ranking updates are pending.", nil)
					} else {
						// A failed first write must not be advertised as durable. The in-memory
						// retry may be lost if the process stops before Mongo acknowledges it.
						r.sendGroup("Match statistics could not be confirmed saved. Ranking updates may be missing if the bot restarts.", nil)
					}
					slog.Warn("[Mafia] match stats persistence not complete", "game_id", result.GameID, "persistence", result.StatsPersistence, "error", err)
				} else {
					r.mu.Lock()
					r.statsRecorded = true
					r.mu.Unlock()
					result.StatsPersistence = "durable"
					if store, ok := r.buffStore.(*MongoBuffStore); ok && store.db == nil {
						result.StatsPersistence = "local_only"
						r.sendGroup("Match statistics are stored only in memory; durable ranking storage is unavailable.", nil)
					}
				}
			}
		}
		r.mu.RLock()
		onEnded := r.onGameEnded
		r.mu.RUnlock()
		if r.dispatcher != nil {
			r.dispatcher.OnGameEnded(r.chatID, playerIDs)
		}
		if onEnded != nil {
			onEnded(result)
		}
	})
}

func teamDisplayName(t Team) string {
	switch t {
	case TeamMafia:
		return "Mafia"
	case TeamNeutral:
		return "Neutral"
	default:
		return "Town"
	}
}

func (r *GameRoom) effectiveAlignmentLocked(target *Player, lawyerCovered map[int64]bool, pending *[]buffConsumeReq) Team {
	if target == nil {
		return TeamCivilian
	}
	if target.Team == TeamMafia {
		if lawyerCovered[target.ID] {
			return TeamCivilian
		}
		if r.cfg.BuffsEnabled && target.HasFakeID && r.consumeFakeIDLocked(target, pending) {
			return TeamCivilian
		}
	}
	return target.Team
}

func (r *GameRoom) compareJournalistTargetsLocked(p1, p2 *Player, lawyerCovered map[int64]bool, pending *[]buffConsumeReq) (Team, Team) {
	raw := func(p *Player) Team {
		if p.Team == TeamMafia && lawyerCovered[p.ID] {
			return TeamCivilian
		}
		return p.Team
	}
	raw1, raw2 := raw(p1), raw(p2)
	mask1, mask2 := raw1, raw2
	if r.cfg.BuffsEnabled {
		if raw1 == TeamMafia && p1.HasFakeID {
			mask1 = TeamCivilian
		}
		if raw2 == TeamMafia && p2.HasFakeID {
			mask2 = TeamCivilian
		}
	}
	// Only consume FakeID if masking actually flips the Journalist comparison result.
	if (raw1 == raw2) != (mask1 == mask2) {
		if raw1 == TeamMafia && p1.HasFakeID && mask1 == TeamCivilian {
			r.consumeFakeIDLocked(p1, pending)
		}
		if raw2 == TeamMafia && p2.HasFakeID && mask2 == TeamCivilian {
			r.consumeFakeIDLocked(p2, pending)
		}
		return mask1, mask2
	}
	return raw1, raw2
}

func (r *GameRoom) tryLuckySaveLocked(victim *Player, dms *[]outboundDM) bool {
	if victim == nil || victim.Role != RoleLucky || victim.LuckyEscapeUsed {
		return false
	}
	rng := r.luckyRNG
	if rng == nil {
		rng = rand.Float64
	}
	if rng() >= 0.5 {
		return false
	}
	victim.LuckyEscapeUsed = true
	*dms = append(*dms, outboundDM{
		userID:   victim.ID,
		userName: victim.Name,
		text:     "🍀 <b>Lucky Escape!</b>\nYou narrowly escaped a lethal night attack!",
	})
	return true
}

func (r *GameRoom) promoteSergeantLocked(dms *[]outboundDM) {
	for _, uid := range r.playerOrder {
		if p := r.players[uid]; p != nil && p.Alive && p.Role == RoleDetective {
			return
		}
	}
	for _, uid := range r.playerOrder {
		if p := r.players[uid]; p != nil && p.Alive && p.Role == RoleSergeant {
			p.Role = RoleDetective
			p.Team = TeamCivilian
			*dms = append(*dms, outboundDM{
				userID:   p.ID,
				userName: p.Name,
				text:     "🎖️ <b>Promoted to Acting Detective!</b>\nThe Detective is gone. You now have full investigation authority each night.",
			})
			return
		}
	}
}

func (r *GameRoom) promoteDonLocked(dms *[]outboundDM) {
	for _, uid := range r.playerOrder {
		if p := r.players[uid]; p != nil && p.Alive && p.Role == RoleDon {
			return
		}
	}
	for _, uid := range r.playerOrder {
		if p := r.players[uid]; p != nil && p.Alive && p.Role == RoleMafia {
			p.Role = RoleDon
			*dms = append(*dms, outboundDM{
				userID:   p.ID,
				userName: p.Name,
				text:     "👑 <b>Promoted to Mafia Don!</b>\nThe Don is gone. You now lead the syndicate and can check for the Detective each night.",
			})
			return
		}
	}
}

func (r *GameRoom) triggerSuicideWinLocked(suicide *Player) (string, GameResult, []int64) {
	r.phase = PhaseEnded
	r.winnerTeam = TeamNeutral
	r.winnerName = "Suicide"
	r.stopTimerLocked()

	var sb strings.Builder
	sb.WriteString("🏆 <b>Game Over — Suicide Solo Win!</b>\n\n")
	sb.WriteString("<b>Winner</b>\n<pre>")
	info := GetRoleInfo(suicide.Role)
	sb.WriteString(fmt.Sprintf("• %s (%s %s)\n", html.EscapeString(suicide.Name), info.Emoji, html.EscapeString(string(suicide.Role))))
	sb.WriteString("</pre>\n\n")

	sb.WriteString("<b>All Roles</b>\n<pre>")
	for _, uid := range r.playerOrder {
		p := r.players[uid]
		pInfo := GetRoleInfo(p.Role)
		status := "🟢"
		if !p.Alive {
			status = "💀"
		}
		sb.WriteString(fmt.Sprintf("%s %s — %s %s\n", status, html.EscapeString(p.Name), pInfo.Emoji, html.EscapeString(string(p.Role))))
	}
	sb.WriteString("</pre>")

	result := r.buildResultLocked(false, []int64{suicide.ID})
	return sb.String(), result, r.allPlayerIDsLocked()
}

func (r *GameRoom) buildKamikazeDM(kamikazeID int64) (string, *InlineKeyboard) {
	var rows [][]InlineButton
	var currentRow []InlineButton
	nonce := r.callbackNonceLocked()
	for _, uid := range r.playerOrder {
		p := r.players[uid]
		if p == nil || !p.Alive || p.ID == kamikazeID {
			continue
		}
		currentRow = append(currentRow, InlineButton{
			Text:         p.Name,
			CallbackData: fmt.Sprintf("mafia:kamikaze:%s:%d", nonce, p.ID),
		})
		if len(currentRow) == 2 {
			rows = append(rows, currentRow)
			currentRow = nil
		}
	}
	if len(currentRow) > 0 {
		rows = append(rows, currentRow)
	}
	rows = append(rows, []InlineButton{
		{Text: "ꜱᴋɪᴘ", CallbackData: "mafia:kamikaze:" + nonce + ":0"},
	})
	text := fmt.Sprintf(
		"💣 <b>Kamikaze Revenge!</b>\n\n<pre>You were executed! Choose one alive player to drag down with you (%ds):</pre>",
		max(1, int(r.cfg.KamikazeDuration.Seconds())),
	)
	return text, &InlineKeyboard{Rows: rows}
}

// SubmitKamikazeRevenge processes the lynched Kamikaze's revenge drag choice.
func (r *GameRoom) SubmitKamikazeRevenge(userID, targetID int64) (string, error) {
	return r.submitKamikazeRevenge("", userID, targetID)
}

func (r *GameRoom) SubmitKamikazeRevengeForRound(nonce string, userID, targetID int64) (string, error) {
	return r.submitKamikazeRevenge(nonce, userID, targetID)
}

func (r *GameRoom) submitKamikazeRevenge(nonce string, userID, targetID int64) (string, error) {
	r.mu.Lock()
	if nonce != "" && r.callbackNonceLocked() != nonce {
		r.mu.Unlock()
		return "", ErrStaleCallback
	}
	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return "", ErrNoActiveGame
	}
	if r.phase != PhaseKamikaze {
		r.mu.Unlock()
		return "", ErrInvalidPhase
	}
	if userID != r.kamikazeID {
		r.mu.Unlock()
		return "", ErrUnauthorized
	}

	kamikaze := r.players[userID]
	if targetID != 0 {
		target, ok := r.players[targetID]
		if !ok || !target.Alive || targetID == userID {
			r.mu.Unlock()
			return "", ErrInvalidTarget
		}
		target.Alive = false
	}

	r.stopTimerLocked()
	r.kamikazeID = 0

	var groupMsg string
	var confirmMsg string
	var draggedID int64
	if targetID == 0 {
		groupMsg = fmt.Sprintf("💣 <b>%s</b> chose not to drag anyone down.", html.EscapeString(kamikaze.Name))
		confirmMsg = "🚫 You chose not to drag anyone down."
	} else {
		draggedID = targetID
		target := r.players[targetID]
		tInfo := GetRoleInfo(target.Role)
		groupMsg = fmt.Sprintf(
			"💥 <b>%s</b> dragged <b>%s</b> down with them! %s was a %s <b>%s</b>.",
			html.EscapeString(kamikaze.Name),
			html.EscapeString(target.Name),
			html.EscapeString(target.Name),
			tInfo.Emoji,
			html.EscapeString(string(target.Role)),
		)
		confirmMsg = fmt.Sprintf("💥 You dragged <b>%s</b> down with you!", html.EscapeString(target.Name))
	}

	notifyIDs := r.claimNotifyTargetsLocked(draggedID)
	var dms []outboundDM
	r.promoteDonLocked(&dms)
	r.promoteSergeantLocked(&dms)
	ended, winMsg, result, playerIDs := r.checkWinLocked()
	r.mu.Unlock()

	r.sendGroup(groupMsg, nil)
	r.promptNotifyMe(notifyIDs)
	r.deliverDMsWithFallback(dms)
	if ended {
		r.sendGroup(winMsg, nil)
		r.finishCleanup(result, playerIDs)
		return confirmMsg, nil
	}
	r.StartNight()
	return confirmMsg, nil
}

// ResolveKamikazeTimeout auto-skips Kamikaze revenge if the timer expires.
func (r *GameRoom) ResolveKamikazeTimeout() {
	r.mu.Lock()
	if r.ctx.Err() != nil || r.phase != PhaseKamikaze {
		r.mu.Unlock()
		return
	}
	r.stopTimerLocked()
	kamikaze := r.players[r.kamikazeID]
	r.kamikazeID = 0

	name := "Kamikaze"
	if kamikaze != nil {
		name = kamikaze.Name
	}

	var dms []outboundDM
	r.promoteDonLocked(&dms)
	r.promoteSergeantLocked(&dms)
	ended, winMsg, result, playerIDs := r.checkWinLocked()
	r.mu.Unlock()

	r.sendGroup(fmt.Sprintf("⌛ <b>%s</b> ran out of time and took no one down.", html.EscapeString(name)), nil)
	r.deliverDMsWithFallback(dms)
	if ended {
		r.sendGroup(winMsg, nil)
		r.finishCleanup(result, playerIDs)
		return
	}
	r.StartNight()
}

func (r *GameRoom) buildJournalistPromptLocked(userID, firstPick int64) (string, *InlineKeyboard) {
	var rows [][]InlineButton
	var currentRow []InlineButton
	nonce := r.callbackNonceLocked()
	step := "1"
	if firstPick != 0 {
		step = "2"
	}
	for _, uid := range r.playerOrder {
		p := r.players[uid]
		if p == nil || !p.Alive || p.ID == userID || p.ID == firstPick {
			continue
		}
		currentRow = append(currentRow, InlineButton{
			Text:         p.Name,
			CallbackData: fmt.Sprintf("mafia:jpick:%s:%s:%d", nonce, step, p.ID),
		})
		if len(currentRow) == 2 {
			rows = append(rows, currentRow)
			currentRow = nil
		}
	}
	if len(currentRow) > 0 {
		rows = append(rows, currentRow)
	}
	var actionRow []InlineButton
	if firstPick != 0 {
		actionRow = append(actionRow, InlineButton{
			Text:         "ʀᴇꜱᴇᴛ",
			CallbackData: "mafia:jpick:" + nonce + ":reset:0",
		})
	}
	actionRow = append(actionRow, InlineButton{
		Text:         "ꜱᴋɪᴘ",
		CallbackData: "mafia:act:" + nonce + ":journalist:0",
	})
	rows = append(rows, actionRow)

	var text string
	if firstPick == 0 {
		text = fmt.Sprintf(
			"📰 <b>Night %d — Journalist</b>\n\n<pre>Select the 1st player to compare:</pre>",
			r.round,
		)
	} else {
		firstName := "Unknown"
		if fp := r.players[firstPick]; fp != nil {
			firstName = fp.Name
		}
		text = fmt.Sprintf(
			"📰 <b>Night %d — Journalist</b>\n\n<pre>1st pick: %s\nNow select the 2nd player to compare (or reset):</pre>",
			r.round,
			html.EscapeString(firstName),
		)
	}
	return text, &InlineKeyboard{Rows: rows}
}

// SelectJournalistPick handles the two-step Journalist DM selection flow.
func (r *GameRoom) SelectJournalistPick(userID int64, step string, targetID int64) (string, *InlineKeyboard, bool, error) {
	return r.selectJournalistPick("", userID, step, targetID)
}

func (r *GameRoom) SelectJournalistPickForRound(nonce string, userID int64, step string, targetID int64) (string, *InlineKeyboard, bool, error) {
	return r.selectJournalistPick(nonce, userID, step, targetID)
}

func (r *GameRoom) selectJournalistPick(nonce string, userID int64, step string, targetID int64) (string, *InlineKeyboard, bool, error) {
	r.mu.Lock()
	if nonce != "" && r.callbackNonceLocked() != nonce {
		r.mu.Unlock()
		return "", nil, false, ErrStaleCallback
	}

	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return "", nil, false, ErrNoActiveGame
	}
	if r.phase != PhaseNight {
		r.mu.Unlock()
		return "", nil, false, ErrInvalidPhase
	}
	actor, ok := r.players[userID]
	if !ok || !actor.Alive {
		r.mu.Unlock()
		return "", nil, false, ErrPlayerNotAlive
	}
	if actor.Role != RoleJournalist {
		r.mu.Unlock()
		return "", nil, false, ErrUnauthorized
	}

	switch step {
	case "reset":
		delete(r.journalistPick, userID)
		text, kb := r.buildJournalistPromptLocked(userID, 0)
		r.mu.Unlock()
		return text, kb, false, nil
	case "1":
		target, ok := r.players[targetID]
		if !ok || !target.Alive || targetID == userID {
			r.mu.Unlock()
			return "", nil, false, ErrInvalidTarget
		}
		r.journalistPick[userID] = targetID
		text, kb := r.buildJournalistPromptLocked(userID, targetID)
		r.mu.Unlock()
		return text, kb, false, nil
	case "2":
		firstID := r.journalistPick[userID]
		if firstID == 0 || targetID == 0 || targetID == firstID || targetID == userID {
			r.mu.Unlock()
			return "", nil, false, ErrInvalidTarget
		}
		p1, ok1 := r.players[firstID]
		p2, ok2 := r.players[targetID]
		if !ok1 || !ok2 || !p1.Alive || !p2.Alive {
			r.mu.Unlock()
			return "", nil, false, ErrInvalidTarget
		}
		delete(r.journalistPick, userID)
		r.nightActions[userID] = NightAction{
			Action:         ActionJournalistCheck,
			TargetID:       firstID,
			SecondTargetID: targetID,
		}
		flavor := r.claimNightFlavorLocked(RoleJournalist, ActionJournalistCheck)
		confirm := fmt.Sprintf(
			"✅ You chose to compare <b>%s</b> and <b>%s</b>.",
			html.EscapeString(p1.Name),
			html.EscapeString(p2.Name),
		)
		r.mu.Unlock()
		if flavor != "" {
			r.sendGroup(flavor, nil)
		}
		return confirm, nil, true, nil
	default:
		r.mu.Unlock()
		return "", nil, false, ErrInvalidTarget
	}
}

// SubmitJournalistAction records a two-target Journalist comparison directly.
func (r *GameRoom) SubmitJournalistAction(userID, target1, target2 int64) (string, error) {
	if _, _, _, err := r.SelectJournalistPick(userID, "1", target1); err != nil {
		return "", err
	}
	msg, _, _, err := r.SelectJournalistPick(userID, "2", target2)
	return msg, err
}

func (r *GameRoom) buildDetectivePromptLocked(p *Player, shootMode bool) (string, *InlineKeyboard) {
	var rows [][]InlineButton
	var currentRow []InlineButton
	code := "detective"
	nonce := r.callbackNonceLocked()
	if shootMode {
		code = "detective_shoot"
	}
	for _, uid := range r.playerOrder {
		target := r.players[uid]
		if target == nil || !target.Alive || target.ID == p.ID {
			continue
		}
		currentRow = append(currentRow, InlineButton{
			Text:         target.Name,
			CallbackData: fmt.Sprintf("mafia:act:%s:%s:%d", nonce, code, target.ID),
		})
		if len(currentRow) == 2 {
			rows = append(rows, currentRow)
			currentRow = nil
		}
	}
	if len(currentRow) > 0 {
		rows = append(rows, currentRow)
	}

	remainingShots := MaxDetectiveShots - p.DetectiveShotsUsed
	if r.cfg.DetectiveShootEnabled && remainingShots > 0 {
		if shootMode {
			rows = append(rows, []InlineButton{
				{Text: "ᴄʜᴇᴄᴋ ᴍᴏᴅᴇ", CallbackData: "mafia:dmode:" + nonce + ":check"},
				{Text: "ꜱᴋɪᴘ", CallbackData: "mafia:act:" + nonce + ":detective:0"},
			})
		} else {
			rows = append(rows, []InlineButton{
				{Text: fmt.Sprintf("ꜱʜᴏᴏᴛ ᴍᴏᴅᴇ (%d)", remainingShots), CallbackData: "mafia:dmode:" + nonce + ":shoot"},
				{Text: "ꜱᴋɪᴘ", CallbackData: "mafia:act:" + nonce + ":detective:0"},
			})
		}
	} else {
		rows = append(rows, []InlineButton{
			{Text: "ꜱᴋɪᴘ", CallbackData: "mafia:act:" + nonce + ":detective:0"},
		})
	}

	var text string
	if shootMode {
		text = fmt.Sprintf(
			"🔫 <b>Night %d — Detective (Shoot Mode)</b>\n\n<pre>Choose a suspect to shoot (%d shot(s) remaining this match):</pre>",
			r.round,
			remainingShots,
		)
	} else {
		text = fmt.Sprintf(
			"🕵️‍♂️ <b>Night %d — Detective (Check Mode)</b>\n\n<pre>Choose a player to investigate:</pre>",
			r.round,
		)
	}
	return text, &InlineKeyboard{Rows: rows}
}

// SetDetectiveShootMode switches the Detective's DM prompt between Check and Shoot mode.
func (r *GameRoom) SetDetectiveShootMode(userID int64, shoot bool) (string, *InlineKeyboard, error) {
	return r.setDetectiveShootMode("", userID, shoot)
}

func (r *GameRoom) SetDetectiveShootModeForRound(nonce string, userID int64, shoot bool) (string, *InlineKeyboard, error) {
	return r.setDetectiveShootMode(nonce, userID, shoot)
}

func (r *GameRoom) setDetectiveShootMode(nonce string, userID int64, shoot bool) (string, *InlineKeyboard, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if nonce != "" && r.callbackNonceLocked() != nonce {
		return "", nil, ErrStaleCallback
	}

	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		return "", nil, ErrNoActiveGame
	}
	if r.phase != PhaseNight {
		return "", nil, ErrInvalidPhase
	}
	actor, ok := r.players[userID]
	if !ok || !actor.Alive {
		return "", nil, ErrPlayerNotAlive
	}
	if actor.Role != RoleDetective {
		return "", nil, ErrUnauthorized
	}
	if shoot && (!r.cfg.DetectiveShootEnabled || actor.DetectiveShotsUsed >= MaxDetectiveShots) {
		return "", nil, ErrInvalidPhase
	}
	text, kb := r.buildDetectivePromptLocked(actor, shoot)
	return text, kb, nil
}

// SubmitDetectiveShoot records a Detective lethal shot for the current night.
func (r *GameRoom) SubmitDetectiveShoot(userID, targetID int64) (string, error) {
	return r.submitDetectiveShoot("", userID, targetID)
}

func (r *GameRoom) SubmitDetectiveShootForRound(nonce string, userID, targetID int64) (string, error) {
	return r.submitDetectiveShoot(nonce, userID, targetID)
}

func (r *GameRoom) submitDetectiveShoot(nonce string, userID, targetID int64) (string, error) {
	r.mu.Lock()
	if nonce != "" && r.callbackNonceLocked() != nonce {
		r.mu.Unlock()
		return "", ErrStaleCallback
	}

	if r.ctx.Err() != nil || r.phase == PhaseEnded {
		r.mu.Unlock()
		return "", ErrNoActiveGame
	}
	if r.phase != PhaseNight {
		r.mu.Unlock()
		return "", ErrInvalidPhase
	}
	actor, ok := r.players[userID]
	if !ok || !actor.Alive {
		r.mu.Unlock()
		return "", ErrPlayerNotAlive
	}
	if actor.Role != RoleDetective {
		r.mu.Unlock()
		return "", ErrUnauthorized
	}
	if !r.cfg.DetectiveShootEnabled || actor.DetectiveShotsUsed >= MaxDetectiveShots {
		r.mu.Unlock()
		return "", ErrInvalidPhase
	}
	target, ok := r.players[targetID]
	if !ok || !target.Alive || targetID == userID {
		r.mu.Unlock()
		return "", ErrInvalidTarget
	}
	r.nightActions[userID] = NightAction{Action: ActionDetectiveShoot, TargetID: targetID}
	flavor := r.claimNightFlavorLocked(RoleDetective, ActionDetectiveShoot)
	confirm := fmt.Sprintf("🔫 You aimed your shot at <b>%s</b>.", html.EscapeString(target.Name))
	r.mu.Unlock()

	if flavor != "" {
		r.sendGroup(flavor, nil)
	}
	return confirm, nil
}

func (r *GameRoom) claimNightFlavorLocked(role Role, action ActionType) string {
	key := role
	if role == RoleDon {
		key = RoleMafia
	}
	if r.nightFlavorSent[key] {
		return ""
	}
	r.nightFlavorSent[key] = true
	switch key {
	case RoleMafia:
		return "🤵 <i>Mafia chose a victim...</i>"
	case RoleDetective:
		if action == ActionDetectiveShoot {
			return "🔫 <i>Detective has his weapons lock'n'loaded...</i>"
		}
		return "🕵️ <i>Detective is out investigating a suspect...</i>"
	case RoleDoctor:
		return "👨‍⚕️ <i>Doctor is heading out with a medkit...</i>"
	case RoleEscort:
		return "💃 <i>Hooker is already waiting for someone to pay her visit...</i>"
	case RoleManiac:
		return "🔪 <i>Maniac is sharpening his blade...</i>"
	case RoleBodyguard:
		return "🛡️ <i>Bodyguard is standing watch outside a door...</i>"
	case RoleLawyer:
		return "⚖️ <i>Lawyer is reviewing confidential case files...</i>"
	case RoleJournalist:
		return "📰 <i>Journalist is preparing tonight's interviews...</i>"
	default:
		return ""
	}
}

func (r *GameRoom) claimNotifyTargetsLocked(userIDs ...int64) []int64 {
	if len(userIDs) == 0 {
		return nil
	}
	var out []int64
	for _, uid := range userIDs {
		if uid <= 0 || r.notifySent[uid] {
			continue
		}
		r.notifySent[uid] = true
		out = append(out, uid)
	}
	return out
}

func (r *GameRoom) promptNotifyMe(userIDs []int64) {
	if len(userIDs) == 0 || r.dispatcher == nil {
		return
	}
	if nh, ok := r.dispatcher.(NotifyMeHandler); ok {
		nh.OnNotifyMePrompt(r.chatID, userIDs)
	}
}
