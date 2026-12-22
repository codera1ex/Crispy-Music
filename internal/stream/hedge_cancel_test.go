package stream

import (
	"context"
	"errors"
	"testing"

	"github.com/codera1ex/crispy-music/internal/utils"
)

func TestHedgedUpstreamDownloadAbortsOnCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	const u = "https://www.youtube.com/watch?v=My8TCTHu5M0"
	info := &utils.TrackInfo{Id: "My8TCTHu5M0", URL: u, Platform: utils.YouTube}

	yt := newYouTubeData(u)
	if p, err := yt.downloadTrackCtx(ctx, info, false); !errors.Is(err, context.Canceled) || p != "" {
		t.Fatalf("downloadTrackCtx: got path=%q err=%v", p, err)
	}
	if p, err := yt.downloadWithYtDlpCtx(ctx, "My8TCTHu5M0", false); !errors.Is(err, context.Canceled) || p != "" {
		t.Fatalf("downloadWithYtDlpCtx: got path=%q err=%v", p, err)
	}
	if p, ok := tryTypeTubeDownloadCtx(ctx, "My8TCTHu5M0"); ok || p != "" {
		t.Fatalf("tryTypeTubeDownloadCtx: got path=%q ok=%v", p, ok)
	}
	if p, err := NewDlWrapper(u).DownloadTrackCtx(ctx, info, false); !errors.Is(err, context.Canceled) || p != "" {
		t.Fatalf("DownloadTrackCtx: got path=%q err=%v", p, err)
	}
	if p, err := downloadViaWrapperCtx(ctx, &utils.PlayerCache{URL: u, Platform: utils.YouTube}, nil); !errors.Is(err, context.Canceled) || p != "" {
		t.Fatalf("downloadViaWrapperCtx: got path=%q err=%v", p, err)
	}
}
