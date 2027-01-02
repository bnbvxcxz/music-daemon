// Package worker implements background acquisition, tagging, and maintenance pipelines.
package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

const (
	defaultAcoustIDBaseURL  = "https://api.acoustid.org/v2"
	defaultAcoustIDSpacing  = 350 * time.Millisecond
	defaultAcoustIDCacheTTL = 15 * time.Minute
	defaultAcoustIDCacheMax = 512
)

type acoustIDCacheEntry struct {
	matches   []AcoustIDMatch
	expiresAt time.Time
}

// AcoustIDReleaseHit represents a MusicBrainz release linked from AcoustID metadata.
type AcoustIDReleaseHit struct {
	ID         string `json:"id"`
	Title      string `json:"title,omitempty"`
	Country    string `json:"country,omitempty"`
	TrackCount int    `json:"track_count,omitempty"`
}

// AcoustIDMatch represents a candidate MusicBrainz recording resolved via Chromaprint.
type AcoustIDMatch struct {
	Score            float64              `json:"score"`
	RecordingMBID    string               `json:"recording_mbid"`
	Title            string               `json:"title"`
	Artist           string               `json:"artist"`
	ArtistMBID       string               `json:"artist_mbid,omitempty"`
	Album            string               `json:"album,omitempty"`
	ReleaseGroupMBID string               `json:"release_group_mbid,omitempty"`
	ReleaseMBID      string               `json:"release_mbid,omitempty"`
	ReleaseTitle     string               `json:"release_title,omitempty"`
	ReleaseCountry   string               `json:"release_country,omitempty"`
	TrackCount       int                  `json:"track_count,omitempty"`
	Releases         []AcoustIDReleaseHit `json:"releases,omitempty"`
}

// AcoustIDClient computes Chromaprint fingerprints via fpcalc and queries AcoustID.
type AcoustIDClient struct {
	APIKey     string
	FpcalcBin  string
	BaseURL    string
	HTTPClient *http.Client
	Budget     httpclient.ProviderBudget
	Spacing    time.Duration

	fpcalcMu sync.Mutex
	fpcalcOK bool

	cacheMu    sync.Mutex
	cache      map[string]acoustIDCacheEntry
	cacheOrder []string
	cacheTTL   time.Duration
	cacheMax   int
	nowFn      func() time.Time
}

// NewAcoustIDClient constructs an AcoustIDClient with sensible defaults.
func NewAcoustIDClient(apiKey, fpcalcBin string) *AcoustIDClient {
	if strings.TrimSpace(fpcalcBin) == "" {
		fpcalcBin = "fpcalc"
	}
	return &AcoustIDClient{
		APIKey:     strings.TrimSpace(apiKey),
		FpcalcBin:  strings.TrimSpace(fpcalcBin),
		BaseURL:    defaultAcoustIDBaseURL,
		HTTPClient: httpclient.NewClient(10 * time.Second),
		Spacing:    defaultAcoustIDSpacing,
		cache:      make(map[string]acoustIDCacheEntry),
		cacheTTL:   defaultAcoustIDCacheTTL,
		cacheMax:   defaultAcoustIDCacheMax,
		nowFn:      time.Now,
	}
}

// LookupFile fingerprints path using fpcalc and queries AcoustID for matching recordings.
func (c *AcoustIDClient) LookupFile(ctx context.Context, path string) ([]AcoustIDMatch, error) {
	if c == nil || strings.TrimSpace(c.APIKey) == "" {
		return nil, fmt.Errorf("acoustid api key not configured")
	}
	bin := strings.TrimSpace(c.FpcalcBin)
	if bin == "" {
		bin = "fpcalc"
	}
	c.fpcalcMu.Lock()
	ok := c.fpcalcOK
	c.fpcalcMu.Unlock()
	if !ok {
		if _, err := exec.LookPath(bin); err != nil {
			fpErr := fmt.Errorf("fpcalc binary %q unavailable: %w", bin, err)
			log.Printf("WARN AcoustID fingerprinting disabled: %v", fpErr)
			return nil, fpErr
		}
		c.fpcalcMu.Lock()
		c.fpcalcOK = true
		c.fpcalcMu.Unlock()
	}
	durSec, fp, err := FingerprintFile(ctx, bin, path)
	if err != nil {
		return nil, fmt.Errorf("fpcalc %s: %w", path, err)
	}
	return c.LookupFingerprint(ctx, durSec, fp)
}

