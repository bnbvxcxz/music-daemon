// Package worker tracks persistent rejected_sources cooldowns and slskd peer reputation.
package worker

import (
	"context"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

// RecordRejectedSource records an automatic transient rejection cooldown for a source.
func (w *Worker) RecordRejectedSource(ctx context.Context, sourceKey, kind, reason string, cooldown time.Duration) {
	if w.st == nil || strings.TrimSpace(sourceKey) == "" {
		return
	}
	if cooldown <= 0 {
		cooldown = 6 * time.Hour
	}
	_ = w.st.Wanted().RecordRejectedSource(ctx, sourceKey, kind, reason, time.Now().UTC().Add(cooldown), false)
}

// RecordExplicitRejectedSource records an explicit user denial that is never downgraded by
// automatic failures or cleared by automatic retry/prune sweeps.
func (w *Worker) RecordExplicitRejectedSource(ctx context.Context, sourceKey, kind, reason string) {
	if w.st == nil || strings.TrimSpace(sourceKey) == "" {
		return
	}
	_ = w.st.Wanted().RecordRejectedSource(ctx, sourceKey, kind, reason, time.Now().UTC().Add(3650*24*time.Hour), true)
}

// IsSourceInCooldown implements IsSourceInCooldown.
func (w *Worker) IsSourceInCooldown(ctx context.Context, sourceKey string) bool {
	if w.st == nil || strings.TrimSpace(sourceKey) == "" {
		return false
	}
	rejected, err := w.st.Wanted().IsSourceRejected(ctx, sourceKey, time.Now().UTC())
	return err == nil && rejected
}

var peerCooldownSchedule = []time.Duration{
	30 * time.Minute,
	2 * time.Hour,
	12 * time.Hour,
	24 * time.Hour,
	48 * time.Hour,
	7 * 24 * time.Hour,
	14 * 24 * time.Hour,
	30 * 24 * time.Hour,
}

// EscalatingPeerCooldown returns the escalating cooldown duration for a failure step,
// progressing 30m -> 2h -> 12h -> 24h -> 48h -> 7d -> 14d -> 30d (capped at 30d).
func EscalatingPeerCooldown(step int) time.Duration {
	if step <= 1 {
		return peerCooldownSchedule[0]
	}
	idx := min(step-1, len(peerCooldownSchedule)-1)
	return peerCooldownSchedule[idx]
}

// RecordPeerOutcome implements RecordPeerOutcome.
func (w *Worker) RecordPeerOutcome(ctx context.Context, username string, success, quarantined bool, lastErr string) {
	u := strings.TrimSpace(username)
	if w.st == nil || u == "" {
		return
	}
	if success {
		_ = w.st.Wanted().RecordPeerSuccess(ctx, u)
		return
	}
	step, err := w.st.Wanted().RecordPeerFailureStep(ctx, u, quarantined, lastErr)
	if err == nil && step > 0 {
		cd := EscalatingPeerCooldown(step)
		until := time.Now().UTC().Add(cd)
		_ = w.st.Wanted().SetPeerCooldown(ctx, u, until)
		domain.Debugf("slskd: peer=%s cooldown=%s step=%d quarantined=%t err=%s", u, cd, step, quarantined, lastErr)
	}
}

// LoadCooldownPeers implements LoadCooldownPeers.
func (w *Worker) LoadCooldownPeers(ctx context.Context) []string {
	if w.st == nil {
		return nil
	}
	peers, err := w.st.Wanted().ListCooldownPeers(ctx)
	if err != nil {
		return nil
	}
	return peers
}

// LoadPeerReputationScores implements LoadPeerReputationScores.
func (w *Worker) LoadPeerReputationScores(ctx context.Context) map[string]int {
	out := make(map[string]int)
	if w.st == nil {
		return out
	}
	reps, err := w.st.Wanted().ListPeerReputations(ctx, 500)
	if err != nil {
		return out
	}
	now := time.Now().UTC()
	for _, r := range reps {
		if r.Username == "" {
			continue
		}
		penalty := r.FailureCount + r.QuarantineCount*2
		if penalty > 0 && !r.UpdatedAt.IsZero() {
			if ageDays := now.Sub(r.UpdatedAt).Hours() / 24.0; ageDays >= 14 {
				halves := int(ageDays / 14.0)
				if halves >= 8 {
					penalty = 0
				} else {
					penalty >>= halves
				}
			}
		}
		out[r.Username] = r.SuccessCount - penalty
	}
	return out
}
