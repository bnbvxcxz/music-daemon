package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
)

// JobErrorClass categorizes worker dispatch errors into one explicit policy class.
type JobErrorClass string

const (
	// JobErrorClassPermanent marks errors that will not succeed on retry and fail immediately.
	JobErrorClassPermanent JobErrorClass = "permanent"
	// JobErrorClassTransientRetry marks retryable or deferred errors that are not upstream circuit breakers.
	JobErrorClassTransientRetry JobErrorClass = "transient_retry"
	// JobErrorClassUpstreamBreaker marks upstream outage/rate-limit/breaker errors that defer without consuming attempts.
	JobErrorClassUpstreamBreaker JobErrorClass = "upstream_breaker"
	// JobErrorClassManualPriorityYield marks deferred manual jobs that must yield initial queue priority.
	JobErrorClassManualPriorityYield JobErrorClass = "manual_priority_yield"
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
	Class              JobErrorClass
	Action             AcquireErrorAction
	DeferUntil         time.Time
	MarkWantedDeferred bool
	MarkExhaustedFail  bool
	Permanent          bool
	UnlimitedDefer     bool
	YieldPriority      bool
	Reason             string
}

const noMatchRetryBackoff = 6 * time.Hour

func isMBBreakerJobKind(jobKind string) bool {
	switch jobKind {
	case JobKindArtistMonitor, JobKindArtistSync, JobKindReleaseAcquire, JobKindRecordingAcquire, JobKindMetadataMatch, JobKindManualAlbumMatch, JobKindUploadMatch:
		return true
	default:
		return false
	}
}

func isAcquireJobKind(jobKind string) bool {
	return jobKind == JobKindReleaseAcquire || jobKind == JobKindRecordingAcquire
}

func isUpstreamBreakerErr(jobKind string, err error) bool {
	if !isMBBreakerJobKind(jobKind) {
		return false
	}
	_, ok := musicBrainzBreakerDeferUntil(err, time.Now().UTC())
	return ok
}

func isDeferrableDispatchErr(jobKind string, err error) bool {
	return isUpstreamBreakerErr(jobKind, err) || isTransientSlskdErr(err)
}

func isTransientSlskdErr(err error) bool {
	if errors.Is(err, slskd.ErrTransientOutage) ||
		errors.Is(err, slskd.ErrRateLimited) ||
		errors.Is(err, slskd.ErrSearchConflict) ||
		slskd.IsConnectingError(err) ||
		slskd.IsBanOrLogoutError(err) {
		return true
	}
	if err != nil {
		var apiErr *slskd.APIError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusInternalServerError &&
			strings.Contains(apiErr.Endpoint, "/api/v0/transfers/downloads/") &&
			strings.Contains(strings.ToLower(apiErr.Body), "the wait timed out") {
			return true
		}
	}
	return false
}

func slskdUnavailableDeferUntil(err error, now time.Time) (time.Time, bool) {
	if err == nil {
		return time.Time{}, false
	}
	var apiErr *slskd.APIError
	if errors.Is(err, slskd.ErrRateLimited) || (errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusTooManyRequests) {
		wait := 15 * time.Second
		if errors.As(err, &apiErr) && apiErr.RetryAfter > 0 {
			wait = apiErr.RetryAfter
		}
		return now.Add(wait), true
	}
	if slskd.IsConnectingError(err) || errors.Is(err, slskd.ErrSearchConflict) {
		return now.Add(20 * time.Second), true
	}
	if errors.Is(err, ErrSlskdUnavailable) || errors.Is(err, slskd.ErrTransientOutage) {
		return now.Add(30 * time.Second), true
	}
	return time.Time{}, false
}

func metadataMatchMBDeferBackoff(count int) time.Duration {
	switch {
	case count <= 1:
		return 1 * time.Minute
	case count == 2:
		return 2 * time.Minute
	case count == 3:
		return 5 * time.Minute
	case count == 4:
		return 15 * time.Minute
	default:
		return 30 * time.Minute
	}
}

func jobIsManual(job *Job) bool {
	if job == nil || len(job.Payload) == 0 {
		return false
	}
	var meta struct {
		Source string `json:"source"`
		Origin string `json:"origin"`
		Manual bool   `json:"manual"`
	}
	if err := json.Unmarshal(job.Payload, &meta); err != nil {
		return false
	}
	return meta.Manual ||
		strings.EqualFold(strings.TrimSpace(meta.Source), "manual") ||
		strings.EqualFold(strings.TrimSpace(meta.Origin), "manual")
}

func isNoReleasesForGroupErr(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "no releases found for release group")
}

