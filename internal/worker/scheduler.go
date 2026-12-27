package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
)

// ScheduleMode represents ScheduleMode data.
type ScheduleMode string

// ScheduleMode constants for worker sleep/active scheduling.
const (
	// ScheduleModeActive defines the ScheduleModeActive constant.
	ScheduleModeActive ScheduleMode = "active"
	ScheduleModeSleep  ScheduleMode = "sleep"
)

// SleepConfig represents SleepConfig data.
type SleepConfig struct {
	Enabled          bool   `json:"enabled"`
	WindowStart      string `json:"window_start"` // HH:MM local time, default 22:00
	WindowEnd        string `json:"window_end"`   // HH:MM local time, default 06:00
	IdleGraceMinutes int    `json:"idle_grace_minutes"`
	ManualSleep      bool   `json:"manual_sleep"`
	Timezone         string `json:"timezone,omitempty"`
	WebhookURL       string `json:"webhook_url"`
	ScanMinutes      int    `json:"scan_minutes"`
	DiscoHours       int    `json:"discography_hours"`
	MissingHours     int    `json:"missing_hours"`
	CleanupHours     int    `json:"cleanup_hours"`
}

// DefaultSleepConfig performs DefaultSleepConfig.
func DefaultSleepConfig() SleepConfig {
	return SleepConfig{
		Enabled:          true,
		WindowStart:      "22:00",
		WindowEnd:        "06:00",
		IdleGraceMinutes: 15,
		ScanMinutes:      30,
		DiscoHours:       6,
		MissingHours:     12,
		CleanupHours:     24,
	}
}

const defaultNowPlayingTTL = 15 * time.Minute

// UsageScheduler combines a configured sleep window with actual observed UI/API
// and playback/scrobble activity to gate heavy background maintenance batches.
type UsageScheduler struct {
	mu              sync.RWMutex
	cfg             SleepConfig
	lastActivity    time.Time
	nowPlaying      atomic.Int64
	nowPlayingUntil atomic.Int64
	nowPlayingTTL   time.Duration
	nowFn           func() time.Time
	httpClient      *http.Client
}

func normalizeSleepConfig(cfg SleepConfig) SleepConfig {
	def := DefaultSleepConfig()
	if strings.TrimSpace(cfg.WindowStart) == "" {
		cfg.WindowStart = def.WindowStart
	}
	if strings.TrimSpace(cfg.WindowEnd) == "" {
		cfg.WindowEnd = def.WindowEnd
	}
	if cfg.IdleGraceMinutes <= 0 {
		cfg.IdleGraceMinutes = def.IdleGraceMinutes
	}
	return cfg
}

// NewUsageScheduler performs NewUsageScheduler.
func NewUsageScheduler(cfg SleepConfig, now time.Time) *UsageScheduler {
	return &UsageScheduler{
		cfg:           normalizeSleepConfig(cfg),
		lastActivity:  now,
		nowPlayingTTL: defaultNowPlayingTTL,
		nowFn:         time.Now,
		httpClient:    httpclient.NewSafeClient(4 * time.Second),
	}
}

// UpdateConfig implements UpdateConfig.
func (s *UsageScheduler) UpdateConfig(cfg SleepConfig) {
	cfg = normalizeSleepConfig(cfg)
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
}

// Config implements Config.
func (s *UsageScheduler) Config() SleepConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// RecordActivity implements RecordActivity.
func (s *UsageScheduler) RecordActivity(now time.Time) {
	s.mu.Lock()
	s.lastActivity = now
	s.mu.Unlock()
}

func (s *UsageScheduler) currentNow() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// BeginNowPlaying implements BeginNowPlaying.
func (s *UsageScheduler) BeginNowPlaying() {
	ttl := s.nowPlayingTTL
	if ttl <= 0 {
		ttl = defaultNowPlayingTTL
	}
	s.nowPlaying.Add(1)
	s.nowPlayingUntil.Store(s.currentNow().Add(ttl).UnixNano())
}

