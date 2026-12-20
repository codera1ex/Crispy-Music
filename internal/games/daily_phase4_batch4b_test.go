package games

import (
	"context"
	"testing"
	"time"
)

func TestDailyLateBoardResponseCannotReplaceTodaysBoard(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 18, 29, 0, 0, time.UTC) // 23:59 IST
	dm := NewDailyManager(nil, nil, nil)
	dm.SetNowFuncForTest(func() time.Time { return now })
	const uid = int64(99101)

	yesterday, err := dm.StartOrResumeDaily(ctx, uid, "ClockUser", -100991)
	if err != nil || yesterday == nil || yesterday.AttemptID == "" {
		t.Fatalf("yesterday Daily start failed: result=%+v err=%v", yesterday, err)
	}
	if yesterday.DateIST != "2026-12-20" {
		t.Fatalf("expected yesterday IST date, got %s", yesterday.DateIST)
	}

	// The first Telegram send is still blocked. Midnight passes and today's send returns first.
	now = now.Add(2 * time.Minute)
	today, err := dm.StartOrResumeDaily(ctx, uid, "ClockUser", -100991)
	if err != nil || today == nil || today.AttemptID == "" {
		t.Fatalf("today Daily start failed: result=%+v err=%v", today, err)
	}
	if today.DateIST != "2026-12-21" {
		t.Fatalf("expected new IST date, got %s", today.DateIST)
	}
	if _, state := dm.SetBoardMessageIDWithSnapshot(uid, today.DateIST, today.AttemptID, 2202); state == nil {
		t.Fatal("today's board registration was rejected")
	}

	// The old Telegram response arrives after today's board is attached.
	if _, state := dm.SetBoardMessageIDWithSnapshot(uid, yesterday.DateIST, yesterday.AttemptID, 1101); state != nil {
		t.Fatal("late yesterday response attached to a Daily session")
	}
	state, ok := dm.BuildDailyBoardRenderState(uid, today.DateIST)
	if !ok || state.BoardMsgID != 2202 {
		t.Fatalf("today's board ID was overwritten: state=%+v ok=%v", state, ok)
	}
}
