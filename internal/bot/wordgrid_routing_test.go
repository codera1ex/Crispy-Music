/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AshokShau/gotdbot"
	"github.com/codera1ex/crispy-music/internal/games"
)

func TestWordGridGuessRoutingIsolationAndPriority(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 15, 0, 0, 0, time.FixedZone("IST", 5*3600+30*60))

	dm := games.NewDailyManager(nil, nil, nil)
	dm.SetNowFuncForTest(func() time.Time { return now })

	gm := games.NewGameManager(5*time.Minute, 0)
	duelMgr := games.NewDuelManager(nil, nil)

	const (
		userID    = int64(5001)
		oppID     = int64(5002)
		dmChatID  = int64(5001)
		grpChatID = int64(-100444555)
	)

	// 1. Start /daily in DM (chatID > 0).
	if _, err := dm.StartOrResumeDaily(ctx, userID, "Alice", dmChatID); err != nil {
		t.Fatalf("StartOrResumeDaily(DM) failed: %v", err)
	}

	// DM /daily must NOT intercept guesses in a group chat (even when no group round is active).
	if got := resolveWordGridGuessRouteWithManagers(duelMgr, gm, dm, grpChatID, userID, now); got != routeNone {
		t.Fatalf("expected routeNone in group when daily started in DM, got %v", got)
	}

	// DM /daily MUST intercept guesses in the same DM chatID.
	if got := resolveWordGridGuessRouteWithManagers(duelMgr, gm, dm, dmChatID, userID, now); got != routeDaily {
		t.Fatalf("expected routeDaily in same DM chatID, got %v", got)
	}

	// 2. Idle expiry after 15 minutes stops daily interception.
	if got := resolveWordGridGuessRouteWithManagers(duelMgr, gm, dm, dmChatID, userID, now.Add(15*time.Minute)); got != routeNone {
		t.Fatalf("expected routeNone after 15m inactivity, got %v", got)
	}

	// 3. Start /daily inside the group chat, then start a group /new round: group round must take priority over /daily.
	if _, err := dm.StartOrResumeDaily(ctx, userID, "Alice", grpChatID); err != nil {
		t.Fatalf("StartOrResumeDaily(group) failed: %v", err)
	}
	if got := resolveWordGridGuessRouteWithManagers(duelMgr, gm, dm, grpChatID, userID, now); got != routeDaily {
		t.Fatalf("expected routeDaily in group when only daily is active, got %v", got)
	}

	groupGame, err := gm.StartGame(grpChatID, nil)
	if err != nil {
		t.Fatalf("StartGame failed: %v", err)
	}
	gm.SetBoardMessageID(grpChatID, groupGame.GameID, 999001)
	if got := resolveWordGridGuessRouteWithManagers(duelMgr, gm, dm, grpChatID, userID, now); got != routeGroup {
		t.Fatalf("expected routeGroup to take priority over routeDaily, got %v", got)
	}

	// 4. Active 1v1 duel takes priority over both group round and daily.
	sess, err := duelMgr.CreateChallenge(grpChatID, userID, "Alice", oppID, "Bob", "", 0, nil)
	if err != nil {
		t.Fatalf("CreateChallenge failed: %v", err)
	}
	if _, err := duelMgr.AcceptChallenge(grpChatID, sess.ID, oppID, "Bob", "", nil, nil); err != nil {
		t.Fatalf("AcceptChallenge failed: %v", err)
	}
	if got := resolveWordGridGuessRouteWithManagers(duelMgr, gm, dm, grpChatID, userID, now); got != routeDuel {
		t.Fatalf("expected routeDuel to take top priority, got %v", got)
	}
	_, _ = duelMgr.FinishDuel(grpChatID, sess.ID, false)
	gm.AbortGame(grpChatID)

	// 5. CancelSession (/enddaily) stops daily interception immediately.
	if !dm.CancelSession(userID) {
		t.Fatal("expected CancelSession to return true")
	}
	if got := resolveWordGridGuessRouteWithManagers(duelMgr, gm, dm, grpChatID, userID, now); got != routeNone {
		t.Fatalf("expected routeNone after CancelSession, got %v", got)
	}
}

