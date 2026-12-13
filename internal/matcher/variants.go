package matcher

import (
	"regexp"
	"strings"
)

// VariantProfile captures non-canonical recording/edition markers found in a
// title, album name, folder, or listing label.
type VariantProfile struct {
	Live         bool
	Acoustic     bool
	Instrumental bool
	Karaoke      bool
	Demo         bool
	Cover        bool
	Remix        bool
	Edit         bool
	SpedUp       bool
	Slowed       bool
	Nightcore    bool
	EightD       bool
	MixVariant   string // e.g. "extended-mix", "radio-mix", "dub-mix", "rough-mix"
	MixCredit    string // normalized remixer/mix credit, e.g. "avalon"
}

// ActiveMarkers returns the canonical marker names set in p (excluding MixCredit).
func (p VariantProfile) ActiveMarkers() []string {
	var out []string
	if p.Live {
		out = append(out, "live")
	}
	if p.Acoustic {
		out = append(out, "acoustic")
	}
	if p.Instrumental {
		out = append(out, "instrumental")
	}
	if p.Karaoke {
		out = append(out, "karaoke")
	}
	if p.Demo {
		out = append(out, "demo")
	}
	if p.Cover {
		out = append(out, "cover")
	}
	if p.Remix {
		out = append(out, "remix")
	}
	if p.Edit {
		out = append(out, "edit")
	}
	if p.SpedUp {
		out = append(out, "sped-up")
	}
	if p.Slowed {
		out = append(out, "slowed")
	}
	if p.Nightcore {
		out = append(out, "nightcore")
	}
	if p.EightD {
		out = append(out, "8d")
	}
	if p.MixVariant != "" {
		out = append(out, p.MixVariant)
	}
	return out
}

// ReleaseMixVariants are mix/mastering descriptors tolerated on individual
// files even when the manifest title omits them (e.g. mono/stereo/original mix).
var ReleaseMixVariants = map[string]bool{
	"mono":         true,
	"stereo":       true,
	"original-mix": true,
	"album-mix":    true,
}

var (
	featParensRe  = regexp.MustCompile(`(?i)\s*[\[(]\s*(?:feat\.?|ft\.?|featuring|with)\s+[^\])]*[\])]`)
	featTailRe    = regexp.MustCompile(`(?i)\s+(?:feat\.?|ft\.?|featuring)\s+[^(\[\-–—]*`)
	promoRe       = regexp.MustCompile(`(?i)\s*[\[(][^\])]*\b(?:official\s+(?:audio|video|lyric\s+video)|visualizer|lyrics?|hq|hd|4k|audio\s+only|explicit|clean)\b[^\])]*[\])]`)
	coreBracketRe = regexp.MustCompile(`(?i)\s*[\[(][^\])]*\b(?:live|remix(?:es)?|acoustic|instrumental|demo|edit|karaoke|cover|nightcore|mix|mono|stereo|remaster(?:ed)?|feat\.?|ft\.?|featuring|official\s+audio|official\s+video|visualizer|lyrics|album\s+version|original\s+version|bonus|hidden\s+track|deluxe(?:\s+edition)?)\b[^\])]*[\])]`)
	coreDashRe    = regexp.MustCompile(`(?i)\s+[-–—]\s+[^-–—]*\b(?:edit|mix|live|remix|acoustic|instrumental|demo|karaoke|remaster(?:ed)?)\b.*$`)
	coreMonoRe    = regexp.MustCompile(`(?i)\s+[-–—]\s+(?:mono|stereo)(?:\s+(?:version|mix))?\s*$`)

	// Qualifier patterns inspect bracketed tags, dash-separated suffixes, or
	// explicit qualifier phrases so song titles like "Live Forever" are not misread.
	qualifierSegmentRe = regexp.MustCompile(`[\[(]([^\])]+)[\])]|\s+[-–—]\s+(.+)$`)
	livePhraseRe       = regexp.MustCompile(`(?i)\b(?:live\s+(?:at|in|from|on|\d{4}|album|disc|session|version|edition)|bonus\s+live|live\s+bonus)\b`)
	mixRe              = regexp.MustCompile(`(?i)\b(extended|radio|club|dance|single|dub|rough|acoustic|instrumental)\s+mix\b`)
	remixCreditRe      = regexp.MustCompile(`(?i)^\s*(.+?)\s+(?:remix|rework|vip)\s*$`)
)

