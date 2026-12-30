package bot

import (
	"errors"
	td "github.com/AshokShau/gotdbot"
	"log/slog"
	"time"
)

// Finish the attempted response before applying the optional command deletion.
// Do not delete when the handler reports a failure; this preserves the request
// for diagnosis. A returned nil is not proof of remote delivery.
func finishCommand(run func() error, cleanup func()) error {
	if err := run(); err != nil {
		return err
	}
	cleanup()
	return nil
}

type commandHandler func(*td.Client, *td.Message) error

func observeSelectedCommand(name string, handler commandHandler) commandHandler {
	switch name {
	case "ping", "start", "play", "p", "fplay", "fp", "stop", "end":
	default:
		return handler
	}
	return func(c *td.Client, m *td.Message) error {
		scope := "unknown"
		if m != nil {
			if m.IsPrivate() {
				scope = "private"
			} else if m.ChatId < 0 {
				scope = "group"
			}
		}
		started := time.Now()
		slog.Info("[Command] handler entered", "name", name, "scope", scope)
		err := handler(c, m)
		result := "returned"
		if errors.Is(err, td.EndGroups) {
			result = "ended"
		} else if err != nil {
			result = "error"
		}
		// Never log arguments, chat IDs, tokens or the remote error string.
		slog.Info("[Command] handler returned", "name", name, "scope", scope, "result", result, "elapsed_ms", time.Since(started).Milliseconds())
		return err
	}
}

// A failed or uncertain stop cannot delete the card or claim completion.
func finishStopCallback(confirmed bool, onConfirmed, onPending func() error) error {
	if !confirmed {
		return onPending()
	}
	return onConfirmed()
}
