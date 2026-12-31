package slskd

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

// Sentinel errors returned by the slskd client.
var (
	// ErrSoulseekLoggedOut holds the ErrSoulseekLoggedOut value.
	ErrSoulseekLoggedOut  = errors.New("slskd is not logged in to Soulseek")
	ErrSoulseekConnecting = errors.New("slskd is connecting to Soulseek")
	ErrSoulseekBanned     = errors.New("slskd is banned or disconnected from Soulseek")
	ErrTransferStalled    = errors.New("slskd transfer stalled without progress")
	ErrTransferFailed     = errors.New("slskd transfer failed")
	ErrPeerRejected       = errors.New("slskd peer rejected or cancelled transfer")
	ErrUnauthorized       = errors.New("slskd unauthorized")
	ErrRateLimited        = errors.New("slskd rate limited")
	ErrTransientOutage    = errors.New("slskd transient outage")
	ErrSearchConflict     = errors.New("slskd search conflict (retryable)")
)

// APIError represents APIError data.
type APIError struct {
	StatusCode int
	Endpoint   string
	Body       string
	RetryAfter time.Duration
	Err        error
}

func (e *APIError) Error() string {
	return fmt.Sprintf("slskd %s returned HTTP %d: %s", e.Endpoint, e.StatusCode, e.Body)
}

func (e *APIError) Unwrap() error {
	return e.Err
}

