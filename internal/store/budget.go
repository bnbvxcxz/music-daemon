// Package store provides persistent upstream provider rate-limit budget tracking
// so 429/503 Retry-After and 403 cooldowns survive process restarts.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

// ProviderBudget represents ProviderBudget data.
type ProviderBudget struct {
	db *sql.DB
}

// NewProviderBudget performs NewProviderBudget.
func NewProviderBudget(db *sql.DB) *ProviderBudget {
	if db == nil {
		return nil
	}
	return &ProviderBudget{db: db}
}

// CheckCooldown implements CheckCooldown.
func (b *ProviderBudget) CheckCooldown(ctx context.Context, provider string) (time.Time, error) {
	if b == nil || b.db == nil {
		return time.Time{}, nil
	}
	var nextAt sql.NullTime
	var rateUntil, forbidUntil sql.NullTime
	err := b.db.QueryRowContext(ctx, `
		SELECT next_request_at, rate_limited_until, forbidden_until
		FROM metadata_provider_budget
		WHERE provider = $1`, strings.ToLower(strings.TrimSpace(provider))).Scan(&nextAt, &rateUntil, &forbidUntil)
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

// Wait implements Wait.
func (b *ProviderBudget) Wait(ctx context.Context, provider string) error {
	if b == nil || b.db == nil {
		return nil
	}
	until, err := b.CheckCooldown(ctx, provider)
	if err != nil || until.IsZero() {
		return nil
	}
	now := time.Now().UTC()
	if !until.After(now) {
		return nil
	}
	wait := until.Sub(now)
	if wait > 15*time.Second {
		return fmt.Errorf("provider %s in cooldown until %s", provider, until.Format(time.RFC3339))
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// RecordResponse implements RecordResponse.
func (b *ProviderBudget) RecordResponse(ctx context.Context, provider string, status int, retryAfterHeader string, minSpacing time.Duration) {
	if b == nil || b.db == nil {
		return
	}
	prov := strings.ToLower(strings.TrimSpace(provider))
	if prov == "" {
		return
	}
	now := time.Now().UTC()
	nextAt := now.Add(minSpacing)
	var rateUntil, forbidUntil sql.NullTime

	switch status {
	case http.StatusTooManyRequests, http.StatusServiceUnavailable:
		d, ok := httpclient.ParseRetryAfter(retryAfterHeader, now)
		if !ok || d <= 0 {
			d = 30 * time.Second
		}
		t := now.Add(d)
		rateUntil = sql.NullTime{Time: t, Valid: true}
		if t.After(nextAt) {
			nextAt = t
		}
	case http.StatusForbidden:
		t := now.Add(15 * time.Minute)
		forbidUntil = sql.NullTime{Time: t, Valid: true}
		if t.After(nextAt) {
			nextAt = t
		}
	}

	_, _ = b.db.ExecContext(ctx, `
		INSERT INTO metadata_provider_budget (provider, next_request_at, rate_limited_until, forbidden_until, last_status, updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW())
		ON CONFLICT (provider) DO UPDATE SET
			next_request_at = GREATEST(metadata_provider_budget.next_request_at, EXCLUDED.next_request_at),
			rate_limited_until = COALESCE(EXCLUDED.rate_limited_until, metadata_provider_budget.rate_limited_until),
			forbidden_until = COALESCE(EXCLUDED.forbidden_until, metadata_provider_budget.forbidden_until),
			last_status = EXCLUDED.last_status,
			updated_at = NOW()`, prov, nextAt, rateUntil, forbidUntil, status)
}
