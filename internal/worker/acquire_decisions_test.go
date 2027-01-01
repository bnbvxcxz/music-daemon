package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/ytdlp"
)

func TestClassifyAcquireError(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	circUntil := now.Add(45 * time.Second)

	cases := []struct {
		name               string
		jobKind            string
		err                error
		attempts           int
		maxAttempts        int
		wantAction         AcquireErrorAction
		wantReason         string
		wantMarkedDeferred bool
		wantExhaustedFail  bool
		wantDeferAt        time.Time
	}{
		{
			name:               "mb circuit open defers acquire",
			jobKind:            JobKindReleaseAcquire,
			err:                &httpclient.CircuitOpenError{Until: circUntil},
			attempts:           1,
			maxAttempts:        3,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        circUntil.Add(2 * time.Second),
			wantMarkedDeferred: true,
		},
		{
			name:               "mb 503 upstream paused defers artist monitor",
			jobKind:            JobKindArtistMonitor,
			err:                mb.ErrUpstreamPaused,
			attempts:           1,
			maxAttempts:        3,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(35 * time.Second),
			wantMarkedDeferred: true,
		},
		{
			name:               "mb raw 503 defers release acquire",
			jobKind:            JobKindReleaseAcquire,
			err:                &mb.APIError{StatusCode: 503, Endpoint: "/release/abc"},
			attempts:           3,
			maxAttempts:        3,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(35 * time.Second),
			wantMarkedDeferred: true,
		},
		{
			name:               "mb dial i/o timeout defers release acquire",
			jobKind:            JobKindReleaseAcquire,
			err:                fmt.Errorf("musicbrainz request /release/abc: dial tcp 1.2.3.4:443: i/o timeout"),
			attempts:           3,
			maxAttempts:        3,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(35 * time.Second),
			wantMarkedDeferred: true,
		},
		{
			name:               "mb tls handshake timeout defers release acquire",
			jobKind:            JobKindReleaseAcquire,
			err:                fmt.Errorf("musicbrainz request /release/abc: net/http: TLS handshake timeout"),
			attempts:           3,
			maxAttempts:        3,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(35 * time.Second),
			wantMarkedDeferred: true,
		},
		{
			name:               "mb context deadline exceeded defers release acquire",
			jobKind:            JobKindReleaseAcquire,
			err:                fmt.Errorf("musicbrainz request /release/abc: %w", context.DeadlineExceeded),
			attempts:           3,
			maxAttempts:        3,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(35 * time.Second),
			wantMarkedDeferred: true,
		},
		{
			name:        "slskd connecting defers recording acquire",
			jobKind:     JobKindRecordingAcquire,
			err:         slskd.ErrSoulseekConnecting,
			attempts:    1,
			maxAttempts: 3,
			wantAction:  AcquireActionDefer,
			wantReason:  "slskd_unavailable",
			wantDeferAt: now.Add(20 * time.Second),
		},
		{
			name:        "slskd transient outage defers release acquire",
			jobKind:     JobKindReleaseAcquire,
			err:         fmt.Errorf("%w: %w", ErrSlskdUnavailable, slskd.ErrTransientOutage),
			attempts:    1,
			maxAttempts: 3,
			wantAction:  AcquireActionDefer,
			wantReason:  "slskd_unavailable",
			wantDeferAt: now.Add(30 * time.Second),
		},
		{
			name:               "ytdlp rate limit defers recording acquire",
			jobKind:            JobKindRecordingAcquire,
			err:                ytdlp.ErrRateLimited,
			attempts:           1,
			maxAttempts:        3,
			wantAction:         AcquireActionDefer,
			wantReason:         "ytdlp_cooldown",
			wantMarkedDeferred: true,
			wantDeferAt:        now.Add(15 * time.Minute),
		},
		{
			name:               "ytdlp bot check defers recording acquire",
			jobKind:            JobKindRecordingAcquire,
			err:                ytdlp.ErrBotCheck,
			attempts:           1,
			maxAttempts:        3,
			wantAction:         AcquireActionDefer,
			wantReason:         "ytdlp_cooldown",
			wantMarkedDeferred: true,
			wantDeferAt:        now.Add(15 * time.Minute),
		},
		{
			name:               "no downloader configured defers and pauses wanted",
			jobKind:            JobKindReleaseAcquire,
			err:                ErrNoDownloaderConfigured,
			attempts:           1,
			maxAttempts:        3,
			wantAction:         AcquireActionDefer,
			wantReason:         "no_downloader_configured",
			wantMarkedDeferred: true,
			wantDeferAt:        now.Add(5 * time.Minute),
		},
		{
			name:               "insufficient disk space fails with deferral and marks wanted deferred",
			jobKind:            JobKindReleaseAcquire,
			err:                tagger.ErrInsufficientDiskSpace,
			attempts:           1,
			maxAttempts:        3,
			wantAction:         AcquireActionFail,
			wantReason:         "insufficient_disk_space",
			wantMarkedDeferred: true,
			wantDeferAt:        now.Add(5 * time.Minute),
		},
		{
			name:               "roots not writable fails and marks wanted deferred",
			jobKind:            JobKindReleaseAcquire,
			err:                ErrRootsNotWritable,
			attempts:           1,
			maxAttempts:        3,
			wantAction:         AcquireActionFail,
			wantReason:         "roots_not_writable",
			wantMarkedDeferred: true,
		},
		{
			name:              "non-exhausted generic failure retries",
			jobKind:           JobKindReleaseAcquire,
			err:               errors.New("temporary peer timeout"),
			attempts:          1,
			maxAttempts:       3,
			wantAction:        AcquireActionFail,
			wantReason:        "failed",
			wantExhaustedFail: false,
		},
		{
			name:              "exhausted generic failure marks wanted failed",
			jobKind:           JobKindReleaseAcquire,
			err:               errors.New("no matching release found"),
			attempts:          3,
			maxAttempts:       3,
			wantAction:        AcquireActionFail,
			wantReason:        "failed",
			wantExhaustedFail: true,
		},
		{
			name:        "slskd 409 search conflict defers without consuming attempt",
			jobKind:     JobKindReleaseAcquire,
			err:         slskd.ErrSearchConflict,
			attempts:    1,
			maxAttempts: 3,
			wantAction:  AcquireActionDefer,
			wantReason:  "slskd_unavailable",
			wantDeferAt: now.Add(20 * time.Second),
		},
		{
			name:              "no matching release on slskd uses long retry backoff",
			jobKind:           JobKindReleaseAcquire,
			err:               ErrNoMatchingRelease,
			attempts:          1,
			maxAttempts:       3,
			wantAction:        AcquireActionFail,
			wantReason:        "no_matching_release",
			wantDeferAt:       now.Add(noMatchRetryBackoff),
			wantExhaustedFail: false,
		},
		{
			name:              "no releases found for release group fails permanently without retries",
			jobKind:           JobKindReleaseAcquire,
			err:               errors.New("resolve best release rg-1: no releases found for release group rg-1"),
			attempts:          1,
			maxAttempts:       3,
			wantAction:        AcquireActionFail,
			wantReason:        "no_releases_in_group",
			wantExhaustedFail: true,
		},
		{
			name:               "musicbrainz HTTP 500 defers without consuming attempt",
			jobKind:            JobKindReleaseAcquire,
			err:                &mb.APIError{StatusCode: http.StatusInternalServerError, Endpoint: "/release/abc"},
			attempts:           1,
			maxAttempts:        3,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(35 * time.Second),
			wantMarkedDeferred: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyAcquireError(tc.jobKind, tc.err, tc.attempts, tc.maxAttempts, now)
			if got.Action != tc.wantAction {
				t.Fatalf("Action = %q, want %q", got.Action, tc.wantAction)
			}
			if got.Reason != tc.wantReason {
				t.Fatalf("Reason = %q, want %q", got.Reason, tc.wantReason)
			}
			if got.MarkWantedDeferred != tc.wantMarkedDeferred {
				t.Fatalf("MarkWantedDeferred = %v, want %v", got.MarkWantedDeferred, tc.wantMarkedDeferred)
			}
			if got.MarkExhaustedFail != tc.wantExhaustedFail {
				t.Fatalf("MarkExhaustedFail = %v, want %v", got.MarkExhaustedFail, tc.wantExhaustedFail)
			}
			if !tc.wantDeferAt.IsZero() && !got.DeferUntil.Equal(tc.wantDeferAt) {
				t.Fatalf("DeferUntil = %v, want %v", got.DeferUntil, tc.wantDeferAt)
			}
		})
	}
}

