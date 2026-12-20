package bot

import (
	"strings"
	"testing"
	"time"

	"github.com/AshokShau/gotdbot"
)

func TestMafiaMuteChatLockIsolatedByChat(t *testing.T) {
	firstChat, secondChat := int64(-100601), int64(-100602)
	entered, release := make(chan struct{}), make(chan struct{})
	go func() {
		lock := acquireMafiaMuteChatLock(firstChat)
		close(entered)
		<-release
		releaseMafiaMuteChatLock(firstChat, lock)
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first chat operation did not enter")
	}
	progress := make(chan struct{})
	go func() {
		lock := acquireMafiaMuteChatLock(secondChat)
		close(progress)
		releaseMafiaMuteChatLock(secondChat, lock)
	}()
	select {
	case <-progress:
	case <-time.After(time.Second):
		close(release)
		t.Fatal("blocked Telegram work in chat 1 blocked chat 2")
	}
	close(release)
}

func TestWordGridMutationCallbacksCarryCompactRoundNonce(t *testing.T) {
	first := wordGridCallbackNonce("chat-a-round-one")
	second := wordGridCallbackNonce("chat-a-round-two")
	if first == second || len(first) != 12 {
		t.Fatalf("unexpected callback nonces: %q and %q", first, second)
	}
	kb := wordGridBoardKeyboard("", first)
	fencedCount := 0
	for _, row := range kb.Rows {
		for _, button := range row {
			if cb, ok := button.Type.(*gotdbot.InlineKeyboardButtonTypeCallback); ok {
				data := string(cb.Data)
				if strings.HasPrefix(data, "wg_lb:") {
					continue
				}
				fencedCount++
				if len(data) > 64 || !strings.Contains(data, first) {
					t.Fatalf("callback payload is not compact/fenced: %q", data)
				}
			}
		}
	}
	if fencedCount < 3 {
		t.Fatalf("expected at least 3 fenced mutating callbacks, got %d", fencedCount)
	}
}
