package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"golang.org/x/time/rate"
)

func (s *Server) wrapHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline' 'unsafe-eval'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; media-src 'self' data: blob: https:; connect-src 'self' https://musicbrainz.org ws: wss:; font-src 'self' data:; object-src 'none'; base-uri 'self'; form-action 'self' https://musicbrainz.org; frame-ancestors 'self'")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin-allow-popups")
		w.Header().Set("X-DNS-Prefetch-Control", "off")
		w.Header().Set("X-Permitted-Cross-Domain-Policies", "none")

		if rejectReason := s.rejectUnsafeCrossOrigin(r); rejectReason != "" {
			http.Error(w, rejectReason, http.StatusForbidden)
			return
		}
		needSetup := s.isSetupRequired(r.Context())
		if !s.enforceSetupAndAuth(w, r, needSetup) {
			return
		}
		p := r.URL.Path
		if isSheddablePoll(p) && s.inFlight.Load() > 64 {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "server busy", http.StatusServiceUnavailable)
			return
		}
		s.inFlight.Add(1)
		defer s.inFlight.Add(-1)
		if !s.allowExpensiveRoute(r, p) {
			w.Header().Set("Retry-After", "2")
			http.Error(w, "rate limit exceeded", http.StatusTooManyRequests)
			return
		}
		s.backend.RecordUIActivity(time.Now())
		reqCtx := withRequestLocation(r.Context(), resolveRequestLocation(r))
		if actor := domain.FirstNonEmpty(domain.ActorFromContext(reqCtx), s.clientIP(r)); actor != "" {
			reqCtx = domain.WithActor(reqCtx, actor)
		}
		r = r.WithContext(reqCtx)
		if shouldCapRequestBody(r, p) {
			r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
		}
		start := time.Now()
		outW := http.ResponseWriter(&timingResponseWriter{ResponseWriter: w, start: start})
		rec := &statusRecorder{ResponseWriter: outW, status: http.StatusOK}
		if r.Method == http.MethodGet && isJSONETagCandidatePath(p) {
			ew := &jsonETagWriter{
				ResponseWriter: rec,
				req:            r,
				path:           p,
				compress:       shouldCompressHTTP(r, p),
			}
			next.ServeHTTP(ew, r)
			ew.finish()
		} else {
			handlerW := http.ResponseWriter(rec)
			if shouldCompressHTTP(r, p) {
				w.Header().Add("Vary", "Accept-Encoding")
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Del("Content-Length")
				gz, _ := gzipWriterPool.Get().(*gzip.Writer)
				gz.Reset(rec)
				defer func() {
					_ = gz.Close()
					gz.Reset(io.Discard)
					gzipWriterPool.Put(gz)
				}()
				handlerW = &gzipResponseWriter{ResponseWriter: rec, Writer: gz, gz: gz}
			}
			next.ServeHTTP(handlerW, r)
		}
		dur := time.Since(start)
		switch {
		case rec.status >= http.StatusInternalServerError:
			log.Printf("ERROR http %s %s -> %d (%s)", r.Method, r.URL.RequestURI(), rec.status, dur.Round(time.Millisecond))
		case dur >= slowHTTPThreshold && !isExcludedSlowPath(p):
			s.recordSlowRequest(r.Method, p, dur)
			log.Printf("WARN slow http %s %s -> %d (%s)", r.Method, r.URL.RequestURI(), rec.status, dur.Round(time.Millisecond))
		}
	})
}

func isSheddablePoll(p string) bool {
	return p == "/status/footer" || p == "/queue/rows"
}

func expensiveRouteTier(p string) (tier string, rps rate.Limit, burst int, ok bool) {
	switch {
	case p == "/library/scan":
		return "scan", rate.Limit(1), 5, true
	case p == "/search" || p == "/search/results":
		return "search", rate.Limit(5), 20, true
	case strings.HasPrefix(p, "/stream/"):
		return "stream", rate.Limit(8), 30, true
	case strings.HasPrefix(p, "/artists/mbz/") ||
		strings.HasPrefix(p, "/releases/mbz/") ||
		strings.HasPrefix(p, "/release-groups/mbz/") ||
		strings.HasPrefix(p, "/labels/"):
		return "mbz", rate.Limit(5), 20, true
	default:
		return "", 0, 0, false
	}
}

