package bot

import (
	"errors"
	td "github.com/AshokShau/gotdbot"
	"testing"
)

func TestCommandCleanupAfterResponse(t *testing.T) {
	order := ""
	err := finishCommand(func() error { order += "send"; return nil }, func() { order += "delete" })
	if err != nil || order != "senddelete" {
		t.Fatal(order, err)
	}
	order = ""
	failure := errors.New("fixture send failed")
	err = finishCommand(func() error { order += "send"; return failure }, func() { order += "delete" })
	if !errors.Is(err, failure) || order != "send" {
		t.Fatal(order, err)
	}
}
func TestCommandObserverPreservesResult(t *testing.T) {
	wanted := errors.New("fixture failure")
	calls := 0
	wrapped := observeSelectedCommand("ping", func(*td.Client, *td.Message) error { calls++; return wanted })
	if err := wrapped(nil, nil); !errors.Is(err, wanted) || calls != 1 {
		t.Fatal(err, calls)
	}
}

func TestStopCallbackNeedsPositiveConfirmation(t *testing.T) {
	cleared, pending := 0, 0
	onConfirmed := func() error { cleared++; return nil }
	onPending := func() error { pending++; return nil }
	if err := finishStopCallback(false, onConfirmed, onPending); err != nil || cleared != 0 || pending != 1 {
		t.Fatal(cleared, pending, err)
	}
	if err := finishStopCallback(true, onConfirmed, onPending); err != nil || cleared != 1 || pending != 1 {
		t.Fatal(cleared, pending, err)
	}
}