func TestDailyFirstStartedAtAntiTimerFarmingAndCompletedToday(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.FixedZone("IST", 5*3600+30*60))
	cur := t0

	dm := games.NewDailyManager(nil, nil, nil)
	dm.SetNowFuncForTest(func() time.Time { return cur })

	const uid = int64(6001)
	const chatID = int64(6001)

	res1, err := dm.StartOrResumeDaily(ctx, uid, "Runner", chatID)
	if err != nil || res1.Game == nil {
		t.Fatalf("initial StartOrResumeDaily failed: %v", err)
	}

	// Cancel 90 seconds later via /enddaily, then restart immediately.
	cur = t0.Add(90 * time.Second)
	if !dm.CancelSessionInChat(uid, chatID) {
		t.Fatal("expected CancelSessionInChat to succeed")
	}

	res2, err := dm.StartOrResumeDaily(ctx, uid, "Runner", chatID)
	if err != nil || res2.Game == nil {
		t.Fatalf("restarted StartOrResumeDaily failed: %v", err)
	}

	// Solve all 10 words at t0 + 100s -> SolveSeconds must reflect t0 (100s), not 10s!
	cur = t0.Add(100 * time.Second)
	var finalRes games.DailyGuessResult
	for _, w := range res2.Game.TargetOrder {
		gr, handled := dm.ProcessDailyGuess(ctx, uid, "Runner", w)
		if !handled {
			t.Fatal("expected ProcessDailyGuess to handle word")
		}
		finalRes = gr
	}
	if !finalRes.Completed || finalRes.SolveSeconds < 100 {
		t.Fatalf("expected SolveSeconds >= 100 preserving firstStartedAt, got completed=%v solveSeconds=%d", finalRes.Completed, finalRes.SolveSeconds)
	}

	// Immediately calling StartOrResumeDaily after completion must be blocked by completedToday.
	again, err := dm.StartOrResumeDaily(ctx, uid, "Runner", chatID)
	if err != nil {
		t.Fatalf("StartOrResumeDaily after completion failed: %v", err)
	}
	if !again.AlreadyCompleted {
		t.Fatal("expected AlreadyCompleted=true immediately after completion")
	}
}

func TestDailyConcurrentGuessCancelAndHasActiveRace(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.FixedZone("IST", 5*3600+30*60))
	dm := games.NewDailyManager(nil, nil, nil)
	dm.SetNowFuncForTest(func() time.Time { return now })

	const uid = int64(7001)
	const chatID = int64(7001)
	res, err := dm.StartOrResumeDaily(ctx, uid, "Racer", chatID)
	if err != nil || res.Game == nil {
		t.Fatalf("StartOrResumeDaily failed: %v", err)
	}
	targets := append([]string(nil), res.Game.TargetOrder...)

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for _, w := range targets {
			_, _ = dm.ProcessDailyGuess(ctx, uid, "Racer", w)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			_ = dm.HasActiveSessionInChat(uid, chatID, now)
			dm.SetBoardMessageID(uid, res.DateIST, res.AttemptID, int64(100+i))
		}
	}()
	go func() {
		defer wg.Done()
		_ = dm.CancelSessionInChat(uid, chatID)
	}()
	wg.Wait()
}