func (s *Server) allowExpensiveRoute(r *http.Request, p string) bool {
	tier, rps, burst, ok := expensiveRouteTier(p)
	if !ok {
		return true
	}
	ident := s.clientIP(r)
	if ident == "" {
		ident = "unknown"
	}
	key := tier + ":" + ident
	now := time.Now()
	s.rateMu.Lock()
	if s.rateBuckets == nil {
		s.rateBuckets = make(map[string]*rateBucket)
	}
	const maxRateBuckets = 4096
	if len(s.rateBuckets) > 1024 {
		cutoff := now.Add(-5 * time.Minute)
		for k, b := range s.rateBuckets {
			if b.lastSeen.Before(cutoff) {
				delete(s.rateBuckets, k)
			}
		}
	}
	b, exists := s.rateBuckets[key]
	if !exists {
		if len(s.rateBuckets) >= maxRateBuckets {
			for k := range s.rateBuckets {
				delete(s.rateBuckets, k)
				if len(s.rateBuckets) < maxRateBuckets {
					break
				}
			}
		}
		b = &rateBucket{lim: rate.NewLimiter(rps, burst)}
		s.rateBuckets[key] = b
	}
	b.lastSeen = now
	lim := b.lim
	s.rateMu.Unlock()
	return lim.AllowN(now, 1)
}

func isExcludedSlowPath(p string) bool {
	return strings.HasPrefix(p, "/stream/") ||
		strings.HasPrefix(p, "/static/") ||
		strings.HasPrefix(p, "/export/track/") ||
		p == "/export/album.zip" ||
		strings.HasSuffix(p, "/chunk") ||
		p == "/logs/stream" ||
		p == "/settings/test-connection"
}

type timingResponseWriter struct {
	http.ResponseWriter
	start       time.Time
	wroteHeader bool
}

func (t *timingResponseWriter) WriteHeader(code int) {
	if !t.wroteHeader {
		t.wroteHeader = true
		ms := float64(time.Since(t.start).Microseconds()) / 1000.0
		t.Header().Set("Server-Timing", fmt.Sprintf("app;dur=%.1f", ms))
	}
	t.ResponseWriter.WriteHeader(code)
}

func (t *timingResponseWriter) Write(b []byte) (int, error) {
	if !t.wroteHeader {
		t.WriteHeader(http.StatusOK)
	}
	n, err := t.ResponseWriter.Write(b)
	if err != nil {
		return n, fmt.Errorf("write response: %w", err)
	}
	return n, nil
}

func (t *timingResponseWriter) Flush() {
	_ = http.NewResponseController(t.ResponseWriter).Flush()
}

func (t *timingResponseWriter) Unwrap() http.ResponseWriter {
	return t.ResponseWriter
}

func shouldCapRequestBody(r *http.Request, p string) bool {
	if r.Body == nil {
		return false
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		return false
	}
	if strings.HasPrefix(p, "/upload") || strings.HasPrefix(p, "/settings/restore") {
		return false
	}
	return !strings.HasPrefix(strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type"))), "multipart/form-data")
}

func shouldCompressHTTP(r *http.Request, p string) bool {
	if !strings.Contains(strings.ToLower(r.Header.Get("Accept-Encoding")), "gzip") {
		return false
	}
	if strings.HasPrefix(p, "/upload/") || p == "/logs/stream" || p == "/export/album.zip" || strings.HasPrefix(p, "/export/track/") || strings.HasPrefix(p, "/stream/") || strings.HasPrefix(p, "/covers/") || strings.HasSuffix(p, "/spectrogram.png") {
		return false
	}
	if strings.HasPrefix(p, "/static/") {
		return strings.HasSuffix(p, ".js") || strings.HasSuffix(p, ".css")
	}
	return true
}

type gzipResponseWriter struct {
	http.ResponseWriter
	io.Writer
	gz *gzip.Writer
}

func (g *gzipResponseWriter) Flush() {
	if g.gz != nil {
		_ = g.gz.Flush()
	}
	_ = http.NewResponseController(g.ResponseWriter).Flush()
}

const maxJSONETagBufferBytes = 4 << 20

func isJSONETagCandidatePath(p string) bool {
	if p == "/logs/stream" || p == "/export/album.zip" ||
		strings.HasPrefix(p, "/static/") ||
		strings.HasPrefix(p, "/covers/") ||
		strings.HasPrefix(p, "/export/track/") ||
		strings.HasPrefix(p, "/stream/") ||
		strings.HasSuffix(p, "/spectrogram.png") {
		return false
	}
	return true
}

func isJSONContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	return strings.HasPrefix(ct, "application/json")
}

