// Package judge evaluates release manifest completion, audio quality tiers,
// and peer candidate rankings for music acquisition.
package judge

import (
	"math"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// QualityTier identifies a canonical audio format and bitrate/resolution tier.
type QualityTier string

// QualityTier constants ordered by codec and resolution preference.
const (
	// TierFLACHiRes defines the TierFLACHiRes constant.
	TierFLACHiRes     QualityTier = "flac-hires"
	TierFLACStandard  QualityTier = "flac-standard"
	TierOtherLossless QualityTier = "lossless-other"
	TierOpus          QualityTier = "opus"
	TierMP3320        QualityTier = "mp3-320"
	TierM4A320        QualityTier = "m4a-320"
	TierMP3256        QualityTier = "mp3-256"
	TierM4A256        QualityTier = "m4a-256"
	TierMP3192        QualityTier = "mp3-192"
	TierM4A192        QualityTier = "m4a-192"
	TierMP3128        QualityTier = "mp3-128"
	TierM4A128        QualityTier = "m4a-128"
	TierMP3Other      QualityTier = "mp3-other"
	TierM4AOther      QualityTier = "m4a-other"
	TierUnknown       QualityTier = ""
)

// DefaultTierOrder defines the default preference hierarchy: FLAC > Opus > MP3 > M4A.
var DefaultTierOrder = []QualityTier{
	TierFLACHiRes,
	TierFLACStandard,
	TierOtherLossless,
	TierOpus,
	TierMP3320,
	TierM4A320,
	TierMP3256,
	TierM4A256,
	TierMP3192,
	TierM4A192,
	TierMP3128,
	TierM4A128,
	TierMP3Other,
	TierM4AOther,
}

// QualityProfile controls acceptable tiers, preference order, and lossless-only enforcement.
type QualityProfile struct {
	LosslessOnly bool
	Order        []QualityTier
	Enabled      []QualityTier
	Cutoff       QualityTier
}

// DefaultQualityProfile prefers FLAC > Opus > MP3 and accepts all standard tiers.
func DefaultQualityProfile() QualityProfile {
	order := append([]QualityTier(nil), DefaultTierOrder...)
	enabled := append([]QualityTier(nil), DefaultTierOrder...)
	return QualityProfile{
		LosslessOnly: false,
		Order:        order,
		Enabled:      enabled,
		Cutoff:       TierFLACStandard,
	}
}

// LosslessOnlyProfile rejects any lossy tier (Opus, MP3, M4A, OGG).
func LosslessOnlyProfile() QualityProfile {
	return QualityProfile{
		LosslessOnly: true,
		Order:        []QualityTier{TierFLACHiRes, TierFLACStandard, TierOtherLossless},
		Enabled:      []QualityTier{TierFLACHiRes, TierFLACStandard, TierOtherLossless},
		Cutoff:       TierFLACStandard,
	}
}

// IsLossless reports whether tier represents a lossless audio format.
func (t QualityTier) IsLossless() bool {
	return t == TierFLACHiRes || t == TierFLACStandard || t == TierOtherLossless
}

// RankTier returns the 0-based preference rank of tier in profile (lower is better),
// or math.MaxInt when tier is disabled, rejected by LosslessOnly, or unknown.
func RankTier(tier QualityTier, profile QualityProfile) int {
	if !IsTierEligible(tier, profile) {
		return math.MaxInt
	}
	order := profile.Order
	if len(order) == 0 {
		order = DefaultTierOrder
	}
	for i, candidate := range order {
		if candidate == tier {
			return i
		}
	}
	return math.MaxInt
}

// IsTierEligible reports whether tier is permitted by profile.
func IsTierEligible(tier QualityTier, profile QualityProfile) bool {
	if tier == TierUnknown {
		return false
	}
	if profile.LosslessOnly && !tier.IsLossless() {
		return false
	}
	enabled := profile.Enabled
	if len(enabled) == 0 {
		enabled = DefaultTierOrder
	}
	for _, e := range enabled {
		if e == tier {
			return true
		}
	}
	return false
}

// CompareQuality compares two tiers under profile, returning <0 if a is preferred over b.
func CompareQuality(a, b QualityTier, profile QualityProfile) int {
	ra := RankTier(a, profile)
	rb := RankTier(b, profile)
	if ra < rb {
		return -1
	}
	if ra > rb {
		return 1
	}
	return 0
}

var (
	gluedSourceCodecRe = regexp.MustCompile(`(?i)\b(web|cd|vinyl|sacd|bd|blu-?ray)(flac|alac|opus|mp3|m4a|aac)\b`)
	bitDepthRe         = regexp.MustCompile(`(?i)\b(16|24|32)(?:-?\s*bit\b|b\b)`)
	sampleRateRe       = regexp.MustCompile(`(?i)\b(44\.1|48|88\.2|96|176\.4|192|352\.8|384)\s*k?hz\b`)
	bracketedFlacRe    = regexp.MustCompile(`(?i)[\[(]\s*(16|24|32)\s*(?:bit|b)?\s*[-/]\s*(44\.1|48|88\.2|96|176\.4|192|352\.8|384)\s*(?:k?hz)?\s*[\])]`)
	lossyBitrateRe     = regexp.MustCompile(`(?i)\b(\d{2,3})\s*k(?:bps|bits?(?:/s)?|b(?:/s)?)?\b|\b(?:mp3|aac|m4a)[\s._-]*(\d{2,3})\b`)
)

// ClassifyAdvertisedQuality infers a QualityTier from a filename or release label
// plus optional advertised bitrate (kbps), bit depth, and sample rate (Hz).
func ClassifyAdvertisedQuality(name string, bitrateKbps, bitDepth, sampleRate int) QualityTier {
	lower := gluedSourceCodecRe.ReplaceAllString(strings.ToLower(name), "$1-$2")
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(name)))

	classifyFLAC := func() QualityTier {
		bd := bitDepth
		if bd <= 0 {
			bd = parseAdvertisedBitDepth(lower)
		}
		sr := sampleRate
		if sr <= 0 {
			sr = parseAdvertisedSampleRate(lower)
		}
		if bd > 16 || sr > 48000 {
			return TierFLACHiRes
		}
		return TierFLACStandard
	}

	family := ""
	switch ext {
	case ".flac":
		return classifyFLAC()
	case ".wav", ".alac":
		return TierOtherLossless
	case ".opus":
		return TierOpus
	case ".mp3":
		family = "mp3"
	case ".m4a", ".aac":
		family = "m4a"
	case ".ogg", ".oga":
		return TierMP3Other
	default:
		// Only inspect folder/release tokens when the path has no recognized audio extension.
		switch {
		case strings.Contains(lower, ".flac") || regexp.MustCompile(`\bflac\b`).MatchString(lower):
			return classifyFLAC()
		case regexp.MustCompile(`\b(?:wav|alac)\b`).MatchString(lower):
			return TierOtherLossless
		case strings.Contains(lower, ".opus") || regexp.MustCompile(`\bopus\b`).MatchString(lower):
			return TierOpus
		case strings.Contains(lower, ".mp3") || regexp.MustCompile(`\bmp3\b`).MatchString(lower):
			family = "mp3"
		case strings.Contains(lower, ".m4a") || strings.Contains(lower, ".aac") || regexp.MustCompile(`\b(?:m4a|aac)\b`).MatchString(lower):
			family = "m4a"
		}
	}
	if family == "" {
		return TierUnknown
	}

	br := bitrateKbps
	if br <= 0 {
		br = parseAdvertisedBitrate(lower)
	}
	return classifyLossyTier(family, br)
}

