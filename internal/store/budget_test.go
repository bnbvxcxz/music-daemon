package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

type memBudgetRow struct {
	nextAt      time.Time
	rateUntil   sql.NullTime
	forbidUntil sql.NullTime
	lastStatus  int
	consec503   int
}

func newMemBudgetDB(t *testing.T) (*sql.DB, map[string]*memBudgetRow, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	table := make(map[string]*memBudgetRow)

	drv := &fnDriver{
		execFn: func(q string, args []driver.NamedValue) (driver.Result, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.Contains(q, "WHERE metadata_provider_budget.next_request_at <= $3"):
				prov := args[0].Value.(string)
				nextAt := args[1].Value.(time.Time)
				now := args[2].Value.(time.Time)
				row, ok := table[prov]
				if !ok {
					table[prov] = &memBudgetRow{nextAt: nextAt}
					return driver.RowsAffected(1), nil
				}
				if row.nextAt.After(now) ||
					(row.rateUntil.Valid && row.rateUntil.Time.After(now)) ||
					(row.forbidUntil.Valid && row.forbidUntil.Time.After(now)) {
					return driver.RowsAffected(0), nil
				}
				row.nextAt = nextAt
				return driver.RowsAffected(1), nil

			case strings.Contains(q, "INSERT INTO metadata_provider_budget"):
				prov := args[0].Value.(string)
				nextAt := args[1].Value.(time.Time)
				var rateUntil, forbidUntil sql.NullTime
				if args[2].Value != nil {
					rateUntil = sql.NullTime{Time: args[2].Value.(time.Time), Valid: true}
				}
				if args[3].Value != nil {
					forbidUntil = sql.NullTime{Time: args[3].Value.(time.Time), Valid: true}
				}
				status := int(args[4].Value.(int64))
				consec503 := int(args[5].Value.(int64))
				clear503 := args[7].Value.(bool)

				row, ok := table[prov]
				if !ok {
					table[prov] = &memBudgetRow{
						nextAt:      nextAt,
						rateUntil:   rateUntil,
						forbidUntil: forbidUntil,
						lastStatus:  status,
						consec503:   consec503,
					}
					return driver.RowsAffected(1), nil
				}
				if nextAt.After(row.nextAt) {
					row.nextAt = nextAt
				}
				if clear503 {
					row.rateUntil = sql.NullTime{}
					row.forbidUntil = sql.NullTime{}
					row.consec503 = 0
				} else {
					if rateUntil.Valid {
						row.rateUntil = rateUntil
					}
					if forbidUntil.Valid {
						row.forbidUntil = forbidUntil
					}
					if consec503 > 0 {
						row.consec503 = consec503
					}
				}
				row.lastStatus = status
				return driver.RowsAffected(1), nil
			}
			return driver.RowsAffected(0), nil
		},
		queryFn: func(q string, args []driver.NamedValue) (driver.Rows, error) {
			mu.Lock()
			defer mu.Unlock()
			prov := args[0].Value.(string)
			row, ok := table[prov]
			if strings.Contains(q, "SELECT consec_503") {
				if !ok {
					return &fnRows{cols: []string{"consec_503"}, rows: nil}, nil
				}
				return &fnRows{cols: []string{"consec_503"}, rows: [][]driver.Value{{int64(row.consec503)}}}, nil
			}
			if !ok {
				return &fnRows{cols: []string{"next_request_at", "rate_limited_until", "forbidden_until"}, rows: nil}, nil
			}
			var rVal, fVal any
			if row.rateUntil.Valid {
				rVal = row.rateUntil.Time
			}
			if row.forbidUntil.Valid {
				fVal = row.forbidUntil.Time
			}
			return &fnRows{
				cols: []string{"next_request_at", "rate_limited_until", "forbidden_until"},
				rows: [][]driver.Value{{row.nextAt, rVal, fVal}},
			}, nil
		},
	}

	db := sql.OpenDB(&fnConnector{d: drv})
	t.Cleanup(func() { _ = db.Close() })
	return db, table, &mu
}

func TestProviderBudgetNilSafeAndRetryAfter(t *testing.T) {
	pb := NewProviderBudget(nil)
	ctx := context.Background()

	if until, err := pb.CheckCooldown(ctx, "musicbrainz"); err != nil || !until.IsZero() {
		t.Fatalf("expected zero cooldown on nil DB, got err=%v until=%v", err, until)
	}
	if err := pb.Wait(ctx, "musicbrainz"); err != nil {
		t.Fatalf("expected nil Wait on nil DB, got %v", err)
	}
	pb.RecordResponse(ctx, "musicbrainz", http.StatusTooManyRequests, "5", time.Second)

	if got, ok := httpclient.ParseRetryAfter("12", time.Now()); !ok || got != 12*time.Second {
		t.Fatalf("ParseRetryAfter(12) = (%s, %v), want (12s, true)", got, ok)
	}
	if got, ok := httpclient.ParseRetryAfter("", time.Now()); ok || got != 0 {
		t.Fatalf("ParseRetryAfter('') = (%s, %v), want (0, false)", got, ok)
	}
}

