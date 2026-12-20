package relevance

import "testing"

func TestSearchTitleMatchesProductionQueries(t *testing.T) {
	for _, tc := range []struct {
		query, title string
		want         bool
	}{
		{"song Jitni dafa", "Jitni Dafa", true},
		{"song khariyat", "Khairiyat (Bonus Track)", true},
		{"labo pe", "Labon Ko", true},
		{"death bet", "death bed (coffee for your head)", true},
		{"song Ata nhi", "Naad Karaycha Naay", false},
		{"official full audio music video lyrics mp3 Jitni Dafa", "Jitni Dafa", true},
		{"Tum Hi Ho", "Tum Hi Ho (Remix)", false},
		{"song music", "Jitni Dafa", false},
	} {
		t.Run(tc.query, func(t *testing.T) {
			if got := QueryMatchesTitle(tc.query, tc.title, ""); got != tc.want {
				t.Fatalf("QueryMatchesTitle(%q, %q) = %v, want %v", tc.query, tc.title, got, tc.want)
			}
		})
	}
}
