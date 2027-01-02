// Package app implements the application service layer, catalog/library
// orchestration, upload processing, and settings persistence for music-daemon.
package app

import (
	"regexp"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

// WantedRow represents WantedRow data.
type WantedRow struct {
	ID               int64
	Kind             domain.WantedKind
	ReleaseMBID      string
	ReleaseGroupMBID string
	RecordingMBID    string
	ArtistName       string
	ArtistMBID       string
	Title            string
	Status           domain.WantedStatus
	SlskdUsername    string
	StagedPath       string
	FailedPeers      []string
	LastError        string
	UpdatedAt        string
	ProgressPct      int
	ProgressLabel    string
}

var (
	reErrReleaseGroupMBID = regexp.MustCompile(`(?i)(?:release-group/|release_group_mbid["'\s:=]+)([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)
	reErrReleaseMBID      = regexp.MustCompile(`(?i)(?:release/|release_mbid["'\s:=]+)([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)
	reErrRecordingMBID    = regexp.MustCompile(`(?i)(?:recording/|recording_mbid["'\s:=]+)([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})`)
)

func extractTypedMBIDFromText(raw string) (kind, mbid string) {
	if raw == "" {
		return "", ""
	}
	for _, pat := range []struct {
		kind string
		re   *regexp.Regexp
	}{
		{"release_group", reErrReleaseGroupMBID},
		{"release", reErrReleaseMBID},
		{"recording", reErrRecordingMBID},
	} {
		if m := pat.re.FindStringSubmatch(raw); len(m) == 2 {
			norm := domain.NormalizeMBID(m[1])
			if domain.IsValidMBID(norm) {
				return pat.kind, norm
			}
		}
	}
	return "", ""
}

func (w WantedRow) resolveActiveMBID() (kind, mbid string) {
	switch w.Kind {
	case domain.WantedKindRelease:
		if w.ReleaseMBID != "" {
			return "release", w.ReleaseMBID
		}
		if w.ReleaseGroupMBID != "" {
			return "release_group", w.ReleaseGroupMBID
		}
	case domain.WantedKindReleaseGroup:
		if w.ReleaseGroupMBID != "" {
			return "release_group", w.ReleaseGroupMBID
		}
		if w.ReleaseMBID != "" {
			return "release", w.ReleaseMBID
		}
	}
	if w.RecordingMBID != "" {
		return "recording", w.RecordingMBID
	}
	if w.ReleaseMBID != "" {
		return "release", w.ReleaseMBID
	}
	if w.ReleaseGroupMBID != "" {
		return "release_group", w.ReleaseGroupMBID
	}
	if ek, em := extractTypedMBIDFromText(w.LastError); em != "" {
		return ek, em
	}
	return string(w.Kind), ""
}

// ActiveMBIDKind returns the MusicBrainz entity kind matching ActiveMBID ("release", "release_group", or "recording").
func (w WantedRow) ActiveMBIDKind() string {
	k, _ := w.resolveActiveMBID()
	return k
}

// ActiveMBID implements ActiveMBID.
func (w WantedRow) ActiveMBID() string {
	_, id := w.resolveActiveMBID()
	return id
}

// FailedPeersJoined implements FailedPeersJoined.
func (w WantedRow) FailedPeersJoined() string {
	return strings.Join(w.FailedPeers, ", ")
}

// IsTerminal reports whether the wanted item is in a terminal status.
func (w WantedRow) IsTerminal() bool {
	return w.Status.IsTerminal()
}

// StatusBadgeClass returns the CSS badge modifier class for queue/activity rows.
func (w WantedRow) StatusBadgeClass() string {
	switch w.Status {
	case domain.WantedStatusImported:
		return "badge-ok"
	case domain.WantedStatusFailed:
		return "badge-err"
	default:
		return ""
	}
}

// HomeStatusBadgeClass returns the CSS badge modifier class for the home page active queue card.
func (w WantedRow) HomeStatusBadgeClass() string {
	switch w.Status {
	case domain.WantedStatusFailed:
		return "badge-err"
	case domain.WantedStatusDownloading:
		return "badge-ok"
	case domain.WantedStatusCanceled, domain.WantedStatusSkipped:
		return ""
	default:
		return "badge-warn"
	}
}

// WantedRetryDecision returns whether the retry action should be shown and its button label.
func WantedRetryDecision(status domain.WantedStatus, slskdUsername string) (show bool, label string) {
	hasPeer := strings.TrimSpace(slskdUsername) != ""
	if status == domain.WantedStatusImported {
		return false, ""
	}
	if hasPeer {
		return true, "Blacklist Peer & Retry"
	}
	if status != domain.WantedStatusPending {
		return true, "Retry"
	}
	return false, ""
}

// ShowRetryButton reports whether the retry/blacklist-retry button should render for this row.
func (w WantedRow) ShowRetryButton() bool {
	show, _ := WantedRetryDecision(w.Status, w.SlskdUsername)
	return show
}

// RetryButtonLabel returns the label for the retry/blacklist-retry button.
func (w WantedRow) RetryButtonLabel() string {
	_, label := WantedRetryDecision(w.Status, w.SlskdUsername)
	return label
}

// UpgradePolicy represents UpgradePolicy data.
type UpgradePolicy struct {
	Enabled            bool `json:"enabled"`              // toggled OFF by default
	MinAgeDays         int  `json:"min_age_days"`         // minimum days since track was added
	CooldownHours      int  `json:"cooldown_hours"`       // cooldown between upgrade attempts
	MaxPerRun          int  `json:"max_per_run"`          // cap per pass to avoid pounding slskd
	SkipReadOnly       bool `json:"skip_read_only"`       // never auto-upgrade read-only mounts
	RequireReleaseMBID bool `json:"require_release_mbid"` // require valid ReleaseMBID
}

// DefaultUpgradePolicy performs DefaultUpgradePolicy.
func DefaultUpgradePolicy() UpgradePolicy {
	return UpgradePolicy{
		Enabled:            false,
		MinAgeDays:         7,
		CooldownHours:      72,
		MaxPerRun:          5,
		SkipReadOnly:       true,
		RequireReleaseMBID: true,
	}
}

// DefaultMonitoringRule delegates to domain.DefaultMonitoringRule.
func DefaultMonitoringRule() domain.MonitoringRule {
	return domain.DefaultMonitoringRule()
}

// ShouldMonitorReleaseGroup delegates to domain.ShouldMonitorReleaseGroup.
func ShouldMonitorReleaseGroup(rule domain.MonitoringRule, rg domain.ReleaseGroup, now time.Time) bool {
	return domain.ShouldMonitorReleaseGroup(rule, rg, now)
}

// QualityProfileForRule performs QualityProfileForRule.
func QualityProfileForRule(rule domain.MonitoringRule) judge.QualityProfile {
	var p judge.QualityProfile
	switch strings.ToLower(strings.TrimSpace(string(rule.QualityProfile))) {
	case "flac_only":
		p = judge.LosslessOnlyProfile()
	case "320_or_better":
		p = judge.QualityProfile{
			Order:   []judge.QualityTier{judge.TierFLACHiRes, judge.TierFLACStandard, judge.TierOtherLossless, judge.TierOpus, judge.TierMP3320, judge.TierM4A320},
			Enabled: []judge.QualityTier{judge.TierFLACHiRes, judge.TierFLACStandard, judge.TierOtherLossless, judge.TierOpus, judge.TierMP3320, judge.TierM4A320},
			Cutoff:  judge.TierMP3320,
		}
	case "any_acceptable":
		p = judge.DefaultQualityProfile()
		p.Cutoff = judge.TierMP3192
	default:
		p = judge.DefaultQualityProfile()
	}
	applyRuleTierOrder(&p, rule.TierOrder)
	applyRuleMaxTier(&p, rule.MaxTier)
	if strings.TrimSpace(rule.CutoffTier) != "" {
		p.Cutoff = judge.QualityTier(strings.TrimSpace(rule.CutoffTier))
	}
	return p
}

func applyRuleTierOrder(p *judge.QualityProfile, rawOrder string) {
	rawOrder = strings.TrimSpace(rawOrder)
	if rawOrder == "" {
		return
	}
	var custom []judge.QualityTier
	seen := make(map[judge.QualityTier]bool)
	for _, part := range strings.Split(rawOrder, ",") {
		t := judge.QualityTier(strings.TrimSpace(part))
		if t != "" && !seen[t] {
			seen[t] = true
			custom = append(custom, t)
		}
	}
	if len(custom) > 0 {
		p.Order = custom
		p.Enabled = append([]judge.QualityTier(nil), custom...)
	}
}

func applyRuleMaxTier(p *judge.QualityProfile, rawMax string) {
	maxTier := strings.TrimSpace(rawMax)
	if maxTier == "" {
		return
	}
	capIdx := -1
	for i, t := range judge.DefaultTierOrder {
		if string(t) == maxTier {
			capIdx = i
			break
		}
	}
	if capIdx < 0 {
		return
	}
	allowed := make(map[judge.QualityTier]bool)
	for i := capIdx; i < len(judge.DefaultTierOrder); i++ {
		allowed[judge.DefaultTierOrder[i]] = true
	}
	p.Order = filterRuleTiers(p.Order, allowed)
	p.Enabled = filterRuleTiers(p.Enabled, allowed)
	if !allowed[p.Cutoff] {
		p.Cutoff = judge.QualityTier(maxTier)
	}
}

func filterRuleTiers(tiers []judge.QualityTier, allowed map[judge.QualityTier]bool) []judge.QualityTier {
	var out []judge.QualityTier
	for _, t := range tiers {
		if allowed[t] {
			out = append(out, t)
		}
	}
	return out
}

// MeetsQualityCutoff reports whether existing meets or exceeds profile.Cutoff
// so satisfied tracks are not downgraded or re-queued.
func MeetsQualityCutoff(existing judge.QualityTier, profile judge.QualityProfile) bool {
	if existing == judge.TierUnknown {
		return false
	}
	exRank := judge.RankTier(existing, profile)
	cutoffRank := judge.RankTier(profile.Cutoff, profile)
	if exRank != int(^uint(0)>>1) {
		return exRank <= cutoffRank
	}
	// If existing is excluded from profile.Order/Enabled (e.g., max_tier caps out flac-hires),
	// never falsely flag a strictly higher-quality tier as below cutoff.
	dEx := defaultTierOrderRank(existing)
	dCut := defaultTierOrderRank(profile.Cutoff)
	if dEx != int(^uint(0)>>1) && dCut != int(^uint(0)>>1) {
		return dEx <= dCut
	}
	return false
}

func defaultTierOrderRank(t judge.QualityTier) int {
	for i, cand := range judge.DefaultTierOrder {
		if cand == t {
			return i
		}
	}
	return int(^uint(0) >> 1)
}

// ArtistRow represents ArtistRow data.
type ArtistRow struct {
	MBID           string
	Name           string
	Monitored      bool
	LastCheckedAt  string
	RuleMode       string `json:"rule_mode,omitempty"`
	RulePresetID   int64  `json:"rule_preset_id,omitempty"`
	RulePresetName string `json:"rule_preset_name,omitempty"`
	Rule           domain.MonitoringRule
	AlbumCount     int
	TrackCount     int
}

// ReleaseCalendarItem represents ReleaseCalendarItem data.
type ReleaseCalendarItem struct {
	ReleaseGroupMBID string
	Title            string
	ArtistMBID       string
	ArtistName       string
	PrimaryType      string
	FirstReleaseDate string
	Owned            bool
}

// UnifiedArtistHit represents UnifiedArtistHit data.
type UnifiedArtistHit struct {
	MBID           string
	Name           string
	Type           string
	Disambiguation string
	Country        string
	InLibrary      bool
	DetailURL      string
	AlbumCount     int
	TrackCount     int
}

// UnifiedAlbumHit represents UnifiedAlbumHit data.
type UnifiedAlbumHit struct {
	MBID             string
	ReleaseGroupMBID string
	ArtistMBID       string
	Title            string
	ArtistName       string
	PrimaryType      string
	FirstReleaseDate string
	CoverURL         string
	DetailURL        string
	LocalDetailURL   string
	InLibrary        bool
	StatusLabel      string
	Quality          string
	TrackCount       int
	FirstTrackID     int64
	ReadOnly         bool
}

// UnifiedTrackHit represents UnifiedTrackHit data.
type UnifiedTrackHit struct {
	ID               int64
	MBID             string
	ReleaseMBID      string
	ReleaseGroupMBID string
	Title            string
	ArtistName       string
	AlbumTitle       string
	DurationMS       int
	QualityLabel     string
	ReadOnly         bool
	InLibrary        bool
}

// SearchView represents SearchView data.
type SearchView struct {
	Query             string
	Scope             string // unified | local | remote
	Status            string // idle | loading | ready | error
	UpdatedAt         string
	Error             string
	ExactTargetURL    string
	Result            mb.CatalogSearchResult
	OwnedMBID         map[string]string
	LocalMatches      map[string]string
	LocalAlbums       []LibraryAlbumRow
	LocalArtists      []LibraryArtistRow
	LocalTracks       []LibraryTrackRow
	UnifiedArtists    []UnifiedArtistHit
	UnifiedAlbums     []UnifiedAlbumHit
	UnifiedTracks     []UnifiedTrackHit
	ArtistPagination  PageMeta
	AlbumPagination   PageMeta
	TrackPagination   PageMeta
	RootsReadOnlyMode bool
}

// DiscographyCard represents DiscographyCard data.
type DiscographyCard struct {
	ReleaseGroup    domain.ReleaseGroup
	CoverURL        string
	StatusLabel     string // Owned | Partial X/Y | Downloading | Not Downloaded | Failed
	OwnedTracks     int
	TotalTracks     int
	ReleaseMBID     string
	FirstTrackID    int64
	Quality         string
	ReadOnly        bool
	LocalDetailURL  string
	AlbumArtist     string
	LocalTrackCount int
	TypeBadge       string
}

// ArtistMismatchedAlbum highlights a local album for an artist whose MusicBrainz
// release group is unmatched or points to a different release group.
type ArtistMismatchedAlbum struct {
	Album      LibraryAlbumRow
	ActualRG   string
	ExpectedRG string
	Reason     string
}

// ArtistDetailView represents ArtistDetailView data.
type ArtistDetailView struct {
	Artist               ArtistRow
	Profile              mb.ArtistProfile
	Status               string
	UpdatedAt            string
	Error                string
	Albums               []DiscographyCard
	SinglesEPs           []DiscographyCard
	Compilations         []DiscographyCard
	LiveBootlegs         []DiscographyCard
	AppearsOn            []DiscographyCard
	LocalAlbums          []LibraryAlbumRow
	LocalAlbumsMain      []LibraryAlbumRow
	LocalEPs             []LibraryAlbumRow
	LocalSingles         []LibraryAlbumRow
	LocalCompilations    []LibraryAlbumRow
	LocalLive            []LibraryAlbumRow
	LocalRemixes         []LibraryAlbumRow
	LocalSoundtracks     []LibraryAlbumRow
	LocalAppearsOn       []LibraryAlbumRow
	UnmatchedLocalAlbums []LibraryAlbumRow
	MismatchedAlbums     []ArtistMismatchedAlbum
	PhotoURL             string
	TrackCount           int
	TotalSizeBytes       int64
	IsLocalOnly          bool
	ArtistTracked        bool
	ShowRemoteMB         bool
	RemoteArtistMBID     string
	NavidromeSynced      bool
	NavidromeURL         string
}

// TrackRow represents TrackRow data.
type TrackRow struct {
	ID               int64
	Path             string
	ReadOnly         bool
	DiscNumber       int
	TrackNumber      int
	Title            string
	AlbumTitle       string
	ArtistCredit     string
	DurationMS       int
	SizeBytes        int64
	QualityLabel     string
	NeedsUpgrade     bool
	IgnoreCutoff     bool
	IgnoreMBMatching bool
	Starred          bool
	Owned            bool
	ReleaseMBID      string
	RecordingMBID    string
	ReleaseTrackMBID string
	ISRC             string
	Lyrics           string
	LyricStatus      string
	AliasTitle       string
	MismatchNote     string
	ShowDiscHeader   bool
}

// ReleaseDetailView represents ReleaseDetailView data.
type ReleaseDetailView struct {
	Release                domain.Release
	ReleaseType            string
	TotalDiscs             int
	OriginalDate           string
	Barcode                string
	CoverURL               string
	Editions               []domain.Release
	ReleaseGroupMBID       string
	PrimaryEditionMBID     string
	IsReleaseGroupView     bool
	SelectedEditionLabel   string
	LocalHasCover          bool
	CAAHasCover            bool
	CAAKnownMissing        bool
	InLibraryEditions      map[string]bool
	ProposedCovers         []CoverCandidate
	Tracks                 []TrackRow
	HasReadOnly            bool
	HasWritable            bool
	LocalAlbum             bool
	IgnoreMBMatching       bool
	FirstTrackID           int64
	LocalURL               string
	RemoteURL              string
	RemoteReleaseMBID      string
	RemoteReleaseGroupMBID string
	DiskFiles              []string
	Syncing                bool
	SyncError              string
	NavidromeSynced        bool
	NavidromeURL           string
	HasAliases             bool
	TracklistSeed          *worker.TracklistSeed
	OwnedTrackCount        int
	MissingTrackCount      int
	TotalDurationMS        int
	Queued                 bool
	QueuedStatus           string
	QueuedTracks           map[string]bool
}

// AlbumTagUpdate represents AlbumTagUpdate data.
type AlbumTagUpdate struct {
	Title         string
	AlbumArtist   string
	Date          string
	OriginalDate  string
	Label         string
	CatalogNumber string
	Barcode       string
	ReleaseType   string
	TotalDiscs    int
	ClearLabel    bool
	ClearBarcode  bool
}

// TrackTagUpdate represents TrackTagUpdate data.
type TrackTagUpdate struct {
	TrackNumber        int
	DiscNumber         int
	Title              string
	AlbumTitle         string
	ArtistCredit       string
	ISRC               string
	Lyrics             string
	LyricsMode         string
	ReleaseTrackMBID   string
	RecordingMBID      string
	ReleaseMBID        string
	ClearISRC          bool
	ClearRecordingMBID bool
	ClearReleaseMBID   bool
	ClearLyrics        bool
}

// FooterStatus represents FooterStatus data.
type FooterStatus struct {
	QueuePaused            bool
	Scanning               bool
	PendingJobs            int
	FailedWanted           int
	QuarantineCnt          int
	ReviewCnt              int
	HealthCnt              int
	ImportErrCnt           int
	ImportWarnCnt          int
	ImportActiveCnt        int
	FreeBytes              uint64
	TotalBytes             uint64
	StorageLabel           string
	SlskdDown              bool
	SlskdConnecting        bool
	SlskdBanned            bool
	SlskdHealth            string
	SlskdNotSharing        bool
	NoDownloaderConfigured bool
	SlskdVersion           string
	SlskdLatestVersion     string
	SlskdUpdateAvailable   bool
	Goroutines             int
	HeapAllocMB            uint64
	ActiveHeavyJobs        int
	SlowRequestCount       int
	HighLoad               bool
	SaturationLabel        string
	SaturationDetail       string
	BuildVersion           string
	BuildCommit            string
}

// HealthCheckItem represents HealthCheckItem data.
type HealthCheckItem struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// DownloaderConfig represents DownloaderConfig data.
type DownloaderConfig struct {
	SlskdURL               string          `json:"slskd_url"`
	SlskdAPIKey            string          `json:"slskd_api_key"`
	SlskdDownloadRoot      string          `json:"slskd_download_root"`
	SlskdLocalDownloadRoot string          `json:"slskd_local_download_root"`
	YtdlpBin               string          `json:"ytdlp_bin"`
	YtdlpCookies           string          `json:"ytdlp_cookies"`
	SubsonicURL            string          `json:"subsonic_url"`
	SubsonicUser           string          `json:"subsonic_user"`
	SubsonicPass           string          `json:"subsonic_pass"`
	AcoustIDAPIKey         string          `json:"acoustid_api_key"`
	ListenBrainzURL        string          `json:"listenbrainz_url"`
	EnabledSources         map[string]bool `json:"enabled_sources,omitempty"`
	Priority               []string        `json:"priority,omitempty"`
}

// DefaultDownloaderConfig returns default source enablement and priority.
func DefaultDownloaderConfig() DownloaderConfig {
	return DownloaderConfig{
		EnabledSources: map[string]bool{
			"slskd":    true,
			"ytdlp":    true,
			"subsonic": true,
			"acoustid": true,
		},
		Priority: []string{"slskd", "ytdlp"},
	}
}

// IsSourceEnabled returns true if the integration or downloader source is enabled.
func (c DownloaderConfig) IsSourceEnabled(name string) bool {
	if len(c.EnabledSources) == 0 {
		return true
	}
	v, ok := c.EnabledSources[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return true
	}
	return v
}

// NormalizeDownloaderConfig fills default enabled states and priority order.
func NormalizeDownloaderConfig(in DownloaderConfig) DownloaderConfig {
	def := DefaultDownloaderConfig()
	enabled := make(map[string]bool, len(def.EnabledSources))
	for k, v := range def.EnabledSources {
		enabled[k] = v
	}
	for k, v := range in.EnabledSources {
		key := strings.ToLower(strings.TrimSpace(k))
		if _, ok := enabled[key]; ok {
			enabled[key] = v
		}
	}
	in.EnabledSources = enabled

	seen := make(map[string]bool)
	var prio []string
	for _, raw := range in.Priority {
		p := strings.ToLower(strings.TrimSpace(raw))
		if (p == "slskd" || p == "ytdlp") && !seen[p] {
			seen[p] = true
			prio = append(prio, p)
		}
	}
	for _, d := range def.Priority {
		if !seen[d] {
			seen[d] = true
			prio = append(prio, d)
		}
	}
	in.Priority = prio
	in.SlskdURL = httpclient.NormalizeBaseURL(in.SlskdURL)
	in.SubsonicURL = httpclient.NormalizeBaseURL(in.SubsonicURL)
	in.ListenBrainzURL = httpclient.NormalizeBaseURL(in.ListenBrainzURL)
	return in
}

// DirectoryConfig represents DirectoryConfig data.
type DirectoryConfig struct {
	MusicRoot     string   `json:"music_root"`
	StagingRoot   string   `json:"staging_root"`
	ReadOnlyRoots []string `json:"read_only_roots"`
}

// SettingsView represents SettingsView data.
type SettingsView struct {
	CoverArt                 coverart.Config
	LyricsConfig             lyrics.Config
	PathRules                tagger.PathRulesConfig
	DefaultRule              domain.MonitoringRule
	MonitoringPresets        []domain.MonitoringPreset
	LegacyCustomRuleCount    int
	LegacyScopeAllCount      int
	LegacyCustomAlbumEPCount int
	OrganizePlan             *tagger.OrganizePlan
	Health                   []HealthCheckItem
	WritableRoots            []string
	ReadOnlyRoots            []string
	PreviewStandard          string
	PreviewComp              string
	PreviewSingle            string
	Message                  string
	Error                    string
	SleepConfig              worker.SleepConfig
	ScheduleMode             string
	HygieneConfig            worker.HygieneConfig
	ReleasePrefs             worker.ReleasePreferences
	Downloaders              DownloaderConfig
	Directories              DirectoryConfig
	UpgradePolicy            UpgradePolicy
	BelowCutoffCount         int
	SlskdConfigured          bool
	SlskdReachable           bool
	SlskdNotSharing          bool
	SlskdSharedFiles         int
	SlskdShareAutoRescan     bool
	SlskdUploadThrottled     bool
	RootStatuses             []RootStatus
	RestorePreview           *BackupPreview
	DailyBackup              worker.DailyBackupConfig
	ImportLists              []ImportListRow
	Users                    []UserRow
}

// ImportListRow represents ImportListRow data.
type ImportListRow struct {
	ID           int64
	Name         string
	Kind         string
	Source       string
	Enabled      bool
	LastSyncedAt string
	LastError    string
}

// RootStatus represents RootStatus data.
type RootStatus struct {
	Path     string
	Mode     string // rw | ro
	Exists   bool
	Writable bool
	Error    string
}

// BackupPreview represents BackupPreview data.
type BackupPreview struct {
	Artists     int    `json:"artists"`
	Wanted      int    `json:"wanted"`
	HasSettings bool   `json:"has_settings"`
	HasDirs     bool   `json:"has_directories"`
	ExportedAt  string `json:"exported_at,omitempty"`
}
