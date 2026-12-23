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
