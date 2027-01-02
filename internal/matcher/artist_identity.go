package matcher

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

type splitterDebugKey struct{}

// WithSplitterDebugLog enables splitter DEBUG logging for scan/match contexts.
func WithSplitterDebugLog(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, splitterDebugKey{}, true)
}

func isSplitterDebugLog(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(splitterDebugKey{}).(bool)
	return v
}

// ArtistLookup verifies whether a candidate artist string corresponds to a known
// single local or remote (MusicBrainz) artist entity without relying on static allowlists.
type ArtistLookup interface {
	ArtistExists(ctx context.Context, name string) (canonical string, ok bool)
}

var (
	bilingualParenRe = regexp.MustCompile(`[\(（\[【]([^\)）\]】]+)[\)）\]】]`)
	unambigSepRe     = regexp.MustCompile(`(?i)\s*(?:;| / | • |\s+feat\.?\s+|\s+ft\.?\s+|\s+featuring\s+|\s+vs\.?\s+)\s*`)
	ambigSepRe       = regexp.MustCompile(`(?i)(?:\s*\+\s*|\s*,\s*|\s*&\s*|\s+and\s+|\s*_\s*)`)
	collabSplitRe    = regexp.MustCompile(`(?i)(?:\s*;\s*|\s*•\s*|\s*/\s*|\s+feat\.?\s+|\s+ft\.?\s+|\s+featuring\s+|\s+vs\.?\s+|\s+with\s+|\s+and\s+|\s+[x×]\s+|\s*×\s*|\s*&\s*|\s*,\s*)`)
)

// ArtistExactFoldKey returns a Unicode NFKC, dash-normalized, case-folded representation
// that preserves non-alphanumeric symbol distinctions such as '+' or '&'.
func ArtistExactFoldKey(s string) string {
	kc := norm.NFKC.String(strings.TrimSpace(s))
	if kc == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(kc))
	inSpace := true
	for _, r := range kc {
		if isVariationSelector(r) {
			continue
		}
		switch r {
		case '‐', '‑', '‒', '–', '—', '―', '−':
			r = '-'
		case '’', '‘', '＇':
			r = '\''
		}
		if unicode.IsSpace(r) {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		b.WriteRune(unicode.ToLower(r))
		inSpace = false
	}
	return strings.TrimSpace(b.String())
}

var disambiguationTags = map[string]bool{
	"band": true, "singer": true, "rapper": true, "producer": true, "dj": true,
	"duo": true, "trio": true, "group": true, "composer": true, "musician": true,
	"electronic": true, "rock": true, "pop": true, "jazz": true, "metal": true,
	"uk": true, "us": true, "usa": true, "jp": true, "jpn": true, "de": true, "fr": true, "ca": true, "au": true,
}

var disambiguationYearRe = regexp.MustCompile(`^(?:19|20)\d{2}$`)

func isArtistDisambiguationTag(inner string) bool {
	low := strings.ToLower(strings.TrimSpace(inner))
	return low == "" || disambiguationTags[low] || disambiguationYearRe.MatchString(low)
}

// BilingualArtistVariants returns the trimmed input plus stripped primary and
// parenthetical/bracketed alternate names (e.g. "Hako Yamasaki(山崎ハコ)" -> ["...", "Hako Yamasaki", "山崎ハコ"]).
func BilingualArtistVariants(s string) []string {
	trimmed := strings.TrimSpace(norm.NFKC.String(s))
	if trimmed == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			return
		}
		seen[v] = true
		out = append(out, v)
	}
	add(trimmed)

	matches := bilingualParenRe.FindAllStringSubmatch(trimmed, -1)
	if len(matches) > 0 {
		outer := strings.TrimSpace(bilingualParenRe.ReplaceAllString(trimmed, " "))
		outer = strings.Join(strings.Fields(outer), " ")
		add(outer)
		for _, m := range matches {
			if len(m) > 1 && !isArtistDisambiguationTag(m[1]) {
				add(m[1])
			}
		}
	}
	return out
}

// TokenOrderArtistKey returns a whitespace-token-sorted NormalizeText key when the
// artist has 2..4 tokens (e.g. "Kojima Mayumi" == "mayumi kojima"), or "" otherwise.
func TokenOrderArtistKey(s string) string {
	nt := NormalizeText(s)
	if nt == "" {
		return ""
	}
	toks := strings.Fields(nt)
	if len(toks) < 2 || len(toks) > 4 {
		return ""
	}
	sort.Strings(toks)
	return strings.Join(toks, " ")
}

func containsKana(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Hiragana, unicode.Katakana) {
			return true
		}
	}
	return false
}