func TestEvaluateAcquireEligibility(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	albumOnlyRule := domain.MonitoringRule{
		PrimaryTypes:   []string{"Album"},
		SecondaryTypes: []string{},
	}

	cases := []struct {
		name           string
		rule           domain.MonitoringRule
		hasRule        bool
		rg             domain.ReleaseGroup
		origin         string
		manual         bool
		wantAllowed    bool
		wantReasonPart string
	}{
		{
			name:        "manual flag always allowed",
			rule:        albumOnlyRule,
			hasRule:     true,
			rg:          domain.ReleaseGroup{PrimaryType: "Single", SecondaryTypes: []string{"Live"}},
			manual:      true,
			wantAllowed: true,
		},
		{
			name:        "manual origin always allowed",
			rule:        albumOnlyRule,
			hasRule:     true,
			rg:          domain.ReleaseGroup{PrimaryType: "Single"},
			origin:      "manual",
			wantAllowed: true,
		},
		{
			name:        "matching primary type allowed by rule",
			rule:        albumOnlyRule,
			hasRule:     true,
			rg:          domain.ReleaseGroup{PrimaryType: "Album"},
			origin:      "artist_monitor",
			wantAllowed: true,
		},
		{
			name:           "disallowed primary type canceled with reason",
			rule:           albumOnlyRule,
			hasRule:        true,
			rg:             domain.ReleaseGroup{PrimaryType: "Single"},
			origin:         "artist_monitor",
			wantAllowed:    false,
			wantReasonPart: "skipped by monitoring rule (Single)",
		},
		{
			name:           "disallowed secondary type canceled with both types",
			rule:           albumOnlyRule,
			hasRule:        true,
			rg:             domain.ReleaseGroup{PrimaryType: "Album", SecondaryTypes: []string{"Live"}},
			origin:         "bulk_missing",
			wantAllowed:    false,
			wantReasonPart: "skipped by monitoring rule (Album / Live)",
		},
		{
			name:        "default rule without artist rule allows studio album",
			hasRule:     false,
			rg:          domain.ReleaseGroup{PrimaryType: "Album"},
			origin:      "artist_monitor",
			wantAllowed: true,
		},
		{
			name:           "default rule without artist rule rejects compilation",
			hasRule:        false,
			rg:             domain.ReleaseGroup{PrimaryType: "Album", SecondaryTypes: []string{"Compilation"}},
			origin:         "artist_monitor",
			wantAllowed:    false,
			wantReasonPart: "Compilation",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EvaluateAcquireEligibility(tc.rule, tc.hasRule, tc.rg, tc.origin, tc.manual, now)
			if got.Allowed != tc.wantAllowed {
				t.Fatalf("Allowed = %v, want %v (reason=%q)", got.Allowed, tc.wantAllowed, got.CancelReason)
			}
			if tc.wantReasonPart != "" && !strings.Contains(got.CancelReason, tc.wantReasonPart) {
				t.Fatalf("CancelReason = %q, want substring %q", got.CancelReason, tc.wantReasonPart)
			}
		})
	}
}