func classifyLossyTier(family string, bitrateKbps int) QualityTier {
	if bitrateKbps <= 0 {
		if family == "mp3" {
			return TierMP3Other
		}
		return TierM4AOther
	}
	switch {
	case bitrateKbps >= 320:
		if family == "mp3" {
			return TierMP3320
		}
		return TierM4A320
	case bitrateKbps >= 256:
		if family == "mp3" {
			return TierMP3256
		}
		return TierM4A256
	case bitrateKbps >= 192:
		if family == "mp3" {
			return TierMP3192
		}
		return TierM4A192
	case bitrateKbps >= 128:
		if family == "mp3" {
			return TierMP3128
		}
		return TierM4A128
	default:
		if family == "mp3" {
			return TierMP3Other
		}
		return TierM4AOther
	}
}

func parseAdvertisedBitDepth(lower string) int {
	if m := bitDepthRe.FindStringSubmatch(lower); m != nil {
		v, _ := strconv.Atoi(m[1])
		return v
	}
	if m := bracketedFlacRe.FindStringSubmatch(lower); m != nil {
		v, _ := strconv.Atoi(m[1])
		return v
	}
	return 0
}

func parseAdvertisedSampleRate(lower string) int {
	if m := sampleRateRe.FindStringSubmatch(lower); m != nil {
		f, _ := strconv.ParseFloat(m[1], 64)
		return int(math.Round(f * 1000))
	}
	if m := bracketedFlacRe.FindStringSubmatch(lower); m != nil {
		f, _ := strconv.ParseFloat(m[2], 64)
		return int(math.Round(f * 1000))
	}
	return 0
}

func parseAdvertisedBitrate(lower string) int {
	if m := lossyBitrateRe.FindStringSubmatch(lower); m != nil {
		raw := m[1]
		if raw == "" {
			raw = m[2]
		}
		v, _ := strconv.Atoi(raw)
		return v
	}
	if regexp.MustCompile(`\bv0\b`).MatchString(lower) {
		return 256
	}
	return 0
}