func isExplicitBanText(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return false
	}
	for _, tok := range []string{"banned", "kicked", "flood"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// IsSoulseekBanText reports whether s indicates a Soulseek ban, kick, flood limit, or forced disconnect.
func IsSoulseekBanText(s string) bool {
	if isExplicitBanText(s) {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return false
	}
	for _, tok := range []string{"logged out", "loggedout", "not logged in", "not connected", "disconnected"} {
		if strings.Contains(low, tok) {
			return true
		}
	}
	return false
}

// IsBanOrLogoutError reports whether err reflects a Soulseek ban, logout, or forced server disconnect.
func IsBanOrLogoutError(err error) bool {
	return errors.Is(err, ErrSoulseekBanned) || errors.Is(err, ErrSoulseekLoggedOut)
}

// IsConnectingError reports whether err reflects a transient Soulseek connecting or login state.
func IsConnectingError(err error) bool {
	return errors.Is(err, ErrSoulseekConnecting)
}

func isConnectingBody(body string) bool {
	if isExplicitBanText(body) {
		return false
	}
	low := strings.ToLower(strings.TrimSpace(body))
	return strings.Contains(low, "currently: connecting") ||
		strings.Contains(low, "currently: loggingin") ||
		strings.Contains(low, "currently: logging in") ||
		strings.Contains(low, "is currently connecting") ||
		strings.Contains(low, "is currently logging in")
}

func isLoggedOutBody(body string) bool {
	low := strings.ToLower(body)
	return strings.Contains(low, "logged out") ||
		strings.Contains(low, "loggedout") ||
		strings.Contains(low, "not logged in") ||
		strings.Contains(low, "disconnected") ||
		strings.Contains(low, "not connected")
}

// ClassifySearchAPIError classifies an *APIError from POST /api/v0/searches into a
// typed Soulseek connecting, ban, or logout error with optional search cooldown.
func ClassifySearchAPIError(apiErr *APIError) (cooldown time.Duration, isBan bool, classified error) {
	if apiErr == nil {
		return 0, false, nil
	}
	if isExplicitBanText(apiErr.Body) {
		cd := defaultSearchBanCooldown
		if apiErr.RetryAfter > cd {
			cd = apiErr.RetryAfter
		}
		return cd, true, fmt.Errorf("%w: http %d %s", ErrSoulseekBanned, apiErr.StatusCode, apiErr.Body)
	}
	if apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden {
		return 0, false, fmt.Errorf("slskd auth failed: %w", apiErr)
	}
	if apiErr.StatusCode == http.StatusTooManyRequests {
		cd := 15 * time.Second
		if apiErr.RetryAfter > 0 {
			cd = apiErr.RetryAfter
		}
		return cd, false, fmt.Errorf("%w: %w", ErrRateLimited, apiErr)
	}
	if apiErr.StatusCode == http.StatusConflict && isConnectingBody(apiErr.Body) {
		return 0, false, fmt.Errorf("%w: %s", ErrSoulseekConnecting, apiErr.Body)
	}
	if apiErr.StatusCode == http.StatusConflict && isLoggedOutBody(apiErr.Body) {
		return defaultSearchBanCooldown, false, fmt.Errorf("%w: %s", ErrSoulseekLoggedOut, apiErr.Body)
	}
	if IsSoulseekBanText(apiErr.Body) {
		cd := defaultSearchBanCooldown
		if apiErr.RetryAfter > cd {
			cd = apiErr.RetryAfter
		}
		return cd, true, fmt.Errorf("%w: http %d %s", ErrSoulseekBanned, apiErr.StatusCode, apiErr.Body)
	}
	if apiErr.StatusCode == http.StatusConflict {
		return 0, false, fmt.Errorf("%w: %w", ErrSearchConflict, apiErr)
	}
	return 0, false, apiErr
}

func (c *Client) classifyCreateSearchError(err error) error {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	cooldown, isBan, classified := ClassifySearchAPIError(apiErr)
	if cooldown > 0 {
		c.pauseSearches(cooldown, classified)
		switch {
		case isBan:
			log.Printf("ERROR slskd search rejected (cooling down %s): %v", cooldown, classified)
		case errors.Is(classified, ErrSoulseekLoggedOut):
			log.Printf("ERROR slskd Soulseek logged out / disconnected (cooling down %s): %v", cooldown, classified)
		case apiErr.StatusCode == http.StatusTooManyRequests:
			log.Printf("WARN slskd search rate limited (cooling down %s): %v", cooldown, classified)
		default:
			log.Printf("WARN slskd search paused (cooling down %s): %v", cooldown, classified)
		}
	} else if IsConnectingError(classified) {
		domain.Debugf("slskd: search deferred while Soulseek connecting: %s", strings.TrimSpace(apiErr.Body))
	}
	return classified
}

// ClassifyHTTPError maps an HTTP/transport error from slskd into a typed APIError or sentinel error.
func ClassifyHTTPError(ctxErr error, endpoint string, err error) error {
	if err == nil {
		return nil
	}
	var se *httpclient.HTTPStatusError
	if errors.As(err, &se) {
		ra, _ := se.RetryAfter()
		var sentinel error
		switch se.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			sentinel = ErrUnauthorized
		case http.StatusTooManyRequests:
			sentinel = ErrRateLimited
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			sentinel = ErrTransientOutage
		case http.StatusInternalServerError:
			if strings.Contains(endpoint, "/api/v0/transfers/downloads/") &&
				strings.Contains(strings.ToLower(string(se.Body)), "the wait timed out") {
				sentinel = ErrTransientOutage
			}
		}
		return &APIError{
			StatusCode: se.StatusCode,
			Endpoint:   endpoint,
			Body:       strings.TrimSpace(string(se.Body)),
			RetryAfter: ra,
			Err:        sentinel,
		}
	}
	if ctxErr != nil {
		return fmt.Errorf("slskd request canceled: %w", err)
	}
	if strings.Contains(err.Error(), "decode json:") {
		return fmt.Errorf("decode %s response: %w", endpoint, err)
	}
	return fmt.Errorf("%w: %w", ErrTransientOutage, err)
}

// IsPeerRejection reports whether a transfer state or exception reflects a
// per-peer/per-file block, chat-code wall, or cancellation (never a global search ban).
func IsPeerRejection(state, exception string) bool {
	combined := strings.ToLower(state + " " + exception)
	for _, marker := range []string{"rejected", "cancelled", "aborted", "useroffline", "queued", "denied", "chat"} {
		if marker == "queued" {
			continue
		}
		if strings.Contains(combined, marker) {
			return true
		}
	}
	return false
}