func TestCheckAcquisitionDiskSpaceSeam(t *testing.T) {
	w := &Worker{
		diskSpaceFn: func(path string, _ uint64) error {
			if path == "/staging" {
				return tagger.ErrInsufficientDiskSpace
			}
			return nil
		},
	}
	err := w.checkAcquisitionDiskSpace("/staging", "/music")
	if !errors.Is(err, tagger.ErrInsufficientDiskSpace) {
		t.Fatalf("expected ErrInsufficientDiskSpace, got %v", err)
	}
}

type stubCoverFetcher struct {
	data []byte
	ext  string
	err  error
}

func (s *stubCoverFetcher) FetchCoverArt(_ context.Context, _ domain.Release) ([]byte, string, error) {
	return s.data, s.ext, s.err
}

func TestCoverArtFetcherSeam(t *testing.T) {
	w := &Worker{
		coverFetcher: &stubCoverFetcher{data: []byte("img"), ext: ".png"},
	}
	data, ext, err := w.fetchCoverArt(context.Background(), domain.Release{MBID: "11111111-1111-4111-8111-111111111111"})
	if err != nil || string(data) != "img" || ext != ".png" {
		t.Fatalf("got (%q, %q, %v), want (img, .png, nil)", string(data), ext, err)
	}
}

func TestHandleDispatchErrorDoesNotDeferAfterFailOrExhausted(t *testing.T) {
	q := &deferSpyQueue{}
	w := &Worker{queue: q}

	// Exhausted ErrInsufficientDiskSpace must call Fail once and never Defer.
	w.handleDispatchError(context.Background(), &Job{
		ID:          1,
		Kind:        JobKindReleaseAcquire,
		Attempts:    3,
		MaxAttempts: 3,
	}, time.Millisecond, tagger.ErrInsufficientDiskSpace)
	if q.failCalls != 1 || q.deferCalls != 0 {
		t.Fatalf("exhausted disk space: failCalls=%d deferCalls=%d, want 1 and 0", q.failCalls, q.deferCalls)
	}

	// Non-exhausted ErrInsufficientDiskSpace calls Fail and does not also Defer.
	w.handleDispatchError(context.Background(), &Job{
		ID:          2,
		Kind:        JobKindReleaseAcquire,
		Attempts:    1,
		MaxAttempts: 3,
	}, time.Millisecond, tagger.ErrInsufficientDiskSpace)
	if q.failCalls != 2 || q.deferCalls != 0 {
		t.Fatalf("non-exhausted disk space: failCalls=%d deferCalls=%d, want 2 and 0", q.failCalls, q.deferCalls)
	}
}

