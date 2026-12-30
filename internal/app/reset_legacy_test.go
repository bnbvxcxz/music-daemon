package app

import (
	"context"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestResetLegacyCustomArtistsToDefaultUsesPostgres(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()

	const (
		artist1 = "11111111-1111-4111-8111-111111111111"
		artist2 = "22222222-2222-4222-8222-222222222222"
		artist3 = "33333333-3333-4333-8333-333333333333"
	)
	for _, a := range []struct{ mbid, name string }{
		{artist1, "Artist One"},
		{artist2, "Artist Two"},
		{artist3, "Artist Three"},
	} {
		if err := st.Artists().UpsertArtist(ctx, a.mbid, a.name, true); err != nil {
			t.Fatalf("seed artist %s: %v", a.mbid, err)
		}
	}

	custom := domain.ArtistRuleAssignment{
		Mode: domain.RuleModeCustom,
		Rule: domain.MonitoringRule{
			Scope:        domain.ScopeAll,
			PrimaryTypes: []string{"Album", "EP"},
		},
	}
	def := domain.ArtistRuleAssignment{
		Mode: domain.RuleModeDefault,
	}
	if err := st.Artists().UpsertArtistRuleAssignment(ctx, artist1, custom); err != nil {
		t.Fatalf("seed rule 1: %v", err)
	}
	if err := st.Artists().UpsertArtistRuleAssignment(ctx, artist2, custom); err != nil {
		t.Fatalf("seed rule 2: %v", err)
	}
	if err := st.Artists().UpsertArtistRuleAssignment(ctx, artist3, def); err != nil {
		t.Fatalf("seed rule 3: %v", err)
	}

	b := &StoreBackend{
		st:                st,
		artistAssignments: make(map[string]domain.ArtistRuleAssignment),
		defaultRule:       domain.DefaultMonitoringRule(),
		defaultRuleLoaded: true,
	}

	n, err := b.ResetLegacyCustomArtistsToDefault(ctx, false)
	if err != nil {
		t.Fatalf("ResetLegacyCustomArtistsToDefault: %v", err)
	}
	if n != 2 {
		t.Fatalf("updated = %d, want 2", n)
	}
	if b.artistAssignments[artist1].Mode != domain.RuleModeDefault {
		t.Fatalf("expected artist1 assignment cache updated to default")
	}
	if b.artistAssignments[artist2].Mode != domain.RuleModeDefault {
		t.Fatalf("expected artist2 assignment cache updated to default")
	}

	got, err := st.Artists().ListArtistRuleAssignments(ctx)
	if err != nil {
		t.Fatalf("ListArtistRuleAssignments: %v", err)
	}
	for _, mbid := range []string{artist1, artist2, artist3} {
		if got[mbid].Mode != domain.RuleModeDefault {
			t.Fatalf("artist %s mode = %q, want %q", mbid, got[mbid].Mode, domain.RuleModeDefault)
		}
	}
}