// WithoutFeaturedArtists removes "(feat. ...)" and "feat. ..." credits from a title or artist.
func WithoutFeaturedArtists(s string) string {
	cleaned := featParensRe.ReplaceAllString(s, " ")
	cleaned = featTailRe.ReplaceAllString(cleaned, " ")
	return strings.TrimSpace(cleaned)
}

// CoreTitle strips featured artists, promo tags, remaster notes, and trailing
// variant descriptors so the underlying song title can be compared.
func CoreTitle(title string) string {
	s := promoRe.ReplaceAllString(title, "")
	s = coreBracketRe.ReplaceAllString(s, "")
	s = coreDashRe.ReplaceAllString(s, "")
	s = coreMonoRe.ReplaceAllString(s, "")
	return WithoutFeaturedArtists(s)
}

// TitleKey returns the normalized core title key used for identity comparison.
func TitleKey(title string) string {
	return TitleMatchText(CoreTitle(title))
}

// ExtractVariants extracts version/edition markers from bracketed segments,
// dash-separated suffixes, and explicit qualifier phrases in s.
func ExtractVariants(s string) VariantProfile {
	var p VariantProfile
	if strings.TrimSpace(s) == "" {
		return p
	}

	var segments []string
	for _, m := range qualifierSegmentRe.FindAllStringSubmatch(s, -1) {
		if m[1] != "" {
			segments = append(segments, m[1])
		}
		if m[2] != "" {
			segments = append(segments, m[2])
		}
	}
	if m := livePhraseRe.FindString(s); m != "" {
		p.Live = true
	}

	for _, seg := range segments {
		scanVariantSegment(seg, &p)
	}
	return p
}

// ExtractLabelVariants inspects a release/folder/album label for variant markers
// using both qualifier segments and standalone release-level keywords.
func ExtractLabelVariants(label string) VariantProfile {
	p := ExtractVariants(label)
	norm := " " + NormalizeText(label) + " "
	if strings.Contains(norm, " karaoke ") {
		p.Karaoke = true
	}
	if strings.Contains(norm, " instrumental ") {
		p.Instrumental = true
	}
	if strings.Contains(norm, " acoustic ") {
		p.Acoustic = true
	}
	if strings.Contains(norm, " nightcore ") {
		p.Nightcore = true
	}
	if strings.Contains(norm, " sped up ") {
		p.SpedUp = true
	}
	if strings.Contains(norm, " slowed ") {
		p.Slowed = true
	}
	if strings.Contains(norm, " 8d ") {
		p.EightD = true
	}
	if strings.Contains(norm, " remixes ") || strings.Contains(norm, " remix ") {
		p.Remix = true
	}
	if strings.Contains(norm, " covers album ") {
		p.Cover = true
	}
	return p
}

