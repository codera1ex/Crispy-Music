package bot

import (
"strings"
"testing"
)

func TestApplyCustomEmojisPreservesTagsAndVariants(t *testing.T) {
in := `<b>⚠ Alert</b> · <a href="https://example.com/🎵">Play</a> · <tg-emoji emoji-id="999">🎵</tg-emoji> · ⏱️`
out := ApplyCustomEmojis(in)

if !strings.Contains(out, `href="https://example.com/🎵"`) {
t.Fatalf("URL attribute mutated: %s", out)
}
if !strings.Contains(out, `<tg-emoji emoji-id="999">🎵</tg-emoji>`) {
t.Fatalf("existing tg-emoji mutated: %s", out)
}
if !strings.Contains(out, `<tg-emoji emoji-id="5316554554735607106">⚠</tg-emoji>`) {
t.Fatalf("warning emoji not mapped: %s", out)
}
if !strings.Contains(out, `<tg-emoji emoji-id="5936170807716745162">⏱️</tg-emoji>`) {
t.Fatalf("timer variant not matched longest-first: %s", out)
}
}