func TestWorkerAlbumLockRefcountAndDeferCapAndNilGuard(t *testing.T) {
	q := &deferSpyQueue{}
	w := &Worker{queue: q}

	// 1. lockAlbumDir refcounts and cleans up map entry on unlock.
	unlock := w.lockAlbumDir("/music/Artist/Album")
	if len(w.albumLocks) != 1 {
		t.Fatalf("expected 1 active album lock, got %d", len(w.albumLocks))
	}
	unlock()
	if len(w.albumLocks) != 0 {
		t.Fatalf("expected 0 album locks after unlock, got %d", len(w.albumLocks))
	}

	// 2. deferOrFailJob caps deferrals and fails cleanly.
	job := &Job{ID: 77, Kind: JobKindReleaseAcquire, Attempts: 1, MaxAttempts: 3}
	for i := 0; i < maxJobDeferrals+1; i++ {
		w.deferOrFailJob(context.Background(), job, time.Now().Add(time.Minute), ErrNoDownloaderConfigured)
	}
	if q.deferCalls != maxJobDeferrals || q.failCalls != 1 {
		t.Fatalf("deferCalls=%d failCalls=%d, want %d and 1", q.deferCalls, q.failCalls, maxJobDeferrals)
	}

	// 2b. Upstream breaker deferrals keep deferring past maxJobDeferrals.
	qBreaker := &deferSpyQueue{}
	wBreaker := &Worker{queue: qBreaker}
	breakerJob := &Job{ID: 78, Kind: JobKindReleaseAcquire, Attempts: 1, MaxAttempts: 3}
	for i := 0; i < maxJobDeferrals+5; i++ {
		wBreaker.deferJob(context.Background(), breakerJob, time.Now().Add(time.Minute), mb.ErrUpstreamPaused, true)
	}
	if qBreaker.deferCalls != maxJobDeferrals+5 || qBreaker.failCalls != 0 {
		t.Fatalf("breaker deferCalls=%d failCalls=%d, want %d and 0", qBreaker.deferCalls, qBreaker.failCalls, maxJobDeferrals+5)
	}

	// 3. applyFFmpegMetadata rejects nil PathGuard.
	if err := applyFFmpegMetadata(context.Background(), "ffmpeg", "/tmp/a.flac", nil, nil, nil); err == nil {
		t.Fatal("expected applyFFmpegMetadata with nil guard to fail")
	}
}