func scanVariantSegment(seg string, p *VariantProfile) {
	norm := NormalizeText(seg)
	if norm == "" {
		return
	}
	words := " " + norm + " "
	if strings.Contains(words, " live ") || strings.Contains(words, " concert ") || strings.Contains(words, " unplugged ") {
		p.Live = true
	}
	if strings.Contains(words, " acoustic ") {
		p.Acoustic = true
	}
	if strings.Contains(words, " instrumental ") {
		p.Instrumental = true
	}
	if strings.Contains(words, " karaoke ") {
		p.Karaoke = true
	}
	if strings.Contains(words, " demo ") {
		p.Demo = true
	}
	if strings.Contains(words, " cover ") || strings.Contains(words, " covers ") {
		p.Cover = true
	}
	if strings.Contains(words, " sped up ") {
		p.SpedUp = true
	}
	if strings.Contains(words, " slowed ") {
		p.Slowed = true
	}
	if strings.Contains(words, " nightcore ") {
		p.Nightcore = true
	}
	if strings.Contains(words, " 8d ") {
		p.EightD = true
	}
	if strings.Contains(words, " edit ") {
		p.Edit = true
	}

	if m := mixRe.FindStringSubmatch(seg); m != nil {
		kind := strings.ToLower(m[1]) + "-mix"
		p.MixVariant = kind
		if kind == "acoustic-mix" {
			p.Acoustic = true
		}
		if kind == "instrumental-mix" {
			p.Instrumental = true
		}
	}

	if strings.Contains(words, " remix ") || strings.Contains(words, " remixes ") {
		p.Remix = true
		if m := remixCreditRe.FindStringSubmatch(seg); m != nil {
			credit := NormalizeText(strings.ReplaceAll(m[1], "&", " and "))
			if credit != "" && credit != "original" {
				p.MixCredit = credit
			}
		}
	}
}

// SameVersion reports whether two titles carry compatible version/mix qualifiers.
func SameVersion(left, right string) bool {
	a := ExtractVariants(left)
	b := ExtractVariants(right)
	return len(VariantContradictions(a, b)) == 0 && len(VariantContradictions(b, a)) == 0
}

// VariantContradictions returns marker names present in offered that are absent
// or incompatible in requested.
func VariantContradictions(requested, offered VariantProfile) []string {
	var out []string
	check := func(name string, req, off bool) {
		if off && !req {
			out = append(out, name)
		}
	}
	check("live", requested.Live, offered.Live)
	check("acoustic", requested.Acoustic, offered.Acoustic)
	check("instrumental", requested.Instrumental, offered.Instrumental)
	check("karaoke", requested.Karaoke, offered.Karaoke)
	check("demo", requested.Demo, offered.Demo)
	check("cover", requested.Cover, offered.Cover)
	check("remix", requested.Remix, offered.Remix)
	check("edit", requested.Edit, offered.Edit)
	check("sped-up", requested.SpedUp, offered.SpedUp)
	check("slowed", requested.Slowed, offered.Slowed)
	check("nightcore", requested.Nightcore, offered.Nightcore)
	check("8d", requested.EightD, offered.EightD)

	if offered.MixVariant != "" && offered.MixVariant != requested.MixVariant {
		out = append(out, offered.MixVariant)
	} else if requested.MixVariant != "" && offered.MixVariant != "" && requested.MixVariant != offered.MixVariant {
		out = append(out, offered.MixVariant)
	}

	if offered.MixCredit != "" && requested.MixCredit != "" && offered.MixCredit != requested.MixCredit {
		out = append(out, "mix-credit")
	}
	return out
}

// MergeVariants returns the union of two VariantProfiles.
func MergeVariants(a, b VariantProfile) VariantProfile {
	out := VariantProfile{
		Live:         a.Live || b.Live,
		Acoustic:     a.Acoustic || b.Acoustic,
		Instrumental: a.Instrumental || b.Instrumental,
		Karaoke:      a.Karaoke || b.Karaoke,
		Demo:         a.Demo || b.Demo,
		Cover:        a.Cover || b.Cover,
		Remix:        a.Remix || b.Remix,
		Edit:         a.Edit || b.Edit,
		SpedUp:       a.SpedUp || b.SpedUp,
		Slowed:       a.Slowed || b.Slowed,
		Nightcore:    a.Nightcore || b.Nightcore,
		EightD:       a.EightD || b.EightD,
		MixVariant:   a.MixVariant,
		MixCredit:    a.MixCredit,
	}
	if out.MixVariant == "" {
		out.MixVariant = b.MixVariant
	}
	if out.MixCredit == "" {
		out.MixCredit = b.MixCredit
	}
	return out
}
