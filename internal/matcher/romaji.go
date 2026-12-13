package matcher

import (
	"strings"
	"unicode"
)

// CrossScriptArtistKey normalizes an artist name across NFKC, Kana/Katakana->Romaji,
// and punctuation/whitespace stripping for offline duplicate-artist detection.
func CrossScriptArtistKey(s string) string {
	rom := KanaToRomaji(s)
	var b strings.Builder
	b.Grow(len(rom))
	for _, r := range rom {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}