func TestTryAcquireGridCommandPreservesEditSeq(t *testing.T) {
	gm := games.NewGameManager(5*time.Minute, 0)
	chatID := int64(-100888999)
	game, err := gm.StartGameWithStarter(chatID, 42, nil)
	if err != nil {
		t.Fatalf("StartGameWithStarter failed: %v", err)
	}
	gm.SetBoardMessage(chatID, game.GameID, 555001, false)
	if !gm.IsStarter(chatID, 42) {
		t.Fatal("expected starterID=42 to be set atomically")
	}

	summary, oldMsgID, acq, rem, ok := gm.TryAcquireGridCommand(chatID, 15*time.Second)
	if !ok || rem != 0 || oldMsgID != 555001 || summary == nil || acq.IsZero() {
		t.Fatalf("TryAcquireGridCommand failed: ok=%v rem=%v oldMsgID=%d acq=%v", ok, rem, oldMsgID, acq)
	}
	if !gm.IsBoardEditCurrent(chatID, summary.EditSeq) {
		t.Fatal("expected TryAcquireGridCommand to preserve EditSeq so live board edits are not dropped")
	}

	// Second call within 15s cooldown must be rate-limited.
	if _, _, _, rem2, ok2 := gm.TryAcquireGridCommand(chatID, 15*time.Second); ok2 || rem2 <= 0 {
		t.Fatalf("expected cooldown on immediate second /grid call, got ok=%v rem=%v", ok2, rem2)
	}

	// CAS RefundGridCommand with a stale timestamp must NOT reset the active cooldown.
	gm.RefundGridCommand(chatID, acq.Add(-time.Minute))
	if _, _, _, rem3, ok3 := gm.TryAcquireGridCommand(chatID, 15*time.Second); ok3 || rem3 <= 0 {
		t.Fatalf("stale RefundGridCommand must not clear cooldown, got ok=%v rem=%v", ok3, rem3)
	}

	// CAS RefundGridCommand with the matching acquiredAt timestamp MUST clear cooldown.
	gm.RefundGridCommand(chatID, acq)
	if _, _, _, _, ok4 := gm.TryAcquireGridCommand(chatID, 15*time.Second); !ok4 {
		t.Fatal("matching RefundGridCommand should clear cooldown")
	}
	gm.AbortGame(chatID)
}

func TestDailyCancelIsolationAndStaleCallbackRejection(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 16, 0, 0, 0, time.FixedZone("IST", 5*3600+30*60))
	dm := games.NewDailyManager(nil, nil, nil)
	dm.SetNowFuncForTest(func() time.Time { return now })

	const uid = int64(8001)
	const dmChat = int64(8001)
	const grpChat = int64(-1008001)

	// 1. Start in DM and record BoardMsgID=101; group cancel must NOT cancel DM session.
	res, err := dm.StartOrResumeDaily(ctx, uid, "IsoUser", dmChat)
	if err != nil {
		t.Fatalf("StartOrResumeDaily(DM) failed: %v", err)
	}
	dm.SetBoardMessageID(uid, res.DateIST, res.AttemptID, 101)
	if dm.CancelSessionInChat(uid, grpChat) {
		t.Fatal("group /enddaily must not cancel a DM Daily session")
	}
	if !dm.HasActiveSessionInChat(uid, dmChat, now) {
		t.Fatal("DM Daily session should still be active")
	}

	// 2. Resume in group with BoardMsgID=202; DM cancel must NOT cancel group session.
	res, err = dm.StartOrResumeDaily(ctx, uid, "IsoUser", grpChat)
	if err != nil {
		t.Fatalf("StartOrResumeDaily(group) failed: %v", err)
	}
	prev := dm.SetBoardMessageID(uid, res.DateIST, res.AttemptID, 202)
	if prev != 101 {
		t.Fatalf("expected prevBoardMsgID=101, got %d", prev)
	}
	if dm.CancelSessionInChat(uid, dmChat) {
		t.Fatal("DM /enddaily must not cancel a group Daily session")
	}

	// 3. Stale wg_daily_end callback (old msgID=101) must be rejected; matching msgID=202 succeeds.
	if dm.CancelSessionInChatIfBoard(uid, grpChat, 101) {
		t.Fatal("stale wg_daily_end callback must not cancel newer board")
	}
	if !dm.CancelSessionInChatIfBoard(uid, grpChat, 202) {
		t.Fatal("matching wg_daily_end callback should cancel active session")
	}
}

