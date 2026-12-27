// Package ytdlp provides yt-dlp search, candidate scoring, and fallback audio
// acquisition for standalone recordings (kind = 'recording').
package ytdlp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

const (
	defaultBinary      = "yt-dlp"
	defaultSearchLimit = 5
	defaultTimeout     = 5 * time.Minute
	youtubeCooldown    = 15 * time.Minute
	maxConcurrentRuns  = 2
)

// Sentinel errors returned by the yt-dlp client.
var (
	// ErrRateLimited holds the ErrRateLimited value.
	ErrRateLimited       = errors.New("youtube is rate-limiting yt-dlp requests")
	ErrForbidden         = errors.New("youtube returned HTTP 403 forbidden")
	ErrBotCheck          = errors.New("youtube requires cookies authentication")
	ErrNoSelectableMatch = errors.New("no selectable yt-dlp match found")
	ErrInvalidBinary     = errors.New("invalid yt-dlp binary")

	rateLimitRe  = regexp.MustCompile(`rate-limited by YouTube|HTTP Error 429`)
	forbiddenRe  = regexp.MustCompile(`(?i)HTTP Error 403|403:? Forbidden`)
	botCheckRe   = regexp.MustCompile(`(?i)not a bot|Sign in to confirm`)
	retryAfterRe = regexp.MustCompile(`(?i)retry-after[:\s]+(\d+)`)
)

// QueryContext represents QueryContext data.
type QueryContext struct {
	TrackName     string
	ArtistName    string
	ArtistAliases []string
	ISRC          string
}

// SearchResult represents SearchResult data.
type SearchResult struct {
	ID          string   `json:"id"`
	URL         string   `json:"url"`
	WebpageURL  string   `json:"webpage_url"`
	Title       string   `json:"title"`
	Track       string   `json:"track"`
	Artist      string   `json:"artist"`
	Album       string   `json:"album"`
	Channel     string   `json:"channel"`
	Uploader    string   `json:"uploader"`
	Duration    float64  `json:"duration"`
	LiveStatus  string   `json:"live_status"`
	Description string   `json:"description"`
	Tags        []string `json:"tags"`
}

// EffectiveURL implements EffectiveURL.
func (r SearchResult) EffectiveURL() string {
	if strings.TrimSpace(r.WebpageURL) != "" {
		return strings.TrimSpace(r.WebpageURL)
	}
	if strings.HasPrefix(strings.TrimSpace(r.URL), "http") {
		return strings.TrimSpace(r.URL)
	}
	if strings.TrimSpace(r.ID) != "" {
		return "https://www.youtube.com/watch?v=" + strings.TrimSpace(r.ID)
	}
	return ""
}

// EffectiveArtist implements EffectiveArtist.
func (r SearchResult) EffectiveArtist() string {
	if strings.TrimSpace(r.Channel) != "" {
		return strings.TrimSpace(r.Channel)
	}
	return strings.TrimSpace(r.Uploader)
}

// DownloadOutcome represents DownloadOutcome data.
type DownloadOutcome struct {
	FilePath string
	Result   SearchResult
}

// Client represents Client data.
type Client struct {
	binary      string
	cookiesPath string
	audioFormat string
	timeout     time.Duration

	mu            sync.Mutex
	sem           chan struct{}
	limitedUntil  time.Time
	limitErr      error
	prefetchCache *PrefetchCache
}

// Option represents Option data.
type Option func(*Client)

// WithBinary performs WithBinary.
func WithBinary(bin string) Option {
	return func(c *Client) {
		if t := strings.TrimSpace(bin); t != "" {
			c.binary = t
		}
	}
}

// WithCookiesPath performs WithCookiesPath.
func WithCookiesPath(p string) Option {
	return func(c *Client) {
		c.cookiesPath = strings.TrimSpace(p)
	}
}

// WithAudioFormat performs WithAudioFormat.
func WithAudioFormat(ext string) Option {
	return func(c *Client) {
		if t := strings.TrimSpace(ext); t != "" {
			c.audioFormat = t
		}
	}
}