// EndNowPlaying implements EndNowPlaying.
func (s *UsageScheduler) EndNowPlaying() {
	for {
		cur := s.nowPlaying.Load()
		if cur <= 0 {
			return
		}
		if s.nowPlaying.CompareAndSwap(cur, cur-1) {
			if cur-1 == 0 {
				s.nowPlayingUntil.Store(0)
			}
			return
		}
	}
}

// SetNowPlaying implements SetNowPlaying.
func (s *UsageScheduler) SetNowPlaying(active bool) {
	if active {
		s.BeginNowPlaying()
	} else {
		s.EndNowPlaying()
	}
}

// SetManualSleep implements SetManualSleep.
func (s *UsageScheduler) SetManualSleep(enabled bool) {
	s.mu.Lock()
	s.cfg.ManualSleep = enabled
	s.mu.Unlock()
}

// Mode implements Mode.
func (s *UsageScheduler) Mode(now time.Time) ScheduleMode {
	s.mu.RLock()
	cfg := s.cfg
	last := s.lastActivity
	s.mu.RUnlock()
	playing := s.nowPlaying.Load() > 0
	if playing {
		if until := s.nowPlayingUntil.Load(); until > 0 && s.currentNow().UnixNano() > until {
			s.nowPlaying.Store(0)
			s.nowPlayingUntil.Store(0)
			playing = false
		}
	}

	if cfg.ManualSleep {
		return ScheduleModeSleep
	}
	if !cfg.Enabled || playing {
		return ScheduleModeActive
	}
	windowNow := now
	if tz := strings.TrimSpace(cfg.Timezone); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			windowNow = now.In(loc)
		}
	}
	if !inClockWindow(windowNow, cfg.WindowStart, cfg.WindowEnd) {
		return ScheduleModeActive
	}
	grace := time.Duration(cfg.IdleGraceMinutes) * time.Minute
	if now.Sub(last) < grace {
		return ScheduleModeActive
	}
	return ScheduleModeSleep
}

// ShouldRunHeavyJob allows immediate manual triggers and otherwise runs heavy
// background jobs when actual usage + sleep window enter sleep/idle mode.
func (s *UsageScheduler) ShouldRunHeavyJob(now time.Time, manual bool) bool {
	if manual {
		return true
	}
	return s.Mode(now) == ScheduleModeSleep
}

// FireWebhook implements FireWebhook.
func (s *UsageScheduler) FireWebhook(ctx context.Context, event string, payload any) error {
	s.mu.RLock()
	target := strings.TrimSpace(s.cfg.WebhookURL)
	s.mu.RUnlock()
	if target == "" {
		return nil
	}
	if _, err := httpclient.ValidateExternalURL(target); err != nil {
		return fmt.Errorf("invalid webhook URL: %w", err)
	}
	body, err := json.Marshal(map[string]any{
		"event":     event,
		"timestamp": time.Now().UTC().Format(time.RFC3339),
		"payload":   payload,
	})
	if err != nil {
		return fmt.Errorf("marshal webhook payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("new webhook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := s.httpClient
	if client == nil {
		client = httpclient.NewSafeClient(4 * time.Second)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send webhook: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("webhook %s returned HTTP %d", event, resp.StatusCode)
	}
	return nil
}

func inClockWindow(now time.Time, startStr, endStr string) bool {
	startMin, ok1 := parseHHMM(startStr)
	endMin, ok2 := parseHHMM(endStr)
	if !ok1 || !ok2 {
		return false
	}
	cur := now.Hour()*60 + now.Minute()
	if startMin <= endMin {
		return cur >= startMin && cur < endMin
	}
	return cur >= startMin || cur < endMin
}

func parseHHMM(raw string) (int, bool) {
	hStr, mStr, ok := strings.Cut(strings.TrimSpace(raw), ":")
	if !ok {
		return 0, false
	}
	h, err1 := strconv.Atoi(hStr)
	m, err2 := strconv.Atoi(mStr)
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}
