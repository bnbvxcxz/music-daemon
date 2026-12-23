// Package store provides persistent upstream provider rate-limit budget tracking
// so 429/503 Retry-After, 503 exponential backoff, and 403 cooldowns survive restarts.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

const (
	defaultRateLimitCooldown = 30 * time.Second
	defaultForbiddenCooldown = 15 * time.Minute
	base503Backoff           = 2 * time.Second
	max503Backoff            = 30 * time.Second
	maxBudgetInlineWait      = 15 * time.Second
)

// ProviderBudget persists per-provider rate-limit slots and HTTP cooldowns in Postgres.
type ProviderBudget struct {
	db    *sql.DB
	nowFn func() time.Time
}

// NewProviderBudget constructs a ProviderBudget backed by db (returns nil when db is nil).
func NewProviderBudget(db *sql.DB) *ProviderBudget {
	if db == nil {
		return nil
	}
	return &ProviderBudget{db: db, nowFn: time.Now}
}

func (b *ProviderBudget) now() time.Time {
	if b != nil && b.nowFn != nil {
		return b.nowFn().UTC()
	}
	return time.Now().UTC()
}

// CheckCooldown returns the latest active cooldown/slot timestamp for provider.
func (b *ProviderBudget) CheckCooldown(ctx context.Context, provider string) (time.Time, error) {
	if b == nil || b.db == nil {
		return time.Time{}, nil
	}
	prov := strings.ToLower(strings.TrimSpace(provider))
	if prov == "" {
		return time.Time{}, nil
	}
	var nextAt sql.NullTime
	var rateUntil, forbidUntil sql.NullTime
	err := b.db.QueryRowContext(ctx, `
		SELECT next_request_at, rate_limited_until, forbidden_until
		FROM metadata_provider_budget
		WHERE provider = $1`, prov).Scan(&nextAt, &rateUntil, &forbidUntil)
	if err == sql.ErrNoRows {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("query provider budget: %w", err)
	}
	var blockUntil time.Time
	for _, nt := range []sql.NullTime{nextAt, rateUntil, forbidUntil} {
		if nt.Valid && nt.Time.After(blockUntil) {
			blockUntil = nt.Time
		}
	}
	return blockUntil, nil
}