func TestClassifyAcquireErrorEmptyMBIDPermanent(t *testing.T) {
	now := time.Now().UTC()
	dec := ClassifyAcquireError(JobKindReleaseAcquire, ErrMissingReleaseMBID, 1, 5, now)
	if dec.Action != AcquireActionFail || !dec.Permanent || !dec.MarkExhaustedFail {
		t.Fatalf("empty MBID decision = %+v, want permanent fail on attempt 1", dec)
	}
}

func TestIsTransientSlskdTransferTimeout(t *testing.T) {
	timeoutErr := slskd.ClassifyHTTPError(nil, "/api/v0/transfers/downloads/peer", &httpclient.HTTPStatusError{
		StatusCode: http.StatusInternalServerError,
		Body:       []byte(`"The wait timed out after 5000 milliseconds"`),
	})
	if !isTransientSlskdErr(timeoutErr) {
		t.Fatalf("expected transfer enqueue wait timeout to be transient: %v", timeoutErr)
	}

	rawAPI := &slskd.APIError{
		StatusCode: http.StatusInternalServerError,
		Endpoint:   "/api/v0/transfers/downloads/peer",
		Body:       `"The wait timed out after 5000 milliseconds"`,
	}
	if !isTransientSlskdErr(rawAPI) {
		t.Fatalf("expected raw APIError transfer enqueue wait timeout to be transient: %v", rawAPI)
	}

	other500 := slskd.ClassifyHTTPError(nil, "/api/v0/transfers/downloads/peer", &httpclient.HTTPStatusError{
		StatusCode: http.StatusInternalServerError,
		Body:       []byte(`"NullReferenceException"`),
	})
	if isTransientSlskdErr(other500) {
		t.Fatalf("expected non-timeout HTTP 500 not to be transient: %v", other500)
	}
}

