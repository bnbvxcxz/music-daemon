package matcher

import (
	"regexp"
	"strings"
)

// VariantProfile captures non-canonical recording/edition markers found in a
// title, album name, folder, or listing label.
type VariantProfile struct {
	Live          bool
	Acoustic      bool
	Instrumental  bool
	Karaoke       bool
	Demo          bool
	Cover         bool
	Tribute       bool
	Rerecorded    bool
	Rehearsal     bool
	Remix         bool
	Edit          bool
	SpedUp        bool
	Slowed        bool
	Nightcore     bool
	EightD        bool
	ChannelMix    string // "mono" or "stereo" when explicitly marked
	ContentRating string // "clean" or "explicit" when explicitly marked
	MixVariant    string // e.g. "extended-mix", "radio-edit", "single-edit", "alternate-mix", "dub-mix", "rough-mix"
	MixCredit     string // normalized remixer/mix credit, e.g. "avalon"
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
	if p.Tribute {
		out = append(out, "tribute")
	}
	if p.Rerecorded {
		out = append(out, "re-recorded")
	}
	if p.Rehearsal {
		out = append(out, "rehearsal")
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
	if p.ChannelMix != "" {
		out = append(out, p.ChannelMix)
	}
	if p.ContentRating != "" {
		out = append(out, p.ContentRating)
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
	mixRe              = regexp.MustCompile(`(?i)\b(extended|radio|club|dance|single|dub|rough|acoustic|instrumental|alternate|alt)\s+(?:mix|version)\b`)
	editVariantRe      = regexp.MustCompile(`(?i)\b(radio|single|extended)\s+edit\b`)
	remixCreditRe      = regexp.MustCompile(`(?i)^\s*(.+?)\s+(?:remix|rework|vip)\s*$`)
	ytLoopHourRe       = regexp.MustCompile(`(?i)\b(?:\d+\s*hours?|10\s*hr|1\s*hr)\b`)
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

var trailingBareVariantRe = regexp.MustCompile(`(?i)\s+(instrumental|acoustic|karaoke|acapella|a\s+cappella|demo|live|remix|radio\s+edit|single\s+edit|extended\s+(?:mix|edit|version)|dub\s+mix|rough\s+mix|nightcore|sped\s+up|slowed)\s*$`)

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
	if m := trailingBareVariantRe.FindStringSubmatch(s); len(m) > 1 {
		segments = append(segments, m[1])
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
	if strings.Contains(norm, " covers album ") || strings.Contains(norm, " tribute ") {
		if strings.Contains(norm, " tribute ") {
			p.Tribute = true
		} else {
			p.Cover = true
		}
	}
	if strings.Contains(norm, " re recorded ") || strings.Contains(norm, " rerecorded ") {
		p.Rerecorded = true
	}
	if strings.Contains(norm, " rehearsal ") {
		p.Rehearsal = true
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
	if strings.Contains(words, " tribute ") {
		p.Tribute = true
	}
	if strings.Contains(words, " re recorded ") || strings.Contains(words, " rerecorded ") {
		p.Rerecorded = true
	}
	if strings.Contains(words, " rehearsal ") {
		p.Rehearsal = true
	}
	if strings.Contains(words, " mono ") {
		p.ChannelMix = "mono"
	} else if strings.Contains(words, " stereo ") {
		p.ChannelMix = "stereo"
	}
	if strings.Contains(words, " clean ") || strings.Contains(words, " censored ") || strings.Contains(words, " edited ") {
		p.ContentRating = "clean"
	} else if strings.Contains(words, " explicit ") {
		p.ContentRating = "explicit"
	}
	scanVariantAudioFlags(words, p)
	scanVariantMixAndCredit(seg, words, p)
}

func scanVariantAudioFlags(words string, p *VariantProfile) {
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
}

func scanVariantMixAndCredit(seg, words string, p *VariantProfile) {
	if m := editVariantRe.FindStringSubmatch(seg); m != nil {
		p.MixVariant = strings.ToLower(m[1]) + "-edit"
		p.Edit = true
	} else if m := mixRe.FindStringSubmatch(seg); m != nil {
		base := strings.ToLower(m[1])
		if base == "alt" {
			base = "alternate"
		}
		kind := base + "-mix"
		p.MixVariant = kind
		if kind == "acoustic-mix" {
			p.Acoustic = true
		}
		if kind == "instrumental-mix" {
			p.Instrumental = true
		}
	} else if strings.Contains(words, " extended ") {
		p.MixVariant = "extended"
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
	check("tribute", requested.Tribute, offered.Tribute)
	check("re-recorded", requested.Rerecorded, offered.Rerecorded)
	check("rehearsal", requested.Rehearsal, offered.Rehearsal)
	check("remix", requested.Remix, offered.Remix)
	check("edit", requested.Edit, offered.Edit)
	check("sped-up", requested.SpedUp, offered.SpedUp)
	check("slowed", requested.Slowed, offered.Slowed)
	check("nightcore", requested.Nightcore, offered.Nightcore)
	check("8d", requested.EightD, offered.EightD)

	if requested.ChannelMix != "" && offered.ChannelMix != "" && requested.ChannelMix != offered.ChannelMix {
		out = append(out, offered.ChannelMix)
	}
	if requested.ContentRating != "" && offered.ContentRating != "" && requested.ContentRating != offered.ContentRating {
		out = append(out, offered.ContentRating)
	}

	if offered.MixVariant != "" && offered.MixVariant != requested.MixVariant {
		out = append(out, offered.MixVariant)
	} else if requested.MixVariant != "" && offered.MixVariant != "" && requested.MixVariant != offered.MixVariant {
		out = append(out, offered.MixVariant)
	}

	if offered.MixCredit != "" && requested.MixCredit != "" && !mixCreditCompatible(requested.MixCredit, offered.MixCredit) {
		out = append(out, "mix-credit")
	}
	return out
}

var mixCreditFiller = map[string]bool{
	"mix": true, "remix": true, "rework": true, "vip": true, "edit": true,
	"by": true, "and": true, "x": true, "vs": true, "dj": true, "the": true,
}

func mixCreditTokens(credit string) map[string]bool {
	out := make(map[string]bool)
	for _, tok := range strings.Fields(NormalizeText(credit)) {
		if tok == "" || mixCreditFiller[tok] {
			continue
		}
		out[tok] = true
	}
	return out
}

func mixCreditCompatible(a, b string) bool {
	if a == b {
		return true
	}
	ta := mixCreditTokens(a)
	tb := mixCreditTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return a == b
	}
	for tok := range ta {
		if tb[tok] {
			return true
		}
	}
	return false
}

var youtubeNoiseRe = regexp.MustCompile(`(?i)\b(reaction|tutorial|lesson|how\s+to\s+play|full\s+album|discography|fan[\s-]+made)\b`)

// IsYouTubeNoiseTitle reports whether candidateTitle contains non-song YouTube
// upload noise (reactions, tutorials, full albums, discographies, fan-made, or hour loops)
// that is absent from reqTitle.
func IsYouTubeNoiseTitle(candidateTitle, reqTitle string) bool {
	candLow := strings.ToLower(candidateTitle)
	reqLow := strings.ToLower(reqTitle)
	reqTokens := make(map[string]bool)
	for _, m := range youtubeNoiseRe.FindAllStringSubmatch(reqLow, -1) {
		reqTokens[strings.Join(strings.Fields(strings.ReplaceAll(m[1], "-", " ")), " ")] = true
	}
	for _, m := range youtubeNoiseRe.FindAllStringSubmatch(candLow, -1) {
		tok := strings.Join(strings.Fields(strings.ReplaceAll(m[1], "-", " ")), " ")
		if !reqTokens[tok] {
			return true
		}
	}
	if ytLoopHourRe.MatchString(candLow) && !ytLoopHourRe.MatchString(reqLow) {
		return true
	}
	return false
}

// MergeVariants returns the union of two VariantProfiles.
func MergeVariants(a, b VariantProfile) VariantProfile {
	out := VariantProfile{
		Live:          a.Live || b.Live,
		Acoustic:      a.Acoustic || b.Acoustic,
		Instrumental:  a.Instrumental || b.Instrumental,
		Karaoke:       a.Karaoke || b.Karaoke,
		Demo:          a.Demo || b.Demo,
		Cover:         a.Cover || b.Cover,
		Tribute:       a.Tribute || b.Tribute,
		Rerecorded:    a.Rerecorded || b.Rerecorded,
		Rehearsal:     a.Rehearsal || b.Rehearsal,
		Remix:         a.Remix || b.Remix,
		Edit:          a.Edit || b.Edit,
		SpedUp:        a.SpedUp || b.SpedUp,
		Slowed:        a.Slowed || b.Slowed,
		Nightcore:     a.Nightcore || b.Nightcore,
		EightD:        a.EightD || b.EightD,
		ChannelMix:    a.ChannelMix,
		ContentRating: a.ContentRating,
		MixVariant:    a.MixVariant,
		MixCredit:     a.MixCredit,
	}
	if out.ChannelMix == "" {
		out.ChannelMix = b.ChannelMix
	}
	if out.ContentRating == "" {
		out.ContentRating = b.ContentRating
	}
	if out.MixVariant == "" {
		out.MixVariant = b.MixVariant
	}
	if out.MixCredit == "" {
		out.MixCredit = b.MixCredit
	}
	return out
}
