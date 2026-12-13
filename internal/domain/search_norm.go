package domain

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// FoldSearchText folds diacritics and punctuation into a lowercase ASCII-friendly
// search string so queries like "Bjork", "Tiesto", or "REM" match accented/punctuated titles.
func FoldSearchText(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	decomposed := norm.NFD.String(strings.ToLower(s))
	var b strings.Builder
	b.Grow(len(decomposed))
	lastSpace := true
	for _, r := range decomposed {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			lastSpace = false
		case r == '\'' || r == '’' || r == '.':
			// Strip apostrophes and periods so R.E.M. -> rem and don't -> dont.
			continue
		default:
			if !lastSpace {
				b.WriteByte(' ')
				lastSpace = true
			}
		}
	}
	return strings.TrimSpace(b.String())
}