func TestClassifyJobErrorPolicyAndBackoff(t *testing.T) {
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)

	cases := []struct {
		name               string
		jobKind            string
		err                error
		attempts           int
		maxAttempts        int
		deferCount         int
		manual             bool
		wantClass          JobErrorClass
		wantAction         AcquireErrorAction
		wantReason         string
		wantDeferAt        time.Time
		wantPermanent      bool
		wantUnlimitedDefer bool
		wantYieldPriority  bool
		wantExhaustedFail  bool
		wantMarkedDeferred bool
	}{
		{
			name:              "permanent empty release MBID on attempt 1",
			jobKind:           JobKindReleaseAcquire,
			err:               ErrMissingReleaseMBID,
			attempts:          1,
			maxAttempts:       5,
			wantClass:         JobErrorClassPermanent,
			wantAction:        AcquireActionFail,
			wantReason:        "missing_release_mbid",
			wantPermanent:     true,
			wantExhaustedFail: true,
		},
		{
			name:              "permanent no releases in group",
			jobKind:           JobKindReleaseAcquire,
			err:               errors.New("no releases found for release group rg-123"),
			attempts:          1,
			maxAttempts:       3,
			wantClass:         JobErrorClassPermanent,
			wantAction:        AcquireActionFail,
			wantReason:        "no_releases_in_group",
			wantPermanent:     true,
			wantExhaustedFail: true,
		},
		{
			name:               "upstream breaker mb 429 on artist_sync",
			jobKind:            JobKindArtistSync,
			err:                &mb.APIError{StatusCode: http.StatusTooManyRequests, Endpoint: "/artist/abc"},
			attempts:           1,
			maxAttempts:        3,
			wantClass:          JobErrorClassUpstreamBreaker,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(35 * time.Second),
			wantUnlimitedDefer: true,
			wantMarkedDeferred: true,
		},
		{
			name:               "upstream breaker mb 503 retry-after honored",
			jobKind:            JobKindArtistMonitor,
			err:                &mb.APIError{StatusCode: http.StatusServiceUnavailable, RetryAfter: 2 * time.Minute},
			attempts:           1,
			maxAttempts:        3,
			wantClass:          JobErrorClassUpstreamBreaker,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(2 * time.Minute),
			wantUnlimitedDefer: true,
			wantMarkedDeferred: true,
		},
		{
			name:               "upstream breaker slskd 409 search conflict",
			jobKind:            JobKindReleaseAcquire,
			err:                slskd.ErrSearchConflict,
			attempts:           1,
			maxAttempts:        3,
			wantClass:          JobErrorClassUpstreamBreaker,
			wantAction:         AcquireActionDefer,
			wantReason:         "slskd_unavailable",
			wantDeferAt:        now.Add(20 * time.Second),
			wantUnlimitedDefer: true,
		},
		{
			name:               "upstream breaker ytdlp rate limited",
			jobKind:            JobKindRecordingAcquire,
			err:                ytdlp.ErrRateLimited,
			attempts:           1,
			maxAttempts:        3,
			wantClass:          JobErrorClassUpstreamBreaker,
			wantAction:         AcquireActionDefer,
			wantReason:         "ytdlp_cooldown",
			wantDeferAt:        now.Add(15 * time.Minute),
			wantMarkedDeferred: true,
		},
		{
			name:               "metadata_match mb 503 defer 1 backs off 1m",
			jobKind:            JobKindMetadataMatch,
			err:                &mb.APIError{StatusCode: http.StatusServiceUnavailable},
			deferCount:         0,
			wantClass:          JobErrorClassUpstreamBreaker,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(1 * time.Minute),
			wantUnlimitedDefer: true,
			wantMarkedDeferred: true,
		},
		{
			name:               "metadata_match mb 503 defer 2 backs off 2m",
			jobKind:            JobKindMetadataMatch,
			err:                &mb.APIError{StatusCode: http.StatusServiceUnavailable},
			deferCount:         1,
			wantClass:          JobErrorClassUpstreamBreaker,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(2 * time.Minute),
			wantUnlimitedDefer: true,
			wantMarkedDeferred: true,
		},
		{
			name:               "metadata_match mb 503 defer 3 backs off 5m",
			jobKind:            JobKindMetadataMatch,
			err:                &mb.APIError{StatusCode: http.StatusServiceUnavailable},
			deferCount:         2,
			wantClass:          JobErrorClassUpstreamBreaker,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(5 * time.Minute),
			wantUnlimitedDefer: true,
			wantMarkedDeferred: true,
		},
		{
			name:               "metadata_match mb 503 defer 4 backs off 15m",
			jobKind:            JobKindMetadataMatch,
			err:                &mb.APIError{StatusCode: http.StatusServiceUnavailable},
			deferCount:         3,
			wantClass:          JobErrorClassUpstreamBreaker,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(15 * time.Minute),
			wantUnlimitedDefer: true,
			wantMarkedDeferred: true,
		},
		{
			name:               "metadata_match mb 503 defer 5+ caps at 30m",
			jobKind:            JobKindMetadataMatch,
			err:                &mb.APIError{StatusCode: http.StatusServiceUnavailable},
			deferCount:         6,
			wantClass:          JobErrorClassUpstreamBreaker,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(30 * time.Minute),
			wantUnlimitedDefer: true,
			wantMarkedDeferred: true,
		},
		{
			name:               "manual metadata_match mb 503 yields queue priority",
			jobKind:            JobKindMetadataMatch,
			err:                &mb.APIError{StatusCode: http.StatusServiceUnavailable},
			deferCount:         1,
			manual:             true,
			wantClass:          JobErrorClassManualPriorityYield,
			wantAction:         AcquireActionDefer,
			wantReason:         "musicbrainz_breaker",
			wantDeferAt:        now.Add(2 * time.Minute),
			wantUnlimitedDefer: true,
			wantYieldPriority:  true,
			wantMarkedDeferred: true,
		},
		{
			name:        "transient generic error retries",
			jobKind:     JobKindReleaseAcquire,
			err:         errors.New("socket reset"),
			attempts:    1,
			maxAttempts: 3,
			wantClass:   JobErrorClassTransientRetry,
			wantAction:  AcquireActionFail,
			wantReason:  "failed",
		},
		{
			name:               "transient no downloader configured defers",
			jobKind:            JobKindReleaseAcquire,
			err:                ErrNoDownloaderConfigured,
			attempts:           1,
			maxAttempts:        3,
			wantClass:          JobErrorClassTransientRetry,
			wantAction:         AcquireActionDefer,
			wantReason:         "no_downloader_configured",
			wantDeferAt:        now.Add(5 * time.Minute),
			wantMarkedDeferred: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyJobError(tc.jobKind, tc.err, tc.attempts, tc.maxAttempts, tc.deferCount, tc.manual, now)
			if got.Class != tc.wantClass {
				t.Fatalf("Class = %q, want %q", got.Class, tc.wantClass)
			}
			if got.Action != tc.wantAction {
				t.Fatalf("Action = %q, want %q", got.Action, tc.wantAction)
			}
			if got.Reason != tc.wantReason {
				t.Fatalf("Reason = %q, want %q", got.Reason, tc.wantReason)
			}
			if got.Permanent != tc.wantPermanent {
				t.Fatalf("Permanent = %v, want %v", got.Permanent, tc.wantPermanent)
			}
			if got.UnlimitedDefer != tc.wantUnlimitedDefer {
				t.Fatalf("UnlimitedDefer = %v, want %v", got.UnlimitedDefer, tc.wantUnlimitedDefer)
			}
			if got.YieldPriority != tc.wantYieldPriority {
				t.Fatalf("YieldPriority = %v, want %v", got.YieldPriority, tc.wantYieldPriority)
			}
			if got.MarkExhaustedFail != tc.wantExhaustedFail {
				t.Fatalf("MarkExhaustedFail = %v, want %v", got.MarkExhaustedFail, tc.wantExhaustedFail)
			}
			if got.MarkWantedDeferred != tc.wantMarkedDeferred {
				t.Fatalf("MarkWantedDeferred = %v, want %v", got.MarkWantedDeferred, tc.wantMarkedDeferred)
			}
			if !tc.wantDeferAt.IsZero() && !got.DeferUntil.Equal(tc.wantDeferAt) {
				t.Fatalf("DeferUntil = %v, want %v", got.DeferUntil, tc.wantDeferAt)
			}
		})
	}
}

