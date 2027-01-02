// Package subsonic implements an OpenSubsonic REST client and debounced
// trailing-timer scanner trigger for Navidrome/Gonic rescan notifications.
package subsonic

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

const (
	defaultAPIVersion       = "1.16.1"
	defaultClientName       = "music-daemon"
	defaultTimeout          = 10 * time.Second
	defaultDebounceDelay    = 10 * time.Second
	scanUnsupportedCooldown = 24 * time.Hour
)

// ScanStatus represents ScanStatus data.
type ScanStatus struct {
	Scanning    bool   `json:"scanning"`
	Count       int64  `json:"count"`
	FolderCount int64  `json:"folderCount"`
	LastScan    string `json:"lastScan"`
}

// Search3Artist represents Search3Artist data.
type Search3Artist struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	AlbumCount int    `json:"albumCount"`
}

// Search3Album represents Search3Album data.
type Search3Album struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Artist    string `json:"artist"`
	ArtistID  string `json:"artistId"`
	SongCount int    `json:"songCount"`
}

// AlbumList2Album holds album metadata and play count returned by getAlbumList2.
type AlbumList2Album struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Artist    string `json:"artist"`
	SongCount int    `json:"songCount"`
	PlayCount int64  `json:"playCount"`
}

// Search3AllResult represents Search3AllResult data.
type Search3AllResult struct {
	Artists []Search3Artist
	Albums  []Search3Album
	Songs   []Search3Song
}

// Starred2Result represents Starred2Result data.
type Starred2Result struct {
	Artists []Search3Artist
	Albums  []Search3Album
	Songs   []Search3Song
}

// Search3Song represents Search3Song data.
type Search3Song struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Artist   string `json:"artist"`
	Album    string `json:"album"`
	Track    int    `json:"track"`
	Duration int    `json:"duration"`
	Path     string `json:"path"`
}

// ErrScanUnsupported indicates the OpenSubsonic server explicitly rejects startScan.
var ErrScanUnsupported = errors.New("subsonic startScan unsupported by server")

// Client represents Client data.
type Client struct {
	baseURL              string
	username             string
	password             string
	clientName           string
	apiVersion           string
	httpClient           *http.Client
	scanUnsupportedUntil atomic.Int64
}

// Option represents Option data.
type Option func(*Client)

// WithHTTPClient performs WithHTTPClient.
func WithHTTPClient(hc *http.Client) Option {
	return func(c *Client) {
		if hc != nil {
			c.httpClient = hc
		}
	}
}

// WithClientName performs WithClientName.
func WithClientName(name string) Option {
	return func(c *Client) {
		if t := strings.TrimSpace(name); t != "" {
			c.clientName = t
		}
	}
}

