package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type resetLegacyStubDriver struct {
	mu      sync.Mutex
	begins  int
	commits int
	upserts int
	sets    int
}

type resetLegacyConnector struct{ drv *resetLegacyStubDriver }

func (c *resetLegacyConnector) Connect(context.Context) (driver.Conn, error) {
	return &resetLegacyConn{drv: c.drv}, nil
}
func (c *resetLegacyConnector) Driver() driver.Driver { return nil }

type resetLegacyConn struct{ drv *resetLegacyStubDriver }

func (c *resetLegacyConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("not implemented")
}
func (c *resetLegacyConn) Close() error { return nil }
func (c *resetLegacyConn) Begin() (driver.Tx, error) {
	c.drv.mu.Lock()
	c.drv.begins++
	c.drv.mu.Unlock()
	return &resetLegacyTx{drv: c.drv}, nil
}

type resetLegacyTx struct{ drv *resetLegacyStubDriver }

func (tx *resetLegacyTx) Commit() error {
	tx.drv.mu.Lock()
	tx.drv.commits++
	tx.drv.mu.Unlock()
	return nil
}
func (tx *resetLegacyTx) Rollback() error { return nil }

func (c *resetLegacyConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM artist_monitoring_rules") {
		return &resetLegacyRows{
			cols: []string{"artist_mbid", "mode", "preset_id", "preset_name", "scope", "primary_types", "secondary_types", "quality_profile", "cutoff_tier", "max_tier", "tier_order"},
			data: [][]driver.Value{
				{"11111111-1111-4111-8111-111111111111", "custom", int64(0), "", "all", "{Album,EP}", "{}", "", "", "", ""},
				{"22222222-2222-4222-8222-222222222222", "custom", int64(0), "", "all", "{Album,EP}", "{}", "", "", "", ""},
				{"33333333-3333-4333-8333-333333333333", "default", int64(0), "", "selected", "{Album,EP}", "{}", "", "", "", ""},
			},
		}, nil
	}
	return &resetLegacyRows{cols: []string{"value"}}, nil
}

func (c *resetLegacyConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.drv.mu.Lock()
	defer c.drv.mu.Unlock()
	if strings.Contains(query, "INSERT INTO artist_monitoring_rules") {
		c.drv.upserts++
	}
	if strings.Contains(query, "UPDATE artists") {
		c.drv.sets++
	}
	return driver.RowsAffected(1), nil
}

type resetLegacyRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *resetLegacyRows) Columns() []string { return r.cols }
func (r *resetLegacyRows) Close() error      { return nil }
func (r *resetLegacyRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

func TestResetLegacyCustomArtistsToDefaultUsesSingleTransaction(t *testing.T) {
	drv := &resetLegacyStubDriver{}
	db := sql.OpenDB(&resetLegacyConnector{drv: drv})
	t.Cleanup(func() { _ = db.Close() })

	b := &StoreBackend{
		st:                store.New(db),
		artistAssignments: make(map[string]domain.ArtistRuleAssignment),
		defaultRule:       domain.DefaultMonitoringRule(),
		defaultRuleLoaded: true,
	}

	n, err := b.ResetLegacyCustomArtistsToDefault(context.Background(), false)
	if err != nil {
		t.Fatalf("ResetLegacyCustomArtistsToDefault: %v", err)
	}
	if n != 2 {
		t.Fatalf("updated = %d, want 2", n)
	}
	if drv.begins != 1 || drv.commits != 1 {
		t.Fatalf("expected 1 transaction (begin=1, commit=1), got begin=%d commit=%d", drv.begins, drv.commits)
	}
	if drv.upserts != 2 || drv.sets != 2 {
		t.Fatalf("expected 2 upserts and 2 artist updates, got upserts=%d sets=%d", drv.upserts, drv.sets)
	}
	if b.artistAssignments["11111111-1111-4111-8111-111111111111"].Mode != domain.RuleModeDefault {
		t.Fatalf("expected artist assignment cache updated to default")
	}
}