// ReserveSlot atomically claims the next request slot for provider if no cooldown or spacing
// window is active. Returns (true, zero, nil) on success, or (false, until, nil) if busy.
func (b *ProviderBudget) ReserveSlot(ctx context.Context, provider string, spacing time.Duration) (bool, time.Time, error) {
	if b == nil || b.db == nil {
		return true, time.Time{}, nil
	}
	prov := strings.ToLower(strings.TrimSpace(provider))
	if prov == "" {
		return true, time.Time{}, nil
	}
	now := b.now()
	nextAt := now
	if spacing > 0 {
		nextAt = now.Add(spacing)
	}
	res, err := b.db.ExecContext(ctx, `
		INSERT INTO metadata_provider_budget (provider, next_request_at, updated_at)
		VALUES ($1, $2, $3)
		ON CONFLICT (provider) DO UPDATE SET
			next_request_at = EXCLUDED.next_request_at,
			updated_at = EXCLUDED.updated_at
		WHERE metadata_provider_budget.next_request_at <= $3
		  AND (metadata_provider_budget.rate_limited_until IS NULL OR metadata_provider_budget.rate_limited_until <= $3)
		  AND (metadata_provider_budget.forbidden_until IS NULL OR metadata_provider_budget.forbidden_until <= $3)`,
		prov, nextAt, now)
	if err != nil {
		return false, time.Time{}, fmt.Errorf("reserve provider slot: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n > 0 {
		return true, time.Time{}, nil
	}
	until, err := b.CheckCooldown(ctx, prov)
	return false, until, err
}

// Wait blocks until provider's slot/cooldown is clear (up to 15s) or returns an error.
func (b *ProviderBudget) Wait(ctx context.Context, provider string) error {
	if b == nil || b.db == nil {
		return nil
	}
	for {
		reserved, until, err := b.ReserveSlot(ctx, provider, 0)
		if err != nil {
			return err
		}
		if reserved {
			return nil
		}
		now := b.now()
		if !until.After(now) {
			return nil
		}
		wait := until.Sub(now)
		if wait > maxBudgetInlineWait {
			return fmt.Errorf("provider %s in cooldown until %s", provider, until.Format(time.RFC3339))
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// compute503Backoff returns jittered exponential backoff for repeated 503 responses.
func compute503Backoff(consec int) time.Duration {
	if consec < 1 {
		consec = 1
	}
	shift := min(consec-1, 5)
	d := base503Backoff << shift
	if d > max503Backoff {
		d = max503Backoff
	}
	// Add up to 25% positive jitter so concurrent workers do not synchronize retries.
	jitter := time.Duration(rand.Int64N(int64(d/4) + 1))
	d += jitter
	if d > max503Backoff {
		return max503Backoff
	}
	return d
}

// RecordResponse persists spacing and 403/429/503 cooldowns for provider.
func (b *ProviderBudget) RecordResponse(ctx context.Context, provider string, status int, retryAfterHeader string, minSpacing time.Duration) {
	if b == nil || b.db == nil {
		return
	}
	prov := strings.ToLower(strings.TrimSpace(provider))
	if prov == "" {
		return
	}
	now := b.now()
	nextAt := now.Add(minSpacing)
	var rateUntil, forbidUntil sql.NullTime
	consec503 := 0
	clear503 := false

	switch {
	case status >= 200 && status < 300:
		clear503 = true
	case status == http.StatusTooManyRequests:
		d, ok := httpclient.ParseRetryAfter(retryAfterHeader, now)
		if !ok || d <= 0 {
			d = defaultRateLimitCooldown
		}
		t := now.Add(d)
		rateUntil = sql.NullTime{Time: t, Valid: true}
		if t.After(nextAt) {
			nextAt = t
		}
	case status == http.StatusServiceUnavailable:
		d, ok := httpclient.ParseRetryAfter(retryAfterHeader, now)
		if !ok || d <= 0 {
			var prev503 int
			_ = b.db.QueryRowContext(ctx, `SELECT consec_503 FROM metadata_provider_budget WHERE provider = $1`, prov).Scan(&prev503)
			consec503 = prev503 + 1
			d = compute503Backoff(consec503)
		} else if d > 5*time.Second {
			var prev503 int
			_ = b.db.QueryRowContext(ctx, `SELECT consec_503 FROM metadata_provider_budget WHERE provider = $1`, prov).Scan(&prev503)
			consec503 = prev503 + 1
		}
		t := now.Add(d)
		rateUntil = sql.NullTime{Time: t, Valid: true}
		if t.After(nextAt) {
			nextAt = t
		}
	case status == http.StatusForbidden:
		t := now.Add(defaultForbiddenCooldown)
		forbidUntil = sql.NullTime{Time: t, Valid: true}
		if t.After(nextAt) {
			nextAt = t
		}
	}

	_, _ = b.db.ExecContext(ctx, `
		INSERT INTO metadata_provider_budget (provider, next_request_at, rate_limited_until, forbidden_until, last_status, consec_503, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (provider) DO UPDATE SET
			next_request_at = GREATEST(metadata_provider_budget.next_request_at, EXCLUDED.next_request_at),
			rate_limited_until = CASE
				WHEN $8 THEN NULL
				ELSE COALESCE(EXCLUDED.rate_limited_until, metadata_provider_budget.rate_limited_until)
			END,
			forbidden_until = CASE
				WHEN $8 THEN NULL
				ELSE COALESCE(EXCLUDED.forbidden_until, metadata_provider_budget.forbidden_until)
			END,
			last_status = EXCLUDED.last_status,
			consec_503 = CASE
				WHEN $8 THEN 0
				WHEN EXCLUDED.consec_503 > 0 THEN EXCLUDED.consec_503
				ELSE metadata_provider_budget.consec_503
			END,
			updated_at = EXCLUDED.updated_at`,
		prov, nextAt, rateUntil, forbidUntil, status, consec503, now, clear503)
}