func TestDailyCompletedTodayScoreAndMidnightRollover(t *testing.T) {
	ctx := context.Background()
	ist := time.FixedZone("IST", 5*3600+30*60)
	cur := time.Date(2026, 12, 16, 23, 58, 0, 0, ist)

	dm := games.NewDailyManager(nil, nil, nil)
	dm.SetNowFuncForTest(func() time.Time { return cur })

	const uid = int64(8002)
	const chatID = int64(8002)

	res, err := dm.StartOrResumeDaily(ctx, uid, "NightOwl", chatID)
	if err != nil || res.Game == nil {
		t.Fatalf("StartOrResumeDaily failed: %v", err)
	}

	// Advance past IST midnight (23:58 -> 00:01): yesterday's session closes cleanly on guess.
	cur = time.Date(2026, 12, 17, 0, 1, 0, 0, ist)
	gr, handled := dm.ProcessDailyGuess(ctx, uid, "NightOwl", res.Game.TargetOrder[0])
	if !handled || !gr.ExpiredYesterday {
		t.Fatalf("expected ExpiredYesterday=true after IST midnight rollover, got handled=%v res=%+v", handled, gr)
	}

	// Today's /daily starts a fresh puzzle and solving it preserves real Score & SolveSeconds in completedToday.
	todayRes, err := dm.StartOrResumeDaily(ctx, uid, "NightOwl", chatID)
	if err != nil || todayRes.AlreadyCompleted || todayRes.Game == nil {
		t.Fatalf("expected fresh puzzle on new IST day, got %+v err=%v", todayRes, err)
	}
	cur = cur.Add(25 * time.Second)
	var doneRes games.DailyGuessResult
	for _, w := range todayRes.Game.TargetOrder {
		doneRes, _ = dm.ProcessDailyGuess(ctx, uid, "NightOwl", w)
	}
	if !doneRes.Completed || doneRes.Score <= 0 || doneRes.SolveSeconds < 25 {
		t.Fatalf("unexpected completion result: %+v", doneRes)
	}

	// Subsequent /daily must return real Score and SolveSeconds (never 0).
	checkRes, err := dm.StartOrResumeDaily(ctx, uid, "NightOwl", chatID)
	if err != nil || !checkRes.AlreadyCompleted || checkRes.Attempt == nil {
		t.Fatalf("expected AlreadyCompleted=true, got %+v err=%v", checkRes, err)
	}
	if checkRes.Attempt.Score != doneRes.Score || checkRes.Attempt.SolveSeconds != doneRes.SolveSeconds {
		t.Fatalf("expected Score=%d SolveSeconds=%d, got %+v", doneRes.Score, doneRes.SolveSeconds, checkRes.Attempt)
	}
}

func TestDailyStartResultSnapshotAndConcurrentGridMediaRace(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 18, 0, 0, 0, time.FixedZone("IST", 5*3600+30*60))
	dm := games.NewDailyManager(nil, nil, nil)
	dm.SetNowFuncForTest(func() time.Time { return now })

	const uid = int64(8003)
	const chatID = int64(-1008003)

	res, err := dm.StartOrResumeDaily(ctx, uid, "SnapUser", chatID)
	if err != nil || res.Game == nil {
		t.Fatalf("StartOrResumeDaily failed: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for _, w := range res.Game.TargetOrder {
			_, _ = dm.ProcessDailyGuess(ctx, uid, "SnapUser", w)
		}
	}()
	go func() {
		defer wg.Done()
		// Reading immutable snapshot fields on DailyStartResult must be race-free under -race.
		for i := 0; i < 20; i++ {
			_ = res.DateIST
			_ = res.TargetsFound
			_ = res.Score
		}
	}()
	wg.Wait()

	// Concurrent /grid + SetBoardMessage + IsBoardEditCurrent must never deadlock.
	gm := games.NewGameManager(5*time.Minute, 0)
	game, err := gm.StartGameWithStarter(chatID, uid, nil)
	if err != nil {
		t.Fatalf("StartGameWithStarter failed: %v", err)
	}
	gm.SetBoardMessage(chatID, game.GameID, 1, false)
	var gridWg sync.WaitGroup
	gridWg.Add(2)
	go func() {
		defer gridWg.Done()
		for i := 0; i < 10; i++ {
			s, _, acq, _, ok := gm.TryAcquireGridCommand(chatID, 0)
			if ok && s != nil {
				mediaMu := getWordGridMediaLock(chatID)
				mediaMu.Lock()
				gm.SetBoardMessage(chatID, game.GameID, int64(100+i), false)
				mediaMu.Unlock()
				gm.RefundGridCommand(chatID, acq)
			}
		}
	}()
	go func() {
		defer gridWg.Done()
		for i := 0; i < 10; i++ {
			s := gm.GetBoardMessageID(chatID)
			_ = s
		}
	}()
	gridWg.Wait()
	gm.AbortGame(chatID)
}

