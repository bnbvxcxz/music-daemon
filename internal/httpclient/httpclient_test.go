package httpclient

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBuildURLAndWithQuery(t *testing.T) {
	u, err := BuildURL("https://musicbrainz.org/ws/2/", "release", "abc-123")
	if err != nil {
		t.Fatalf("BuildURL: %v", err)
	}
	if u != "https://musicbrainz.org/ws/2/release/abc-123" {
		t.Fatalf("got %q", u)
	}
	q := url.Values{}
	q.Set("fmt", "json")
	q.Set("inc", "recordings+artists")
	full, err := WithQuery(u, q)
	if err != nil {
		t.Fatalf("WithQuery: %v", err)
	}
	if !strings.Contains(full, "fmt=json") || !strings.Contains(full, "inc=recordings%2Bartists") {
		t.Fatalf("unexpected query string: %q", full)
	}
}

func TestValidateExternalURLBlocksSSRF(t *testing.T) {
	bad := []string{
		"file:///etc/passwd",
		"http://localhost:8080/admin",
		"http://127.0.0.1:5432/",
		"http://10.0.0.1/secret",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1]/",
		"http://foo.local/bar",
	}
	for _, raw := range bad {
		if _, err := ValidateExternalURL(raw); err == nil {
			t.Fatalf("expected SSRF block for %q", raw)
		}
	}
	if _, err := ValidateExternalURL("https://musicbrainz.org/ws/2/"); err != nil {
		t.Fatalf("unexpected error for public URL: %v", err)
	}
}

func TestSafeClientBlocksLoopbackDial(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	c := NewSafeClient(2 * time.Second)
	req1, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	if resp, err := c.Do(req1); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected SafeClient to block loopback dial")
	}
}

func TestIsBlockedIP(t *testing.T) {
	if !IsBlockedIP(net.ParseIP("192.168.1.1")) {
		t.Fatal("192.168.1.1 should be blocked")
	}
	if !IsBlockedIP(net.ParseIP("100.64.0.1")) || !IsBlockedIP(net.ParseIP("198.18.0.1")) {
		t.Fatal("CGNAT 100.64/10 and benchmarking 198.18/15 should be blocked")
	}
	if IsBlockedIP(net.ParseIP("8.8.8.8")) {
		t.Fatal("8.8.8.8 should be allowed")
	}
	for _, raw := range []string{"http://localhost./", "http://foo.local./", "http://[::1%25eth0]/"} {
		if _, err := ValidateExternalURL(raw); err == nil {
			t.Fatalf("expected ValidateExternalURL to block %q", raw)
		}
	}
	c := NewSafeClient(time.Second)
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:8888")
	req2, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://127.0.0.1:1/", nil)
	if resp, err := c.Do(req2); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected SafeClient to block loopback even when HTTP_PROXY is set")
	}
}

func TestDoJSONSuccessAndStatusError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte("missing"))
			return
		}
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Fatalf("unexpected method/content-type: %s %q", r.Method, r.Header.Get("Content-Type"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	var out struct {
		OK bool `json:"ok"`
	}
	if err := DoJSON(context.Background(), srv.Client(), JSONRequest{
		Method: http.MethodPost,
		URL:    srv.URL + "/ok",
		Body:   map[string]string{"hello": "world"},
	}, &out); err != nil || !out.OK {
		t.Fatalf("DoJSON ok failed: out=%+v err=%v", out, err)
	}

	err := DoJSON(context.Background(), srv.Client(), JSONRequest{URL: srv.URL + "/fail"}, &out)
	if err == nil || !strings.Contains(err.Error(), "http 404: missing") {
		t.Fatalf("expected HTTPStatusError 404, got %v", err)
	}
}

func TestHTTPStatusErrorHelpersRedactionAndLogging(t *testing.T) {
	if got := RedactedURL("https://example.com/v3/albums/123?api_key=topsecret&token=abc"); got != "https://example.com/v3/albums/123" {
		t.Fatalf("RedactedURL leaked query: %q", got)
	}
	se403 := &HTTPStatusError{StatusCode: http.StatusForbidden}
	se429 := &HTTPStatusError{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": []string{"15"}}}
	se503 := &HTTPStatusError{StatusCode: http.StatusServiceUnavailable}
	if !se403.IsForbidden() || se403.IsRateLimited() || se403.IsTransient() {
		t.Fatalf("unexpected 403 flags")
	}
	if !se429.IsRateLimited() || !se429.IsTransient() {
		t.Fatalf("unexpected 429 flags")
	}
	if ra, ok := se429.RetryAfter(); !ok || ra != 15*time.Second {
		t.Fatalf("RetryAfter = (%s, %v), want 15s", ra, ok)
	}
	if !se503.IsTransient() {
		t.Fatalf("expected 503 IsTransient=true")
	}

	origOut := log.Writer()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	origThresh := slowLogThreshold
	slowLogThreshold = 15 * time.Millisecond
	t.Cleanup(func() { slowLogThreshold = origThresh })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/forbidden":
			http.Error(w, "nope", http.StatusForbidden)
		case "/limit":
			w.Header().Set("Retry-After", "9")
			http.Error(w, "slow down", http.StatusTooManyRequests)
		case "/slow":
			time.Sleep(25 * time.Millisecond)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok"))
		}
	}))
	defer srv.Close()

	_, err := DoBytes(context.Background(), srv.Client(), JSONRequest{URL: srv.URL + "/forbidden?api_key=secret123"})
	var se *HTTPStatusError
	if !errors.As(err, &se) || !se.IsForbidden() {
		t.Fatalf("expected 403 HTTPStatusError, got %v", err)
	}
	_, err = DoBytes(context.Background(), srv.Client(), JSONRequest{URL: srv.URL + "/limit?token=tok456"})
	if !errors.As(err, &se) || !se.IsRateLimited() {
		t.Fatalf("expected 429 HTTPStatusError, got %v", err)
	}
	if _, err := DoBytes(context.Background(), srv.Client(), JSONRequest{URL: srv.URL + "/slow"}); err != nil {
		t.Fatalf("slow request unexpected err: %v", err)
	}

	logs := buf.String()
	for _, want := range []string{"status=403", "status=429", "retry_after=9", "httpclient slow"} {
		if !strings.Contains(logs, want) {
			t.Fatalf("expected log substring %q in:\n%s", want, logs)
		}
	}
	for _, secret := range []string{"secret123", "tok456", "api_key=", "token="} {
		if strings.Contains(logs, secret) {
			t.Fatalf("logs leaked sensitive token %q:\n%s", secret, logs)
		}
	}
}