func TestJobIsManual(t *testing.T) {
	if !jobIsManual(&Job{Payload: []byte(`{"source":"manual"}`)}) {
		t.Fatal("expected source=manual to be manual")
	}
	if !jobIsManual(&Job{Payload: []byte(`{"origin":"manual"}`)}) {
		t.Fatal("expected origin=manual to be manual")
	}
	if !jobIsManual(&Job{Payload: []byte(`{"manual":true}`)}) {
		t.Fatal("expected manual=true to be manual")
	}
	if jobIsManual(&Job{Payload: []byte(`{"source":"auto"}`)}) {
		t.Fatal("expected source=auto not to be manual")
	}
	if jobIsManual(&Job{Payload: []byte(`{invalid`)}) {
		t.Fatal("expected invalid JSON not to be manual")
	}
	if jobIsManual(nil) {
		t.Fatal("expected nil job not to be manual")
	}
}

func TestSlskdTimeoutNotLabeledAsMusicBrainzBreaker(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	slskdTimeout := fmt.Errorf("%w: %w", slskd.ErrTransientOutage, errors.New(`Post "http://slskd:5030/api/v0/searches": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`))

	if _, isMB := musicBrainzBreakerDeferUntil(slskdTimeout, now); isMB {
		t.Fatal("expected slskd timeout not to match musicBrainzBreakerDeferUntil")
	}

	dec := ClassifyJobError(JobKindReleaseAcquire, slskdTimeout, 1, 3, 0, false, now)
	if dec.Action != AcquireActionDefer || dec.Reason != "slskd_unavailable" {
		t.Fatalf("ClassifyJobError(slskdTimeout) = (%s, %s), want (defer, slskd_unavailable)", dec.Action, dec.Reason)
	}

	var buf bytes.Buffer
	origOut := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(origOut)

	w := &Worker{}
	w.logBreakerDeferral(77, JobKindReleaseAcquire, now.Add(30*time.Second), slskdTimeout)
	logged := buf.String()
	if strings.Contains(logged, "MusicBrainz") {
		t.Fatalf("expected slskd timeout defer log not to mention MusicBrainz, got: %q", logged)
	}
	if !strings.Contains(logged, "slskd cooldown/circuit breaker") {
		t.Fatalf("expected slskd timeout defer log to mention slskd, got: %q", logged)
	}
}

