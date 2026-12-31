// Package slskd tests covering Chunk E error classification sentinels.
package slskd

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

func TestSlskdErrorClassification(t *testing.T) {
	cases := []struct {
		status int
		want   error
	}{
		{http.StatusUnauthorized, ErrUnauthorized},
		{http.StatusTooManyRequests, ErrRateLimited},
		{http.StatusServiceUnavailable, ErrTransientOutage},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
		}))
		c := NewClient(srv.URL, WithAPIKey("test-key"))
		_, err := c.TestConnection(context.Background())
		srv.Close()
		if !errors.Is(err, tc.want) {
			t.Fatalf("status %d: err = %v, want errors.Is(%v)", tc.status, err, tc.want)
		}
	}
}

func TestClassifyHTTPErrorPureTable(t *testing.T) {
	cases := []struct {
		name           string
		ctxErr         error
		endpoint       string
		err            error
		wantSentinel   error
		wantConnecting bool
		wantBanLogout  bool
		wantSubstring  string
	}{
		{
			name:         "401 unauthorized",
			endpoint:     "/api/v0/application",
			err:          &httpclient.HTTPStatusError{StatusCode: http.StatusUnauthorized, Body: []byte("Unauthorized")},
			wantSentinel: ErrUnauthorized,
		},
		{
			name:         "403 forbidden",
			endpoint:     "/api/v0/searches",
			err:          &httpclient.HTTPStatusError{StatusCode: http.StatusForbidden, Body: []byte("Forbidden")},
			wantSentinel: ErrUnauthorized,
		},
		{
			name:         "429 rate limited",
			endpoint:     "/api/v0/searches",
			err:          &httpclient.HTTPStatusError{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": []string{"15"}}},
			wantSentinel: ErrRateLimited,
		},
		{
			name:         "502 bad gateway",
			endpoint:     "/api/v0/searches",
			err:          &httpclient.HTTPStatusError{StatusCode: http.StatusBadGateway},
			wantSentinel: ErrTransientOutage,
		},
		{
			name:         "503 service unavailable",
			endpoint:     "/api/v0/searches",
			err:          &httpclient.HTTPStatusError{StatusCode: http.StatusServiceUnavailable},
			wantSentinel: ErrTransientOutage,
		},
		{
			name:         "504 gateway timeout",
			endpoint:     "/api/v0/searches",
			err:          &httpclient.HTTPStatusError{StatusCode: http.StatusGatewayTimeout},
			wantSentinel: ErrTransientOutage,
		},
		{
			name:           "409 connecting log wording",
			endpoint:       "/api/v0/searches",
			err:            &httpclient.HTTPStatusError{StatusCode: http.StatusConflict, Body: []byte("The server connection is not logged in (currently: Connecting)")},
			wantConnecting: true,
		},
		{
			name:           "409 logging in log wording",
			endpoint:       "/api/v0/searches",
			err:            &httpclient.HTTPStatusError{StatusCode: http.StatusConflict, Body: []byte("The server connection is currently: LoggingIn")},
			wantConnecting: true,
		},
		{
			name:          "409 banned log wording",
			endpoint:      "/api/v0/searches",
			err:           &httpclient.HTTPStatusError{StatusCode: http.StatusConflict, Body: []byte("You are banned from the Soulseek server")},
			wantBanLogout: true,
		},
		{
			name:          "409 logged out log wording",
			endpoint:      "/api/v0/searches",
			err:           &httpclient.HTTPStatusError{StatusCode: http.StatusConflict, Body: []byte("The server connection is not logged in")},
			wantBanLogout: true,
		},
		{
			name:          "decode json error preserves endpoint context",
			endpoint:      "/api/v0/transfers/downloads",
			err:           errors.New("decode json: unexpected EOF"),
			wantSubstring: "decode /api/v0/transfers/downloads response",
		},
		{
			name:          "canceled context wraps as request canceled",
			ctxErr:        context.Canceled,
			endpoint:      "/api/v0/searches",
			err:           context.Canceled,
			wantSentinel:  context.Canceled,
			wantSubstring: "slskd request canceled",
		},
		{
			name:         "transport dial error wraps ErrTransientOutage",
			endpoint:     "/api/v0/application",
			err:          errors.New("dial tcp 127.0.0.1:5030: connection refused"),
			wantSentinel: ErrTransientOutage,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyHTTPError(tc.ctxErr, tc.endpoint, tc.err)
			var apiErr *APIError
			if errors.As(got, &apiErr) && (tc.wantConnecting || tc.wantBanLogout) {
				_, _, got = ClassifySearchAPIError(apiErr)
			}
			if tc.wantSentinel != nil && !errors.Is(got, tc.wantSentinel) {
				t.Fatalf("got %v, want errors.Is(%v)", got, tc.wantSentinel)
			}
			if IsConnectingError(got) != tc.wantConnecting {
				t.Fatalf("IsConnectingError(%v) = %v, want %v", got, IsConnectingError(got), tc.wantConnecting)
			}
			if IsBanOrLogoutError(got) != tc.wantBanLogout {
				t.Fatalf("IsBanOrLogoutError(%v) = %v, want %v", got, IsBanOrLogoutError(got), tc.wantBanLogout)
			}
			if tc.wantSubstring != "" && !strings.Contains(got.Error(), tc.wantSubstring) {
				t.Fatalf("got %q, want substring %q", got.Error(), tc.wantSubstring)
			}
		})
	}

	// Verify RetryAfter is preserved on APIError.
	got := ClassifyHTTPError(nil, "/api/v0/searches", &httpclient.HTTPStatusError{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Retry-After": []string{"12"}},
	})
	var apiErr *APIError
	if !errors.As(got, &apiErr) || apiErr.RetryAfter != 12*time.Second {
		t.Fatalf("expected APIError with RetryAfter=12s, got %#v", got)
	}

	// Verify ClassifySearchAPIError distinguishes 401/403 auth, 429 rate-limit, and explicit ban.
	cd403, isBan403, err403 := ClassifySearchAPIError(&APIError{StatusCode: http.StatusForbidden, Body: "Forbidden"})
	if isBan403 || cd403 != 0 || err403 == nil {
		t.Fatalf("403 without ban body = (%v, %v, %v), want non-ban auth error", cd403, isBan403, err403)
	}
	cd429, isBan429, err429 := ClassifySearchAPIError(&APIError{StatusCode: http.StatusTooManyRequests, RetryAfter: 25 * time.Second})
	if isBan429 || cd429 != 25*time.Second || !errors.Is(err429, ErrRateLimited) {
		t.Fatalf("429 = (%v, %v, %v), want (25s, false, ErrRateLimited)", cd429, isBan429, err429)
	}

	// Verify HTTP 500 transfer-enqueue timeout is classified as ErrTransientOutage, while generic 500 is not.
	timeoutErr := ClassifyHTTPError(nil, "/api/v0/transfers/downloads/peer", &httpclient.HTTPStatusError{
		StatusCode: http.StatusInternalServerError,
		Body:       []byte(`"The wait timed out after 5000 milliseconds"`),
	})
	if !errors.Is(timeoutErr, ErrTransientOutage) {
		t.Fatalf("transfer enqueue timeout = %v, want ErrTransientOutage", timeoutErr)
	}
	generic500 := ClassifyHTTPError(nil, "/api/v0/transfers/downloads/peer", &httpclient.HTTPStatusError{
		StatusCode: http.StatusInternalServerError,
		Body:       []byte(`"Internal server error"`),
	})
	if errors.Is(generic500, ErrTransientOutage) {
		t.Fatalf("generic 500 = %v, must not be ErrTransientOutage", generic500)
	}
	cdBan, isBanExplicit, errBan := ClassifySearchAPIError(&APIError{StatusCode: http.StatusForbidden, Body: "You are banned from Soulseek"})
	if !isBanExplicit || cdBan < defaultSearchBanCooldown || !errors.Is(errBan, ErrSoulseekBanned) {
		t.Fatalf("explicit ban = (%v, %v, %v), want ErrSoulseekBanned", cdBan, isBanExplicit, errBan)
	}
	cd409, isBan409, err409 := ClassifySearchAPIError(&APIError{
		StatusCode: http.StatusConflict,
		Body:       "The server connection must be connected and logged in to perform a search (currently: Connected)",
	})
	if isBan409 || cd409 != 0 || !errors.Is(err409, ErrSearchConflict) {
		t.Fatalf("409 Connected = (%v, %v, %v), want ErrSearchConflict without ban cooldown", cd409, isBan409, err409)
	}
}
