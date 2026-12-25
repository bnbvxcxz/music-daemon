package store

import (
	"strings"
	"testing"
)

func TestMigration033ArtistRuleBackfill(t *testing.T) {
	migs, err := LoadMigrations()
	if err != nil {
		t.Fatalf("LoadMigrations: %v", err)
	}
	var m33 string
	for _, m := range migs {
		if m.Version == 33 {
			m33 = m.SQL
			break
		}
	}
	if m33 == "" {
		t.Fatal("migration 033 not found")
	}
	for _, want := range []string{
		"INSERT INTO artist_monitoring_rules",
		"'custom'",
		"FROM daemon_state ds",
		"ON CONFLICT (artist_mbid) DO NOTHING",
		"DELETE FROM daemon_state",
		"artist_rule:%",
	} {
		if !strings.Contains(m33, want) {
			t.Fatalf("migration 033 missing %q", want)
		}
	}
}