// ArtistNamesEquivalent reports whether a and b refer to the same artist under Unicode
// NFKC case-folding, hyphen/punctuation normalization, bilingual parenthetical extraction,
// token-order-insensitive matching, or Japanese kana-to-romaji comparison.
func ArtistNamesEquivalent(a, b string) bool {
	vaList := BilingualArtistVariants(a)
	vbList := BilingualArtistVariants(b)
	for _, va := range vaList {
		for _, vb := range vbList {
			if singleVariantsEquivalent(va, vb) {
				return true
			}
		}
	}
	return false
}

func singleVariantsEquivalent(a, b string) bool {
	ea, eb := ArtistExactFoldKey(a), ArtistExactFoldKey(b)
	if ea != "" && ea == eb {
		return true
	}
	na, nb := NormalizeText(a), NormalizeText(b)
	if na != "" && na == nb {
		return true
	}
	ta, tb := TokenOrderArtistKey(a), TokenOrderArtistKey(b)
	if ta != "" && ta == tb {
		return true
	}
	if containsKana(a) || containsKana(b) {
		ra, rb := NormalizeText(KanaToRomaji(a)), NormalizeText(KanaToRomaji(b))
		if ra != "" && ra == rb {
			return true
		}
	}
	return false
}

// ArtistAliasRecord links a canonical artist name and optional MBID with alternate aliases.
type ArtistAliasRecord struct {
	CanonicalName string
	MBID          string
	Aliases       []string
}

type canonicalEntry struct {
	name string
	mbid string
}

// ArtistIdentityIndex maps exact, normalized, bilingual, token-order, kana-romaji,
// and persisted/MusicBrainz alias forms back to one canonical artist name and MBID.
type ArtistIdentityIndex struct {
	byExact      map[string]canonicalEntry
	byNorm       map[string]canonicalEntry
	byTokenOrder map[string]canonicalEntry
	byRomaji     map[string]canonicalEntry
}

// NewArtistIdentityIndex constructs a canonical identity index from records.
func NewArtistIdentityIndex(records []ArtistAliasRecord) *ArtistIdentityIndex {
	idx := &ArtistIdentityIndex{
		byExact:      make(map[string]canonicalEntry),
		byNorm:       make(map[string]canonicalEntry),
		byTokenOrder: make(map[string]canonicalEntry),
		byRomaji:     make(map[string]canonicalEntry),
	}
	for _, rec := range records {
		idx.Register(rec.CanonicalName, rec.MBID, rec.Aliases...)
	}
	return idx
}

// Register adds canonicalName (and optional MBID + aliases) to the identity index.
func (idx *ArtistIdentityIndex) Register(canonicalName, mbid string, aliases ...string) {
	canonicalName = strings.TrimSpace(norm.NFKC.String(canonicalName))
	if canonicalName == "" {
		return
	}
	entry := canonicalEntry{name: canonicalName, mbid: strings.TrimSpace(mbid)}
	idx.registerForm(canonicalName, entry)
	for _, al := range aliases {
		idx.registerForm(al, entry)
	}
}

func (idx *ArtistIdentityIndex) registerForm(form string, entry canonicalEntry) {
	for _, variant := range BilingualArtistVariants(form) {
		if ek := ArtistExactFoldKey(variant); ek != "" {
			if _, exists := idx.byExact[ek]; !exists {
				idx.byExact[ek] = entry
			}
		}
		if nk := NormalizeText(variant); nk != "" {
			if _, exists := idx.byNorm[nk]; !exists {
				idx.byNorm[nk] = entry
			}
		}
		if tk := TokenOrderArtistKey(variant); tk != "" {
			if _, exists := idx.byTokenOrder[tk]; !exists {
				idx.byTokenOrder[tk] = entry
			}
		}
		if containsKana(variant) {
			if rk := NormalizeText(KanaToRomaji(variant)); rk != "" {
				if _, exists := idx.byRomaji[rk]; !exists {
					idx.byRomaji[rk] = entry
				}
			}
		}
	}
}

