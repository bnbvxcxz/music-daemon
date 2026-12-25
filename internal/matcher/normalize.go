// Package matcher implements offline track identity, normalization, variant checking,
// and bipartite track-to-file matching against MusicBrainz release manifests.
package matcher

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// audioExtensions is the strict allowlist from SPEC.md so clutter files
// (.cue, .log, .m3u, .nfo) never skew candidate track counts or pairing.
var audioExtensions = map[string]bool{
	".flac": true,
	".opus": true,
	".ogg":  true,
	".mp3":  true,
	".m4a":  true,
	".aac":  true,
	".wav":  true,
	".aiff": true,
	".alac": true,
	".wv":   true,
}

// IsAudioFile reports whether path has an allowed lossless or lossy audio extension.
func IsAudioFile(path string) bool {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(path)))
	return audioExtensions[ext]
}

// IdentityKey returns a canonical normalized key built by joining normalized parts with "|".
func IdentityKey(parts ...string) string {
	norm := make([]string, len(parts))
	for i, p := range parts {
		norm[i] = NormalizeText(strings.TrimSpace(p))
	}
	return strings.Join(norm, "|")
}

// FilterAudioFiles returns only paths that match the strict audio extension allowlist.
func FilterAudioFiles(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if IsAudioFile(p) {
			out = append(out, p)
		}
	}
	return out
}

// NormalizeText applies Unicode NFKC normalization, Latin-safe diacritic folding,
// variation-selector removal, case folding, and punctuation stripping.
// Non-Latin marks (such as Russian й vs и or Devanagari vowel signs) are preserved
// so distinct words in non-Latin scripts do not collapse onto each other.
func NormalizeText(s string) string {
	if s == "" {
		return ""
	}
	// NFKC resolves compatibility equivalents (fullwidth ASCII, halfwidth kana,
	// and decomposed kana like か + U+3099 -> が) while canonically composing
	// sequences like Cyrillic и + U+0306 -> й.
	kc := norm.NFKC.String(s)

	var buf strings.Builder
	buf.Grow(len(kc))
	inSpace := true

	for _, r := range kc {
		if isVariationSelector(r) {
			continue
		}
		if unicode.In(r, unicode.Latin) {
			// Decompose only Latin characters so accents like í -> i fold away
			// without stripping Cyrillic, Kana, or Devanagari marks.
			for _, dr := range norm.NFD.String(string(r)) {
				if unicode.Is(unicode.Mn, dr) {
					continue
				}
				buf.WriteRune(unicode.ToLower(dr))
				inSpace = false
			}
			continue
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) {
			buf.WriteRune(unicode.ToLower(r))
			inSpace = false
			continue
		}
		if !inSpace {
			buf.WriteByte(' ')
			inSpace = true
		}
	}
	return strings.TrimSpace(buf.String())
}

// SymbolText extracts non-punctuation symbol runes (e.g. emoji or geometric shapes)
// with variation selectors removed, used as a fallback when NormalizeText is empty.
func SymbolText(s string) string {
	kc := norm.NFKC.String(s)
	var buf strings.Builder
	for _, r := range kc {
		if isVariationSelector(r) {
			continue
		}
		if unicode.Is(unicode.S, r) {
			buf.WriteRune(r)
		}
	}
	return buf.String()
}

// TitleMatchText returns NormalizeText(s), falling back to SymbolText(s) for
// emoji-only or symbol-only titles like "👋" or "❤️".
func TitleMatchText(s string) string {
	if n := NormalizeText(s); n != "" {
		return n
	}
	return SymbolText(s)
}

func isVariationSelector(r rune) bool {
	return (r >= 0xFE00 && r <= 0xFE0F) || (r >= 0xE0100 && r <= 0xE01EF)
}

// HasNonLatinLetter reports whether s contains any letter outside the Latin script.
func HasNonLatinLetter(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) && !unicode.In(r, unicode.Latin) {
			return true
		}
	}
	return false
}