// WithTimeout performs WithTimeout.
func WithTimeout(d time.Duration) Option {
	return func(c *Client) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// ValidateBinaryPath validates a configured yt-dlp binary. It allows only the
// bare basename "yt-dlp" or an absolute path to a regular executable named
// "yt-dlp" outside any forbidden writable directories.
func ValidateBinaryPath(raw string, forbiddenDirs ...string) (string, error) {
	bin := strings.TrimSpace(raw)
	if bin == "" || bin == defaultBinary {
		return defaultBinary, nil
	}
	if !filepath.IsAbs(bin) {
		return "", fmt.Errorf("%w: must be %q or an absolute path", ErrInvalidBinary, defaultBinary)
	}
	cleaned := filepath.Clean(bin)
	if filepath.Base(cleaned) != defaultBinary {
		return "", fmt.Errorf("%w: binary name must be %q", ErrInvalidBinary, defaultBinary)
	}
	if isInsideAnyDir(cleaned, forbiddenDirs) {
		return "", fmt.Errorf("%w: path cannot be inside a writable library or upload directory", ErrInvalidBinary)
	}
	info, err := os.Stat(cleaned)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidBinary, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: must be a regular file", ErrInvalidBinary)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%w: file is not executable", ErrInvalidBinary)
	}
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", fmt.Errorf("%w: resolve symlinks: %w", ErrInvalidBinary, err)
	}
	if isInsideAnyDir(resolved, forbiddenDirs) {
		return "", fmt.Errorf("%w: symlink target cannot be inside a writable library or upload directory", ErrInvalidBinary)
	}
	return cleaned, nil
}

// ValidateCookiesPath validates that a configured yt-dlp cookies file path is an
// absolute regular file outside any forbidden writable or upload directories.
func ValidateCookiesPath(raw string, forbiddenDirs ...string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("yt-dlp cookies path must be absolute")
	}
	cleaned := filepath.Clean(p)
	if isInsideAnyDir(cleaned, forbiddenDirs) {
		return "", fmt.Errorf("yt-dlp cookies path cannot be inside a writable library or upload directory")
	}
	info, err := os.Stat(cleaned)
	if err != nil {
		return "", fmt.Errorf("yt-dlp cookies path: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("yt-dlp cookies path must be a regular file")
	}
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", fmt.Errorf("yt-dlp cookies path: resolve symlinks: %w", err)
	}
	if isInsideAnyDir(resolved, forbiddenDirs) {
		return "", fmt.Errorf("yt-dlp cookies symlink target cannot be inside a writable library or upload directory")
	}
	return cleaned, nil
}

func isInsideAnyDir(target string, dirs []string) bool {
	targetClean := filepath.Clean(target)
	for _, d := range dirs {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		dClean := filepath.Clean(d)
		if resolved, err := filepath.EvalSymlinks(dClean); err == nil {
			dClean = resolved
		}
		rel, err := filepath.Rel(dClean, targetClean)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)) {
			return true
		}
	}
	return false
}

