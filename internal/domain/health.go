package domain

import (
	"math"
	"sync"
	"time"
)

// ServiceHealthStatus records the latest probe or runtime health of an external dependency.
type ServiceHealthStatus struct {
	Name      string
	OK        bool
	Detail    string
	CheckedAt time.Time
}

// SlskdHealthSnapshot records cached runtime connectivity, sharing, and update state for slskd.
type SlskdHealthSnapshot struct {
	Configured          bool
	Reachable           bool
	Connecting          bool
	Disconnected        bool
	BanReason           string
	Version             string
	LatestVersion       string
	UpdateAvailable     bool
	SharesLoaded        bool
	ShareCount          int
	SharedDirs          int
	SharedFiles         int
	NotSharing          bool
	ShareAutoRescan     bool
	ShareCacheRetention int
	UploadSlots         int
	UploadSpeedLimit    int
	UploadThrottled     bool
	Detail              string
	CheckedAt           time.Time
}

// HasUploadThrottle reports whether slskd reports both upload slot and speed limits below unthrottled sentinels.
func (s SlskdHealthSnapshot) HasUploadThrottle() bool {
	if s.UploadSlots > 0 || s.UploadSpeedLimit > 0 {
		return s.UploadSlots > 0 && s.UploadSlots < math.MaxInt32 && s.UploadSpeedLimit > 0 && s.UploadSpeedLimit < math.MaxInt32
	}
	return s.UploadThrottled
}

// ServiceHealthRegistry is a thread-safe store of external service health snapshots.
type ServiceHealthRegistry struct {
	mu       sync.RWMutex
	statuses map[string]ServiceHealthStatus
	slskd    SlskdHealthSnapshot
}

// SetSlskd updates the cached slskd connectivity, sharing, and version snapshot.
func (r *ServiceHealthRegistry) SetSlskd(snap SlskdHealthSnapshot) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.slskd = snap
	r.mu.Unlock()
}

// Slskd returns the latest cached slskd snapshot.
func (r *ServiceHealthRegistry) Slskd() SlskdHealthSnapshot {
	if r == nil {
		return SlskdHealthSnapshot{}
	}
	r.mu.RLock()
	snap := r.slskd
	r.mu.RUnlock()
	return snap
}

// NewServiceHealthRegistry creates an initialized ServiceHealthRegistry.
func NewServiceHealthRegistry() *ServiceHealthRegistry {
	return &ServiceHealthRegistry{
		statuses: make(map[string]ServiceHealthStatus),
	}
}

// Set updates the health status for a named service.
func (r *ServiceHealthRegistry) Set(name string, ok bool, detail string) {
	if r == nil || name == "" {
		return
	}
	r.mu.Lock()
	if r.statuses == nil {
		r.statuses = make(map[string]ServiceHealthStatus)
	}
	r.statuses[name] = ServiceHealthStatus{
		Name:      name,
		OK:        ok,
		Detail:    detail,
		CheckedAt: time.Now().UTC(),
	}
	r.mu.Unlock()
}

// Get returns the latest recorded status for a named service.
func (r *ServiceHealthRegistry) Get(name string) (ServiceHealthStatus, bool) {
	if r == nil {
		return ServiceHealthStatus{}, false
	}
	r.mu.RLock()
	st, ok := r.statuses[name]
	r.mu.RUnlock()
	return st, ok
}

// Snapshot returns a copy of all recorded service health statuses.
func (r *ServiceHealthRegistry) Snapshot() map[string]ServiceHealthStatus {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	out := make(map[string]ServiceHealthStatus, len(r.statuses))
	for k, v := range r.statuses {
		out[k] = v
	}
	r.mu.RUnlock()
	return out
}