// ClassifyAcquireError maps a dispatch error and job metadata to a deterministic retry/defer/pause/fail decision.
func ClassifyAcquireError(jobKind string, err error, attempts, maxAttempts int, now time.Time) AcquireErrorDecision {
	return ClassifyJobError(jobKind, err, attempts, maxAttempts, 0, false, now)
}

func classifyMBBreakerDecision(jobKind string, runAt time.Time, deferCount int, manual bool, now time.Time) AcquireErrorDecision {
	class := JobErrorClassUpstreamBreaker
	yield := false
	if jobKind == JobKindMetadataMatch {
		if backoffAt := now.Add(metadataMatchMBDeferBackoff(deferCount + 1)); backoffAt.After(runAt) {
			runAt = backoffAt
		}
		if manual {
			class = JobErrorClassManualPriorityYield
			yield = true
		}
	}
	return AcquireErrorDecision{
		Class:              class,
		Action:             AcquireActionDefer,
		DeferUntil:         runAt,
		MarkWantedDeferred: true,
		UnlimitedDefer:     true,
		YieldPriority:      yield,
		Reason:             "musicbrainz_breaker",
	}
}

// ClassifyJobError applies the unified table-driven worker error classification and backoff policy.
func ClassifyJobError(jobKind string, err error, attempts, maxAttempts, deferCount int, manual bool, now time.Time) AcquireErrorDecision {
	if isMBBreakerJobKind(jobKind) {
		if runAt, ok := musicBrainzBreakerDeferUntil(err, now); ok {
			return classifyMBBreakerDecision(jobKind, runAt, deferCount, manual, now)
		}
	}
	if isAcquireJobKind(jobKind) {
		if runAt, ok := slskdUnavailableDeferUntil(err, now); ok {
			return AcquireErrorDecision{
				Class:          JobErrorClassUpstreamBreaker,
				Action:         AcquireActionDefer,
				DeferUntil:     runAt,
				UnlimitedDefer: true,
				Reason:         "slskd_unavailable",
			}
		}
		if errors.Is(err, ErrMissingReleaseMBID) {
			return AcquireErrorDecision{
				Class:             JobErrorClassPermanent,
				Action:            AcquireActionFail,
				MarkExhaustedFail: true,
				Permanent:         true,
				Reason:            "missing_release_mbid",
			}
		}
		if isNoReleasesForGroupErr(err) {
			return AcquireErrorDecision{
				Class:             JobErrorClassPermanent,
				Action:            AcquireActionFail,
				MarkExhaustedFail: true,
				Permanent:         true,
				Reason:            "no_releases_in_group",
			}
		}
		if errors.Is(err, ErrNoMatchingRelease) || strings.Contains(strings.ToLower(err.Error()), "no matching release found on slskd") {
			exhausted := maxAttempts > 0 && attempts >= maxAttempts
			return AcquireErrorDecision{
				Class:             JobErrorClassTransientRetry,
				Action:            AcquireActionFail,
				DeferUntil:        now.Add(noMatchRetryBackoff),
				MarkExhaustedFail: exhausted,
				Reason:            "no_matching_release",
			}
		}
	}
	if jobKind == JobKindRecordingAcquire && isYtdlpCooldownErr(err) {
		return AcquireErrorDecision{
			Class:              JobErrorClassUpstreamBreaker,
			Action:             AcquireActionDefer,
			DeferUntil:         now.Add(15 * time.Minute),
			MarkWantedDeferred: true,
			Reason:             "ytdlp_cooldown",
		}
	}
	if errors.Is(err, ErrNoDownloaderConfigured) {
		return AcquireErrorDecision{
			Class:              JobErrorClassTransientRetry,
			Action:             AcquireActionDefer,
			DeferUntil:         now.Add(5 * time.Minute),
			MarkWantedDeferred: true,
			Reason:             "no_downloader_configured",
		}
	}
	if errors.Is(err, tagger.ErrInsufficientDiskSpace) {
		exhausted := maxAttempts > 0 && attempts >= maxAttempts
		return AcquireErrorDecision{
			Class:              JobErrorClassTransientRetry,
			Action:             AcquireActionFail,
			DeferUntil:         now.Add(5 * time.Minute),
			MarkWantedDeferred: !exhausted,
			MarkExhaustedFail:  exhausted,
			Reason:             "insufficient_disk_space",
		}
	}
	if errors.Is(err, ErrRootsNotWritable) {
		return AcquireErrorDecision{
			Class:              JobErrorClassTransientRetry,
			Action:             AcquireActionFail,
			MarkWantedDeferred: true,
			Reason:             "roots_not_writable",
		}
	}
	return AcquireErrorDecision{
		Class:             JobErrorClassTransientRetry,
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
