package store

import "github.com/codera1ex/crispy-music/internal/store/relevance"

// QueryMatchesTitle checks title relevance while preserving version modifiers.
func QueryMatchesTitle(query, title, artist string) bool {
	return relevance.QueryMatchesTitle(query, title, artist)
}

// VersionModifiersCompatible returns true iff requested and candidate carry the exact same version modifiers.
func VersionModifiersCompatible(requested, candidate string) bool {
	return relevance.VersionModifiersCompatible(requested, candidate)
}

func tokenizeAlnum(s string) []string {
	return relevance.TokenizeAlnum(s)
}
