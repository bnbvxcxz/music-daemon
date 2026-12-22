package web

import (
	"archive/zip"
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"image"
	"image/jpeg"
	_ "image/png" // Register PNG decoder for cover thumbnail generation.
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/sync/singleflight"
)

func (s *Server) readCoverSubmissionForTarget(r *http.Request, releaseMBID string, trackID int64) ([]byte, string, bool, error) {
	data, ext, embed, err := readCoverSubmission(r)
	if err == nil {
		return data, ext, embed, nil
	}
	embed = isFormChecked(r.FormValue("embed"))
	localName := strings.TrimSpace(r.FormValue("local_cover_file"))
	rawURL := strings.TrimSpace(r.FormValue("cover_url"))
	if localName == "" && strings.HasPrefix(rawURL, "/covers/local-file?") {
		if parsed, pErr := url.Parse(rawURL); pErr == nil {
			localName = strings.TrimSpace(parsed.Query().Get("name"))
		}
	}
	if localName != "" {
		return s.readLocalDirectoryCoverBytes(r, releaseMBID, trackID, localName, embed)
	}
	if !strings.HasPrefix(rawURL, "/covers/") {
		return nil, "", embed, err
	}
	var lp string
	var raw []byte
	var resolvedExt string
	if trackID > 0 {
		lp, raw, resolvedExt = s.backend.ResolveTrackCover(r.Context(), trackID)
	} else if domain.IsValidMBID(releaseMBID) {
		lp, raw, resolvedExt = s.backend.ResolveCover(r.Context(), releaseMBID)
	}
	if lp != "" && len(raw) == 0 {
		if fileBytes, rErr := os.ReadFile(lp); rErr == nil {
			raw = fileBytes
		}
	}
	if len(raw) > 0 {
		vExt, vErr := validateCoverImageBytes(raw, resolvedExt)
		return raw, vExt, embed, vErr
	}
	return nil, "", embed, err
}

func (s *Server) readLocalDirectoryCoverBytes(r *http.Request, releaseMBID string, trackID int64, name string, embed bool) ([]byte, string, bool, error) {
	lp, lErr := s.backend.ResolveLocalDirectoryImage(r.Context(), releaseMBID, trackID, name)
	if lErr != nil || lp == "" {
		return nil, "", embed, fmt.Errorf("local cover file unavailable")
	}
	fileBytes, rErr := os.ReadFile(lp)
	if rErr != nil {
		return nil, "", embed, fmt.Errorf("read local cover file: %w", rErr)
	}
	vExt, vErr := validateCoverImageBytes(fileBytes, filepath.Ext(lp))
	return fileBytes, vExt, embed, vErr
}

func readCoverSubmission(r *http.Request) ([]byte, string, bool, error) {
	ct := r.Header.Get("Content-Type")
	if !strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseForm(); err != nil {
			return nil, "", false, fmt.Errorf("invalid form")
		}
		embed := isFormChecked(r.FormValue("embed"))
		rawURL := strings.TrimSpace(r.FormValue("cover_url"))
		if rawURL == "" {
			return nil, "", embed, fmt.Errorf("cover_url is required")
		}
		data, ext, err := fetchCoverURL(r.Context(), rawURL)
		return data, ext, embed, err
	}
	if err := r.ParseMultipartForm(10 << 20); err != nil {
		return nil, "", false, fmt.Errorf("invalid multipart form")
	}
	embed := isFormChecked(r.FormValue("embed"))
	if f, hdr, err := r.FormFile("cover_file"); err == nil {
		defer f.Close()
		data, readErr := io.ReadAll(io.LimitReader(f, 10<<20))
		if readErr != nil {
			return nil, "", embed, fmt.Errorf("read cover upload: %w", readErr)
		}
		ext, vErr := validateCoverImageBytes(data, filepath.Ext(hdr.Filename))
		return data, ext, embed, vErr
	}
	if rawURL := strings.TrimSpace(r.FormValue("cover_url")); rawURL != "" {
		data, ext, err := fetchCoverURL(r.Context(), rawURL)
		return data, ext, embed, err
	}
	return nil, "", embed, fmt.Errorf("cover_file or cover_url is required")
}

func isFormChecked(v string) bool {
	return v == "1" || v == "true" || v == "on"
}

