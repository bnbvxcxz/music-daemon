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