// NewClient performs NewClient.
func NewClient(baseURL, username, password string, opts ...Option) *Client {
	c := &Client{
		baseURL:    httpclient.NormalizeBaseURL(baseURL),
		username:   strings.TrimSpace(username),
		password:   password,
		clientName: defaultClientName,
		apiVersion: defaultAPIVersion,
		httpClient: httpclient.NewClient(defaultTimeout),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// Ping implements Ping.
func (c *Client) Ping(ctx context.Context) error {
	return c.call(ctx, "ping", nil)
}

// IsScanUnsupported reports whether the server is currently in a cooldown after reporting startScan as unsupported.
func (c *Client) IsScanUnsupported() bool {
	if c == nil {
		return false
	}
	until := c.scanUnsupportedUntil.Load()
	return until > 0 && time.Now().UnixNano() < until
}

// StartScan implements StartScan.
func (c *Client) StartScan(ctx context.Context) (ScanStatus, error) {
	if c.IsScanUnsupported() {
		return ScanStatus{}, ErrScanUnsupported
	}
	var env struct {
		ScanStatus ScanStatus `json:"scanStatus"`
	}
	if err := c.call(ctx, "startScan", &env); err != nil {
		var se *httpclient.HTTPStatusError
		var apiErr *apiError
		unsupported := false
		switch {
		case errors.As(err, &se) && (se.StatusCode == http.StatusNotFound || se.StatusCode == http.StatusNotImplemented):
			unsupported = true
		case errors.As(err, &apiErr) && (apiErr.Code == 0 || apiErr.Code == 30):
			lower := strings.ToLower(apiErr.Message)
			unsupported = strings.Contains(lower, "unsupported") || strings.Contains(lower, "not implemented")
		default:
			lower := strings.ToLower(err.Error())
			unsupported = strings.Contains(lower, "unsupported request") || (strings.Contains(lower, "unsupported") && strings.Contains(lower, "startscan"))
		}
		if unsupported {
			c.scanUnsupportedUntil.Store(time.Now().Add(scanUnsupportedCooldown).UnixNano())
			domain.Debugf("subsonic startScan unsupported by server; cooling down for %s (%v)", scanUnsupportedCooldown, err)
			return ScanStatus{}, ErrScanUnsupported
		}
		return ScanStatus{}, err
	}
	c.scanUnsupportedUntil.Store(0)
	domain.Debugf("subsonic: startScan ok scanning=%t count=%d", env.ScanStatus.Scanning, env.ScanStatus.Count)
	return env.ScanStatus, nil
}

// GetScanStatus implements GetScanStatus.
func (c *Client) GetScanStatus(ctx context.Context) (ScanStatus, error) {
	var env struct {
		ScanStatus ScanStatus `json:"scanStatus"`
	}
	if err := c.call(ctx, "getScanStatus", &env); err != nil {
		return ScanStatus{}, err
	}
	return env.ScanStatus, nil
}

// GetAlbumList2 fetches a page of albums from the OpenSubsonic getAlbumList2 endpoint.
func (c *Client) GetAlbumList2(ctx context.Context, listType string, size, offset int) ([]AlbumList2Album, error) {
	if strings.TrimSpace(listType) == "" {
		listType = "alphabeticalByName"
	}
	if size <= 0 || size > 500 {
		size = 500
	}
	if offset < 0 {
		offset = 0
	}
	extra := url.Values{
		"type":   {listType},
		"size":   {strconv.Itoa(size)},
		"offset": {strconv.Itoa(offset)},
	}
	var env struct {
		AlbumList2 struct {
			Album []AlbumList2Album `json:"album"`
		} `json:"albumList2"`
	}
	if err := c.callWithParams(ctx, "getAlbumList2", extra, &env); err != nil {
		return nil, err
	}
	return env.AlbumList2.Album, nil
}

// GetAlbumPlayCounts returns a map of normalized "artist||album" keys to Subsonic play counts.
// It paginates alphabeticalByName up to maxAlbums so 0-play albums are accurately represented.
func (c *Client) GetAlbumPlayCounts(ctx context.Context, maxAlbums int) (map[string]int64, error) {
	if maxAlbums <= 0 {
		maxAlbums = 10000
	}
	const pageSize = 500
	out := make(map[string]int64)
	for offset := 0; offset < maxAlbums; offset += pageSize {
		albums, err := c.GetAlbumList2(ctx, "alphabeticalByName", pageSize, offset)
		if err != nil {
			return nil, err
		}
		for _, a := range albums {
			key := strings.ToLower(strings.TrimSpace(a.Artist)) + "||" + strings.ToLower(strings.TrimSpace(a.Name))
			if key == "||" {
				continue
			}
			if prev, ok := out[key]; !ok || a.PlayCount > prev {
				out[key] = a.PlayCount
			}
		}
		if len(albums) < pageSize {
			break
		}
	}
	return out, nil
}

// GetStarred2 implements GetStarred2.
func (c *Client) GetStarred2(ctx context.Context) (Starred2Result, error) {
	var env struct {
		Starred2 struct {
			Artist []Search3Artist `json:"artist"`
			Album  []Search3Album  `json:"album"`
			Song   []Search3Song   `json:"song"`
		} `json:"starred2"`
	}
	if err := c.call(ctx, "getStarred2", &env); err != nil {
		return Starred2Result{}, err
	}
	return Starred2Result{
		Artists: env.Starred2.Artist,
		Albums:  env.Starred2.Album,
		Songs:   env.Starred2.Song,
	}, nil
}

// Search3All implements Search3All.
func (c *Client) Search3All(ctx context.Context, query string, artistCount, albumCount, songCount int) (Search3AllResult, error) {
	extra := url.Values{
		"query":       {strings.TrimSpace(query)},
		"artistCount": {strconv.Itoa(artistCount)},
		"albumCount":  {strconv.Itoa(albumCount)},
		"songCount":   {strconv.Itoa(songCount)},
	}
	var env struct {
		SearchResult3 struct {
			Artist []Search3Artist `json:"artist"`
			Album  []Search3Album  `json:"album"`
			Song   []Search3Song   `json:"song"`
		} `json:"searchResult3"`
	}
	if err := c.callWithParams(ctx, "search3", extra, &env); err != nil {
		return Search3AllResult{}, err
	}
	return Search3AllResult{
		Artists: env.SearchResult3.Artist,
		Albums:  env.SearchResult3.Album,
		Songs:   env.SearchResult3.Song,
	}, nil
}

// CreatePlaylist implements CreatePlaylist.
func (c *Client) CreatePlaylist(ctx context.Context, name string, songIDs []string) (string, error) {
	extra := url.Values{
		"name": {strings.TrimSpace(name)},
	}
	for _, id := range songIDs {
		if tid := strings.TrimSpace(id); tid != "" {
			extra.Add("songId", tid)
		}
	}
	var env struct {
		Playlist struct {
			ID string `json:"id"`
		} `json:"playlist"`
	}
	method := http.MethodGet
	if len(extra["songId"]) > 50 {
		method = http.MethodPost
	}
	if err := c.callWithMethod(ctx, method, "createPlaylist", extra, &env); err != nil {
		return "", err
	}
	return env.Playlist.ID, nil
}

// Search3 implements Search3.
func (c *Client) Search3(ctx context.Context, query string, songCount int) ([]Search3Song, error) {
	if songCount <= 0 {
		songCount = 5
	}
	extra := url.Values{
		"query":       {strings.TrimSpace(query)},
		"songCount":   {strconv.Itoa(songCount)},
		"albumCount":  {"0"},
		"artistCount": {"0"},
	}
	var env struct {
		SearchResult3 struct {
			Song []Search3Song `json:"song"`
		} `json:"searchResult3"`
	}
	if err := c.callWithParams(ctx, "search3", extra, &env); err != nil {
		return nil, err
	}
	return env.SearchResult3.Song, nil
}

// BuildStreamURL returns a salted MD5-authenticated /rest/stream URL for a song ID.
func (c *Client) BuildStreamURL(songID string) (string, error) {
	if c.baseURL == "" {
		return "", fmt.Errorf("subsonic base URL is empty")
	}
	if strings.TrimSpace(songID) == "" {
		return "", fmt.Errorf("song ID is empty")
	}
	q := c.authParams()
	q.Del("f")
	q.Set("id", strings.TrimSpace(songID))
	return fmt.Sprintf("%s/rest/stream?%s", c.baseURL, q.Encode()), nil
}

func (c *Client) authParams() url.Values {
	salt := randomSalt(6)
	sum := md5.Sum([]byte(c.password + salt))
	token := hex.EncodeToString(sum[:])
	return url.Values{
		"u": {c.username},
		"t": {token},
		"s": {salt},
		"v": {c.apiVersion},
		"c": {c.clientName},
		"f": {"json"},
	}
}

type apiError struct {
	Endpoint string
	Code     int
	Message  string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("subsonic %s error %d: %s", e.Endpoint, e.Code, e.Message)
}

func (c *Client) call(ctx context.Context, endpoint string, dst any) error {
	return c.callWithParams(ctx, endpoint, nil, dst)
}

func (c *Client) callWithParams(ctx context.Context, endpoint string, extra url.Values, dst any) error {
	return c.callWithMethod(ctx, http.MethodGet, endpoint, extra, dst)
}

func (c *Client) callWithMethod(ctx context.Context, method, endpoint string, extra url.Values, dst any) error {
	if c.baseURL == "" {
		return fmt.Errorf("subsonic base URL is empty")
	}

	q := c.authParams()
	for k, vs := range extra {
		q.Del(k)
		for _, v := range vs {
			q.Add(k, v)
		}
	}

	req := httpclient.JSONRequest{
		Method:   method,
		MaxBytes: 2 << 20,
	}
	if method == http.MethodPost {
		req.URL = fmt.Sprintf("%s/rest/%s", c.baseURL, endpoint)
		req.Body = strings.NewReader(q.Encode())
		req.Headers = map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
		}
	} else {
		req.URL = fmt.Sprintf("%s/rest/%s?%s", c.baseURL, endpoint, q.Encode())
	}

	var raw struct {
		SubsonicResponse json.RawMessage `json:"subsonic-response"`
	}
	if err := httpclient.DoJSON(ctx, c.httpClient, req, &raw); err != nil {
		var se *httpclient.HTTPStatusError
		if errors.As(err, &se) {
			return fmt.Errorf("subsonic %s returned HTTP %d: %w", endpoint, se.StatusCode, se)
		}
		return fmt.Errorf("subsonic %s: %w", endpoint, err)
	}
	if len(bytes.TrimSpace(raw.SubsonicResponse)) == 0 {
		return fmt.Errorf("subsonic %s returned empty subsonic-response", endpoint)
	}

	var wrapper struct {
		Status string `json:"status"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw.SubsonicResponse, &wrapper); err != nil {
		return fmt.Errorf("decode subsonic %s response: %w", endpoint, err)
	}
	if wrapper.Status != "ok" {
		if wrapper.Error != nil {
			return &apiError{
				Endpoint: endpoint,
				Code:     wrapper.Error.Code,
				Message:  wrapper.Error.Message,
			}
		}
		return fmt.Errorf("subsonic %s failed with status %q", endpoint, wrapper.Status)
	}

	if dst != nil {
		if err := json.Unmarshal(raw.SubsonicResponse, dst); err != nil {
			return fmt.Errorf("decode subsonic %s payload: %w", endpoint, err)
		}
	}
	return nil
}

func randomSalt(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// DebouncedScanner coalesces bursts of TriggerScan calls behind a trailing timer.
type DebouncedScanner struct {
	ctx    context.Context
	cancel context.CancelFunc
	client *Client
	delay  time.Duration
	onErr  func(error)

	mu     sync.Mutex
	timer  *time.Timer
	closed bool
	wg     sync.WaitGroup
}

// NewDebouncedScanner performs NewDebouncedScanner.
func NewDebouncedScanner(ctx context.Context, client *Client, delay time.Duration, onErr func(error)) *DebouncedScanner {
	if delay <= 0 {
		delay = defaultDebounceDelay
	}
	scanCtx, cancel := context.WithCancel(ctx)
	return &DebouncedScanner{
		ctx:    scanCtx,
		cancel: cancel,
		client: client,
		delay:  delay,
		onErr:  onErr,
	}
}

// TriggerScan implements TriggerScan.
func (d *DebouncedScanner) TriggerScan() {
	if d == nil || d.client == nil || d.client.IsScanUnsupported() {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.scheduleLocked(d.delay, false)
}

func (d *DebouncedScanner) scheduleLocked(delay time.Duration, retrying bool) {
	if d.closed {
		return
	}
	if d.timer != nil {
		d.timer.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(delay, func() {
		d.mu.Lock()
		if d.closed || d.timer != t {
			d.mu.Unlock()
			return
		}
		d.timer = nil
		d.wg.Add(1)
		d.mu.Unlock()
		defer d.wg.Done()

		ctx, cancel := context.WithTimeout(d.ctx, 15*time.Second)
		defer cancel()
		if _, err := d.client.StartScan(ctx); err != nil {
			if errors.Is(err, ErrScanUnsupported) {
				domain.Debugf("subsonic startScan suppressed: server does not support startScan")
				return
			}
			if d.onErr != nil {
				d.onErr(err)
			}
			if !retrying && !errors.Is(err, context.Canceled) && d.ctx.Err() == nil {
				d.mu.Lock()
				d.scheduleLocked(d.delay, true)
				d.mu.Unlock()
			}
		}
	})
	d.timer = t
}

// Stop implements Stop.
func (d *DebouncedScanner) Stop() {
	if d == nil {
		return
	}
	d.mu.Lock()
	d.closed = true
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	cancel := d.cancel
	d.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	d.wg.Wait()
}
