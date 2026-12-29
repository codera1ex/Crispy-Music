package assistant

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type fakeAckTransport func(*http.Request) (*http.Response, error)

func (f fakeAckTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func ackFixture(body string) *BridgeDriver {
	d := NewBridgeDriver("http://fixture.invalid", "")
	d.httpClient = &http.Client{Transport: fakeAckTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	return d
}
func TestSOLBridgeAcknowledgement(t *testing.T) {
	ctx := WithPlaybackFence(context.Background(), "fixture", 5, 9)
	for _, body := range []string{"", "{}", "bad", `{"ok":true}`, `{"ok":false,"assistantId":"fixture-a","chatId":-1,"operation":"stop","playbackVersion":5,"playbackGeneration":9}`, `{"ok":true,"assistantId":"fixture-b","chatId":-1,"operation":"stop","playbackVersion":5,"playbackGeneration":9}`, `{"ok":true,"assistantId":"fixture-a","chatId":-1,"operation":"stop","playbackVersion":5,"playbackGeneration":8}`} {
		if err := ackFixture(body).Stop(ctx, "fixture-a", -1); err == nil {
			t.Fatalf("invalid acknowledgement accepted: %s", body)
		}
	}
	if err := ackFixture(`{"ok":true,"assistantId":"fixture-a","chatId":-1,"operation":"stop","playbackVersion":5,"playbackGeneration":9}`).Stop(ctx, "fixture-a", -1); err != nil {
		t.Fatal(err)
	}
	if n, err := ackFixture(`{"count":0,"assistantId":"fixture-a","chatId":-1}`).ParticipantCount(ctx, "fixture-a", -1); err != nil || n != 0 {
		t.Fatalf("valid zero rejected: %v %v", n, err)
	}
	if _, err := ackFixture(`{"assistantId":"fixture-a","chatId":-1}`).ParticipantCount(ctx, "fixture-a", -1); err == nil {
		t.Fatal("unknown participant count reported zero")
	}
}