func validateCoverImageBytes(data []byte, fallbackExt string) (string, error) {
	if len(data) == 0 {
		return "", fmt.Errorf("empty cover image")
	}
	ct := http.DetectContentType(data)
	switch ct {
	case "image/jpeg":
		return ".jpg", nil
	case "image/png":
		return ".png", nil
	case "image/webp":
		return ".webp", nil
	case "image/gif":
		return ".gif", nil
	default:
		_ = fallbackExt
		return "", fmt.Errorf("unsupported cover image type %q (must be JPEG, PNG, WebP, or GIF)", ct)
	}
}

func isPrivateOrLocalHost(ctx context.Context, host string) bool {
	h := strings.TrimSpace(host)
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.TrimSuffix(strings.Trim(h, "[]"), ".")
	low := strings.ToLower(h)
	if h == "" || low == "localhost" || strings.HasSuffix(low, ".localhost") || strings.HasSuffix(low, ".local") || strings.HasSuffix(low, ".internal") {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return httpclient.IsBlockedIP(ip)
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, h)
	if err != nil {
		return false
	}
	for _, ip := range ips {
		if httpclient.IsBlockedIP(ip.IP) {
			return true
		}
	}
	return false
}

func fetchCoverURL(ctx context.Context, rawURL string) ([]byte, string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, "", fmt.Errorf("invalid cover URL")
	}
	if isPrivateOrLocalHost(ctx, parsed.Host) {
		return nil, "", fmt.Errorf("cover URL host is not allowed")
	}
	client := httpclient.NewSafeClient(5 * time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("build cover url request: %w", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("fetch cover url: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("cover fetch returned HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return nil, "", fmt.Errorf("read cover url body: %w", err)
	}
	ext, err := validateCoverImageBytes(data, "")
	if err != nil {
		return nil, "", err
	}
	return data, ext, nil
}

func (s *Server) handleServeCover(w http.ResponseWriter, r *http.Request) {
	if s.isLowDataMode(r.Context()) {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	mbid, ok := parseMBIDParam(w, r.PathValue("mbid"))
	if !ok {
		return
	}
	localPath, raw, _ := s.backend.ResolveCover(r.Context(), mbid)
	if localPath != "" {
		s.serveCoverFile(w, r, localPath)
		return
	}
	if len(raw) > 0 {
		s.serveRawCover(w, r, raw)
		return
	}
	var remoteRaw []byte
	var ct string
	if asyncFetcher, ok := s.backend.(interface {
		FetchRemoteCoverCachedAsync(context.Context, string) ([]byte, string)
	}); ok {
		remoteRaw, ct = asyncFetcher.FetchRemoteCoverCachedAsync(r.Context(), mbid)
	} else {
		remoteRaw, ct = s.backend.FetchRemoteCover(r.Context(), mbid)
	}
	if len(remoteRaw) > 0 {
		if ct != "" && !strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("size")), "thumb") {
			serveRawCoverBytesWithCT(w, r, remoteRaw, ct)
			return
		}
		s.serveRawCover(w, r, remoteRaw)
		return
	}
	http.NotFound(w, r)
}

func (s *Server) thumbsDir(ctx context.Context) string {
	if s == nil || s.backend == nil {
		return ""
	}
	if st, err := s.backend.GetSettings(ctx); err == nil {
		root := strings.TrimSpace(st.Directories.StagingRoot)
		if root != "" {
			return filepath.Join(filepath.Clean(root), ".thumbs")
		}
	}
	return ""
}

func (s *Server) serveCoverFile(w http.ResponseWriter, r *http.Request, localPath string) {
	serveCoverFileWithDiskCache(w, r, localPath, s.thumbsDir(r.Context()), s.guard)
}

func (s *Server) serveRawCover(w http.ResponseWriter, r *http.Request, raw []byte) {
	serveRawCoverBytesWithDiskCache(w, r, raw, s.thumbsDir(r.Context()), s.guard)
}

func serveCoverFileWithCache(w http.ResponseWriter, r *http.Request, localPath string) {
	serveCoverFileWithDiskCache(w, r, localPath, "", nil)
}

func tryWriteThumbToDisk(ctx context.Context, thumbsDir, thumbPath string, thumb []byte, guard *tagger.PathGuard) bool {
	if guard == nil {
		return false
	}
	if _, gErr := guard.AssertWritablePath(thumbPath); gErr != nil {
		return false
	}
	if os.MkdirAll(thumbsDir, 0o755) != nil || tagger.AtomicWriteFile(ctx, thumbPath, thumb, 0o644, guard) != nil {
		return false
	}
	pruneThumbDir(thumbsDir, 256<<20, 30*24*time.Hour)
	return true
}