// LookupFingerprint queries AcoustID with a precomputed duration (seconds) and fingerprint.
func (c *AcoustIDClient) LookupFingerprint(ctx context.Context, durationSec int, fingerprint string) ([]AcoustIDMatch, error) {
	if c == nil || strings.TrimSpace(c.APIKey) == "" {
		return nil, fmt.Errorf("acoustid api key not configured")
	}
	if durationSec <= 0 || strings.TrimSpace(fingerprint) == "" {
		return nil, fmt.Errorf("valid duration and fingerprint required")
	}
	cacheKey := strconv.Itoa(durationSec) + "|" + strings.TrimSpace(fingerprint)
	if cached, ok := c.getCachedMatches(cacheKey); ok {
		return cached, nil
	}
	baseURL := strings.TrimRight(domain.FirstNonEmpty(c.BaseURL, defaultAcoustIDBaseURL), "/")
	form := url.Values{
		"client":      {c.APIKey},
		"duration":    {strconv.Itoa(durationSec)},
		"fingerprint": {fingerprint},
		"meta":        {"recordings releasegroups releases compress"},
	}
	hc := c.HTTPClient
	if hc == nil {
		hc = httpclient.NewClient(10 * time.Second)
	}
	spacing := c.Spacing
	if spacing <= 0 {
		spacing = defaultAcoustIDSpacing
	}
	var payload acoustidPayload
	started := time.Now()
	err := httpclient.DoJSON(ctx, hc, httpclient.JSONRequest{
		Method: http.MethodPost,
		URL:    baseURL + "/lookup",
		Body:   form.Encode(),
		Headers: map[string]string{
			"Content-Type": "application/x-www-form-urlencoded",
			"User-Agent":   httpclient.DefaultUserAgent,
		},
		MaxBytes: 2 << 20,
		Budget:   c.Budget,
		Provider: "acoustid",
		Spacing:  spacing,
	}, &payload)
	if err != nil {
		domain.Debugf("acoustid: lookup dur_sec=%d dur=%s err=%v", durationSec, time.Since(started).Round(time.Millisecond), err)
		return nil, formatAcoustIDError(err)
	}
	matches, decErr := decodeAcoustIDPayload(payload)
	if decErr == nil {
		c.setCachedMatches(cacheKey, matches)
	}
	domain.Debugf("acoustid: lookup dur_sec=%d dur=%s matches=%d err=%v", durationSec, time.Since(started).Round(time.Millisecond), len(matches), decErr)
	return matches, decErr
}

func (c *AcoustIDClient) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

// ClearCache clears all cached AcoustID fingerprint lookup results.
func (c *AcoustIDClient) ClearCache() {
	if c == nil {
		return
	}
	c.cacheMu.Lock()
	c.cache = make(map[string]acoustIDCacheEntry)
	c.cacheOrder = nil
	c.cacheMu.Unlock()
}

func (c *AcoustIDClient) getCachedMatches(key string) ([]AcoustIDMatch, bool) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.cache == nil {
		return nil, false
	}
	ent, ok := c.cache[key]
	if !ok {
		return nil, false
	}
	if !ent.expiresAt.IsZero() && c.now().After(ent.expiresAt) {
		delete(c.cache, key)
		return nil, false
	}
	return cloneAcoustIDMatches(ent.matches), true
}

func (c *AcoustIDClient) setCachedMatches(key string, matches []AcoustIDMatch) {
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	if c.cache == nil {
		c.cache = make(map[string]acoustIDCacheEntry)
	}
	ttl := c.cacheTTL
	if ttl <= 0 {
		ttl = defaultAcoustIDCacheTTL
	}
	maxEntries := c.cacheMax
	if maxEntries <= 0 {
		maxEntries = defaultAcoustIDCacheMax
	}
	if _, exists := c.cache[key]; !exists {
		if len(c.cacheOrder) >= maxEntries && maxEntries > 0 {
			oldest := c.cacheOrder[0]
			c.cacheOrder = c.cacheOrder[1:]
			delete(c.cache, oldest)
		}
		c.cacheOrder = append(c.cacheOrder, key)
	}
	c.cache[key] = acoustIDCacheEntry{
		matches:   cloneAcoustIDMatches(matches),
		expiresAt: c.now().Add(ttl),
	}
}

func cloneAcoustIDMatches(in []AcoustIDMatch) []AcoustIDMatch {
	if in == nil {
		return nil
	}
	out := make([]AcoustIDMatch, len(in))
	for i, m := range in {
		if len(m.Releases) > 0 {
			m.Releases = append([]AcoustIDReleaseHit(nil), m.Releases...)
		}
		out[i] = m
	}
	return out
}

