package lyrics

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

const (
	// ProviderLRCLIB is the primary LRCLIB synced/plain lyrics provider.
	ProviderLRCLIB = "lrclib"
	// ProviderNetEase is the NetEase Cloud Music public synced/plain lyrics provider.
	ProviderNetEase = "netease"
	// ProviderLyricsOVH is the Lyrics.ovh public plain-lyrics fallback provider.
	ProviderLyricsOVH = "lyricsovh"
)

// Config controls enabled lyrics providers and their lookup priority order.
type Config struct {
	Priority         []string        `json:"priority"`
	EnabledProviders map[string]bool `json:"enabled_providers"`
}

// DefaultConfig returns the default multi-provider lyrics configuration.
func DefaultConfig() Config {
	return Config{
		Priority: []string{ProviderLRCLIB, ProviderNetEase, ProviderLyricsOVH},
		EnabledProviders: map[string]bool{
			ProviderLRCLIB:    true,
			ProviderNetEase:   true,
			ProviderLyricsOVH: true,
		},
	}
}

// NormalizeConfig fills missing provider keys, defaults, and deduplicates priority entries.
func NormalizeConfig(cfg Config) Config {
	def := DefaultConfig()
	known := map[string]bool{
		ProviderLRCLIB:    true,
		ProviderNetEase:   true,
		ProviderLyricsOVH: true,
	}

	seen := make(map[string]bool, len(def.Priority))
	prio := make([]string, 0, len(def.Priority))
	for _, raw := range cfg.Priority {
		key := strings.ToLower(strings.TrimSpace(raw))
		if !known[key] || seen[key] {
			continue
		}
		seen[key] = true
		prio = append(prio, key)
	}
	for _, key := range def.Priority {
		if !seen[key] {
			prio = append(prio, key)
		}
	}

	enabled := make(map[string]bool, len(def.EnabledProviders))
	for k, v := range def.EnabledProviders {
		enabled[k] = v
	}
	if cfg.EnabledProviders != nil {
		for k, v := range cfg.EnabledProviders {
			key := strings.ToLower(strings.TrimSpace(k))
			if known[key] {
				enabled[key] = v
			}
		}
	}
	return Config{
		Priority:         prio,
		EnabledProviders: enabled,
	}
}

// ErrAllProvidersUnavailable is returned when every enabled lyrics provider is in cooldown or unavailable.
var ErrAllProvidersUnavailable = errors.New("all enabled lyrics providers unavailable")

// ProviderOption configures MultiProvider construction.
type ProviderOption func(*MultiProvider)

// WithBudget attaches a ProviderBudget to default clients created by NewMultiProvider.
func WithBudget(b ProviderBudget) ProviderOption {
	return func(m *MultiProvider) {
		m.budget = b
	}
}

// WithProviderFetcher registers or overrides a named lyrics Fetcher implementation.
func WithProviderFetcher(name string, f Fetcher) ProviderOption {
	return func(m *MultiProvider) {
		key := strings.ToLower(strings.TrimSpace(name))
		if key != "" && f != nil {
			m.clients[key] = f
		}
	}
}

// WithInitialConfig sets the starting provider enable/priority configuration.
func WithInitialConfig(cfg Config) ProviderOption {
	return func(m *MultiProvider) {
		m.cfg = NormalizeConfig(cfg)
	}
}

const (
	providerTimeoutThreshold = 2
	providerTimeoutCooldown  = 5 * time.Minute
)

// MultiProvider queries enabled lyrics Fetcher providers in configured priority order,
// returning immediately on synced/instrumental hits and falling back to the highest-priority
// plain lyrics hit if no enabled provider returns synced lyrics.
type MultiProvider struct {
	mu              sync.RWMutex
	cfg             Config
	budget          ProviderBudget
	clients         map[string]Fetcher
	consecTimeouts  map[string]int
	timeoutCooldown map[string]time.Time
	nowFn           func() time.Time
}

// NewMultiProvider creates a MultiProvider with LRCLIB, NetEase, and Lyrics.ovh fetchers.
func NewMultiProvider(opts ...ProviderOption) *MultiProvider {
	m := &MultiProvider{
		cfg:             DefaultConfig(),
		clients:         make(map[string]Fetcher, 3),
		consecTimeouts:  make(map[string]int, 3),
		timeoutCooldown: make(map[string]time.Time, 3),
		nowFn:           time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	if _, ok := m.clients[ProviderLRCLIB]; !ok {
		m.clients[ProviderLRCLIB] = NewClient(WithProviderBudget(m.budget))
	}
	if _, ok := m.clients[ProviderNetEase]; !ok {
		m.clients[ProviderNetEase] = NewNetEaseClient(WithNetEaseBudget(m.budget))
	}
	if _, ok := m.clients[ProviderLyricsOVH]; !ok {
		m.clients[ProviderLyricsOVH] = NewOVHClient(WithOVHBudget(m.budget))
	}
	return m
}

// Config returns a copy of the active normalized Config.
func (m *MultiProvider) Config() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return Config{
		Priority:         slices.Clone(m.cfg.Priority),
		EnabledProviders: cloneBoolMap(m.cfg.EnabledProviders),
	}
}

