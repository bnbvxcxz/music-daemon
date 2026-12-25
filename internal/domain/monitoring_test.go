package domain

import (
	"testing"
	"time"
)

func TestResolveArtistRuleAndShouldMonitorReleaseGroup(t *testing.T) {
	def := MonitoringRule{Scope: "albums"}
	art := MonitoringRule{Scope: "selected", PrimaryTypes: []string{"Album", "EP"}}
	m := map[string]MonitoringRule{
		"11111111-1111-4111-8111-111111111111": {Scope: "all"},
	}

	if got := ResolveArtistRule("11111111-1111-4111-8111-111111111111", &art, m, &def); got.Scope != "selected" {
		t.Fatalf("expected direct artistRule precedence, got %+v", got)
	}
	if got := ResolveArtistRule("11111111-1111-4111-8111-111111111111", nil, m, &def); got.Scope != "all" {
		t.Fatalf("expected map fallback, got %+v", got)
	}
	if got := ResolveArtistRule("22222222-2222-4222-8222-222222222222", nil, m, &def); got.Scope != "albums" {
		t.Fatalf("expected defaultRule fallback, got %+v", got)
	}
	if got := ResolveArtistRule("22222222-2222-4222-8222-222222222222", nil, nil, nil); got.Scope != "selected" {
		t.Fatalf("expected DefaultMonitoringRule fallback, got %+v", got)
	}

	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	if !ShouldMonitorReleaseGroup(MonitoringRule{Scope: "future"}, ReleaseGroup{FirstReleaseDate: "2026"}, now) {
		t.Fatalf("expected year-only current year to match future scope")
	}
	if ShouldMonitorReleaseGroup(MonitoringRule{Scope: "future"}, ReleaseGroup{FirstReleaseDate: "2020-01-01"}, now) {
		t.Fatalf("expected past date not to match future scope")
	}
	if !ShouldMonitorReleaseGroup(art, ReleaseGroup{PrimaryType: "EP"}, now) {
		t.Fatalf("expected EP to match selected Album/EP rule")
	}
}

func TestShouldMonitorReleaseGroupEdgeCases(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)

	// Empty PrimaryTypes must return false when scope is "selected" or "".
	if ShouldMonitorReleaseGroup(MonitoringRule{Scope: "selected"}, ReleaseGroup{PrimaryType: "Album"}, now) {
		t.Fatal("expected empty PrimaryTypes under selected scope to return false")
	}
	if ShouldMonitorReleaseGroup(MonitoringRule{Scope: ""}, ReleaseGroup{PrimaryType: "Album"}, now) {
		t.Fatal("expected empty PrimaryTypes under default scope to return false")
	}

	// Future scope enforces PrimaryTypes and SecondaryTypes when configured.
	futureRule := MonitoringRule{
		Scope:        "future",
		PrimaryTypes: []string{"Album", "EP"},
	}
	if !ShouldMonitorReleaseGroup(futureRule, ReleaseGroup{PrimaryType: "Album", FirstReleaseDate: "2027-01-01"}, now) {
		t.Fatal("expected future Album to match")
	}
	if ShouldMonitorReleaseGroup(futureRule, ReleaseGroup{PrimaryType: "Single", FirstReleaseDate: "2027-01-01"}, now) {
		t.Fatal("expected future Single to be rejected by PrimaryTypes")
	}
	if ShouldMonitorReleaseGroup(futureRule, ReleaseGroup{PrimaryType: "Album", SecondaryTypes: []string{"Live"}, FirstReleaseDate: "2027-01-01"}, now) {
		t.Fatal("expected future Live album to be rejected by SecondaryTypes")
	}

	// Whitespace in target and items is trimmed in containsFoldTrim.
	wsRule := MonitoringRule{
		Scope:          "selected",
		PrimaryTypes:   []string{" Album "},
		SecondaryTypes: []string{" Live "},
	}
	if !ShouldMonitorReleaseGroup(wsRule, ReleaseGroup{PrimaryType: "  album ", SecondaryTypes: []string{" live\t"}}, now) {
		t.Fatal("expected trimmed case-insensitive match for primary and secondary types")
	}
}