// Resolve finds a canonical artist name and optional MBID for raw using exact,
// normalized, bilingual, token-order, and kana-romaji lookups.
func (idx *ArtistIdentityIndex) Resolve(raw string) (canonical, mbid string, ok bool) {
	if idx == nil {
		return "", "", false
	}
	variants := BilingualArtistVariants(raw)
	for _, v := range variants {
		if ek := ArtistExactFoldKey(v); ek != "" {
			if hit, found := idx.byExact[ek]; found {
				return hit.name, hit.mbid, true
			}
		}
	}
	for _, v := range variants {
		if nk := NormalizeText(v); nk != "" {
			if hit, found := idx.byNorm[nk]; found {
				return hit.name, hit.mbid, true
			}
		}
	}
	for _, v := range variants {
		if tk := TokenOrderArtistKey(v); tk != "" {
			if hit, found := idx.byTokenOrder[tk]; found {
				return hit.name, hit.mbid, true
			}
		}
		if containsKana(v) {
			if rk := NormalizeText(KanaToRomaji(v)); rk != "" {
				if hit, found := idx.byRomaji[rk]; found {
					return hit.name, hit.mbid, true
				}
			}
		}
	}
	return "", "", false
}

// ArtistExists implements ArtistLookup against the local/cached identity index.
func (idx *ArtistIdentityIndex) ArtistExists(_ context.Context, name string) (string, bool) {
	can, _, ok := idx.Resolve(name)
	return can, ok
}

// SplitCreditedArtists resolves individual artist credits using a truth hierarchy:
//  1. Structured MB credit parts or multi-value tags when length > 1.
//  2. Unambiguous separators (';', ' / ', ' • ', ' feat. ', ' ft. ', ' featuring ', ' vs. ', ' vs ').
//  3. Ambiguous separators ('+', ',', '&', ' and ', '_') only when the unsplit string is
//     NOT a known single artist AND the split segments resolve via lookup (local DB / MB).
func SplitCreditedArtists(ctx context.Context, artist string, multiTags, structuredCredits []string, lookup ArtistLookup) []string {
	if parts := compactUniqueNames(structuredCredits); len(parts) > 1 {
		return parts
	}
	if parts := compactUniqueNames(multiTags); len(parts) > 1 {
		return parts
	}
	trimmed := strings.TrimSpace(norm.NFKC.String(artist))
	if trimmed == "" {
		return nil
	}

	unambig := splitUnambiguousSeparators(trimmed)
	var out []string
	seen := make(map[string]bool)
	appendUnique := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" {
			return
		}
		k := ArtistExactFoldKey(v)
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		out = append(out, v)
	}

	for _, seg := range unambig {
		if resolved := maybeSplitAmbiguousSegment(ctx, seg, lookup); len(resolved) > 1 {
			for _, sub := range resolved {
				appendUnique(sub)
			}
			continue
		}
		appendUnique(seg)
	}
	if isSplitterDebugLog(ctx) && (len(out) > 1 || (len(unambig) > 0 && ambigSepRe.MatchString(trimmed))) {
		_ = artist
	}
	return out
}

func compactUniqueNames(items []string) []string {
	seen := make(map[string]bool, len(items))
	var out []string
	for _, it := range items {
		trimmed := strings.TrimSpace(norm.NFKC.String(it))
		if trimmed == "" {
			continue
		}
		k := ArtistExactFoldKey(trimmed)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, trimmed)
	}
	return out
}

// SplitCollabArtistTerms splits a collaborative artist credit into unique constituent
// artist names for UI/search fallbacks after a full-name lookup returned no exact match.
func SplitCollabArtistTerms(artist string) []string {
	trimmed := strings.TrimSpace(norm.NFKC.String(artist))
	if trimmed == "" {
		return nil
	}
	raw := collabSplitRe.Split(trimmed, -1)
	return compactUniqueNames(raw)
}

func splitUnambiguousSeparators(s string) []string {
	raw := unambigSepRe.Split(s, -1)
	var out []string
	for _, r := range raw {
		if t := strings.TrimSpace(r); t != "" {
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return []string{s}
	}
	return out
}

func maybeSplitAmbiguousSegment(ctx context.Context, seg string, lookup ArtistLookup) []string {
	if !ambigSepRe.MatchString(seg) || lookup == nil {
		return nil
	}
	if canonical, ok := lookup.ArtistExists(ctx, seg); ok && canonical != "" {
		// Unsplit segment itself is a verified single artist (e.g. "t+pazolite", "Pens+", "yes, mama ok_").
		if isSplitterDebugLog(ctx) {
			_ = canonical
		}
		return []string{canonical}
	}
	candidates := ambigSepRe.Split(seg, -1)
	var clean []string
	for _, c := range candidates {
		if t := strings.TrimSpace(c); t != "" {
			clean = append(clean, t)
		}
	}
	if len(clean) < 2 {
		return nil
	}
	verified := make([]string, 0, len(clean))
	for _, c := range clean {
		canon, ok := lookup.ArtistExists(ctx, c)
		if !ok || strings.TrimSpace(canon) == "" {
			return nil
		}
		verified = append(verified, canon)
	}
	return verified
}
