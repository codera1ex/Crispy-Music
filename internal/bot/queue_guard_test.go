package bot

import (
	"errors"
	"github.com/codera1ex/crispy-music/internal/session"
	"strings"
	"testing"
)

func TestQueueGuardNotice(t *testing.T) {
	for _, err := range []error{session.ErrVCCleanupPending, errors.New("fixture outage")} {
		if !strings.Contains(formatPlayPreparationError(err), "not added to the queue") {
			t.Fatal("missing truthful queue notice")
		}
	}
}