func TestResolveArtistAssignmentModes(t *testing.T) {
	def := MonitoringRule{Scope: "selected", PrimaryTypes: []string{"Album", "EP"}, QualityProfile: "lossless_preferred"}
	presetAlbum := MonitoringPreset{
		ID:   1,
		Name: "Album Only",
		Rule: MonitoringRule{Scope: "selected", PrimaryTypes: []string{"Album"}, QualityProfile: "flac_only"},
	}
	presetsByID := map[int64]MonitoringPreset{1: presetAlbum}
	presetsByName := map[string]MonitoringPreset{"album only": presetAlbum}

	// Default mode follows defaultRule dynamically.
	gotDefault := ResolveArtistAssignment(&ArtistRuleAssignment{Mode: RuleModeDefault}, presetsByID, presetsByName, &def)
	if len(gotDefault.PrimaryTypes) != 2 || gotDefault.QualityProfile != "lossless_preferred" {
		t.Fatalf("expected default mode to resolve defaultRule, got %+v", gotDefault)
	}

	// Preset mode resolves by ID or Name.
	gotPresetID := ResolveArtistAssignment(&ArtistRuleAssignment{Mode: RuleModePreset, PresetID: 1}, presetsByID, presetsByName, &def)
	if gotPresetID.QualityProfile != "flac_only" || len(gotPresetID.PrimaryTypes) != 1 {
		t.Fatalf("expected preset mode by ID to resolve preset rule, got %+v", gotPresetID)
	}
	gotPresetName := ResolveArtistAssignment(&ArtistRuleAssignment{Mode: RuleModePreset, PresetName: "Album Only"}, nil, presetsByName, &def)
	if gotPresetName.QualityProfile != "flac_only" {
		t.Fatalf("expected preset mode by Name to resolve preset rule, got %+v", gotPresetName)
	}

	// Missing preset falls back to defaultRule.
	gotMissing := ResolveArtistAssignment(&ArtistRuleAssignment{Mode: RuleModePreset, PresetID: 99}, presetsByID, presetsByName, &def)
	if gotMissing.QualityProfile != "lossless_preferred" {
		t.Fatalf("expected missing preset to fall back to defaultRule, got %+v", gotMissing)
	}

	// Custom mode uses the artist's explicit rule.
	custom := MonitoringRule{Scope: "all", QualityProfile: "any_acceptable"}
	gotCustom := ResolveArtistAssignment(&ArtistRuleAssignment{Mode: RuleModeCustom, Rule: custom}, presetsByID, presetsByName, &def)
	if gotCustom.Scope != "all" || gotCustom.QualityProfile != "any_acceptable" {
		t.Fatalf("expected custom mode to resolve custom rule, got %+v", gotCustom)
	}
}

func TestArtistRuleAssignmentValidate(t *testing.T) {
	tests := []struct {
		name    string
		asgn    ArtistRuleAssignment
		wantErr bool
	}{
		{
			name: "valid default",
			asgn: ArtistRuleAssignment{Mode: RuleModeDefault},
		},
		{
			name:    "default with preset_id",
			asgn:    ArtistRuleAssignment{Mode: RuleModeDefault, PresetID: 1},
			wantErr: true,
		},
		{
			name:    "default with preset_name",
			asgn:    ArtistRuleAssignment{Mode: RuleModeDefault, PresetName: "Album Only"},
			wantErr: true,
		},
		{
			name:    "default with rule",
			asgn:    ArtistRuleAssignment{Mode: RuleModeDefault, Rule: MonitoringRule{Scope: ScopeSelected}},
			wantErr: true,
		},
		{
			name: "valid preset by id",
			asgn: ArtistRuleAssignment{Mode: RuleModePreset, PresetID: 2},
		},
		{
			name: "valid preset by name",
			asgn: ArtistRuleAssignment{Mode: RuleModePreset, PresetName: "Album Only"},
		},
		{
			name:    "preset without id or name",
			asgn:    ArtistRuleAssignment{Mode: RuleModePreset},
			wantErr: true,
		},
		{
			name: "valid custom",
			asgn: ArtistRuleAssignment{Mode: RuleModeCustom, Rule: MonitoringRule{Scope: ScopeSelected, QualityProfile: QualityFLACOnly}},
		},
		{
			name:    "custom with preset_id",
			asgn:    ArtistRuleAssignment{Mode: RuleModeCustom, PresetID: 1, Rule: MonitoringRule{Scope: ScopeSelected}},
			wantErr: true,
		},
		{
			name:    "custom with empty scope",
			asgn:    ArtistRuleAssignment{Mode: RuleModeCustom},
			wantErr: true,
		},
		{
			name:    "unknown mode",
			asgn:    ArtistRuleAssignment{Mode: "bogus"},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.asgn.Validate()
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %+v, got nil", tc.asgn)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for %+v: %v", tc.asgn, err)
			}
		})
	}
}