func TestSlskd429ConcurrentOperationDefersWithBackoff(t *testing.T) {
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

	api429 := &slskd.APIError{
		StatusCode: http.StatusTooManyRequests,
		Endpoint:   "/api/v0/searches",
		Body:       "Only one concurrent operation is permitted. Wait until the previous request completes",
	}
	_, _, classified := slskd.ClassifySearchAPIError(api429)
	dec := ClassifyJobError(JobKindReleaseAcquire, classified, 1, 3, 0, false, now)
	if dec.Class != JobErrorClassUpstreamBreaker || dec.Action != AcquireActionDefer || dec.Reason != "slskd_unavailable" {
		t.Fatalf("ClassifyJobError(slskd 429) = %+v, want defer/slskd_unavailable", dec)
	}
	if !dec.DeferUntil.Equal(now.Add(15 * time.Second)) {
		t.Fatalf("DeferUntil = %v, want %v", dec.DeferUntil, now.Add(15*time.Second))
	}

	api429RA := &slskd.APIError{
		StatusCode: http.StatusTooManyRequests,
		Endpoint:   "/api/v0/searches",
		Body:       "Only one concurrent operation is permitted.",
		RetryAfter: 25 * time.Second,
	}
	decRA := ClassifyJobError(JobKindRecordingAcquire, api429RA, 1, 3, 0, false, now)
	if decRA.Action != AcquireActionDefer || !decRA.DeferUntil.Equal(now.Add(25*time.Second)) {
		t.Fatalf("ClassifyJobError(slskd 429 Retry-After) = %+v, want defer +25s", decRA)
	}
}
