package matcher

import (
	"strings"
	"unicode"
)

// CrossScriptArtistKey normalizes an artist name across NFKC, Kana/Katakana->Romaji,
// Hangul->Romanized, and punctuation/whitespace stripping for offline duplicate-artist detection.
func CrossScriptArtistKey(s string) string {
	rom := HangulToRomaji(KanaToRomaji(s))
	var b strings.Builder
	b.Grow(len(rom))
	for _, r := range rom {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

var (
	hangulInitials = [19]string{"g", "kk", "n", "d", "tt", "r", "m", "b", "pp", "s", "ss", "", "j", "jj", "ch", "k", "t", "p", "h"}
	hangulMedials  = [21]string{"a", "ae", "ya", "yae", "eo", "e", "yeo", "ye", "o", "wa", "wae", "oe", "yo", "u", "wo", "we", "wi", "yu", "eu", "ui", "i"}
	hangulFinals   = [28]string{"", "k", "k", "ks", "n", "nj", "nh", "t", "l", "lk", "lm", "lb", "ls", "lt", "lp", "lh", "m", "p", "ps", "t", "t", "ng", "t", "t", "k", "t", "p", "t"}
)

// HangulToRomaji transliterates Korean Hangul syllables (U+AC00..U+D7A3) using Revised Romanization.
func HangulToRomaji(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r >= 0xAC00 && r <= 0xD7A3 {
			idx := int(r - 0xAC00)
			ini := idx / (21 * 28)
			med := (idx % (21 * 28)) / 28
			fin := idx % 28
			b.WriteString(hangulInitials[ini])
			b.WriteString(hangulMedials[med])
			b.WriteString(hangulFinals[fin])
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
