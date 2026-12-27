// Package store provides DB-backed distributed leases with heartbeat renewal
// so concurrent workers or restarts cannot overlap on release metadata refreshes.
package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultRefreshLeaseTTL is the lease expiration window for metadata refresh jobs.
	DefaultRefreshLeaseTTL = 120 * time.Second
	// DefaultRefreshLeaseRenewInterval is the background heartbeat interval for active refresh leases.
	DefaultRefreshLeaseRenewInterval = 30 * time.Second
)

// NewLeaseOwnerID returns a unique per-invocation lease owner token.
func NewLeaseOwnerID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	if prefix == "" {
		prefix = "worker"
	}
	return prefix + "-" + hex.EncodeToString(b[:])
}

func (s *Store) leaseNow() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn().UTC()
	}
	return time.Now().UTC()
}

// AcquireRefreshLease atomically claims leaseKey for ownerID for ttl if unowned or expired.
func (s *Store) AcquireRefreshLease(ctx context.Context, leaseKey, ownerID string, ttl time.Duration) (bool, error) {
	if s == nil || !s.HasDB() {
		return true, nil
	}
	key := strings.TrimSpace(leaseKey)
	owner := strings.TrimSpace(ownerID)
	if key == "" || owner == "" {
		return false, fmt.Errorf("leaseKey and ownerID are required")
	}
	if ttl <= 0 {
		ttl = DefaultRefreshLeaseTTL
	}
	now := s.leaseNow()
	expiresAt := now.Add(ttl)
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO metadata_refresh_leases (lease_key, owner_id, expires_at, updated_at)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (lease_key) DO UPDATE SET
			owner_id = EXCLUDED.owner_id,
			expires_at = EXCLUDED.expires_at,
			updated_at = EXCLUDED.updated_at
		WHERE metadata_refresh_leases.expires_at <= $4
		   OR metadata_refresh_leases.owner_id = EXCLUDED.owner_id`,
		key, owner, expiresAt, now)
	if err != nil {
		return false, fmt.Errorf("acquire refresh lease %q: %w", key, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("acquire refresh lease rows: %w", err)
	}
	return n > 0, nil
}

// RenewRefreshLease extends an active lease held by ownerID. Returns false if lost or expired.
func (s *Store) RenewRefreshLease(ctx context.Context, leaseKey, ownerID string, ttl time.Duration) (bool, error) {
	if s == nil || !s.HasDB() {
		return true, nil
	}
	if ttl <= 0 {
		ttl = DefaultRefreshLeaseTTL
	}
	now := s.leaseNow()
	expiresAt := now.Add(ttl)
	res, err := s.db.ExecContext(ctx, `
		UPDATE metadata_refresh_leases
		SET expires_at = $3, updated_at = $4
		WHERE lease_key = $1 AND owner_id = $2 AND expires_at > $4`,
		strings.TrimSpace(leaseKey), strings.TrimSpace(ownerID), expiresAt, now)
	if err != nil {
		return false, fmt.Errorf("renew refresh lease %q: %w", leaseKey, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("renew refresh lease rows: %w", err)
	}
	return n > 0, nil
}

// ReleaseRefreshLease deletes leaseKey if still owned by ownerID.
func (s *Store) ReleaseRefreshLease(ctx context.Context, leaseKey, ownerID string) error {
	if s == nil || !s.HasDB() {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM metadata_refresh_leases
		WHERE lease_key = $1 AND owner_id = $2`,
		strings.TrimSpace(leaseKey), strings.TrimSpace(ownerID))
	if err != nil {
		return fmt.Errorf("release refresh lease %q: %w", leaseKey, err)
	}
	return nil
}

// RunWithRefreshLease acquires leaseKey, maintains a background renewal heartbeat,
// runs fn with a lease-scoped context, and releases the lease on return.
func RunWithRefreshLease(
	ctx context.Context,
	st *Store,
	leaseKey, ownerID string,
	ttl, renewInterval time.Duration,
	fn func(context.Context) error,
) (bool, error) {
	if ttl <= 0 {
		ttl = DefaultRefreshLeaseTTL
	}
	if renewInterval <= 0 {
		renewInterval = DefaultRefreshLeaseRenewInterval
	}
	if st == nil || !st.HasDB() {
		return true, fn(ctx)
	}
	acquired, err := st.AcquireRefreshLease(ctx, leaseKey, ownerID, ttl)
	if err != nil || !acquired {
		return acquired, err
	}

	leaseCtx, cancelLease := context.WithCancel(ctx)
	defer cancelLease()

	stopRenew := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(renewInterval)
		defer t.Stop()
		lastRenewOK := st.leaseNow()
		for {
			select {
			case <-stopRenew:
				return
			case <-leaseCtx.Done():
				return
			case <-t.C:
				ok, rErr := st.RenewRefreshLease(leaseCtx, leaseKey, ownerID, ttl)
				if rErr == nil && ok {
					lastRenewOK = st.leaseNow()
					continue
				}
				if rErr == nil && !ok {
					log.Printf("WARN refresh lease %q lost; canceling lease context", leaseKey)
					cancelLease()
					return
				}
				if st.leaseNow().Sub(lastRenewOK) >= ttl {
					log.Printf("WARN refresh lease %q renewal failed for %s (%v); canceling lease context", leaseKey, ttl, rErr)
					cancelLease()
					return
				}
			}
		}
	}()

	defer func() {
		close(stopRenew)
		wg.Wait()
		relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		_ = st.ReleaseRefreshLease(relCtx, leaseKey, ownerID)
		relCancel()
	}()

	return true, fn(leaseCtx)
}
