/*
 * Crispy Music - Synchronized Telegram Web Music Player
 * Licensed under GNU GPL v3
 * See https://github.com/codera1ex/crispy-music
 */

package games

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"
)

//go:embed data/definitions.json
var rawDefinitionsJSON []byte

var (
	dictOnce sync.Once
	dictMap  map[string]string
)

func loadDictionary() map[string]string {
	dictOnce.Do(func() {
		parsed := make(map[string]string)
		if err := json.Unmarshal(rawDefinitionsJSON, &parsed); err == nil {
			norm := make(map[string]string, len(parsed))
			for k, v := range parsed {
				key := strings.ToUpper(strings.TrimSpace(k))
				if key != "" && strings.TrimSpace(v) != "" {
					norm[key] = strings.TrimSpace(v)
				}
			}
			dictMap = norm
		} else {
			dictMap = make(map[string]string)
		}
	})
	return dictMap
}

// LookupDefinition performs an instant offline lookup for word (case-insensitive).
func LookupDefinition(word string) (string, bool) {
	key := strings.ToUpper(strings.TrimSpace(word))
	if key == "" {
		return "", false
	}
	def, ok := loadDictionary()[key]
	return def, ok
}

// DictionarySize returns the number of loaded offline definitions.
func DictionarySize() int {
	return len(loadDictionary())
}
