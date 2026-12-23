package domain

import (
	"strings"
	"time"
)

// MonitoringRule defines which release groups are monitored and quality targets for an artist.
type MonitoringRule struct {
	Scope          string   `json:"scope"` // all | future | albums | selected | none
	PrimaryTypes   []string `json:"primary_types"`
	SecondaryTypes []string `json:"secondary_types"`
	QualityProfile string   `json:"quality_profile"` // lossless_preferred | flac_only | 320_or_better | any_acceptable
	CutoffTier     string   `json:"cutoff_tier"`
	MaxTier        string   `json:"max_tier"`   // "" (uncapped) | flac-standard (16-bit max) | opus | mp3-320
	TierOrder      string   `json:"tier_order"` // optional comma-separated ordered preference list
}

// DefaultMonitoringRule returns the default artist monitoring rule (Album + EP, lossless preferred).
func DefaultMonitoringRule() MonitoringRule {
	return MonitoringRule{
		Scope:          "selected",
		PrimaryTypes:   []string{"Album", "EP"},
		SecondaryTypes: nil,
		QualityProfile: "lossless_preferred",
		CutoffTier:     "flac-standard",
	}
}

// ResolveArtistRule selects the effective MonitoringRule from per-artist override,
// legacy artist_rules map, default rule, or DefaultMonitoringRule.
func ResolveArtistRule(artistMBID string, artistRule *MonitoringRule, artistRulesMap map[string]MonitoringRule, defaultRule *MonitoringRule) MonitoringRule {
	if artistRule != nil {
		return *artistRule
	}
	norm := NormalizeMBID(artistMBID)
	if norm != "" && len(artistRulesMap) > 0 {
		if r, ok := artistRulesMap[norm]; ok {
			return r
		}
	}
	if defaultRule != nil {
		return *defaultRule
	}
	return DefaultMonitoringRule()
}

// ShouldMonitorReleaseGroup evaluates whether rg qualifies under rule at time now.
func ShouldMonitorReleaseGroup(rule MonitoringRule, rg ReleaseGroup, now time.Time) bool {
	switch strings.ToLower(strings.TrimSpace(rule.Scope)) {
	case "none", "unmonitored":
		return false
	case "all":
		return true
	case "albums":
		return strings.EqualFold(strings.TrimSpace(rg.PrimaryType), "Album") && len(rg.SecondaryTypes) == 0
	case "future":
		d := strings.TrimSpace(rg.FirstReleaseDate)
		if d == "" {
			return false
		}
		today := now.UTC().Format("2006-01-02")
		if len(d) < len(today) {
			return d >= today[:len(d)]
		}
		return d >= today
	default: // "selected"
		if len(rule.PrimaryTypes) > 0 && !containsFoldTrim(rule.PrimaryTypes, rg.PrimaryType) {
			return false
		}
		for _, sec := range rg.SecondaryTypes {
			if !containsFoldTrim(rule.SecondaryTypes, sec) {
				return false
			}
		}
		return true
	}
}

func containsFoldTrim(items []string, target string) bool {
	for _, item := range items {
		if strings.EqualFold(strings.TrimSpace(item), target) {
			return true
		}
	}
	return false
}