// SetConfig atomically replaces the active provider configuration.
func (m *MultiProvider) SetConfig(cfg Config) {
	norm := NormalizeConfig(cfg)
	m.mu.Lock()
	m.cfg = norm
	m.mu.Unlock()
}

// GetLyrics implements Fetcher across enabled providers in configured priority order.
func (m *MultiProvider) GetLyrics(ctx context.Context, req LookupRequest) (LookupResult, error) {
	cfg, clients, cooldowns, now := m.snapshotState()

	var bestSynced *LookupResult
	var bestPlain *LookupResult
	var firstErr error
	configuredEnabled := 0
	unavailableCount := 0

	for _, name := range cfg.Priority {
		if cfg.EnabledProviders[name] && clients[name] != nil {
			configuredEnabled++
		}
		fetcher := activeProviderFetcher(cfg, clients, cooldowns, name, now)
		if fetcher == nil {
			if cfg.EnabledProviders[name] && clients[name] != nil {
				unavailableCount++
			}
			continue
		}
		res, err := fetcher.GetLyrics(ctx, req)
		if err != nil {
			m.recordProviderErr(name, err)
			if isProviderUnavailableErr(err) {
				unavailableCount++
			}
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", name, err)
			}
			continue
		}
		m.resetProviderTimeouts(name)
		if winner, done := classifyProviderHit(res, req.UpgradeMode, &bestSynced, &bestPlain); done {
			return winner, nil
		}
	}

	if bestSynced != nil {
		return *bestSynced, nil
	}
	if bestPlain != nil {
		return *bestPlain, nil
	}
	if configuredEnabled == 0 {
		return LookupResult{Status: domain.LyricStatusNotFound}, nil
	}
	if unavailableCount == configuredEnabled {
		if firstErr != nil {
			return LookupResult{}, fmt.Errorf("%w: %w", ErrAllProvidersUnavailable, firstErr)
		}
		return LookupResult{}, ErrAllProvidersUnavailable
	}
	if firstErr != nil {
		return LookupResult{}, firstErr
	}
	return LookupResult{Status: domain.LyricStatusNotFound}, nil
}

func isProviderUnavailableErr(err error) bool {
	var co *httpclient.CircuitOpenError
	var se *httpclient.HTTPStatusError
	if errors.As(err, &co) || (errors.As(err, &se) && (se.IsForbidden() || se.IsRateLimited())) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "cooldown")
}

func (m *MultiProvider) snapshotState() (Config, map[string]Fetcher, map[string]time.Time, time.Time) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	clients := make(map[string]Fetcher, len(m.clients))
	for k, v := range m.clients {
		clients[k] = v
	}
	cooldowns := make(map[string]time.Time, len(m.timeoutCooldown))
	for k, v := range m.timeoutCooldown {
		cooldowns[k] = v
	}
	return m.cfg, clients, cooldowns, m.now()
}

func activeProviderFetcher(cfg Config, clients map[string]Fetcher, cooldowns map[string]time.Time, name string, now time.Time) Fetcher {
	if !cfg.EnabledProviders[name] {
		return nil
	}
	if until, ok := cooldowns[name]; ok && now.Before(until) {
		return nil
	}
	return clients[name]
}

func classifyProviderHit(res LookupResult, upgradeMode bool, bestSynced, bestPlain **LookupResult) (LookupResult, bool) {
	tier := TierFromResult(res)
	if res.Status == domain.LyricStatusInstrumental {
		return res, !upgradeMode
	}
	if tier == TierEnhanced {
		return res, true
	}
	if tier == TierSynced {
		if !upgradeMode {
			return res, true
		}
		if *bestSynced == nil {
			cp := res
			*bestSynced = &cp
		}
		return LookupResult{}, false
	}
	if tier == TierPlain && *bestPlain == nil {
		cp := res
		*bestPlain = &cp
	}
	return LookupResult{}, false
}

func (m *MultiProvider) now() time.Time {
	if m.nowFn != nil {
		return m.nowFn()
	}
	return time.Now()
}

func (m *MultiProvider) recordProviderErr(name string, err error) {
	if !isTimeoutError(err) {
		return
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.consecTimeouts[name]++
	if m.consecTimeouts[name] >= providerTimeoutThreshold {
		m.timeoutCooldown[name] = now.Add(providerTimeoutCooldown)
		log.Printf("WARN lyrics provider %s timed out %d times consecutively; skipping for %s", name, m.consecTimeouts[name], providerTimeoutCooldown)
	}
}

func (m *MultiProvider) resetProviderTimeouts(name string) {
	m.mu.Lock()
	delete(m.consecTimeouts, name)
	delete(m.timeoutCooldown, name)
	m.mu.Unlock()
}

func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || os.IsTimeout(err) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func cloneBoolMap(src map[string]bool) map[string]bool {
	out := make(map[string]bool, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}