func hasCacheControlNoStore(cc string) bool {
	for _, part := range strings.Split(strings.ToLower(cc), ",") {
		if strings.TrimSpace(part) == "no-store" {
			return true
		}
	}
	return false
}

// jsonETagWriter buffers eligible 200 GET JSON responses to compute a weak-compatible ETag
// and short-circuit matching conditional requests with 304 Not Modified.
type jsonETagWriter struct {
	http.ResponseWriter
	req         *http.Request
	path        string
	compress    bool
	wroteHeader bool
	buffering   bool
	passthrough bool
	status      int
	buf         bytes.Buffer
	dst         http.ResponseWriter
	gz          *gzip.Writer
}

func (e *jsonETagWriter) canBuffer(code int) bool {
	h := e.Header()
	return code == http.StatusOK &&
		isJSONContentType(h.Get("Content-Type")) &&
		h.Get("ETag") == "" &&
		len(h.Values("Set-Cookie")) == 0 &&
		!hasCacheControlNoStore(h.Get("Cache-Control"))
}

func (e *jsonETagWriter) startPassthrough(code int) {
	e.passthrough = true
	e.buffering = false
	dst := e.ResponseWriter
	if e.compress {
		e.Header().Add("Vary", "Accept-Encoding")
		e.Header().Set("Content-Encoding", "gzip")
		e.Header().Del("Content-Length")
		gz, _ := gzipWriterPool.Get().(*gzip.Writer)
		gz.Reset(e.ResponseWriter)
		e.gz = gz
		dst = &gzipResponseWriter{ResponseWriter: e.ResponseWriter, Writer: gz, gz: gz}
	}
	e.dst = dst
	e.dst.WriteHeader(code)
	if e.buf.Len() > 0 {
		_, _ = e.dst.Write(e.buf.Bytes())
		e.buf.Reset()
	}
}

func (e *jsonETagWriter) WriteHeader(code int) {
	if e.wroteHeader {
		return
	}
	e.wroteHeader = true
	e.status = code
	if e.canBuffer(code) {
		e.buffering = true
		return
	}
	e.startPassthrough(code)
}

func (e *jsonETagWriter) Write(p []byte) (int, error) {
	if !e.wroteHeader {
		e.WriteHeader(http.StatusOK)
	}
	if e.buffering {
		if e.buf.Len()+len(p) > maxJSONETagBufferBytes || !e.canBuffer(e.status) {
			e.startPassthrough(e.status)
			n, err := e.dst.Write(p)
			if err != nil {
				return n, fmt.Errorf("write etag passthrough: %w", err)
			}
			return n, nil
		}
		n, err := e.buf.Write(p)
		if err != nil {
			return n, fmt.Errorf("buffer etag response: %w", err)
		}
		return n, nil
	}
	n, err := e.dst.Write(p)
	if err != nil {
		return n, fmt.Errorf("write etag response: %w", err)
	}
	return n, nil
}

func (e *jsonETagWriter) Flush() {
	if e.buffering {
		e.startPassthrough(e.status)
	}
	if e.dst != nil {
		_ = http.NewResponseController(e.dst).Flush()
		return
	}
	_ = http.NewResponseController(e.ResponseWriter).Flush()
}

