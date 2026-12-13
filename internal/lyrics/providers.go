package lyrics

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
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

// MultiProvider queries enabled lyrics Fetcher providers in configured priority order,
// returning immediately on synced/instrumental hits and falling back to the highest-priority
// plain lyrics hit if no enabled provider returns synced lyrics.
type MultiProvider struct {
	mu      sync.RWMutex
	cfg     Config
	budget  ProviderBudget
	clients map[string]Fetcher
}

// NewMultiProvider creates a MultiProvider with LRCLIB, NetEase, and Lyrics.ovh fetchers.
func NewMultiProvider(opts ...ProviderOption) *MultiProvider {
	m := &MultiProvider{
		cfg:     DefaultConfig(),
		clients: make(map[string]Fetcher, 3),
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
	m.mu.RLock()
	cfg := m.cfg
	clients := make(map[string]Fetcher, len(m.clients))
	for k, v := range m.clients {
		clients[k] = v
	}
	m.mu.RUnlock()

	var bestPlain *LookupResult
	var firstErr error
	enabledCount := 0

	for _, name := range cfg.Priority {
		if !cfg.EnabledProviders[name] {
			continue
		}
		fetcher := clients[name]
		if fetcher == nil {
			continue
		}
		enabledCount++
		res, err := fetcher.GetLyrics(ctx, req)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s: %w", name, err)
			}
			continue
		}
		switch res.Status {
		case domain.LyricStatusSynced, domain.LyricStatusInstrumental:
			return res, nil
		case domain.LyricStatusPlain:
			if bestPlain == nil && strings.TrimSpace(res.PlainLyrics) != "" {
				cp := res
				bestPlain = &cp
			}
		}
	}

	if bestPlain != nil {
		return *bestPlain, nil
	}
	if enabledCount == 0 {
		return LookupResult{Status: domain.LyricStatusNotFound}, nil
	}
	if firstErr != nil {
		return LookupResult{}, firstErr
	}
	return LookupResult{Status: domain.LyricStatusNotFound}, nil
}

func cloneBoolMap(src map[string]bool) map[string]bool {
	out := make(map[string]bool, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}