// NewClient performs NewClient.
func NewClient(opts ...Option) *Client {
	c := &Client{
		binary:        defaultBinary,
		audioFormat:   "m4a",
		timeout:       defaultTimeout,
		prefetchCache: NewPrefetchCache(defaultPrefetchTTL, defaultPrefetchMaxEntries, defaultPrefetchCooldown, time.Now),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// BuildSearchQueries constructs primary ("Artist Title", "Artist Title official audio")
// and fallback ("Title Artist") queries, resolving Various Artists via ArtistAliases.
func BuildSearchQueries(qCtx QueryContext) (queries []string, fallbackQuery string) {
	track := strings.TrimSpace(qCtx.TrackName)
	if track == "" {
		return nil, ""
	}
	artist := strings.TrimSpace(qCtx.ArtistName)
	if matcher.IsVariousArtists(artist) {
		artist = ""
		for _, a := range qCtx.ArtistAliases {
			if t := strings.TrimSpace(a); t != "" && !matcher.IsVariousArtists(t) {
				artist = t
				break
			}
		}
	}
	if artist == "" {
		return []string{track}, ""
	}
	return []string{
		artist + " " + track,
		artist + " " + track + " official audio",
	}, track + " " + artist
}

// Search implements Search using full ytsearch metadata (--no-progress, no --flat-playlist).
func (c *Client) Search(ctx context.Context, query string, limit int) ([]SearchResult, error) {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	cacheKey := fmt.Sprintf("%s#limit=%d", q, limit)
	if c.prefetchCache != nil {
		if cached, ok := c.prefetchCache.Get(cacheKey); ok {
			return cached, nil
		}
	}
	args := []string{
		"--dump-json",
		"--no-progress",
		"--skip-download",
		"--no-warnings",
		"--",
		fmt.Sprintf("ytsearch%d:%s", limit, q),
	}
	stdout, err := c.run(ctx, args)
	if err != nil {
		return nil, err
	}

	var results []SearchResult
	scanner := bufio.NewScanner(bytes.NewReader(stdout))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var item SearchResult
		if err := json.Unmarshal(line, &item); err != nil {
			continue
		}
		switch item.LiveStatus {
		case "is_live", "is_upcoming", "was_live", "post_live":
			continue
		}
		results = append(results, item)
	}
	if err := scanner.Err(); err != nil {
		return results, fmt.Errorf("scan ytdlp output: %w", err)
	}
	domain.Debugf("ytdlp: search query=%q results=%d", q, len(results))
	if len(results) > 0 && c.prefetchCache != nil {
		c.prefetchCache.Set(cacheKey, results)
	}
	return results, nil
}

// Download retrieves audio into an isolated per-attempt temp directory inside outDir,
// cleans up any .part/.ytdl artifacts on failure, and atomically moves the final file into outDir.
func (c *Client) Download(ctx context.Context, videoURL, outDir string) (string, error) {
	u := strings.TrimSpace(videoURL)
	if u == "" {
		return "", fmt.Errorf("video URL is required")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", fmt.Errorf("create output dir: %w", err)
	}
	attemptDir, err := os.MkdirTemp(outDir, ".ytdlp-attempt-*")
	if err != nil {
		return "", fmt.Errorf("create ytdlp attempt dir: %w", err)
	}
	defer func() {
		_ = os.RemoveAll(attemptDir)
		cleanupStrayPartFiles(outDir)
	}()

	tpl := filepath.Join(attemptDir, "%(id)s.%(ext)s")
	args := []string{
		"-f", formatSelectorFor(c.audioFormat),
		"-x",
		"--audio-format", c.audioFormat,
		"--audio-quality", "0",
		"--embed-metadata",
		"--no-playlist",
		"--no-progress",
		"--no-warnings",
		"--print", "after_move:filepath",
		"-o", tpl,
		"--",
		u,
	}
	domain.Debugf("ytdlp: download start url=%s format=%s", u, c.audioFormat)
	stdout, err := c.run(ctx, args)
	if err != nil {
		domain.Debugf("ytdlp: download failed url=%s format=%s err=%v", u, c.audioFormat, err)
		return "", err
	}

	downloaded, err := resolveDownloadedAudio(stdout, attemptDir)
	if err != nil {
		return "", err
	}
	finalDst := filepath.Join(outDir, filepath.Base(downloaded))
	if filepath.Clean(downloaded) != filepath.Clean(finalDst) {
		if err := os.Rename(downloaded, finalDst); err != nil {
			return "", fmt.Errorf("move downloaded audio into staging dir: %w", err)
		}
	}
	domain.Debugf("ytdlp: downloaded url=%s file=%s", u, finalDst)
	return finalDst, nil
}

func resolveDownloadedAudio(stdout []byte, attemptDir string) (string, error) {
	lines := strings.Split(strings.TrimSpace(string(stdout)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		p := strings.TrimSpace(lines[i])
		if p == "" {
			continue
		}
		if st, statErr := os.Stat(p); statErr == nil && !st.IsDir() && st.Size() > 0 {
			return p, nil
		}
	}
	entries, readErr := os.ReadDir(attemptDir)
	if readErr != nil {
		return "", fmt.Errorf("yt-dlp completed but attempt dir unreadable: %w", readErr)
	}
	for _, e := range entries {
		if !e.IsDir() && matcher.IsAudioFile(e.Name()) {
			return filepath.Join(attemptDir, e.Name()), nil
		}
	}
	return "", fmt.Errorf("yt-dlp completed but no audio file found in %s", attemptDir)
}

func cleanupStrayPartFiles(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := strings.ToLower(ent.Name())
		if strings.HasSuffix(name, ".part") || strings.HasSuffix(name, ".ytdl") {
			_ = os.Remove(filepath.Join(dir, ent.Name()))
		}
	}
}

func formatSelectorFor(audioFormat string) string {
	switch strings.ToLower(strings.TrimSpace(audioFormat)) {
	case "m4a", "aac":
		return "bestaudio[ext=m4a]/bestaudio"
	case "mp3":
		return "bestaudio[ext=mp3]/bestaudio"
	default:
		return "bestaudio[ext=opus]/bestaudio"
	}
}

var ytdlpNegativeRe = regexp.MustCompile(`(?i)\b(cover|karaoke|instrumental|nightcore|8d\s+audio|slowed|reverb|remix|live|reaction|tutorial|guitar\s+lesson|piano\s+version|8-bit|chiptune|sped\s+up|bass\s+boosted)\b`)

func hasNegativeEvidence(req matcher.TrackRequest, r SearchResult) bool {
	if matcher.IsYouTubeNoiseTitle(r.Title, req.Title) {
		return true
	}
	reqContext := strings.ToLower(req.Title + " " + req.AlbumName)
	reqTokens := make(map[string]bool)
	for _, m := range ytdlpNegativeRe.FindAllStringSubmatch(reqContext, -1) {
		reqTokens[strings.ToLower(strings.Join(strings.Fields(m[1]), " "))] = true
	}
	for _, m := range ytdlpNegativeRe.FindAllStringSubmatch(r.Title, -1) {
		tok := strings.ToLower(strings.Join(strings.Fields(m[1]), " "))
		if !reqTokens[tok] {
			return true
		}
	}
	return false
}

func matchesISRC(isrc string, r SearchResult) bool {
	code := strings.ToUpper(strings.TrimSpace(isrc))
	if code == "" {
		return false
	}
	if strings.Contains(strings.ToUpper(r.Title), code) || strings.Contains(strings.ToUpper(r.Description), code) {
		return true
	}
	for _, t := range r.Tags {
		if strings.Contains(strings.ToUpper(t), code) {
			return true
		}
	}
	return false
}

// SelectBestCandidate performs SelectBestCandidate.
func SelectBestCandidate(req matcher.TrackRequest, results []SearchResult, policy matcher.Policy) (*SearchResult, matcher.DecisionResult) {
	if len(results) == 0 {
		return nil, matcher.DecisionResult{Decision: matcher.DecisionSkip, SelectedIndex: -1}
	}
	var filtered []SearchResult
	for _, r := range results {
		if hasNegativeEvidence(req, r) {
			continue
		}
		filtered = append(filtered, r)
	}
	if len(filtered) == 0 {
		return nil, matcher.DecisionResult{Decision: matcher.DecisionSkip, SelectedIndex: -1}
	}
	candidates := make([]matcher.Candidate, len(filtered))
	for i, r := range filtered {
		var artists []string
		if a := strings.TrimSpace(r.Artist); a != "" {
			artists = append(artists, a)
		}
		if a := r.EffectiveArtist(); a != "" && !domain.ContainsFold(artists, a) {
			artists = append(artists, a)
		}
		candidates[i] = matcher.Candidate{
			Title:      domain.FirstNonEmpty(strings.TrimSpace(r.Track), r.Title),
			Album:      strings.TrimSpace(r.Album),
			Artists:    artists,
			DurationMS: int(r.Duration * 1000),
		}
	}
	dec := matcher.DecideRecording(req, candidates, policy)
	if chosen, res, ok := matchCandidateByISRC(req, candidates, filtered, policy); ok {
		return chosen, res
	}
	if dec.Decision != matcher.DecisionSelectable || dec.SelectedIndex < 0 || dec.SelectedIndex >= len(filtered) {
		return nil, dec
	}
	chosen := filtered[dec.SelectedIndex]
	return &chosen, dec
}

func matchCandidateByISRC(req matcher.TrackRequest, candidates []matcher.Candidate, filtered []SearchResult, policy matcher.Policy) (*SearchResult, matcher.DecisionResult, bool) {
	if strings.TrimSpace(req.ISRC) == "" {
		return nil, matcher.DecisionResult{}, false
	}
	tolMS := policy.MaxDurationGapMS
	if tolMS <= 0 {
		tolMS = 10_000
	}
	for i := range filtered {
		if !matchesISRC(req.ISRC, filtered[i]) {
			continue
		}
		if req.DurationMS > 0 && candidates[i].DurationMS > 0 {
			diff := req.DurationMS - candidates[i].DurationMS
			if diff < 0 {
				diff = -diff
			}
			if diff > tolMS {
				continue
			}
		}
		if len(matcher.VariantContradictions(matcher.ExtractVariants(req.Title), matcher.ExtractVariants(filtered[i].Title))) > 0 {
			continue
		}
		chosen := filtered[i]
		return &chosen, matcher.DecisionResult{Decision: matcher.DecisionSelectable, SelectedIndex: i}, true
	}
	return nil, matcher.DecisionResult{}, false
}

// DownloadRecording implements DownloadRecording.
func (c *Client) DownloadRecording(ctx context.Context, req matcher.TrackRequest, qCtx QueryContext, outDir string) (DownloadOutcome, error) {
	queries, fallback := BuildSearchQueries(qCtx)
	if len(queries) == 0 {
		return DownloadOutcome{}, fmt.Errorf("no search queries for track %q", qCtx.TrackName)
	}
	if fallback != "" {
		queries = append(queries, fallback)
	}

	var allResults []SearchResult
	seenIDs := make(map[string]bool)
	triedURLs := make(map[string]bool)
	var lastDownloadErr error

	for _, q := range queries {
		res, err := c.Search(ctx, q, defaultSearchLimit)
		if err != nil {
			return DownloadOutcome{}, err
		}
		allResults = appendUniqueResults(allResults, seenIDs, res)
		outcome, dlErr := c.tryBestUntriedCandidates(ctx, req, allResults, triedURLs, outDir, &lastDownloadErr)
		if dlErr != nil {
			return DownloadOutcome{}, dlErr
		}
		if outcome != nil {
			return *outcome, nil
		}
	}

	if lastDownloadErr != nil {
		return DownloadOutcome{}, lastDownloadErr
	}
	return DownloadOutcome{}, ErrNoSelectableMatch
}

func appendUniqueResults(dst []SearchResult, seen map[string]bool, items []SearchResult) []SearchResult {
	for _, item := range items {
		key := item.ID
		if key == "" {
			key = item.EffectiveURL()
		}
		if key != "" && seen[key] {
			continue
		}
		if key != "" {
			seen[key] = true
		}
		dst = append(dst, item)
	}
	return dst
}

func (c *Client) tryBestUntriedCandidates(
	ctx context.Context,
	req matcher.TrackRequest,
	allResults []SearchResult,
	triedURLs map[string]bool,
	outDir string,
	lastErr *error,
) (*DownloadOutcome, error) {
	for {
		remaining := make([]SearchResult, 0, len(allResults))
		for _, item := range allResults {
			if u := item.EffectiveURL(); u != "" && !triedURLs[u] {
				remaining = append(remaining, item)
			}
		}
		chosen, _ := SelectBestCandidate(req, remaining, matcher.DefaultPolicy)
		if chosen == nil {
			return nil, nil
		}
		u := chosen.EffectiveURL()
		triedURLs[u] = true
		filePath, dlErr := c.Download(ctx, u, outDir)
		if dlErr == nil {
			return &DownloadOutcome{FilePath: filePath, Result: *chosen}, nil
		}
		if errors.Is(dlErr, ErrRateLimited) || errors.Is(dlErr, ErrForbidden) || errors.Is(dlErr, ErrBotCheck) {
			return nil, dlErr
		}
		*lastErr = dlErr
		domain.Debugf("ytdlp: candidate %s failed (%v); falling back to next candidate", u, dlErr)
	}
}

func (c *Client) checkLimited() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Now().Before(c.limitedUntil) {
		if c.limitErr != nil {
			return c.limitErr
		}
		return ErrRateLimited
	}
	return nil
}