func TestCanCloseWordGridCardAuthorization(t *testing.T) {
	const (
		dmChat  = int64(9001)
		grpChat = int64(-1009001)
		ownerID = int64(9001)
		otherID = int64(9002)
	)

	if !canCloseWordGridCard(nil, dmChat, ownerID, ownerID) {
		t.Fatal("owner in DM should be allowed to close card")
	}
	if !canCloseWordGridCard(nil, grpChat, ownerID, ownerID) {
		t.Fatal("owner in group should be allowed to close their own card")
	}
	if canCloseWordGridCard(nil, grpChat, otherID, ownerID) {
		t.Fatal("non-owner in group must not be allowed to close another player's card")
	}
	if canCloseWordGridCard(nil, grpChat, 0, ownerID) {
		t.Fatal("invalid senderID=0 must not be allowed to close card")
	}
}

func TestWordGridHelpCardAndAllTimeLeaderboardTab(t *testing.T) {
	capHTML, _ := buildWordGridHelpCard("Melody Music")
	for _, cmd := range []string{"/new", "/grid", "/hint", "/define", "/scorecard", "/endgame", "/daily", "/enddaily", "/duel", "/accept", "/leaderboard", "/badges", "/mystats", "/wgsettings"} {
		if !strings.Contains(capHTML, cmd) {
			t.Fatalf("buildWordGridHelpCard missing command %q", cmd)
		}
	}

	kb := leaderboardTabKeyboard("global:alltime", true)
	if kb == nil || len(kb.Rows) < 2 {
		t.Fatalf("expected at least 2 rows in leaderboardTabKeyboard, got %+v", kb)
	}
	foundAllTime := false
	for _, row := range kb.Rows {
		for _, btn := range row {
			if cb, ok := btn.Type.(*gotdbot.InlineKeyboardButtonTypeCallback); ok && string(cb.Data) == "wg_lb:global:alltime" {
				foundAllTime = true
			}
		}
	}
	if !foundAllTime {
		t.Fatal("expected wg_lb:global:alltime button in leaderboardTabKeyboard")
	}
}

func TestDailyMediaLockAndDuelRematchActiveGuard(t *testing.T) {
	mu1 := getWordGridDailyMediaLock(12345)
	mu2 := getWordGridDailyMediaLock(12345)
	if mu1 != mu2 {
		t.Fatal("expected deterministic shard mutex for identical userID")
	}

	dm := games.NewDuelManager(nil, nil)
	const chatID = int64(-1009911)
	if _, err := dm.CreateChallenge(chatID, 11, "P1", 22, "P2", "", 0, nil); err != nil {
		t.Fatalf("CreateChallenge failed: %v", err)
	}
	if !dm.HasActiveDuelInChat(chatID) {
		t.Fatal("expected HasActiveDuelInChat=true while duel challenge is pending")
	}
}

func TestRecoverWordGridPanicAndWagerValidationBounds(t *testing.T) {
	// BUG-09: recoverWordGridPanic must catch panics cleanly without crashing.
	didRecover := false
	func() {
		defer func() {
			didRecover = true
		}()
		defer recoverWordGridPanic("unit_test")
		panic("boom")
	}()
	if !didRecover {
		t.Fatal("expected goroutine helper to continue after recoverWordGridPanic")
	}

	// BUG-12: DuelMaxWager constant is 100 and Help Word Grid keyboard uses Small Caps.
	if games.DuelMaxWager != 100 {
		t.Fatalf("expected DuelMaxWager=100, got %d", games.DuelMaxWager)
	}
	kb := helpWordGridKeyboard("testbot")
	if kb == nil || len(kb.Rows) < 2 || kb.Rows[0][0].Text != "ʀᴜʟᴇꜱ" || kb.Rows[1][0].Text != "« ʙᴀᴄᴋ" {
		t.Fatalf("expected Small Caps labels on helpWordGridKeyboard, got %+v", kb)
	}
}