func serveDiskThumbOrBuild(w http.ResponseWriter, r *http.Request, thumbsDir string, guard *tagger.PathGuard, hashKey, etag string, load func() ([]byte, error)) bool {
	if thumbsDir == "" {
		thumb := getOrBuildCoverThumb(etag, load)
		if len(thumb) == 0 {
			return false
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(thumb)
		return true
	}
	thumbPath := filepath.Join(thumbsDir, hashKey+".jpg")
	if info, err := os.Stat(thumbPath); err == nil && !info.IsDir() && info.Size() > 0 {
		w.Header().Set("Content-Type", "image/jpeg")
		http.ServeFile(w, r, thumbPath)
		return true
	}
	thumb := getOrBuildCoverThumb(etag, load)
	if len(thumb) == 0 {
		return false
	}
	w.Header().Set("Content-Type", "image/jpeg")
	_, _ = w.Write(thumb)
	bgCtx := context.WithoutCancel(r.Context())
	go func(ctx context.Context, dir, path string, data []byte, g *tagger.PathGuard) {
		tryWriteThumbToDisk(ctx, dir, path, data, g)
	}(bgCtx, thumbsDir, thumbPath, thumb, guard)
	return true
}

var lastThumbPruneUnix atomic.Int64

func pruneThumbDir(dir string, maxBytes int64, maxAge time.Duration) {
	now := time.Now().Unix()
	prev := lastThumbPruneUnix.Load()
	if prev != 0 && now-prev < 1800 {
		return
	}
	if !lastThumbPruneUnix.CompareAndSwap(prev, now) {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		path string
		size int64
		mod  time.Time
	}
	cutoff := time.Now().Add(-maxAge)
	var kept []item
	var total int64
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		full := filepath.Join(dir, ent.Name())
		if strings.Contains(ent.Name(), ".tmp") {
			_ = os.Remove(full)
			continue
		}
		info, err := ent.Info()
		if err != nil {
			continue
		}
		if maxAge > 0 && info.ModTime().Before(cutoff) {
			_ = os.Remove(full)
			continue
		}
		kept = append(kept, item{path: full, size: info.Size(), mod: info.ModTime()})
		total += info.Size()
	}
	if total <= maxBytes {
		return
	}
	sort.Slice(kept, func(i, j int) bool {
		return kept[i].mod.Before(kept[j].mod)
	})
	for _, it := range kept {
		if total <= maxBytes {
			break
		}
		if os.Remove(it.path) == nil {
			total -= it.size
		}
	}
}

func serveCoverFileWithDiskCache(w http.ResponseWriter, r *http.Request, localPath, thumbsDir string, guard *tagger.PathGuard) {
	wantThumb := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("size")), "thumb")
	if info, err := os.Stat(localPath); err == nil {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d:%v", localPath, info.Size(), info.ModTime().UnixNano(), wantThumb)))
		hashKey := hex.EncodeToString(sum[:8])
		etag := `"` + hashKey + `"`
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "public, max-age=604800, must-revalidate")
		if headerMatchesETag(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if wantThumb && serveDiskThumbOrBuild(w, r, thumbsDir, guard, hashKey, etag, func() ([]byte, error) { return os.ReadFile(localPath) }) {
			return
		}
	}
	http.ServeFile(w, r, localPath)
}

func serveRawCoverBytesWithDiskCache(w http.ResponseWriter, r *http.Request, raw []byte, thumbsDir string, guard *tagger.PathGuard) {
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("size")), "thumb") {
		sum := sha256.Sum256(raw)
		hashKey := hex.EncodeToString(sum[:8]) + "-thumb"
		etag := `"` + hashKey + `"`
		w.Header().Set("ETag", etag)
		w.Header().Set("Cache-Control", "public, max-age=604800, must-revalidate")
		if headerMatchesETag(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if serveDiskThumbOrBuild(w, r, thumbsDir, guard, hashKey, etag, func() ([]byte, error) { return raw, nil }) {
			return
		}
	}
	ct := http.DetectContentType(raw)
	if strings.HasPrefix(strings.TrimSpace(string(raw)), "<svg") {
		ct = "image/svg+xml; charset=utf-8"
	}
	serveRawCoverBytesWithCT(w, r, raw, ct)
}

