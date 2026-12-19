/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package bot

import "testing"

func TestExtractSearchQueryFromCommand(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"/p kesariya", "kesariya"},
		{"/play zara zara", "zara zara"},
		{"/fplay   tum hi ho  ", "tum hi ho"},
		{"/p@MelodyMusicxbot shape of you", "shape of you"},
		{"/play@MelodyMusicxbot", ""},
		{"/p", ""},
		{"plain song query", "plain song query"},
	}
	for _, tc := range cases {
		if got := extractSearchQueryFromCommand(tc.in); got != tc.want {
			t.Fatalf("extractSearchQueryFromCommand(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
