// Package coverart implements a pluggable, priority-ordered album cover art
// grabber across Cover Art Archive, iTunes, Fanart.tv, Deezer, and local sidecars.
package coverart

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

// Query describes the album or track being searched for cover artwork.
type Query struct {
	ReleaseMBID           string
	ReleaseGroupMBID      string
	PreferredReleaseMBIDs []string
	Artist                string
	Album                 string
	TrackPath             string
}

// Candidate is a single cover art option returned by a provider.
type Candidate struct {
	URL      string `json:"url"`
	Thumb    string `json:"thumb"`
	Source   string `json:"source"`
	Label    string `json:"label"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// Config controls enabled cover art providers, ordering, credentials, and filtering.
type Config struct {
	Priority           []string        `json:"priority"`
	EnabledProviders   map[string]bool `json:"enabled_providers"`
	FanartTVAPIKey     string          `json:"fanart_tv_api_key,omitempty"`
	DeezerARL          string          `json:"deezer_arl,omitempty"`
	MinResolution      int             `json:"min_resolution"`
	MaxAspectRatioDiff float64         `json:"max_aspect_ratio_diff"`
}

// DefaultConfig returns the default pluggable cover art configuration.
// Deezer is disabled by default unless explicitly enabled.
func DefaultConfig() Config {
	return Config{
		Priority: []string{"caa", "itunes", "fanart", "local"},
		EnabledProviders: map[string]bool{
			"caa":    true,
			"itunes": true,
			"fanart": true,
			"deezer": false,
			"local":  true,
		},
		FanartTVAPIKey:     "",
		DeezerARL:          "",
		MinResolution:      1000,
		MaxAspectRatioDiff: 1.15,
	}
}

// NormalizeConfig fills missing defaults on a partial Config.
func NormalizeConfig(cfg Config) Config {
	def := DefaultConfig()
	if len(cfg.Priority) == 0 {
		cfg.Priority = def.Priority
	}
	if cfg.EnabledProviders == nil {
		cfg.EnabledProviders = def.EnabledProviders
	} else {
		cloned := make(map[string]bool, len(def.EnabledProviders)+len(cfg.EnabledProviders))
		for k, v := range def.EnabledProviders {
			cloned[k] = v
		}
		for k, v := range cfg.EnabledProviders {
			cloned[k] = v
		}
		cfg.EnabledProviders = cloned
	}
	if strings.TrimSpace(cfg.FanartTVAPIKey) == "" {
		cfg.FanartTVAPIKey = def.FanartTVAPIKey
	}
	if strings.TrimSpace(cfg.DeezerARL) == "" {
		cfg.DeezerARL = def.DeezerARL
	}
	if cfg.MinResolution <= 0 {
		cfg.MinResolution = def.MinResolution
	}
	if cfg.MaxAspectRatioDiff <= 1.0 {
		cfg.MaxAspectRatioDiff = def.MaxAspectRatioDiff
	}
	return cfg
}

// CoverProvider fetches cover art candidates from a single backend source.
type CoverProvider interface {
	ID() string
	Name() string
	Enabled(cfg Config) bool
	Search(ctx context.Context, q Query, cfg Config) ([]Candidate, error)
}

type cacheEntry struct {
	expiresAt time.Time
	items     []Candidate
}

type providerStat struct {
	successes   int
	failures    int
	ewmaLatency time.Duration
}

func (s *providerStat) isDegraded() bool {
	if s == nil {
		return false
	}
	total := s.successes + s.failures
	if total >= 3 && s.failures*10 > total*7 {
		return true
	}
	return s.successes > 0 && s.ewmaLatency > 2500*time.Millisecond
}

// Registry orchestrates concurrent cover art searches across registered providers.
type Registry struct {
	mu            sync.RWMutex
	providers     map[string]CoverProvider
	cache         map[string]cacheEntry
	cacheTTL      time.Duration
	budget        httpclient.ProviderBudget
	limiters      map[string]*rate.Limiter
	blockedUntil  map[string]time.Time
	providerStats map[string]*providerStat
	now           func() time.Time
}

// NewRegistry creates an empty cover art registry.
func NewRegistry() *Registry {
	return &Registry{
		providers:     make(map[string]CoverProvider),
		cache:         make(map[string]cacheEntry),
		cacheTTL:      15 * time.Minute,
		limiters:      make(map[string]*rate.Limiter),
		blockedUntil:  make(map[string]time.Time),
		providerStats: make(map[string]*providerStat),
		now:           time.Now,
	}
}

// SetProviderBudget attaches a persistent upstream rate-limit budget to the registry.
func (r *Registry) SetProviderBudget(b httpclient.ProviderBudget) {
	r.mu.Lock()
	r.budget = b
	if caa, ok := r.providers["caa"].(*CAAProvider); ok && caa != nil {
		caa.Budget = b
	}
	r.mu.Unlock()
}

// NewDefaultRegistry creates a Registry pre-populated with CAA, iTunes, Fanart.tv, Deezer, and Local providers.
func NewDefaultRegistry(client *http.Client) *Registry {
	if client == nil {
		client = httpclient.NewClient(8 * time.Second)
	}
	r := NewRegistry()
	r.Register(&CAAProvider{Client: client, BaseURL: "https://coverartarchive.org"})
	r.Register(&ITunesProvider{Client: client, BaseURL: "https://itunes.apple.com"})
	r.Register(&FanartProvider{Client: client, BaseURL: "https://webservice.fanart.tv"})
	r.Register(&DeezerProvider{Client: client, BaseURL: "https://api.deezer.com"})
	r.Register(&LocalSidecarProvider{})
	return r
}

// Register adds or replaces a CoverProvider in the registry.
func (r *Registry) Register(p CoverProvider) {
	if p == nil {
		return
	}
	r.mu.Lock()
	r.providers[p.ID()] = p
	r.mu.Unlock()
}

// Search fans out concurrently to enabled providers in priority order, filters by
// minimum resolution and near-square aspect ratio, and deduplicates by URL.
func (r *Registry) Search(ctx context.Context, q Query, cfg Config) []Candidate {
	return r.search(ctx, q, cfg, false)
}

// SearchHedged tries the #1 provider first and hedges #2+ after 400ms, cancelling
// slower providers as soon as a valid candidate is found.
func (r *Registry) SearchHedged(ctx context.Context, q Query, cfg Config) []Candidate {
	return r.search(ctx, q, cfg, true)
}

func (r *Registry) search(ctx context.Context, q Query, cfg Config, hedge bool) []Candidate {
	cfg = NormalizeConfig(cfg)
	cacheKey := fmt.Sprintf("%s|%s|%s|%s|%s|%s|%v|%d",
		q.ReleaseMBID, q.ReleaseGroupMBID, strings.Join(q.PreferredReleaseMBIDs, ","),
		strings.ToLower(q.Artist), strings.ToLower(q.Album), q.TrackPath, cfg.Priority, cfg.MinResolution)
	if cached, ok := r.lookupCache(cacheKey); ok {
		return cached
	}
	ordered := r.orderedProviders(cfg)
	if len(ordered) == 0 {
		return nil
	}
	var out []Candidate
	if hedge {
		out = r.collectHedgedCandidates(ctx, ordered, q, cfg)
	} else {
		out = r.collectAllCandidates(ctx, ordered, q, cfg)
	}
	// Prefer primary front artwork when available; fall back to all candidates if filtering drops everything.
	if filtered := FilterPrimaryAlbumCovers(out); len(filtered) > 0 {
		out = filtered
	}
	if len(out) > 0 {
		r.storeCache(cacheKey, out)
	}
	return out
}

func (r *Registry) allowProvider(ctx context.Context, id string) error {
	if id == "local" {
		return nil
	}
	r.mu.Lock()
	nowFn := r.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	until := r.blockedUntil[id]
	lim := r.limiters[id]
	if lim == nil {
		lim = rate.NewLimiter(rate.Every(400*time.Millisecond), 1)
		r.limiters[id] = lim
	}
	budget := r.budget
	r.mu.Unlock()

	if now.Before(until) {
		return fmt.Errorf("cover provider %s in cooldown until %s", id, until.Format(time.RFC3339))
	}
	if budget != nil {
		if err := budget.Wait(ctx, "coverart:"+id); err != nil {
			return err
		}
	}
	if err := lim.Wait(ctx); err != nil {
		return fmt.Errorf("coverart %s rate limit: %w", id, err)
	}
	return nil
}

func (r *Registry) recordProviderError(ctx context.Context, id string, err error) {
	if id == "local" || err == nil {
		return
	}
	var se *httpclient.HTTPStatusError
	if !errors.As(err, &se) {
		return
	}
	if r.budget != nil {
		ra := ""
		if se.Header != nil {
			ra = se.Header.Get("Retry-After")
		}
		r.budget.RecordResponse(ctx, "coverart:"+id, se.StatusCode, ra, 400*time.Millisecond)
	}
	nowFn := r.now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	var wait time.Duration
	switch {
	case se.IsForbidden():
		wait = 15 * time.Minute
	case se.IsRateLimited() || se.StatusCode == http.StatusServiceUnavailable:
		if ra, ok := se.RetryAfter(); ok && ra > 0 {
			wait = ra
		} else {
			wait = 30 * time.Second
		}
	default:
		return
	}
	r.mu.Lock()
	until := now.Add(wait)
	if until.After(r.blockedUntil[id]) {
		r.blockedUntil[id] = until
	}
	r.mu.Unlock()
}

func (r *Registry) nowTime() time.Time {
	if r != nil && r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Registry) lookupCache(cacheKey string) ([]Candidate, bool) {
	now := r.nowTime()
	r.mu.RLock()
	defer r.mu.RUnlock()
	ent, ok := r.cache[cacheKey]
	if !ok || !now.Before(ent.expiresAt) {
		return nil, false
	}
	return ent.items, true
}

func (r *Registry) recordProviderOutcome(id string, ok bool, dur time.Duration) {
	if id == "local" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.providerStats == nil {
		r.providerStats = make(map[string]*providerStat)
	}
	st := r.providerStats[id]
	if st == nil {
		st = &providerStat{}
		r.providerStats[id] = st
	}
	if ok {
		st.successes++
		if st.ewmaLatency == 0 {
			st.ewmaLatency = dur
		} else {
			st.ewmaLatency = (st.ewmaLatency*3 + dur) / 4
		}
	} else {
		st.failures++
	}
}

func (r *Registry) orderedProviders(cfg Config) []CoverProvider {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var healthy, degraded []CoverProvider
	seenID := make(map[string]bool)
	appendProv := func(id string, p CoverProvider) {
		if r.providerStats[id].isDegraded() {
			degraded = append(degraded, p)
		} else {
			healthy = append(healthy, p)
		}
	}
	for _, id := range cfg.Priority {
		id = strings.TrimSpace(strings.ToLower(id))
		if p, ok := r.providers[id]; ok && !seenID[id] && p.Enabled(cfg) {
			appendProv(id, p)
			seenID[id] = true
		}
	}
	for id, p := range r.providers {
		if !seenID[id] && p.Enabled(cfg) {
			appendProv(id, p)
		}
	}
	return append(healthy, degraded...)
}

func (r *Registry) runProvider(ctx context.Context, prov CoverProvider, q Query, cfg Config) []Candidate {
	pctx, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
	defer cancel()
	if err := r.allowProvider(pctx, prov.ID()); err != nil {
		return nil
	}
	start := time.Now()
	cands, err := prov.Search(pctx, q, cfg)
	dur := time.Since(start)
	if err != nil {
		r.recordProviderOutcome(prov.ID(), false, dur)
		r.recordProviderError(pctx, prov.ID(), err)
		return nil
	}
	r.recordProviderOutcome(prov.ID(), true, dur)
	var valid []Candidate
	for _, c := range cands {
		if c.URL != "" && passesQualityFilter(c, cfg) {
			valid = append(valid, c)
		}
	}
	if filtered := FilterPrimaryAlbumCovers(valid); len(filtered) > 0 {
		return filtered
	}
	return valid
}

func (r *Registry) collectAllCandidates(ctx context.Context, ordered []CoverProvider, q Query, cfg Config) []Candidate {
	results := make([][]Candidate, len(ordered))
	var wg sync.WaitGroup
	for i, p := range ordered {
		wg.Add(1)
		go func(idx int, prov CoverProvider) {
			defer wg.Done()
			results[idx] = r.runProvider(ctx, prov, q, cfg)
		}(i, p)
	}
	wg.Wait()
	var out []Candidate
	seenURL := make(map[string]bool)
	for _, list := range results {
		for _, c := range list {
			if !seenURL[c.URL] {
				seenURL[c.URL] = true
				out = append(out, c)
			}
		}
	}
	return out
}

func (r *Registry) collectHedgedCandidates(ctx context.Context, ordered []CoverProvider, q Query, cfg Config) []Candidate {
	if len(ordered) == 0 {
		return nil
	}
	const hedgeDelay = 400 * time.Millisecond
	hedgeCtx, hedgeCancel := context.WithCancel(ctx)
	defer hedgeCancel()

	type provResult struct {
		idx   int
		cands []Candidate
	}
	resCh := make(chan provResult, len(ordered))
	var wg sync.WaitGroup

	launch := func(idx int, prov CoverProvider) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resCh <- provResult{idx: idx, cands: r.runProvider(hedgeCtx, prov, q, cfg)}
		}()
	}

	// Start provider #0 immediately; hedge subsequent providers after hedgeDelay or on empty result.
	launch(0, ordered[0])
	nextIdx := 1
	var timer *time.Timer
	var timerC <-chan time.Time
	if nextIdx < len(ordered) {
		timer = time.NewTimer(hedgeDelay)
		timerC = timer.C
		defer timer.Stop()
	}

	completed := 0
	for completed < len(ordered) {
		select {
		case <-ctx.Done():
			hedgeCancel()
			wg.Wait()
			return nil
		case <-timerC:
			if nextIdx < len(ordered) {
				launch(nextIdx, ordered[nextIdx])
				nextIdx++
				if nextIdx < len(ordered) {
					timer.Reset(hedgeDelay)
				} else {
					timerC = nil
				}
			}
		case res := <-resCh:
			completed++
			if len(res.cands) > 0 {
				hedgeCancel()
				wg.Wait()
				return dedupCandidates(res.cands)
			}
			if nextIdx < len(ordered) {
				launch(nextIdx, ordered[nextIdx])
				nextIdx++
				timerC = resetHedgeTimer(timer, nextIdx < len(ordered), hedgeDelay)
			}
		}
	}
	wg.Wait()
	return nil
}

func dedupCandidates(cands []Candidate) []Candidate {
	seenURL := make(map[string]bool, len(cands))
	out := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if !seenURL[c.URL] {
			seenURL[c.URL] = true
			out = append(out, c)
		}
	}
	return out
}

func resetHedgeTimer(timer *time.Timer, more bool, delay time.Duration) <-chan time.Time {
	if timer == nil {
		return nil
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	if !more {
		return nil
	}
	timer.Reset(delay)
	return timer.C
}

func (r *Registry) storeCache(cacheKey string, out []Candidate) {
	now := r.nowTime()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cache) >= 256 {
		for k, ent := range r.cache {
			if now.After(ent.expiresAt) {
				delete(r.cache, k)
			}
		}
		for len(r.cache) >= 256 {
			for k := range r.cache {
				delete(r.cache, k)
				break
			}
		}
	}
	r.cache[cacheKey] = cacheEntry{expiresAt: now.Add(r.cacheTTL), items: out}
}

func passesQualityFilter(c Candidate, cfg Config) bool {
	if c.Width <= 0 || c.Height <= 0 {
		return true
	}
	if cfg.MinResolution > 0 && (c.Width < cfg.MinResolution || c.Height < cfg.MinResolution) {
		return false
	}
	if cfg.MaxAspectRatioDiff <= 1.0 {
		return true
	}
	ratio := float64(c.Width) / float64(c.Height)
	if ratio < 1.0 {
		ratio = float64(c.Height) / float64(c.Width)
	}
	return ratio <= cfg.MaxAspectRatioDiff
}

func doGetJSON(ctx context.Context, client *http.Client, endpoint, cookie string, dst any) error {
	hdrs := map[string]string{
		"User-Agent": httpclient.DefaultUserAgent,
		"Accept":     "application/json",
	}
	if cookie != "" {
		hdrs["Cookie"] = cookie
	}
	return httpclient.DoJSON(ctx, client, httpclient.JSONRequest{
		URL:      endpoint,
		Headers:  hdrs,
		MaxBytes: 2 << 20,
	}, dst)
}

// CAAProvider queries Cover Art Archive for release and release-group artwork.
type CAAProvider struct {
	Client  *http.Client
	BaseURL string
	Budget  httpclient.ProviderBudget
}

// ID implements ID.
func (p *CAAProvider) ID() string { return "caa" }

// Name implements Name.
func (p *CAAProvider) Name() string { return "Cover Art Archive" }

// Enabled implements Enabled.
func (p *CAAProvider) Enabled(cfg Config) bool {
	en, ok := cfg.EnabledProviders["caa"]
	return !ok || en
}

// Search implements Search.
func (p *CAAProvider) Search(ctx context.Context, q Query, _ Config) ([]Candidate, error) {
	base := strings.TrimRight(p.BaseURL, "/")
	if base == "" {
		base = "https://coverartarchive.org"
	}
	var endpoints []struct {
		url   string
		label string
	}
	seenRel := make(map[string]bool)
	prefCount := 0
	for _, rawID := range q.PreferredReleaseMBIDs {
		id := strings.TrimSpace(rawID)
		if id == "" || seenRel[id] {
			continue
		}
		seenRel[id] = true
		endpoints = append(endpoints, struct {
			url   string
			label string
		}{base + "/release/" + url.PathEscape(id), "CAA Release"})
		prefCount++
		if prefCount >= 5 {
			break
		}
	}
	if relID := strings.TrimSpace(q.ReleaseMBID); relID != "" && !seenRel[relID] {
		endpoints = append(endpoints, struct {
			url   string
			label string
		}{base + "/release/" + url.PathEscape(relID), "CAA Release"})
	}
	if rgID := strings.TrimSpace(q.ReleaseGroupMBID); rgID != "" {
		endpoints = append(endpoints, struct {
			url   string
			label string
		}{base + "/release-group/" + url.PathEscape(rgID), "CAA Release Group"})
	}
	var firstErr error
	for _, ep := range endpoints {
		cands, err := p.fetchEndpoint(ctx, ep.url, ep.label)
		if err != nil {
			var se *httpclient.HTTPStatusError
			if errors.As(err, &se) && (se.IsForbidden() || se.IsRateLimited()) {
				return nil, err
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if len(cands) > 0 {
			return cands, nil
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return nil, nil
}

func (p *CAAProvider) fetchEndpoint(ctx context.Context, endpoint, label string) ([]Candidate, error) {
	var parsed struct {
		Images []struct {
			Image      string            `json:"image"`
			Front      bool              `json:"front"`
			Types      []string          `json:"types"`
			Thumbnails map[string]string `json:"thumbnails"`
		} `json:"images"`
	}
	if err := httpclient.DoJSON(ctx, p.Client, httpclient.JSONRequest{
		URL: endpoint,
		Headers: map[string]string{
			"User-Agent": httpclient.DefaultUserAgent,
			"Accept":     "application/json",
		},
		MaxBytes: 2 << 20,
		Budget:   p.Budget,
		Provider: "caa",
		Spacing:  350 * time.Millisecond,
	}, &parsed); err != nil {
		var se *httpclient.HTTPStatusError
		if errors.As(err, &se) && se.StatusCode == http.StatusNotFound {
			domain.Debugf("coverart: caa 404 for %s", endpoint)
			return nil, nil
		}
		return nil, err
	}
	var out []Candidate
	for _, img := range parsed.Images {
		if img.Image == "" {
			continue
		}
		if IsNonFrontAlbumPart(img.Types, img.Front, "") {
			continue
		}
		thumb := img.Thumbnails["250"]
		if thumb == "" {
			thumb = img.Thumbnails["small"]
		}
		if thumb == "" {
			thumb = img.Image
		}
		lbl := strings.Join(img.Types, ", ")
		if img.Front && lbl == "" {
			lbl = "Front"
		}
		if lbl == "" {
			lbl = "Cover"
		}
		out = append(out, Candidate{
			URL:      img.Image,
			Thumb:    thumb,
			Source:   label,
			Label:    lbl,
			Provider: "caa",
		})
		if len(out) >= 8 {
			break
		}
	}
	return out, nil
}

// ITunesProvider searches Apple's public iTunes Search API for high-res square album covers.
type ITunesProvider struct {
	Client  *http.Client
	BaseURL string
}

// ID implements ID.
func (p *ITunesProvider) ID() string { return "itunes" }

// Name implements Name.
func (p *ITunesProvider) Name() string { return "iTunes Search" }

// Enabled implements Enabled.
func (p *ITunesProvider) Enabled(cfg Config) bool {
	en, ok := cfg.EnabledProviders["itunes"]
	return !ok || en
}

// Search implements Search.
func coverMatchArtistAlbum(qArtist, qAlbum, gotArtist, gotAlbum string) bool {
	if qa := strings.TrimSpace(qArtist); qa != "" && strings.TrimSpace(gotArtist) != "" {
		if !matcher.MatchEquivalent(gotArtist, qa) {
			na, nb := matcher.NormalizeText(gotArtist), matcher.NormalizeText(qa)
			if na == "" || nb == "" || (!strings.Contains(" "+na+" ", " "+nb+" ") && !strings.Contains(" "+nb+" ", " "+na+" ")) {
				return false
			}
		}
	}
	if qal := strings.TrimSpace(qAlbum); qal != "" && strings.TrimSpace(gotAlbum) != "" {
		if !matcher.MatchEquivalent(gotAlbum, qal) {
			na, nb := matcher.NormalizeText(gotAlbum), matcher.NormalizeText(qal)
			if na == "" || nb == "" || (!strings.Contains(" "+na+" ", " "+nb+" ") && !strings.Contains(" "+nb+" ", " "+na+" ")) {
				return false
			}
		}
	}
	return true
}

// Search queries iTunes for release cover candidates.
func (p *ITunesProvider) Search(ctx context.Context, q Query, _ Config) ([]Candidate, error) {
	term := strings.TrimSpace(strings.TrimSpace(q.Artist) + " " + strings.TrimSpace(q.Album))
	if term == "" {
		return nil, nil
	}
	base := strings.TrimRight(p.BaseURL, "/")
	if base == "" {
		base = "https://itunes.apple.com"
	}
	endpoint := base + "/search?term=" + url.QueryEscape(term) + "&entity=album&limit=6"
	var parsed struct {
		Results []struct {
			CollectionName string `json:"collectionName"`
			ArtistName     string `json:"artistName"`
			ArtworkURL100  string `json:"artworkUrl100"`
		} `json:"results"`
	}
	if err := doGetJSON(ctx, p.Client, endpoint, "", &parsed); err != nil {
		return nil, err
	}
	var out []Candidate
	for _, res := range parsed.Results {
		if res.ArtworkURL100 == "" {
			continue
		}
		if !coverMatchArtistAlbum(q.Artist, q.Album, res.ArtistName, res.CollectionName) {
			continue
		}
		hi := strings.Replace(res.ArtworkURL100, "100x100bb", "1200x1200bb", 1)
		thumb := strings.Replace(res.ArtworkURL100, "100x100bb", "300x300bb", 1)
		out = append(out, Candidate{
			URL:      hi,
			Thumb:    thumb,
			Source:   "iTunes",
			Label:    res.CollectionName,
			Provider: "itunes",
		})
	}
	return out, nil
}

// FanartProvider queries Fanart.tv v3 music album covers using an API key.
type FanartProvider struct {
	Client  *http.Client
	BaseURL string
}

// ID implements ID.
func (p *FanartProvider) ID() string { return "fanart" }

// Name implements Name.
func (p *FanartProvider) Name() string { return "Fanart.tv" }

// Enabled implements Enabled.
func (p *FanartProvider) Enabled(cfg Config) bool {
	return cfg.EnabledProviders["fanart"] && strings.TrimSpace(cfg.FanartTVAPIKey) != ""
}

// Search implements Search.
func (p *FanartProvider) Search(ctx context.Context, q Query, cfg Config) ([]Candidate, error) {
	if q.ReleaseGroupMBID == "" || strings.TrimSpace(cfg.FanartTVAPIKey) == "" {
		return nil, nil
	}
	base := strings.TrimRight(p.BaseURL, "/")
	if base == "" {
		base = "https://webservice.fanart.tv"
	}
	endpoint := fmt.Sprintf("%s/v3/music/albums/%s?api_key=%s", base, url.PathEscape(q.ReleaseGroupMBID), url.QueryEscape(cfg.FanartTVAPIKey))
	var parsed struct {
		Albums map[string]struct {
			AlbumCover []struct {
				URL   string `json:"url"`
				Likes string `json:"likes"`
			} `json:"albumcover"`
		} `json:"albums"`
	}
	if err := doGetJSON(ctx, p.Client, endpoint, "", &parsed); err != nil {
		return nil, err
	}
	var out []Candidate
	for _, alb := range parsed.Albums {
		for _, c := range alb.AlbumCover {
			if c.URL == "" {
				continue
			}
			out = append(out, Candidate{
				URL:      c.URL,
				Thumb:    c.URL,
				Source:   "Fanart.tv",
				Label:    "Album Cover",
				Provider: "fanart",
			})
		}
	}
	return out, nil
}

// DeezerProvider queries Deezer's album search API (disabled by default; optional ARL cookie).
type DeezerProvider struct {
	Client  *http.Client
	BaseURL string
}

// ID implements ID.
func (p *DeezerProvider) ID() string { return "deezer" }

// Name implements Name.
func (p *DeezerProvider) Name() string { return "Deezer" }

// Enabled implements Enabled.
func (p *DeezerProvider) Enabled(cfg Config) bool {
	return cfg.EnabledProviders["deezer"]
}

// Search implements Search.
func (p *DeezerProvider) Search(ctx context.Context, q Query, cfg Config) ([]Candidate, error) {
	term := strings.TrimSpace(strings.TrimSpace(q.Artist) + " " + strings.TrimSpace(q.Album))
	if term == "" {
		return nil, nil
	}
	base := strings.TrimRight(p.BaseURL, "/")
	if base == "" {
		base = "https://api.deezer.com"
	}
	endpoint := base + "/search/album?q=" + url.QueryEscape(term) + "&limit=6"
	var parsed struct {
		Data []struct {
			Title       string `json:"title"`
			CoverXL     string `json:"cover_xl"`
			CoverBig    string `json:"cover_big"`
			CoverMedium string `json:"cover_medium"`
			Artist      struct {
				Name string `json:"name"`
			} `json:"artist"`
		} `json:"data"`
	}
	cookie := ""
	if arl := strings.TrimSpace(cfg.DeezerARL); arl != "" {
		cookie = "arl=" + arl
	}
	if err := doGetJSON(ctx, p.Client, endpoint, cookie, &parsed); err != nil {
		return nil, err
	}
	var out []Candidate
	for _, d := range parsed.Data {
		if !coverMatchArtistAlbum(q.Artist, q.Album, d.Artist.Name, d.Title) {
			continue
		}
		hi := d.CoverXL
		if hi == "" {
			hi = d.CoverBig
		}
		if hi == "" {
			continue
		}
		thumb := d.CoverMedium
		if thumb == "" {
			thumb = hi
		}
		out = append(out, Candidate{
			URL:      hi,
			Thumb:    thumb,
			Source:   "Deezer",
			Label:    d.Title,
			Provider: "deezer",
		})
	}
	return out, nil
}

// LocalSidecarProvider inspects the track's directory for local cover art sidecars.
type LocalSidecarProvider struct{}

// ID implements ID.
func (p *LocalSidecarProvider) ID() string { return "local" }

// Name implements Name.
func (p *LocalSidecarProvider) Name() string { return "Local Sidecar" }

// Enabled implements Enabled.
func (p *LocalSidecarProvider) Enabled(cfg Config) bool {
	en, ok := cfg.EnabledProviders["local"]
	return !ok || en
}

// Search implements Search.
func (p *LocalSidecarProvider) Search(_ context.Context, q Query, _ Config) ([]Candidate, error) {
	if q.TrackPath == "" {
		return nil, nil
	}
	dir := filepath.Dir(q.TrackPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read local cover dir %s: %w", dir, err)
	}
	var files []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		low := strings.ToLower(e.Name())
		ext := filepath.Ext(low)
		if ext != ".jpg" && ext != ".jpeg" && ext != ".png" && ext != ".webp" {
			continue
		}
		stem := strings.TrimSuffix(low, ext)
		if stem == "cover" || stem == "folder" || stem == "front" || stem == "album" {
			files = append(files, e.Name())
		}
	}
	sort.Strings(files)
	var out []Candidate
	for _, name := range files {
		out = append(out, Candidate{
			URL:      "file://" + filepath.Join(dir, name),
			Thumb:    "file://" + filepath.Join(dir, name),
			Source:   "Local Sidecar",
			Label:    name,
			Provider: "local",
		})
	}
	return out, nil
}

// IsNonFrontAlbumPart reports whether an album image is explicitly a non-front part
// (such as back, booklet, medium, tray, spine, disc, or logo).
func IsNonFrontAlbumPart(types []string, front bool, label string) bool {
	if front {
		return false
	}
	nonFrontTokens := []string{"back", "booklet", "medium", "tray", "spine", "disc", "logo", "obi", "sticker"}
	hasNonFront := false
	hasFront := false
	for _, t := range types {
		low := strings.ToLower(strings.TrimSpace(t))
		if low == "" {
			continue
		}
		if low == "front" || strings.Contains(low, "front") {
			hasFront = true
		}
		for _, tok := range nonFrontTokens {
			if strings.Contains(low, tok) {
				hasNonFront = true
			}
		}
	}
	if hasNonFront && !hasFront {
		return true
	}
	if len(types) > 0 && !hasFront {
		return true
	}
	if lowLabel := strings.ToLower(strings.TrimSpace(label)); lowLabel != "" && !strings.Contains(lowLabel, "front") {
		for _, tok := range nonFrontTokens {
			if strings.Contains(lowLabel, tok) {
				return true
			}
		}
	}
	return false
}

// FilterPrimaryAlbumCovers drops CAA candidates labeled as non-front album parts.
func FilterPrimaryAlbumCovers(cands []Candidate) []Candidate {
	out := make([]Candidate, 0, len(cands))
	for _, c := range cands {
		if (c.Provider == "" || c.Provider == "caa") && IsNonFrontAlbumPart(nil, false, c.Label) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// DetectImageExt returns .png, .webp, or .jpg based on magic bytes and Content-Type.
func DetectImageExt(data []byte, contentType string) string {
	if bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return ".png"
	}
	if len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		return ".webp"
	}
	ct := strings.ToLower(strings.TrimSpace(contentType))
	switch {
	case strings.Contains(ct, "png"):
		return ".png"
	case strings.Contains(ct, "webp"):
		return ".webp"
	default:
		return ".jpg"
	}
}
