package bot

import (
	"testing"

	"github.com/codera1ex/crispy-music/internal/config"
	"github.com/codera1ex/crispy-music/internal/store"
)

func TestPlaylistOwnershipRequiresStoredOwner(t *testing.T) {
	playlist := &store.Playlist{UserID: 42}
	if !playlistOwnedBy(playlist, 42) || playlistOwnedBy(playlist, 43) || playlistOwnedBy(playlist, 0) || playlistOwnedBy(nil, 42) {
		t.Fatal("playlist ownership check failed")
	}
}

func TestShellRequiresPrivateAuthorizedDeveloper(t *testing.T) {
	previous := config.DEVS
	config.DEVS = []int64{5938660179}
	t.Cleanup(func() { config.DEVS = previous })
	if !canRunShell(true, 5938660179) || canRunShell(false, 5938660179) || canRunShell(true, 42) {
		t.Fatal("shell permission boundary failed")
	}
}