func (e *jsonETagWriter) finish() {
	if e.gz != nil {
		_ = e.gz.Close()
		e.gz.Reset(io.Discard)
		gzipWriterPool.Put(e.gz)
		e.gz = nil
		return
	}
	if !e.buffering {
		return
	}
	if !e.canBuffer(e.status) {
		e.startPassthrough(e.status)
		if e.gz != nil {
			_ = e.gz.Close()
			e.gz.Reset(io.Discard)
			gzipWriterPool.Put(e.gz)
			e.gz = nil
		}
		return
	}
	sum := sha256.Sum256(e.buf.Bytes())
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	e.Header().Set("ETag", etag)
	if headerMatchesETag(e.req.Header.Get("If-None-Match"), etag) {
		e.Header().Del("Content-Length")
		e.Header().Del("Content-Encoding")
		e.ResponseWriter.WriteHeader(http.StatusNotModified)
		return
	}
	e.startPassthrough(e.status)
	if e.gz != nil {
		_ = e.gz.Close()
		e.gz.Reset(io.Discard)
		gzipWriterPool.Put(e.gz)
		e.gz = nil
	}
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.ResponseWriter
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	n, err := g.Writer.Write(b)
	if err != nil {
		return n, fmt.Errorf("gzip write: %w", err)
	}
	return n, nil
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (sr *statusRecorder) WriteHeader(code int) {
	sr.status = code
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Flush() {
	if fl, ok := sr.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (s *Server) rejectUnsafeCrossOrigin(r *http.Request) string {
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		return "cross-site request rejected"
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if strings.EqualFold(origin, "null") {
			return "cross-origin request rejected"
		}
		if u, err := url.Parse(origin); err != nil || u.Host == "" || !s.matchesRequestHost(u.Host, r) || !strings.EqualFold(u.Scheme, s.requestScheme(r)) {
			return "cross-origin request rejected"
		}
		return ""
	}
	if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		if u, err := url.Parse(ref); err != nil || u.Host == "" || !s.matchesRequestHost(u.Host, r) || !strings.EqualFold(u.Scheme, s.requestScheme(r)) {
			return "cross-origin request rejected"
		}
	}
	return ""
}

func (s *Server) isSetupRequired(ctx context.Context) bool {
	return s.setupPrompt && !s.backend.IsInitialSetupDone(ctx)
}

func (s *Server) enforceSetupAndAuth(w http.ResponseWriter, r *http.Request, needSetup bool) bool {
	p := r.URL.Path
	if p == "/healthz" || p == "/ping" || p == "/favicon.ico" || strings.HasPrefix(p, "/static/") {
		return true
	}
	if needSetup {
		if p == "/setup" {
			return true
		}
		redirectOrHTMX(w, r, "/setup", "setup required")
		return false
	}
	return true
}

func redirectOrHTMX(w http.ResponseWriter, r *http.Request, target, msg string) {
	if r.Header.Get("HX-Request") == "true" {
		w.Header().Set("HX-Redirect", target)
		http.Error(w, msg, http.StatusUnauthorized)
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func (s *Server) requireScannable(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, _ := s.rootsWritable(r.Context()); ok || s.hasReadableRoots(r.Context()) {
			next(w, r)
			return
		}
		_ = s.requireWritableRoots(w, r)
	}
}

func (s *Server) requireWritable(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireWritableRoots(w, r) {
			return
		}
		next(w, r)
	}
}

func (s *Server) requireWritableRoots(w http.ResponseWriter, r *http.Request) bool {
	ok, reason := s.rootsWritable(r.Context())
	if ok {
		return true
	}
	msg := "Library/staging roots are unconfigured or not writable"
	if reason != "" {
		msg += ": " + reason
	}
	msg += ". Configure writable roots at /settings?tab=roots."
	http.Error(w, msg, http.StatusConflict)
	return false
}

func firstForwardedValue(raw string) string {
	first, _, _ := strings.Cut(raw, ",")
	return strings.TrimSpace(first)
}

func (s *Server) requestScheme(r *http.Request) string {
	if s.isTrustedProxy(r.RemoteAddr) {
		if xfp := firstForwardedValue(r.Header.Get("X-Forwarded-Proto")); xfp != "" {
			return strings.ToLower(xfp)
		}
	}
	if r.TLS != nil {
		return "https"
	}
	return "http"
}

func (s *Server) matchesRequestHost(originHost string, r *http.Request) bool {
	originHost = strings.TrimSpace(originHost)
	if originHost == "" {
		return false
	}
	if strings.EqualFold(originHost, strings.TrimSpace(r.Host)) {
		return true
	}
	if s.isTrustedProxy(r.RemoteAddr) {
		if xfHost := firstForwardedValue(r.Header.Get("X-Forwarded-Host")); xfHost != "" {
			return strings.EqualFold(originHost, xfHost)
		}
	}
	return false
}

func isSafeRedirect(target string) bool {
	t := strings.TrimSpace(target)
	return strings.HasPrefix(t, "/") && !strings.HasPrefix(t, "//") && !strings.HasPrefix(t, "/\\")
}