func formatAcoustIDAPIError(code int, msg string) error {
	if code == 4 {
		return fmt.Errorf("acoustid invalid API key (code 4): use an Application API key from https://acoustid.org/new-application, not your personal User API key")
	}
	if msg != "" {
		return fmt.Errorf("acoustid error (code %d): %s", code, msg)
	}
	return nil
}

func formatAcoustIDError(err error) error {
	var se *httpclient.HTTPStatusError
	if !errors.As(err, &se) {
		return fmt.Errorf("acoustid request: %w", err)
	}
	var errPayload acoustidPayload
	if json.Unmarshal(se.Body, &errPayload) == nil && errPayload.Error != nil {
		if apiErr := formatAcoustIDAPIError(errPayload.Error.Code, errPayload.Error.Message); apiErr != nil {
			return apiErr
		}
	}
	return fmt.Errorf("acoustid lookup returned HTTP %d: %s", se.StatusCode, strings.TrimSpace(string(se.Body)))
}

type acoustidReleaseGroupJSON struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Releases []struct {
		ID      string `json:"id"`
		Title   string `json:"title"`
		Country string `json:"country"`
		Mediums []struct {
			TrackCount int `json:"trackcount"`
		} `json:"mediums"`
	} `json:"releases"`
}

type acoustidPayload struct {
	Status string `json:"status"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Results []struct {
		ID         string  `json:"id"`
		Score      float64 `json:"score"`
		Recordings []struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Artists []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"artists"`
			ReleaseGroups []acoustidReleaseGroupJSON `json:"releasegroups"`
		} `json:"recordings"`
	} `json:"results"`
}

func extractAcoustIDRelHits(rgs []acoustidReleaseGroupJSON) []AcoustIDReleaseHit {
	var hits []AcoustIDReleaseHit
	seen := make(map[string]bool)
	for _, rg := range rgs {
		for _, rel := range rg.Releases {
			relID := domain.NormalizeMBID(rel.ID)
			if !domain.IsValidMBID(relID) || seen[relID] {
				continue
			}
			seen[relID] = true
			trCount := 0
			for _, med := range rel.Mediums {
				trCount += med.TrackCount
			}
			hits = append(hits, AcoustIDReleaseHit{
				ID:         relID,
				Title:      domain.FirstNonEmpty(strings.TrimSpace(rel.Title), strings.TrimSpace(rg.Title)),
				Country:    strings.TrimSpace(rel.Country),
				TrackCount: trCount,
			})
		}
	}
	return hits
}

func decodeAcoustIDPayload(payload acoustidPayload) ([]AcoustIDMatch, error) {
	if payload.Status != "" && payload.Status != "ok" {
		if payload.Error != nil {
			if apiErr := formatAcoustIDAPIError(payload.Error.Code, payload.Error.Message); apiErr != nil {
				return nil, apiErr
			}
		}
		return nil, fmt.Errorf("acoustid error: %s", payload.Status)
	}
	seenIdx := make(map[string]int)
	var matches []AcoustIDMatch
	for _, res := range payload.Results {
		for _, rec := range res.Recordings {
			recID := domain.NormalizeMBID(rec.ID)
			if !domain.IsValidMBID(recID) {
				continue
			}
			if idx, ok := seenIdx[recID]; ok && res.Score <= matches[idx].Score {
				continue
			}
			var artistName, artistID, albumTitle, rgID string
			if len(rec.Artists) > 0 {
				artistName = strings.TrimSpace(rec.Artists[0].Name)
				artistID = domain.NormalizeMBID(rec.Artists[0].ID)
			}
			if len(rec.ReleaseGroups) > 0 {
				albumTitle = strings.TrimSpace(rec.ReleaseGroups[0].Title)
				rgID = domain.NormalizeMBID(rec.ReleaseGroups[0].ID)
			}
			relHits := extractAcoustIDRelHits(rec.ReleaseGroups)
			m := AcoustIDMatch{
				Score:            res.Score,
				RecordingMBID:    recID,
				Title:            strings.TrimSpace(rec.Title),
				Artist:           artistName,
				ArtistMBID:       artistID,
				Album:            albumTitle,
				ReleaseGroupMBID: rgID,
				Releases:         relHits,
			}
			if len(relHits) > 0 {
				m.ReleaseMBID = relHits[0].ID
				m.ReleaseTitle = relHits[0].Title
				m.ReleaseCountry = relHits[0].Country
				m.TrackCount = relHits[0].TrackCount
			}
			if idx, ok := seenIdx[recID]; ok {
				matches[idx] = m
			} else {
				seenIdx[recID] = len(matches)
				matches = append(matches, m)
			}
		}
	}
	sort.SliceStable(matches, func(i, j int) bool {
		return matches[i].Score > matches[j].Score
	})
	return matches, nil
}