func (c *Client) run(ctx context.Context, args []string) ([]byte, error) {
	if err := c.checkLimited(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.sem == nil {
		c.sem = make(chan struct{}, maxConcurrentRuns)
	}
	sem := c.sem
	c.mu.Unlock()

	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}

	if err := c.checkLimited(); err != nil {
		return nil, err
	}

	runCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	finalArgs := make([]string, 0, len(args)+6)
	finalArgs = append(finalArgs, "--socket-timeout", "10", "--retries", "2")
	if c.cookiesPath != "" {
		// Copy cookies to an isolated temp file so parallel yt-dlp runs don't race or fail on read-only mounts.
		raw, err := os.ReadFile(c.cookiesPath)
		if err != nil {
			return nil, fmt.Errorf("read cookies file: %w", err)
		}
		tmp, err := os.CreateTemp("", "music-daemon-cookies-*.txt")
		if err != nil {
			return nil, fmt.Errorf("create temp cookies: %w", err)
		}
		tmpPath := tmp.Name()
		_, writeErr := tmp.Write(raw)
		_ = tmp.Close()
		defer os.Remove(tmpPath)
		if writeErr != nil {
			return nil, fmt.Errorf("write temp cookies: %w", writeErr)
		}
		finalArgs = append(finalArgs, "--cookies", tmpPath)
	}
	finalArgs = append(finalArgs, args...)

	bin, err := ValidateBinaryPath(c.binary)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(runCtx, bin, finalArgs...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}
	cmd.WaitDelay = 5 * time.Second

	stdout := &limitedBuffer{limit: 4 << 20}
	stderr := &limitedBuffer{limit: 256 << 10}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Run(); err != nil {
		return nil, c.classifyRunError(err, stderr.String(), stdout.String())
	}
	return stdout.Bytes(), nil
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.limit > 0 && b.buf.Len() < b.limit {
		rem := b.limit - b.buf.Len()
		if len(p) <= rem {
			b.buf.Write(p)
		} else {
			b.buf.Write(p[:rem])
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) Bytes() []byte  { return b.buf.Bytes() }
func (b *limitedBuffer) String() string { return b.buf.String() }

func (c *Client) classifyRunError(err error, stderrStr, stdoutStr string) error {
	errText := strings.TrimSpace(stderrStr)
	if errText == "" {
		errText = strings.TrimSpace(stdoutStr)
	}
	cooldown := youtubeCooldown
	if m := retryAfterRe.FindStringSubmatch(errText); len(m) == 2 {
		if sec, convErr := strconv.Atoi(m[1]); convErr == nil && sec > 0 {
			if d := time.Duration(sec) * time.Second; d > cooldown {
				cooldown = d
			}
		}
	}
	switch {
	case rateLimitRe.MatchString(errText):
		c.setCooldown(cooldown, ErrRateLimited)
		return fmt.Errorf("%w: %s", ErrRateLimited, errText)
	case forbiddenRe.MatchString(errText):
		c.setCooldown(cooldown, ErrForbidden)
		return fmt.Errorf("%w: %s", ErrForbidden, errText)
	case botCheckRe.MatchString(errText):
		c.setCooldown(cooldown, ErrBotCheck)
		return fmt.Errorf("%w: %s", ErrBotCheck, errText)
	case errText != "":
		return fmt.Errorf("yt-dlp failed: %s", errText)
	default:
		return fmt.Errorf("yt-dlp failed: %w", err)
	}
}

func (c *Client) setCooldown(d time.Duration, err error) {
	c.mu.Lock()
	c.limitedUntil = time.Now().Add(d)
	c.limitErr = err
	c.mu.Unlock()
}
