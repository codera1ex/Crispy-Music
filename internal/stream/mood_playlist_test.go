package stream

import "testing"

func TestIsMoodPlaylistQuery(t *testing.T) {
	shouldMatch := []string{
		"sad song lofi",
		"party songs",
		"lofi",
		"slowed reverb",
		"remix",
		"hindi romantic songs",
		"punjabi party",
		"90s bollywood mix",
		"chill vibes",
		"gym workout",
		"night drive",
		"bollywood dj remix",
	}
	for _, q := range shouldMatch {
		if !IsMoodPlaylistQuery(q) {
			t.Errorf("expected IsMoodPlaylistQuery(%q) = true, got false", q)
		}
	}

	shouldNotMatch := []string{
		"Tera hua",
		"Vaaste",
		"Kesariya lofi",
		"Party all night",
		"Slow motion",
		"Love story",
		"Kaho na kaho",
		"https://www.youtube.com/watch?v=abc12345678",
	}
	for _, q := range shouldNotMatch {
		if IsMoodPlaylistQuery(q) {
			t.Errorf("expected IsMoodPlaylistQuery(%q) = false, got true", q)
		}
	}
}
