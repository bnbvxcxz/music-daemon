package worker

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
)

// AcquireErrorAction classifies how the worker should handle a failed acquisition/sync dispatch.
type AcquireErrorAction string

const (
	// AcquireActionDefer defers the job without consuming an attempt.
	AcquireActionDefer AcquireErrorAction = "defer"
	// AcquireActionFail records a failed attempt (with optional deferral or wanted-item failure).
	AcquireActionFail AcquireErrorAction = "fail"
)

// AcquireErrorDecision describes the pure error-classification outcome for a worker job.
type AcquireErrorDecision struct {
	Action             AcquireErrorAction
	DeferUntil         time.Time
	MarkWantedDeferred bool
	MarkExhaustedFail  bool
	Reason             string
}

// ClassifyAcquireError maps a dispatch error and job metadata to a deterministic retry/defer/pause/fail decision.
func ClassifyAcquireError(jobKind string, err error, attempts, maxAttempts int, now time.Time) AcquireErrorDecision {
	switch jobKind {
	case JobKindArtistMonitor, JobKindArtistSync, JobKindReleaseAcquire, JobKindRecordingAcquire:
		if runAt, ok := musicBrainzBreakerDeferUntil(err, now); ok {
			return AcquireErrorDecision{
				Action:     AcquireActionDefer,
				DeferUntil: runAt,
				Reason:     "musicbrainz_breaker",
			}
		}
	}
	if jobKind == JobKindReleaseAcquire || jobKind == JobKindRecordingAcquire {
		if runAt, ok := slskdUnavailableDeferUntil(err, now); ok {
			return AcquireErrorDecision{
				Action:     AcquireActionDefer,
				DeferUntil: runAt,
				Reason:     "slskd_unavailable",
			}
		}
	}
	if jobKind == JobKindRecordingAcquire && isYtdlpCooldownErr(err) {
		return AcquireErrorDecision{
			Action:             AcquireActionDefer,
			DeferUntil:         now.Add(15 * time.Minute),
			MarkWantedDeferred: true,
			Reason:             "ytdlp_cooldown",
		}
	}
	if errors.Is(err, ErrNoDownloaderConfigured) {
		return AcquireErrorDecision{
			Action:             AcquireActionDefer,
			DeferUntil:         now.Add(5 * time.Minute),
			MarkWantedDeferred: true,
			Reason:             "no_downloader_configured",
		}
	}
	if errors.Is(err, tagger.ErrInsufficientDiskSpace) {
		exhausted := maxAttempts > 0 && attempts >= maxAttempts
		return AcquireErrorDecision{
			Action:             AcquireActionFail,
			DeferUntil:         now.Add(5 * time.Minute),
			MarkWantedDeferred: !exhausted,
			MarkExhaustedFail:  exhausted,
			Reason:             "insufficient_disk_space",
		}
	}
	if errors.Is(err, ErrRootsNotWritable) {
		return AcquireErrorDecision{
			Action:             AcquireActionFail,
			MarkWantedDeferred: true,
			Reason:             "roots_not_writable",
		}
	}
	return AcquireErrorDecision{
		Action:            AcquireActionFail,
		MarkExhaustedFail: maxAttempts > 0 && attempts >= maxAttempts,
		Reason:            "failed",
	}
}

func isYtdlpCooldownErr(err error) bool {
	return errors.Is(err, ytdlp.ErrRateLimited) ||
		errors.Is(err, ytdlp.ErrForbidden) ||
		errors.Is(err, ytdlp.ErrBotCheck)
}

// AcquireEligibilityDecision describes whether an auto-queued release group is eligible for acquisition.
type AcquireEligibilityDecision struct {
	Allowed      bool
	CancelReason string
}

// EvaluateAcquireEligibility evaluates monitoring rules for an acquisition candidate without touching DB/IO.
func EvaluateAcquireEligibility(rule domain.MonitoringRule, hasRule bool, rg domain.ReleaseGroup, origin string, manual bool, now time.Time) AcquireEligibilityDecision {
	if manual || strings.EqualFold(strings.TrimSpace(origin), "manual") {
		return AcquireEligibilityDecision{Allowed: true}
	}
	var allowed bool
	if !hasRule {
		allowed = IsDefaultMonitoredReleaseGroup(rg)
	} else {
		allowed = domain.ShouldMonitorReleaseGroup(rule, rg, now)
	}
	if allowed {
		return AcquireEligibilityDecision{Allowed: true}
	}
	reason := fmt.Sprintf("skipped by monitoring rule (%s)", domain.FirstNonEmpty(rg.PrimaryType, "unknown"))
	if len(rg.SecondaryTypes) > 0 {
		reason = fmt.Sprintf("skipped by monitoring rule (%s / %s)", domain.FirstNonEmpty(rg.PrimaryType, "unknown"), strings.Join(rg.SecondaryTypes, ", "))
	}
	return AcquireEligibilityDecision{
		Allowed:      false,
		CancelReason: reason,
	}
}