func serveRawCoverBytesWithCT(w http.ResponseWriter, r *http.Request, raw []byte, ct string) {
	sum := sha256.Sum256(raw)
	etag := `"` + hex.EncodeToString(sum[:8]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, max-age=604800, must-revalidate")
	if headerMatchesETag(r.Header.Get("If-None-Match"), etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", ct)
	_, _ = w.Write(raw)
}

type thumbCacheEntry struct {
	key  string
	data []byte
}

var (
	coverThumbMu    sync.Mutex
	coverThumbMap   = make(map[string]*list.Element)
	coverThumbLRU   = list.New()
	coverThumbBytes int
	coverThumbSF    singleflight.Group
	coverResizeSem  = make(chan struct{}, max(4, runtime.NumCPU()))
	transcodeSem    = make(chan struct{}, max(1, min(4, runtime.NumCPU())))
)

func getOrBuildCoverThumb(key string, load func() ([]byte, error)) []byte {
	coverThumbMu.Lock()
	if el, ok := coverThumbMap[key]; ok {
		coverThumbLRU.MoveToFront(el)
		data := el.Value.(*thumbCacheEntry).data
		coverThumbMu.Unlock()
		return data
	}
	coverThumbMu.Unlock()

	v, _, _ := coverThumbSF.Do(key, func() (any, error) {
		coverThumbMu.Lock()
		if el, ok := coverThumbMap[key]; ok {
			coverThumbLRU.MoveToFront(el)
			data := el.Value.(*thumbCacheEntry).data
			coverThumbMu.Unlock()
			return data, nil
		}
		coverThumbMu.Unlock()

		coverResizeSem <- struct{}{}
		defer func() { <-coverResizeSem }()

		raw, err := load()
		if err != nil || len(raw) == 0 {
			return []byte(nil), nil
		}
		img, _, err := image.Decode(bytes.NewReader(raw))
		if err != nil {
			return []byte(nil), nil
		}
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		const maxDim = 300
		if w <= maxDim && h <= maxDim {
			return []byte(nil), nil
		}
		nw, nh := maxDim, max(1, h*maxDim/w)
		if h > w {
			nh, nw = maxDim, max(1, w*maxDim/h)
		}
		dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
		xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, b, xdraw.Over, nil)
		var out bytes.Buffer
		if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 82}); err != nil || out.Len() == 0 {
			return []byte(nil), nil
		}
		thumb := out.Bytes()

		coverThumbMu.Lock()
		const maxCacheBytes = 16 << 20
		if existing, ok := coverThumbMap[key]; ok {
			coverThumbLRU.MoveToFront(existing)
			old := existing.Value.(*thumbCacheEntry)
			coverThumbBytes += len(thumb) - len(old.data)
			old.data = thumb
		} else {
			el := coverThumbLRU.PushFront(&thumbCacheEntry{key: key, data: thumb})
			coverThumbMap[key] = el
			coverThumbBytes += len(thumb)
		}
		for coverThumbBytes > maxCacheBytes && coverThumbLRU.Len() > 0 {
			back := coverThumbLRU.Back()
			if back == nil {
				break
			}
			ent := back.Value.(*thumbCacheEntry)
			coverThumbBytes -= len(ent.data)
			delete(coverThumbMap, ent.key)
			coverThumbLRU.Remove(back)
		}
		coverThumbMu.Unlock()
		return thumb, nil
	})
	thumb, _ := v.([]byte)
	return thumb
}

func (s *Server) handleServeTrackCover(w http.ResponseWriter, r *http.Request) {
	if s.isLowDataMode(r.Context()) {
		w.Header().Set("Cache-Control", "no-store")
		http.NotFound(w, r)
		return
	}
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	localPath, raw, _ := s.backend.ResolveTrackCover(r.Context(), id)
	if localPath != "" {
		s.serveCoverFile(w, r, localPath)
		return
	}
	if len(raw) > 0 {
		s.serveRawCover(w, r, raw)
		return
	}
	http.NotFound(w, r)
}

