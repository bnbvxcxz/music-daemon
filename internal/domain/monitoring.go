package domain

import (
	"strings"
	"time"
)

// Rule mode constants for artist monitoring assignments.
const (
	RuleModeDefault = "default"
	RuleModePreset  = "preset"
	RuleModeCustom  = "custom"
)

// AllRuleModes enumerates all valid artist_monitoring_rules.mode values matching schema CHECK.
var AllRuleModes = []string{
	RuleModeDefault,
	RuleModePreset,
	RuleModeCustom,
}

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

// MonitoringPreset represents a reusable named monitoring rule stored in PostgreSQL.
type MonitoringPreset struct {
	ID        int64          `json:"id,omitempty"`
	Name      string         `json:"name"`
	Rule      MonitoringRule `json:"rule"`
	UpdatedAt string         `json:"updated_at,omitempty"`
}

// ArtistRuleAssignment stores an artist's monitoring mode and optional preset/custom rule.
type ArtistRuleAssignment struct {
	Mode       string         `json:"mode"`                  // default | preset | custom
	PresetID   int64          `json:"preset_id,omitempty"`   // set when mode == "preset"
	PresetName string         `json:"preset_name,omitempty"` // human/export name when mode == "preset"
	Rule       MonitoringRule `json:"rule,omitempty"`        // set when mode == "custom"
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

// ResolveArtistAssignment selects the effective MonitoringRule for an artist assignment
// across default, preset, and custom modes.
func ResolveArtistAssignment(
	assignment *ArtistRuleAssignment,
	presetsByID map[int64]MonitoringPreset,
	presetsByName map[string]MonitoringPreset,
	defaultRule *MonitoringRule,
) MonitoringRule {
	def := DefaultMonitoringRule()
	if defaultRule != nil && strings.TrimSpace(defaultRule.Scope) != "" {
		def = *defaultRule
	}
	if assignment == nil {
		return def
	}
	switch strings.ToLower(strings.TrimSpace(assignment.Mode)) {
	case RuleModeDefault, "":
		if strings.TrimSpace(assignment.Mode) == "" && strings.TrimSpace(assignment.Rule.Scope) != "" {
			return assignment.Rule
		}
		return def
	case RuleModePreset:
		if assignment.PresetID > 0 && len(presetsByID) > 0 {
			if p, ok := presetsByID[assignment.PresetID]; ok && strings.TrimSpace(p.Rule.Scope) != "" {
				return p.Rule
			}
		}
		if name := strings.ToLower(strings.TrimSpace(assignment.PresetName)); name != "" && len(presetsByName) > 0 {
			if p, ok := presetsByName[name]; ok && strings.TrimSpace(p.Rule.Scope) != "" {
				return p.Rule
			}
		}
		return def
	case RuleModeCustom:
		if strings.TrimSpace(assignment.Rule.Scope) != "" {
			return assignment.Rule
		}
		return def
	default:
		return def
	}
}

// ShouldMonitorReleaseGroup evaluates whether rg qualifies under rule at time now.
// Under "selected" (and default/empty) scope, an empty PrimaryTypes slice rejects
// all release groups. Under "future" scope, PrimaryTypes (when non-empty; legacy
// empty PrimaryTypes allows any primary type) and SecondaryTypes are both enforced.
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
			if d < today[:len(d)] {
				return false
			}
		} else if d < today {
			return false
		}
		return matchesReleaseTypes(rule, rg, false)
	default: // "selected"
		return matchesReleaseTypes(rule, rg, true)
	}
}

func matchesReleaseTypes(rule MonitoringRule, rg ReleaseGroup, requirePrimary bool) bool {
	if len(rule.PrimaryTypes) == 0 {
		if requirePrimary {
			return false
		}
	} else if !containsFoldTrim(rule.PrimaryTypes, rg.PrimaryType) {
		return false
	}
	for _, sec := range rg.SecondaryTypes {
		if !containsFoldTrim(rule.SecondaryTypes, sec) {
			return false
		}
	}
	return true
}

func containsFoldTrim(items []string, target string) bool {
	t := strings.TrimSpace(target)
	for _, item := range items {
		if strings.EqualFold(strings.TrimSpace(item), t) {
			return true
		}
	}
	return false
}