func TestProviderBudgetConcurrentReservationSpacing(t *testing.T) {
	db, _, _ := newMemBudgetDB(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	pb := NewProviderBudget(db)
	pb.nowFn = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	var winners atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, _, err := pb.ReserveSlot(context.Background(), "https://musicbrainz.org", 2*time.Second)
			if err != nil {
				t.Errorf("ReserveSlot: %v", err)
				return
			}
			if ok {
				winners.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := winners.Load(); got != 1 {
		t.Fatalf("expected exactly 1 concurrent winner for spacing slot, got %d", got)
	}

	// Advancing past spacing allows next reservation.
	mu.Lock()
	now = now.Add(2 * time.Second)
	mu.Unlock()
	ok, _, err := pb.ReserveSlot(context.Background(), "https://musicbrainz.org", 2*time.Second)
	if err != nil || !ok {
		t.Fatalf("expected reservation to succeed after spacing elapsed, ok=%v err=%v", ok, err)
	}
}

func TestProviderBudget429_503_403CooldownAndRecovery(t *testing.T) {
	db, table, tmu := newMemBudgetDB(t)
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	pb := NewProviderBudget(db)
	pb.nowFn = func() time.Time { return now }
	ctx := context.Background()
	prov := "https://musicbrainz.org"

	// 1. HTTP 429 with Retry-After: 45s -> Wait fails fast (>15s).
	pb.RecordResponse(ctx, prov, http.StatusTooManyRequests, "45", time.Second)
	until, err := pb.CheckCooldown(ctx, prov)
	if err != nil || until.Sub(now) != 45*time.Second {
		t.Fatalf("expected 45s 429 cooldown, got %v (err=%v)", until.Sub(now), err)
	}
	if err := pb.Wait(ctx, prov); err == nil {
		t.Fatal("expected Wait to fail fast on 45s cooldown")
	}

	// 2. Transient 503 with Retry-After: 1 only sets 1s cooldown and does not escalate consec_503.
	now = now.Add(50 * time.Second)
	pb.RecordResponse(ctx, prov, http.StatusServiceUnavailable, "1", time.Second)
	u0, _ := pb.CheckCooldown(ctx, prov)
	if u0.Sub(now) != time.Second {
		t.Fatalf("transient 503 Retry-After:1 cooldown = %s, want 1s", u0.Sub(now))
	}
	tmu.Lock()
	if row := table[prov]; row != nil && row.consec503 != 0 {
		tmu.Unlock()
		t.Fatalf("expected transient Retry-After:1 503 not to increment consec503, got %d", row.consec503)
	}
	tmu.Unlock()

	// 3. Repeated 503s without Retry-After escalate exponentially (2s -> 4s -> ... capped at 30s).
	now = now.Add(5 * time.Second)
	pb.RecordResponse(ctx, prov, http.StatusServiceUnavailable, "", time.Second)
	u1, _ := pb.CheckCooldown(ctx, prov)
	d1 := u1.Sub(now)
	if d1 < 2*time.Second || d1 > 3*time.Second {
		t.Fatalf("1st 503 backoff = %s, want [2s, 3s]", d1)
	}

	now = now.Add(d1 + time.Second)
	pb.RecordResponse(ctx, prov, http.StatusServiceUnavailable, "", time.Second)
	u2, _ := pb.CheckCooldown(ctx, prov)
	d2 := u2.Sub(now)
	if d2 < 4*time.Second || d2 > 5*time.Second {
		t.Fatalf("2nd 503 backoff = %s, want [4s, 5s]", d2)
	}

	// 3. HTTP 403 persists 15m forbidden_until.
	now = now.Add(20 * time.Second)
	pb.RecordResponse(ctx, prov, http.StatusForbidden, "", time.Second)
	u403, _ := pb.CheckCooldown(ctx, prov)
	if u403.Sub(now) != 15*time.Minute {
		t.Fatalf("expected 15m 403 cooldown, got %s", u403.Sub(now))
	}

	// 4. Recovery after cooldown expiry + 200 OK resets consec_503 and clears cooldowns.
	now = now.Add(16 * time.Minute)
	if err := pb.Wait(ctx, prov); err != nil {
		t.Fatalf("expected Wait to succeed after cooldown expiry, got %v", err)
	}
	pb.RecordResponse(ctx, prov, http.StatusOK, "", time.Second)
	tmu.Lock()
	row := table[prov]
	tmu.Unlock()
	if row.consec503 != 0 || row.rateUntil.Valid || row.forbidUntil.Valid {
		t.Fatalf("expected 200 OK to reset consec503 and cooldowns, got %+v", row)
	}
}