// KeySimilarity computes normalized Levenshtein similarity in [0, 1] over two
// already-normalized keys, returning 0 for empty or oversized (>512 rune) keys.
func KeySimilarity(a, b string) float64 {
	if a == "" || b == "" {
		return 0
	}
	ra := []rune(a)
	rb := []rune(b)
	if len(ra) > 512 || len(rb) > 512 {
		return 0
	}
	if a == b {
		return 1
	}
	// Symbol-only keys (emoji, geometric shapes) must match identically so "❤️" != "☀️".
	if isLeadingSymbol(ra[0]) || isLeadingSymbol(rb[0]) {
		return 0
	}
	dist := levenshteinRunes(ra, rb)
	maxLen := len(ra)
	if len(rb) > maxLen {
		maxLen = len(rb)
	}
	return 1 - float64(dist)/float64(maxLen)
}

func isLeadingSymbol(r rune) bool {
	return unicode.Is(unicode.S, r)
}

func levenshteinRunes(a, b []rune) int {
	if len(a) < len(b) {
		a, b = b, a
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			del := prev[j] + 1
			ins := curr[j-1] + 1
			sub := prev[j-1] + cost
			m := del
			if ins < m {
				m = ins
			}
			if sub < m {
				m = sub
			}
			curr[j] = m
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

// ListingTitleInfo holds the track title, track number, and disc number parsed
// from a candidate file path.
type ListingTitleInfo struct {
	Title       string
	HasTitle    bool
	TrackNumber int
	DiscNumber  int
}

var (
	digitsOnlyRe    = regexp.MustCompile(`^\d{1,3}$`)
	placeholderRe   = regexp.MustCompile(`(?i)^(?:audio\s*)?track\s*(\d{1,3})$`)
	listingPatterns = []*regexp.Regexp{
		regexp.MustCompile(`^(\d{1,2})-(\d{1,3})(?:\s*[-.]\s*|\s+)(.+)$`),
		regexp.MustCompile(`(?i)^.+?\s+-\s+CD(\d{1,2})\s+-\s+(\d{1,3})\s+(.+)$`),
		regexp.MustCompile(`^\[(\d{1,2})\.(\d{1,3})\]\s*(.+)$`),
		regexp.MustCompile(`^.+?\s+-\s+(\d{1,3})\s+-\s+(.+)$`),
		regexp.MustCompile(`^(\d{1,3})[. -]+(.+)$`),
		regexp.MustCompile(`^(.+?)\s+\((\d{1,3})\)$`),
	}
	discFolderRe     = regexp.MustCompile(`(?i)(?:^|[\s(\[._-])(?:cd|disc|lp)\s*0*(\d{1,2}|one|two|three|four|five|six|seven|eight|nine|ten)\b`)
	wordToDiscNumber = map[string]int{
		"one": 1, "two": 2, "three": 3, "four": 4, "five": 5,
		"six": 6, "seven": 7, "eight": 8, "nine": 9, "ten": 10,
	}
	datePrefixRe = regexp.MustCompile(`^\d{4}[-.]\d{2}[-.]\d{2}\b`)
)

// ParseListingTitle extracts track title, track number, and disc number from a
// file path. Passing album prevents album folders like "LP4" from reading as disc 4.
func ParseListingTitle(path, album string) ListingTitleInfo {
	normalized := strings.ReplaceAll(path, "\\", "/")
	segments := strings.Split(normalized, "/")
	base := segments[len(segments)-1]
	if dot := strings.LastIndex(base, "."); dot > 0 {
		base = base[:dot]
	}
	base = strings.TrimSpace(base)

	var parentFolder string
	if len(segments) >= 2 {
		parentFolder = segments[len(segments)-2]
	}

	if digitsOnlyRe.MatchString(base) {
		n, _ := strconv.Atoi(base)
		return ListingTitleInfo{
			TrackNumber: n,
			DiscNumber:  DiscFolderNumber(parentFolder, album),
		}
	}
	if m := placeholderRe.FindStringSubmatch(base); m != nil {
		n, _ := strconv.Atoi(m[1])
		return ListingTitleInfo{
			Title:       base,
			HasTitle:    true,
			TrackNumber: n,
			DiscNumber:  DiscFolderNumber(parentFolder, album),
		}
	}

	if !datePrefixRe.MatchString(base) {
		for idx, pat := range listingPatterns {
			m := pat.FindStringSubmatch(base)
			if m == nil {
				continue
			}
			var title string
			var rawTrack string
			var disc int
			switch idx {
			case 0, 1, 2:
				disc, _ = strconv.Atoi(m[1])
				rawTrack = m[2]
				title = m[3]
			case 3, 4:
				rawTrack = m[1]
				title = m[2]
			case 5:
				title = m[1]
				rawTrack = m[2]
			}
			trackNum, _ := strconv.Atoi(rawTrack)
			if disc == 0 {
				disc = DiscFolderNumber(parentFolder, album)
			}
			title = strings.TrimSpace(title)
			return ListingTitleInfo{
				Title:       title,
				HasTitle:    title != "",
				TrackNumber: trackNum,
				DiscNumber:  disc,
			}
		}
	}

	return ListingTitleInfo{
		Title:      base,
		HasTitle:   base != "",
		DiscNumber: DiscFolderNumber(parentFolder, album),
	}
}

// DiscFolderNumber extracts a disc number from a parent folder name such as
// "CD 2", "Disc Two", or "LP2", returning 0 if the folder simply names the album.
func DiscFolderNumber(folder, album string) int {
	folder = strings.TrimSpace(folder)
	if folder == "" {
		return 0
	}
	if album != "" && NormalizeText(stripBracketedNoise(folder)) == NormalizeText(stripBracketedNoise(album)) {
		return 0
	}
	m := discFolderRe.FindStringSubmatch(folder)
	if m == nil {
		return 0
	}
	token := strings.ToLower(m[1])
	if n, ok := wordToDiscNumber[token]; ok {
		return n
	}
	n, err := strconv.Atoi(token)
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

var bracketedNoiseRe = regexp.MustCompile(`\s*[\[(][^\])]*[\])]\s*`)

func stripBracketedNoise(s string) string {
	return strings.TrimSpace(bracketedNoiseRe.ReplaceAllString(s, " "))
}

// KanaToRomaji transliterates Hiragana and Katakana characters into basic Hepburn
// romaji so romanized local metadata can match Japanese Kana releases and artists.
func KanaToRomaji(s string) string {
	if s == "" {
		return ""
	}
	kc := norm.NFKC.String(s)
	runes := []rune(kc)
	var b strings.Builder
	b.Grow(len(kc))

	// Normalize Katakana (U+30A1..U+30F6) to Hiragana (U+3041..U+3096) for unified lookup.
	toHira := func(r rune) rune {
		if r >= 0x30A1 && r <= 0x30F6 {
			return r - 0x60
		}
		return r
	}

	digraphs := map[string]string{
		"きゃ": "kya", "きゅ": "kyu", "きょ": "kyo",
		"しゃ": "sha", "しゅ": "shu", "しょ": "sho",
		"ちゃ": "cha", "ちゅ": "chu", "ちょ": "cho",
		"にゃ": "nya", "にゅ": "nyu", "にょ": "nyo",
		"ひゃ": "hya", "ひゅ": "hyu", "ひょ": "hyo",
		"みゃ": "mya", "みゅ": "myu", "みょ": "myo",
		"りゃ": "rya", "りゅ": "ryu", "りょ": "ryo",
		"ぎゃ": "gya", "ぎゅ": "gyu", "ぎょ": "gyo",
		"じゃ": "ja", "じゅ": "ju", "じょ": "jo",
		"びゃ": "bya", "びゅ": "byu", "びょ": "byo",
		"ぴゃ": "pya", "ぴゅ": "pyu", "ぴょ": "pyo",
		"ふぁ": "fa", "ふぃ": "fi", "ふぇ": "fe", "ふぉ": "fo",
		"てぃ": "ti", "でぃ": "di", "ゔぁ": "va", "ゔぃ": "vi", "ゔぇ": "ve", "ゔぉ": "vo",
	}
	singles := map[rune]string{
		'あ': "a", 'い': "i", 'う': "u", 'え': "e", 'お': "o",
		'ぁ': "a", 'ぃ': "i", 'ぅ': "u", 'ぇ': "e", 'ぉ': "o",
		'か': "ka", 'き': "ki", 'く': "ku", 'け': "ke", 'こ': "ko",
		'さ': "sa", 'し': "shi", 'す': "su", 'せ': "se", 'そ': "so",
		'た': "ta", 'ち': "chi", 'つ': "tsu", 'て': "te", 'と': "to",
		'な': "na", 'に': "ni", 'ぬ': "nu", 'ね': "ne", 'の': "no",
		'は': "ha", 'ひ': "hi", 'ふ': "fu", 'へ': "he", 'ほ': "ho",
		'ま': "ma", 'み': "mi", 'む': "mu", 'め': "me", 'も': "mo",
		'や': "ya", 'ゆ': "yu", 'よ': "yo", 'ゃ': "ya", 'ゅ': "yu", 'ょ': "yo",
		'ら': "ra", 'り': "ri", 'る': "ru", 'れ': "re", 'ろ': "ro",
		'わ': "wa", 'ゐ': "wi", 'ゑ': "we", 'を': "wo", 'ん': "n",
		'が': "ga", 'ぎ': "gi", 'ぐ': "gu", 'げ': "ge", 'ご': "go",
		'ざ': "za", 'じ': "ji", 'ず': "zu", 'ぜ': "ze", 'ぞ': "zo",
		'だ': "da", 'ぢ': "ji", 'づ': "zu", 'で': "de", 'ど': "do",
		'ば': "ba", 'び': "bi", 'ぶ': "bu", 'べ': "be", 'ぼ': "bo",
		'ぱ': "pa", 'ぴ': "pi", 'ぷ': "pu", 'ぺ': "pe", 'ぽ': "po",
		'ゔ': "v",
	}

	for i := 0; i < len(runes); i++ {
		r := toHira(runes[i])
		if r == 'ー' {
			continue
		}
		if r == 'っ' && i+1 < len(runes) {
			next := toHira(runes[i+1])
			if rom, ok := singles[next]; ok && len(rom) > 0 {
				b.WriteByte(rom[0])
				continue
			}
		}
		if i+1 < len(runes) {
			pair := string([]rune{r, toHira(runes[i+1])})
			if rom, ok := digraphs[pair]; ok {
				b.WriteString(rom)
				i++
				continue
			}
		}
		if rom, ok := singles[r]; ok {
			b.WriteString(rom)
			continue
		}
		b.WriteRune(runes[i])
	}
	return b.String()
}

// MatchEquivalent reports whether two strings match under NormalizeText or KanaToRomaji.
func MatchEquivalent(a, b string) bool {
	na, nb := NormalizeText(a), NormalizeText(b)
	if na != "" && na == nb {
		return true
	}
	ra, rb := NormalizeText(KanaToRomaji(a)), NormalizeText(KanaToRomaji(b))
	return ra != "" && ra == rb
}

var discSubfolderRe = regexp.MustCompile(`(?i)^(?:(?:disc|disk|cd|part|pt|lp|ディスク)\s*(?:\d+|[ivx]{1,4})|side\s*(?:[a-d]|\d+))$`)

// IsDiscSubfolderLabel reports whether s is a multi-disc/side subfolder name
// (e.g., "Disc 1", "CD2", "Disc II", "LP1", "Side A", "Part 1", "ディスク1").
func IsDiscSubfolderLabel(s string) bool {
	return discSubfolderRe.MatchString(strings.TrimSpace(s))
}
