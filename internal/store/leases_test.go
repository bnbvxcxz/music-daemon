package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memLeaseRow struct {
	owner     string
	expiresAt time.Time
}

func newMemLeaseStore(t *testing.T, nowFn func() time.Time) (*Store, map[string]*memLeaseRow, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	table := make(map[string]*memLeaseRow)

	drv := &fnDriver{
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.Contains(q, "INSERT INTO metadata_refresh_leases"):
				key := args[0].Value.(string)
				owner := args[1].Value.(string)
				exp := args[2].Value.(time.Time)
				now := args[3].Value.(time.Time)
				cur, ok := table[key]
				if !ok || !cur.expiresAt.After(now) || cur.owner == owner {
					table[key] = &memLeaseRow{owner: owner, expiresAt: exp}
					return driver.RowsAffected(1), nil
				}
				return driver.RowsAffected(0), nil

			case strings.Contains(q, "UPDATE metadata_refresh_leases"):
				key := args[0].Value.(string)
				owner := args[1].Value.(string)
				exp := args[2].Value.(time.Time)
				now := args[3].Value.(time.Time)
				cur, ok := table[key]
				if !ok || cur.owner != owner || !cur.expiresAt.After(now) {
					return driver.RowsAffected(0), nil
				}
				cur.expiresAt = exp
				return driver.RowsAffected(1), nil

			case strings.Contains(q, "DELETE FROM metadata_refresh_leases"):
				key := args[0].Value.(string)
				owner := args[1].Value.(string)
				if cur, ok := table[key]; ok && cur.owner == owner {
					delete(table, key)
					return driver.RowsAffected(1), nil
				}
				return driver.RowsAffected(0), nil
			}
			return driver.RowsAffected(0), nil
		},
	}

	db := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = db.Close() })
	st := New(db)
	st.nowFn = nowFn
	return st, table, &mu
}

func TestRefreshLeaseContentionAndExpiry(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	st, table, tmu := newMemLeaseStore(t, func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	ctx := context.Background()

	// 1. Worker A acquires lease.
	ok, err := st.AcquireRefreshLease(ctx, "release:mbid-1", "worker-a", 120*time.Second)
	if err != nil || !ok {
		t.Fatalf("worker-a acquire failed: ok=%v err=%v", ok, err)
	}

	// 2. Worker B is blocked while lease is active.
	okB, err := st.AcquireRefreshLease(ctx, "release:mbid-1", "worker-b", 120*time.Second)
	if err != nil || okB {
		t.Fatalf("expected worker-b contention to fail, ok=%v err=%v", okB, err)
	}

	// 3. Worker A renews lease at +90s, extending expiry to +210s.
	mu.Lock()
	now = now.Add(90 * time.Second)
	mu.Unlock()
	renewed, err := st.RenewRefreshLease(ctx, "release:mbid-1", "worker-a", 120*time.Second)
	if err != nil || !renewed {
		t.Fatalf("expected worker-a renewal to succeed, renewed=%v err=%v", renewed, err)
	}

	// At +130s (past original 120s TTL, before renewed 210s), Worker B is still blocked.
	mu.Lock()
	now = now.Add(40 * time.Second)
	mu.Unlock()
	okB2, _ := st.AcquireRefreshLease(ctx, "release:mbid-1", "worker-b", 120*time.Second)
	if okB2 {
		t.Fatal("expected worker-b still blocked after renewal")
	}

	// 4. Past renewed expiry (+220s), Worker B can take over.
	mu.Lock()
	now = now.Add(90 * time.Second)
	mu.Unlock()
	okB3, err := st.AcquireRefreshLease(ctx, "release:mbid-1", "worker-b", 120*time.Second)
	if err != nil || !okB3 {
		t.Fatalf("expected worker-b to acquire expired lease, ok=%v err=%v", okB3, err)
	}

	tmu.Lock()
	owner := table["release:mbid-1"].owner
	tmu.Unlock()
	if owner != "worker-b" {
		t.Fatalf("owner = %q, want worker-b", owner)
	}
}

func TestRunWithRefreshLeaseHeartbeatAndRelease(t *testing.T) {
	st, table, tmu := newMemLeaseStore(t, time.Now)
	var ran atomic.Bool

	acquired, err := RunWithRefreshLease(
		context.Background(),
		st,
		"release:mbid-2",
		"worker-a",
		80*time.Millisecond,
		15*time.Millisecond,
		func(ctx context.Context) error {
			time.Sleep(55 * time.Millisecond)
			ran.Store(ctx.Err() == nil)
			return nil
		},
	)
	if err != nil || !acquired || !ran.Load() {
		t.Fatalf("RunWithRefreshLease failed: acquired=%v ran=%v err=%v", acquired, ran.Load(), err)
	}

	tmu.Lock()
	_, stillPresent := table["release:mbid-2"]
	tmu.Unlock()
	if stillPresent {
		t.Fatal("expected lease to be released after RunWithRefreshLease returned")
	}
}

func TestRunWithRefreshLeaseCancelsOnSustainedRenewFailure(t *testing.T) {
	drv := &fnDriver{
		execFn: func(q string, _ []driver.NamedValue) (driver.Result, error) {
			if strings.Contains(q, "UPDATE metadata_refresh_leases") {
				return nil, errors.New("db unreachable")
			}
			return driver.RowsAffected(1), nil
		},
	}
	db := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = db.Close() })
	st := New(db)

	var canceled bool
	acquired, err := RunWithRefreshLease(
		context.Background(),
		st,
		"daily-maintenance-backup",
		"worker-a",
		60*time.Millisecond,
		15*time.Millisecond,
		func(leaseCtx context.Context) error {
			select {
			case <-leaseCtx.Done():
				canceled = true
			case <-time.After(time.Second):
			}
			return leaseCtx.Err()
		},
	)
	if !acquired || !canceled || err == nil {
		t.Fatalf("expected leaseCtx cancellation on sustained renew failure: acquired=%v canceled=%v err=%v", acquired, canceled, err)
	}
}