func TestPriorityGateDrainsInteractiveBeforeBackground(t *testing.T) {
	var gate PriorityGate
	release := gate.EnterInteractive()
	bgDone := make(chan struct{})
	go func() {
		_ = gate.WaitBackground(t.Context())
		close(bgDone)
	}()
	select {
	case <-bgDone:
		t.Fatal("background proceeded while interactive request was active")
	case <-time.After(30 * time.Millisecond):
	}
	release()
	select {
	case <-bgDone:
	case <-time.After(time.Second):
		t.Fatal("background did not wake after interactive request finished")
	}
}

func TestDoBytesSingleflightDeduplicatesConcurrentGET(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		time.Sleep(40 * time.Millisecond)
		_, _ = w.Write([]byte("shared-body"))
	}))
	defer srv.Close()

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, err := DoBytes(t.Context(), srv.Client(), JSONRequest{URL: srv.URL + "/dedup"})
			if err != nil || string(b) != "shared-body" {
				t.Errorf("DoBytes = (%q, %v)", string(b), err)
			}
		}()
	}
	wg.Wait()
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream hits = %d, want 1 via singleflight", got)
	}
}

func TestCircuitBreakerTripsAndHalfOpenRecovers(t *testing.T) {
	reg := &hostCircuitRegistry{hosts: make(map[string]*hostCircuit)}
	now := time.Now()
	for i := 0; i < 5; i++ {
		reg.recordFailure("api.example.org", now)
	}
	_, err := reg.allow("api.example.org", now.Add(5*time.Second))
	var ce *CircuitOpenError
	if !errors.As(err, &ce) {
		t.Fatalf("expected CircuitOpenError after 5 failures, got %v", err)
	}
	if got := reg.snapshot(now.Add(5 * time.Second)); len(got) != 1 || got[0].State != "open" {
		t.Fatalf("unexpected circuit snapshot: %+v", got)
	}
	// After cooldown expires, allow 1 half-open probe and recover on success.
	halfOpen, err := reg.allow("api.example.org", now.Add(65*time.Second))
	if err != nil || !halfOpen {
		t.Fatalf("expected half-open probe to be allowed, got (%v, %v)", halfOpen, err)
	}
	if _, err := reg.allow("api.example.org", now.Add(65*time.Second)); err == nil {
		t.Fatal("expected second concurrent request during half-open to be rejected")
	}
	// If the half-open lease expires without completion, a new probe is allowed.
	halfOpen2, err := reg.allow("api.example.org", now.Add(65*time.Second+halfOpenLeaseDuration+time.Second))
	if err != nil || !halfOpen2 {
		t.Fatalf("expected expired half-open lease to allow new probe, got (%v, %v)", halfOpen2, err)
	}
	reg.recordSuccess("api.example.org")
	if _, err := reg.allow("api.example.org", now.Add(66*time.Second)); err != nil {
		t.Fatalf("expected closed circuit after success, got %v", err)
	}
}

func TestJitterBackoffHonorsRetryAfter(t *testing.T) {
	d := JitterBackoff(1, 200*time.Millisecond, 10*time.Second, 5*time.Second)
	if d != 5*time.Second {
		t.Fatalf("JitterBackoff = %v, want 5s honoring Retry-After", d)
	}
}

func TestNormalizeBaseURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"http:music.ixxz.moe/", "http://music.ixxz.moe"},
		{"https:music.ixxz.moe", "https://music.ixxz.moe"},
		{"music.ixxz.moe:4533/", "http://music.ixxz.moe:4533"},
		{"https://music.ixxz.moe/sub/", "https://music.ixxz.moe/sub"},
	}
	for _, tc := range cases {
		if got := NormalizeBaseURL(tc.in); got != tc.want {
			t.Fatalf("NormalizeBaseURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestHTTP503DemotedAndHTMLErrorSanitized(t *testing.T) {
	seHTML := &HTTPStatusError{
		StatusCode: http.StatusNotFound,
		Body:       []byte("<!doctype html><html><body>Not Found</body></html>"),
	}
	if strings.Contains(seHTML.Error(), "<!doctype html>") {
		t.Fatalf("expected HTML body to be omitted from error string, got %q", seHTML.Error())
	}

	origOut := log.Writer()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(origOut) })

	host := "503-demote-test.example:8080"
	recordHost503(host, http.StatusOK) // reset
	logRequestOutcome(http.MethodGet, host, "https://"+host+"/1", http.StatusServiceUnavailable, "", 10*time.Millisecond)
	logRequestOutcome(http.MethodGet, host, "https://"+host+"/2", http.StatusServiceUnavailable, "", 10*time.Millisecond)
	logRequestOutcome(http.MethodGet, host, "https://"+host+"/3", http.StatusServiceUnavailable, "", 10*time.Millisecond)

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 log lines, got %d: %q", len(lines), buf.String())
	}
	if !strings.Contains(lines[0], "DEBUG httpclient status=503") || !strings.Contains(lines[1], "DEBUG httpclient status=503") {
		t.Fatalf("expected first two 503s at DEBUG level, got %v", lines[:2])
	}
	if !strings.Contains(lines[2], "WARN httpclient status=503") {
		t.Fatalf("expected 3rd consecutive 503 to escalate to WARN, got %q", lines[2])
	}
}

func TestDoJSONEmpty200Vs204And429Circuit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/empty-200":
			w.WriteHeader(http.StatusOK)
		case "/empty-204":
			w.WriteHeader(http.StatusNoContent)
		case "/429":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/403":
			w.WriteHeader(http.StatusForbidden)
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	defer srv.Close()

	var dst map[string]any
	if err := DoJSON(t.Context(), srv.Client(), JSONRequest{URL: srv.URL + "/empty-200"}, &dst); err == nil {
		t.Fatal("expected DoJSON to reject empty 200 OK body")
	}
	if err := DoJSON(t.Context(), srv.Client(), JSONRequest{URL: srv.URL + "/empty-204"}, &dst); err != nil {
		t.Fatalf("expected DoJSON to allow empty 204 No Content, got %v", err)
	}

	// Verify 429 trips circuit breaker (5x 429 -> open).
	for i := 0; i < 5; i++ {
		_ = DoJSON(t.Context(), srv.Client(), JSONRequest{URL: srv.URL + "/429"}, &dst)
	}
	err := DoJSON(t.Context(), srv.Client(), JSONRequest{URL: srv.URL + "/ok"}, &dst)
	var ce *CircuitOpenError
	if !errors.As(err, &ce) {
		t.Fatalf("expected CircuitOpenError after 5x 429, got %v", err)
	}
}

func TestIsBlockedIPAdditionalRanges(t *testing.T) {
	for _, raw := range []string{"0.0.0.1", "240.0.0.1", "255.255.255.254", "64:ff9b::1.2.3.4"} {
		ip := net.ParseIP(raw)
		if !IsBlockedIP(ip) {
			t.Fatalf("expected IsBlockedIP(%s) = true", raw)
		}
	}
	if IsBlockedIP(net.ParseIP("8.8.8.8")) {
		t.Fatal("expected 8.8.8.8 to be allowed")
	}
}

type cooldownStubBudget struct {
	until time.Time
}

func (b cooldownStubBudget) Wait(context.Context, string) error { return nil }
func (b cooldownStubBudget) ReserveSlot(context.Context, string, time.Duration) (bool, time.Time, error) {
	return false, b.until, nil
}
func (b cooldownStubBudget) RecordResponse(context.Context, string, int, string, time.Duration) {}

func TestWaitForProviderSlotInteractiveHonorsLongCooldown(t *testing.T) {
	budget := cooldownStubBudget{until: time.Now().UTC().Add(30 * time.Second)}
	ctx := WithInteractivePriority(t.Context())
	err := waitForProviderSlot(ctx, budget, "musicbrainz", time.Second)
	if err == nil || !strings.Contains(err.Error(), "cooldown") {
		t.Fatalf("expected interactive request to fail fast on 30s cooldown, got %v", err)
	}
}