func (s *Server) renderAuthPage(w http.ResponseWriter, name string, status int, data map[string]any) {
	t := s.authTmpls[name]
	if t == nil {
		http.Error(w, "auth template not found", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_ = t.ExecuteTemplate(w, "auth_layout", data)
}

func (s *Server) handleLoginPage(w http.ResponseWriter, r *http.Request) {
	if s.auth != nil && s.auth.Enabled() && !s.auth.IsSetupComplete() {
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
		return
	}
	if s.auth != nil && s.auth.IsAuthenticated(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.renderAuthPage(w, "login", http.StatusOK, map[string]any{"Title": "Sign In"})
}

func (s *Server) handleLoginSubmit(w http.ResponseWriter, r *http.Request) {
	if s.auth == nil || !s.auth.Enabled() {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if !s.auth.AllowLoginAttempt(s.clientIP(r), time.Now()) {
		s.renderAuthPage(w, "login", http.StatusTooManyRequests, map[string]any{
			"Title": "Sign In",
			"Error": "Too many login attempts. Try again in a minute.",
		})
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderAuthPage(w, "login", http.StatusBadRequest, map[string]any{"Title": "Sign In", "Error": "Invalid form"})
		return
	}
	user := strings.TrimSpace(r.FormValue("username"))
	pass := r.FormValue("password")
	role := "admin"
	validCred := s.auth.VerifyCredentials(user, pass)
	if !validCred {
		var matchedRole string
		matchedRole, validCred = s.backend.VerifyUserPassword(r.Context(), user, pass)
		if validCred {
			role = matchedRole
		}
	}
	if !validCred {
		s.renderAuthPage(w, "login", http.StatusUnauthorized, map[string]any{
			"Title":    "Sign In",
			"Username": user,
			"Error":    "Invalid username or password.",
		})
		return
	}
	if err := s.auth.issueSessionCookieForUser(w, r, user, role, s.isTrustedProxy(r.RemoteAddr)); err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if s.auth != nil {
		s.auth.ClearSessionCookie(w)
	}
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) setupDirsData(r *http.Request) DirectoryConfig {
	st, _ := s.backend.GetSettings(r.Context())
	return st.Directories
}

func (s *Server) handleSetupPage(w http.ResponseWriter, r *http.Request) {
	authEnabled := s.auth != nil && s.auth.Enabled()
	if (authEnabled && s.auth.IsSetupComplete()) || (!authEnabled && s.backend.IsInitialSetupDone(r.Context())) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.renderAuthPage(w, "setup", http.StatusOK, map[string]any{
		"Title":       "Initial Setup",
		"AuthEnabled": authEnabled,
		"Directories": s.setupDirsData(r),
		"PathRules":   tagger.DefaultPathRulesConfig(),
	})
}

func (s *Server) handleSetupSubmit(w http.ResponseWriter, r *http.Request) {
	authEnabled := s.auth != nil && s.auth.Enabled()
	if (authEnabled && s.auth.IsSetupComplete()) || (!authEnabled && s.backend.IsInitialSetupDone(r.Context())) {
		http.Error(w, "setup already completed", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		s.renderAuthPage(w, "setup", http.StatusBadRequest, map[string]any{
			"Title":       "Initial Setup",
			"AuthEnabled": authEnabled,
			"Directories": s.setupDirsData(r),
			"PathRules":   tagger.DefaultPathRulesConfig(),
			"Error":       "Invalid form submission.",
		})
		return
	}
	var roRoots []string
	for _, raw := range strings.Split(r.FormValue("read_only_roots"), ",") {
		if t := strings.TrimSpace(raw); t != "" {
			roRoots = append(roRoots, t)
		}
	}
	dirCfg := DirectoryConfig{
		MusicRoot:     strings.TrimSpace(r.FormValue("music_root")),
		StagingRoot:   strings.TrimSpace(r.FormValue("staging_root")),
		ReadOnlyRoots: roRoots,
	}
	if err := validateDirectoryConfig(dirCfg); err != nil {
		s.renderAuthPage(w, "setup", http.StatusBadRequest, map[string]any{
			"Title":       "Initial Setup",
			"AuthEnabled": authEnabled,
			"Username":    r.FormValue("username"),
			"Directories": dirCfg,
			"PathRules":   tagger.DefaultPathRulesConfig(),
			"Error":       err.Error(),
		})
		return
	}
	s.invalidateRootsCache()
	if authEnabled {
		user := r.FormValue("username")
		pass := r.FormValue("password")
		confirm := r.FormValue("confirm_password")
		if pass != confirm {
			s.renderAuthPage(w, "setup", http.StatusBadRequest, map[string]any{
				"Title":       "Initial Setup",
				"AuthEnabled": authEnabled,
				"Username":    user,
				"Directories": s.setupDirsData(r),
				"PathRules":   tagger.DefaultPathRulesConfig(),
				"Error":       "Passwords do not match.",
			})
			return
		}
		rec, err := s.auth.CompleteSetup(user, pass)
		if err != nil {
			s.renderAuthPage(w, "setup", http.StatusBadRequest, map[string]any{
				"Title":       "Initial Setup",
				"AuthEnabled": authEnabled,
				"Username":    user,
				"Directories": s.setupDirsData(r),
				"PathRules":   tagger.DefaultPathRulesConfig(),
				"Error":       err.Error(),
			})
			return
		}
		if err := s.backend.SaveAuth(r.Context(), rec); err != nil {
			writeUserError(w, http.StatusInternalServerError, err)
			return
		}
	}

	if err := s.backend.SaveDirectoryConfig(r.Context(), dirCfg); err != nil {
		s.renderAuthPage(w, "setup", http.StatusBadRequest, map[string]any{
			"Title":       "Initial Setup",
			"AuthEnabled": authEnabled,
			"Username":    r.FormValue("username"),
			"Directories": dirCfg,
			"PathRules":   tagger.DefaultPathRulesConfig(),
			"Error":       err.Error(),
		})
		return
	}
	s.invalidateRootsCache()

	rules := tagger.DefaultPathRulesConfig()
	if st := strings.TrimSpace(r.FormValue("standard_template")); st != "" {
		rules.StandardTemplate = st
	}
	if ct := strings.TrimSpace(r.FormValue("compilation_template")); ct != "" {
		rules.CompilationTemplate = ct
	}
	defRule := parseMonitoringRuleFromForm(r)
	_ = s.backend.SavePathRules(r.Context(), rules, defRule)

	sleepCfg := worker.DefaultSleepConfig()
	sleepCfg.Enabled = r.FormValue("sleep_enabled") == "1" || r.FormValue("sleep_enabled") == "on"
	hygCfg := worker.DefaultHygieneConfig()
	hygCfg.EnableReplayGain = r.FormValue("enable_replaygain") == "1" || r.FormValue("enable_replaygain") == "on"
	var countries, media []string
	for _, c := range strings.Split(r.FormValue("preferred_countries"), ",") {
		if t := strings.TrimSpace(c); t != "" {
			countries = append(countries, t)
		}
	}
	for _, m := range strings.Split(r.FormValue("preferred_media"), ",") {
		if t := strings.TrimSpace(m); t != "" {
			media = append(media, t)
		}
	}
	_ = s.backend.SaveExtendedSettings(r.Context(), sleepCfg, hygCfg, worker.ReleasePreferences{
		PreferredCountries: countries,
		PreferredMedia:     media,
	})
	_ = s.backend.MarkInitialSetupDone(r.Context())

	if authEnabled {
		if err := s.auth.IssueSessionCookie(w, r); err != nil {
			writeUserError(w, http.StatusInternalServerError, err)
			return
		}
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleDownloadTrack(w http.ResponseWriter, r *http.Request) {
	s.serveTrackAudio(w, r, true)
}

func (s *Server) handleStreamTrack(w http.ResponseWriter, r *http.Request) {
	download := r.URL.Query().Get("download") == "1"
	s.serveTrackAudio(w, r, download)
}

func (s *Server) sendTrackDownload(w http.ResponseWriter, r *http.Request, localPath string) {
	resolved := localPath
	if s.guard != nil {
		var gErr error
		resolved, gErr = s.guard.AssertReadablePath(localPath)
		if gErr != nil {
			http.Error(w, "track path unavailable", http.StatusNotFound)
			return
		}
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filepath.Base(resolved)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeFile(w, r, resolved)
}

func (s *Server) serveTrackAudio(w http.ResponseWriter, r *http.Request, download bool) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	localPath, dc, title, err := s.backend.TrackStreamPath(r.Context(), id)
	if localPath != "" && download {
		s.sendTrackDownload(w, r, localPath)
		return
	}
	if localPath != "" {
		if s.activeStreams.Add(1) == 1 {
			s.backend.SetNowPlaying(true)
		}
		defer func() {
			if s.activeStreams.Add(-1) == 0 {
				s.backend.SetNowPlaying(false)
			}
		}()
		serveAudioFile(w, r, localPath)
		return
	}
	if !download && proxySubsonicTrackStream(w, r, dc, title) {
		return
	}
	if err != nil {
		writeUserError(w, http.StatusNotFound, err)
		return
	}
	http.Error(w, "track audio unavailable", http.StatusNotFound)
}

func proxySubsonicTrackStream(w http.ResponseWriter, r *http.Request, dc DownloaderConfig, title string) bool {
	if strings.TrimSpace(dc.SubsonicURL) == "" || strings.TrimSpace(title) == "" {
		return false
	}
	sc := subsonic.NewClient(dc.SubsonicURL, dc.SubsonicUser, dc.SubsonicPass)
	songs, err := sc.Search3(r.Context(), title, 1)
	if err != nil || len(songs) == 0 {
		return false
	}
	streamURL, err := sc.BuildStreamURL(songs[0].ID)
	if err != nil {
		return false
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, streamURL, nil)
	if err != nil {
		return false
	}
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}
	sResp, err := httpclient.NewClient(30 * time.Second).Do(req)
	if err != nil {
		return false
	}
	defer sResp.Body.Close()
	for _, hdr := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := sResp.Header.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	if sResp.StatusCode >= 200 && sResp.StatusCode < 400 {
		w.WriteHeader(sResp.StatusCode)
	}
	_, _ = io.Copy(w, sResp.Body)
	return true
}

func (s *Server) handleStreamQuarantine(w http.ResponseWriter, r *http.Request) {
	resolved, err := s.backend.QuarantineStreamPath(r.URL.Query().Get("path"))
	if err != nil {
		handlePathGuardError(w, err, true)
		return
	}
	serveAudioFile(w, r, resolved)
}

func (s *Server) handleDownloadAlbumZIP(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimSpace(r.URL.Query().Get("album_id"))
	if rawID == "" {
		rawID = strings.TrimSpace(r.URL.Query().Get("id"))
	}
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "invalid album_id", http.StatusBadRequest)
		return
	}
	detail, err := s.backend.GetLocalAlbumDetail(r.Context(), id)
	if err != nil {
		writeUserError(w, http.StatusNotFound, err)
		return
	}
	type zipAudioEntry struct {
		resolved string
		info     os.FileInfo
		disc     int
	}
	seenPaths := make(map[string]bool)
	var files []zipAudioEntry
	for _, tr := range detail.Tracks {
		p := strings.TrimSpace(tr.Path)
		if p == "" || !matcher.IsAudioFile(p) {
			continue
		}
		resolved := p
		if s.guard != nil {
			var gErr error
			resolved, gErr = s.guard.AssertReadablePath(p)
			if gErr != nil {
				continue
			}
		}
		if seenPaths[resolved] {
			continue
		}
		st, sErr := os.Stat(resolved)
		if sErr != nil || st.IsDir() {
			continue
		}
		seenPaths[resolved] = true
		files = append(files, zipAudioEntry{resolved: resolved, info: st, disc: tr.DiscNumber})
	}
	if len(files) == 0 {
		http.Error(w, "no local audio files available for album", http.StatusNotFound)
		return
	}

	filename := sanitizeZIPFilename(detail.Release.ArtistCredit, detail.Release.Title, id)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("X-Content-Type-Options", "nosniff")

	zw := zip.NewWriter(w)
	usedNames := make(map[string]int)
	for _, f := range files {
		base := filepath.Base(f.resolved)
		entryName := base
		if detail.TotalDiscs > 1 && f.disc > 0 {
			entryName = fmt.Sprintf("Disc %d/%s", f.disc, base)
		}
		if count := usedNames[entryName]; count > 0 {
			ext := filepath.Ext(entryName)
			stem := strings.TrimSuffix(entryName, ext)
			entryName = fmt.Sprintf("%s (%d)%s", stem, count+1, ext)
		}
		usedNames[entryName]++

		fh, hErr := zip.FileInfoHeader(f.info)
		if hErr != nil {
			continue
		}
		fh.Name = entryName
		fh.Method = zip.Store
		ew, wErr := zw.CreateHeader(fh)
		if wErr != nil {
			break
		}
		in, oErr := os.Open(f.resolved)
		if oErr != nil {
			continue
		}
		_, cErr := io.Copy(ew, in)
		_ = in.Close()
		if cErr != nil {
			break
		}
	}
	_ = zw.Close()
}

func sanitizeZIPFilename(artist, album string, id int64) string {
	parts := make([]string, 0, 2)
	if a := strings.TrimSpace(artist); a != "" {
		parts = append(parts, a)
	}
	if t := strings.TrimSpace(album); t != "" {
		parts = append(parts, t)
	}
	raw := strings.Join(parts, " - ")
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r < 0x20 || r == 0x7f:
			continue
		case r == '/' || r == '\\' || r == ':' || r == '*' || r == '?' || r == '"' || r == '<' || r == '>' || r == '|':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	clean := strings.TrimSpace(strings.Trim(b.String(), "."))
	if clean == "" {
		clean = fmt.Sprintf("album-%d", id)
	}
	if len(clean) > 120 {
		clean = strings.TrimSpace(clean[:120])
	}
	return clean + ".zip"
}

func needsBrowserTranscode(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".alac", ".ape", ".wv", ".wma", ".dsf", ".dff":
		return true
	default:
		return false
	}
}

func serveAudioFile(w http.ResponseWriter, r *http.Request, path string) {
	if !needsBrowserTranscode(path) && r.URL.Query().Get("transcode") != "1" {
		f, err := os.Open(path)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || info.IsDir() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Accept-Ranges", "bytes")
		http.ServeContent(w, r, filepath.Base(path), info.ModTime(), f)
		return
	}
	ffmpegBin, err := exec.LookPath("ffmpeg")
	if err != nil {
		http.ServeFile(w, r, path)
		return
	}
	select {
	case transcodeSem <- struct{}{}:
		defer func() { <-transcodeSem }()
	case <-r.Context().Done():
		return
	}
	ffArgs := []string{"-v", "error", "-threads", "2"}
	if rawSS := strings.TrimSpace(r.URL.Query().Get("ss")); rawSS != "" {
		if ssSec, sErr := strconv.ParseFloat(rawSS, 64); sErr == nil && ssSec > 0 && ssSec < 86400 {
			ffArgs = append(ffArgs, "-ss", strconv.FormatFloat(ssSec, 'f', 3, 64))
		}
	}
	ffArgs = append(ffArgs, "-i", path, "-vn",
		"-c:a", "libopus", "-b:a", "192k", "-flush_packets", "1", "-f", "ogg", "pipe:1",
	)
	cmd := exec.CommandContext(r.Context(), ffmpegBin, ffArgs...)
	cmd.WaitDelay = 2 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		http.ServeFile(w, r, path)
		return
	}
	if err := cmd.Start(); err != nil {
		http.ServeFile(w, r, path)
		return
	}
	reap := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
	}
	buf := make([]byte, 512)
	n, readErr := io.ReadAtLeast(stdout, buf, 1)
	if n == 0 || (readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF) {
		reap()
		http.Error(w, "audio transcode produced no output", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "audio/ogg")
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("X-Transcoded", "1")
	w.Header().Set("Cache-Control", "no-store")
	if _, writeErr := w.Write(buf[:n]); writeErr != nil {
		reap()
		return
	}
	_ = http.NewResponseController(w).Flush()
	if _, copyErr := io.Copy(w, stdout); copyErr != nil {
		reap()
		return
	}
	_ = cmd.Wait()
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	role := strings.TrimSpace(r.FormValue("role"))
	if err := s.backend.CreateUser(r.Context(), username, password, role); err != nil {
		http.Redirect(w, r, "/settings?tab=backup&err="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings?tab=backup&msg="+url.QueryEscape("User "+username+" created"), http.StatusSeeOther)
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id, okID := parsePathID(w, r, "id")
	if !okID {
		return
	}
	if err := s.backend.DeleteUser(r.Context(), id); err != nil {
		http.Redirect(w, r, "/settings?tab=backup&err="+url.QueryEscape(err.Error()), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, "/settings?tab=backup&msg="+url.QueryEscape("User deleted"), http.StatusSeeOther)
}

func (s *Server) handleTrackSpectrogram(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	png, err := s.backend.TrackSpectrogramPNG(r.Context(), id)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "corrupt or unreadable audio input") {
			http.Error(w, FormatUserError(err), http.StatusUnprocessableEntity)
			return
		}
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(png)
}

func (s *Server) handleTrackTranscodeCheck(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(w, r, "id")
	if !ok {
		return
	}
	res, err := s.backend.CheckTrackTranscode(r.Context(), id)
	if err != nil {
		writeUserError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	cls := "badge-ok"
	if res.Status == "suspect_transcode" {
		cls = "badge-warn"
	}
	if res.Status == "unknown" {
		_, _ = fmt.Fprintf(w, `<div class="actions" style="flex-direction:column;align-items:flex-start;"><div><span class="badge badge-err">%s</span> %s</div></div>`,
			html.EscapeString(res.Status), html.EscapeString(res.Note))
		return
	}
	_, _ = fmt.Fprintf(w, `<div class="actions" style="flex-direction:column;align-items:flex-start;"><div><span class="badge %s">%s</span> %s</div><img src="/tracks/%d/spectrogram.png" alt="Spectrogram" style="max-width:100%%;border-radius:var(--radius);border:1px solid var(--border);margin-top:0.35rem;"></div>`,
		cls, html.EscapeString(res.Status), html.EscapeString(res.Note), id)
}
