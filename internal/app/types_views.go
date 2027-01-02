package app

import (
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

// LibraryQuery represents LibraryQuery data.
type LibraryQuery struct {
	Tab           string // overview | albums | artists | tracks | genres | folders
	FolderPath    string
	ArtistMode    string // album_artists | track_artists
	Sort          string // ctime | last_added | alb_artist | artist | album | title | year
	Dir           string // asc | desc
	Genre         string
	Query         string
	GroupByRG     bool
	View          string // grid | list
	Starred       bool
	StarredCutoff bool
	Dismissed     bool
	Page          int
	Limit         int
	Cursor        string
}

// PageMeta represents PageMeta data.
type PageMeta struct {
	Page       int
	Limit      int
	Total      int
	TotalPages int
	Start      int
	End        int
	HasPrev    bool
	HasNext    bool
	PrevPage   int
	NextPage   int
	NextCursor string
}

// LibraryScanStatus represents LibraryScanStatus data.
type LibraryScanStatus struct {
	Scanning   bool
	Stage      string
	Done       int
	Total      int
	LastScanAt string
	TrackCount int
	LastError  string
}

// LibraryAlbumRow represents LibraryAlbumRow data.
type LibraryAlbumRow struct {
	ReleaseMBID      string
	ReleaseGroupMBID string
	FirstTrackID     int64
	DetailURL        string
	RemoteDetailURL  string
	AlbumArtist      string
	ArtistMBID       string
	Title            string
	Year             int
	TrackCount       int
	DiscCount        int
	CoverURL         string
	Quality          string
	ReadOnly         bool
	HasLocalCover    bool
	HasEmbeddedCover bool
	HasCachedCover   bool
	TypeBadge        string
	LastAdded        string
	CTime            string
}

// LibraryArtistRow represents LibraryArtistRow data.
type LibraryArtistRow struct {
	Name       string
	MBID       string
	AlbumCount int
	TrackCount int
	LastAdded  string
	CTime      string
}

// LibraryGenreRow represents LibraryGenreRow data.
type LibraryGenreRow struct {
	Name       string
	AlbumCount int
	TrackCount int
}

// LibraryTrackRow represents LibraryTrackRow data.
type LibraryTrackRow struct {
	TrackRow
	ReleaseGroupMBID    string
	ArtistMBID          string
	AlbumArtist         string
	AlbumTitle          string
	Year                int
	Genres              string
	LastAdded           string
	CTime               string
	untaggedAlbumArtist bool
}

// FolderBreadcrumb represents FolderBreadcrumb data.
type FolderBreadcrumb struct {
	Name string
	Path string
}

// LibraryFolderRow represents LibraryFolderRow data.
type LibraryFolderRow struct {
	Name           string
	Path           string
	AlbumCount     int
	TrackCount     int
	SampleCoverURL string
}

// ArtistMergeSuggestion represents an offline candidate merge of duplicate local artists.
type ArtistMergeSuggestion struct {
	SourceArtists []string
	SourceMBIDs   []string
	TargetName    string
	TargetMBID    string
	Reason        string
}

// LibraryView represents LibraryView data.
type LibraryView struct {
	Query             LibraryQuery
	Scan              LibraryScanStatus
	AlbumCount        int
	ArtistCount       int
	TrackCount        int
	GenreCount        int
	ReadOnlyCnt       int
	WritableCnt       int
	Albums            []LibraryAlbumRow
	Artists           []LibraryArtistRow
	MergeSuggestions  []ArtistMergeSuggestion
	MergeCandidates   []MergeCandidateGroup
	Tracks            []LibraryTrackRow
	Genres            []LibraryGenreRow
	Folders           []LibraryFolderRow
	FolderBreadcrumbs []FolderBreadcrumb
	Pagination        PageMeta
	Message           string
	Error             string
}

// MissingItemRow represents MissingItemRow data.
type MissingItemRow struct {
	ReleaseGroupMBID string
	ReleaseMBID      string
	ArtistMBID       string
	ArtistName       string
	Title            string
	PrimaryType      string
	FirstReleaseDate string
	Reason           string
	OwnedTracks      int
	TotalTracks      int
	Partial          bool
}

// MBZSyncRow represents a queued, active, or recent MusicBrainz matching/enrichment job.
type MBZSyncRow struct {
	Source    string
	Kind      string
	Target    string
	DetailURL string
	Status    string
	Attempts  int
	Error     string
	UpdatedAt string
}

// StatusBadgeClass returns the CSS badge modifier class for MBZ sync status.
func (r MBZSyncRow) StatusBadgeClass() string {
	switch r.Status {
	case "ready", "done", string(domain.JobStatusCompleted):
		return "badge-ok"
	case "loading", string(domain.JobStatusRunning), string(domain.JobStatusPending), "queued", "leased":
		return "badge-warn"
	case "error", string(domain.JobStatusFailed), "not_found":
		return "badge-err"
	default:
		return ""
	}
}

// CutoffAlbumGroup groups below-cutoff tracks by album for Activity -> Cutoff Unmet.
type CutoffAlbumGroup struct {
	Key              string
	ArtistName       string
	ArtistMBID       string
	AlbumTitle       string
	ReleaseMBID      string
	ReleaseGroupMBID string
	FirstTrackID     int64
	DetailURL        string
	TrackCount       int
	LowestQuality    string
	LowestRank       int
	Tracks           []LibraryTrackRow
	TrackIDs         []int64
}

// MBZRequestRow represents one entry in the live remote MusicBrainz request log.
type MBZRequestRow struct {
	Timestamp  string
	Method     string
	Path       string
	StatusCode int
	Outcome    string
	DurationMS int64
	RetryAfter string
	Error      string
}

// OutcomeBadgeClass returns a CSS badge class for the MusicBrainz request outcome.
func (r MBZRequestRow) OutcomeBadgeClass() string {
	switch r.Outcome {
	case "ok":
		return "badge-ok"
	case "cache_hit":
		return ""
	case "stale_fallback", "429":
		return "badge-warn"
	case "503", "404", "error":
		return "badge-err"
	default:
		return ""
	}
}

// MBZRequestSummary aggregates counts and breaker state for the MBZ Activity strip.
type MBZRequestSummary struct {
	Total          int
	OK             int
	Status503      int
	Status429      int
	Status404      int
	Errors         int
	CacheHits      int
	StaleFallbacks int
	CacheHitRate   int
	BreakerOpen    bool
	BreakerUntil   string
}

// ClearFailedScope returns the form scope value for clearing failed wanted items.
func (v ActivityView) ClearFailedScope() string { return "failed" }

// ActivityView represents ActivityView data.
type ActivityView struct {
	Tab          string // queue | history | missing | cutoff | mbz_sync
	Filter       string
	CutoffView   string // albums | tracks
	Paused       bool
	QueueCount   int
	HistoryCount int
	MissingCount int
	CutoffCount  int
	MBZSyncCount int
	Items        []WantedRow
	Missing      []MissingItemRow
	CutoffUnmet  []LibraryTrackRow
	CutoffAlbums []CutoffAlbumGroup
	MBZSync      []MBZSyncRow
	MBZRequests  []MBZRequestRow
	MBZSummary   MBZRequestSummary
}

// DuplicatesView represents DuplicatesView data.
type DuplicatesView struct {
	Groups             []scanner.DuplicateGroup
	CrossReleaseGroups []scanner.DuplicateGroup
	Scanning           bool
	HasCached          bool
	ScanPhase          string
	ScanProcessed      int
	ScanTotal          int
	ScanPercent        int
	LastScanAt         string
	LastError          string
	Message            string
}

// BackupSnapshot represents BackupSnapshot data.
type BackupSnapshot struct {
	Version       int                        `json:"version"`
	ExportedAt    string                     `json:"exported_at"`
	Artists       []ArtistRow                `json:"artists"`
	Wanted        []WantedRow                `json:"wanted_items"`
	PathRules     tagger.PathRulesConfig     `json:"path_rules"`
	DefaultRule   domain.MonitoringRule      `json:"default_monitoring_rule"`
	Presets       []domain.MonitoringPreset  `json:"monitoring_presets,omitempty"`
	QueuePaused   bool                       `json:"queue_paused"`
	Directories   *DirectoryConfig           `json:"directories,omitempty"`
	SleepConfig   *worker.SleepConfig        `json:"sleep_config,omitempty"`
	HygieneConfig *worker.HygieneConfig      `json:"hygiene_config,omitempty"`
	ReleasePrefs  *worker.ReleasePreferences `json:"release_prefs,omitempty"`
	UpgradePolicy *UpgradePolicy             `json:"upgrade_policy,omitempty"`
	LyricsConfig  *lyrics.Config             `json:"lyrics_config,omitempty"`
	CoverArt      *coverart.Config           `json:"coverart_config,omitempty"`
	DailyBackup   *worker.DailyBackupConfig  `json:"daily_backup_config,omitempty"`
	ImportLists   []ImportListRow            `json:"import_lists,omitempty"`
}

// ArtistListEntry represents a parsed artist list entry for batch monitoring import.
type ArtistListEntry struct {
	Name           string                 `json:"name"`
	MBID           string                 `json:"mbid,omitempty"`
	Monitored      *bool                  `json:"monitored,omitempty"`
	RuleMode       string                 `json:"rule_mode,omitempty"`
	RulePresetName string                 `json:"preset_name,omitempty"`
	Rule           *domain.MonitoringRule `json:"rule,omitempty"`
}

// ArtistListImportResult summarizes an artist list batch import.
type ArtistListImportResult struct {
	Added         int `json:"added"`
	QueuedResolve int `json:"queued_resolve"`
	Skipped       int `json:"skipped"`
}

// QuarantineItem represents QuarantineItem data.
type QuarantineItem struct {
	Name       string
	Path       string
	SizeBytes  int64
	ModifiedAt string
}

// StatsView represents StatsView data.
type StatsView struct {
	Stats     worker.LibraryStats
	SmartView string
	Tracks    []TrackRow
}

// AuditView represents AuditView data.
type AuditView struct {
	Entries      []worker.AuditEntry
	Actors       []string
	ActionFilter string
	ActorFilter  string
	Message      string
	Error        string
}

// LogEntry represents LogEntry data.
type LogEntry struct {
	ID        int64     `json:"id"`
	Timestamp string    `json:"timestamp"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
	Boundary  bool      `json:"boundary,omitempty"`
	Time      time.Time `json:"-"`
}

// ProblemGroup represents deduplicated warning/error log entries.
type ProblemGroup struct {
	Key      string
	Level    string
	Message  string
	Sample   string
	Count    int
	LastSeen string
	LastTime time.Time
}

// LogsView represents LogsView data.
type LogsView struct {
	Tab           string // all | problems
	Level         string
	Query         string
	Total         int
	Entries       []LogEntry
	Problems      []ProblemGroup
	ProblemsTotal int
	DebugEnabled  bool
	Paused        bool
}

// HomeView represents HomeView data.
type HomeView struct {
	Stats              worker.LibraryStats
	Scan               LibraryScanStatus
	Footer             FooterStatus
	Health             []HealthCheckItem
	RecentAlbums       []LibraryAlbumRow
	ActiveQueue        []WantedRow
	FailedWanted       int
	FailedJobs         int
	QuarantineCnt      int
	ErrorLogCount      int
	WarnLogCount       int
	RecentIssues       []LogEntry
	UpgradeEnabled     bool
	SubsonicConfigured bool
}

// CoverCandidate represents CoverCandidate data.
type CoverCandidate struct {
	URL      string `json:"url"`
	Thumb    string `json:"thumb"`
	Source   string `json:"source"`
	Label    string `json:"label"`
	Width    int    `json:"width,omitempty"`
	Height   int    `json:"height,omitempty"`
	Provider string `json:"provider,omitempty"`
}

// BatchTrackPatch represents BatchTrackPatch data.
type BatchTrackPatch struct {
	Title             string
	Artist            string
	Album             string
	AlbumArtist       string
	Genre             string
	Year              int
	ReleaseMBID       string
	IncludeReadOnlyDB bool
}

// MergeAlbumSummary represents MergeAlbumSummary data.
type MergeAlbumSummary struct {
	FirstTrackID int64  `json:"first_track_id"`
	Title        string `json:"title"`
	AlbumArtist  string `json:"album_artist"`
	ReleaseMBID  string `json:"release_mbid"`
	FolderPath   string `json:"folder_path"`
	Format       string `json:"format"`
	Year         int    `json:"year"`
	TrackCount   int    `json:"track_count"`
	DiscRange    string `json:"disc_range"`
	ReadOnlyCnt  int    `json:"read_only_cnt"`
}

// MergeCollision represents MergeCollision data.
type MergeCollision struct {
	Disc   int      `json:"disc"`
	Track  int      `json:"track"`
	Titles []string `json:"titles"`
}

// MergePreview represents MergePreview data.
type MergePreview struct {
	Albums          []MergeAlbumSummary `json:"albums"`
	TotalTracks     int                 `json:"total_tracks"`
	ReadOnlyTracks  int                 `json:"read_only_tracks"`
	Collisions      []MergeCollision    `json:"collisions"`
	SuggestedTitle  string              `json:"suggested_title"`
	SuggestedArtist string              `json:"suggested_artist"`
	SuggestedMBID   string              `json:"suggested_mbid"`
	RemoteTitle     string              `json:"remote_title,omitempty"`
	RemoteTracks    int                 `json:"remote_tracks,omitempty"`
	RemoteNote      string              `json:"remote_note,omitempty"`
}

// FileInspectInfo represents FileInspectInfo data.
type FileInspectInfo struct {
	TrackID       int64  `json:"track_id"`
	Path          string `json:"path"`
	Title         string `json:"title"`
	Artist        string `json:"artist"`
	Album         string `json:"album"`
	AlbumArtist   string `json:"album_artist"`
	Year          int    `json:"year"`
	Genre         string `json:"genre"`
	Codec         string `json:"codec"`
	BitDepth      int    `json:"bit_depth"`
	SampleRate    int    `json:"sample_rate"`
	BitrateKbps   int    `json:"bitrate_kbps"`
	DurationMS    int    `json:"duration_ms"`
	FileSizeBytes int64  `json:"file_size_bytes"`
	CoverInfo     string `json:"cover_info"`
	ReleaseMBID   string `json:"release_mbid"`
	RecordingMBID string `json:"recording_mbid"`
	ReadOnly      bool   `json:"read_only"`
	QualityLabel  string `json:"quality_label"`
	TrackNumber   int    `json:"track_number"`
	DiscNumber    int    `json:"disc_number"`
	ISRC          string `json:"isrc"`
	Lyrics        string `json:"lyrics"`
	LyricsPlain   string `json:"lyrics_plain,omitempty"`
	LyricsSource  string `json:"lyrics_source,omitempty"`
	AlbumURL      string `json:"album_url,omitempty"`
	ReplayGainDB  string `json:"replaygain_db,omitempty"`
}

// BinaryVersionInfo represents BinaryVersionInfo data.
type BinaryVersionInfo struct {
	Name      string
	Path      string
	Version   string
	Available bool
}

// DiskVolumeInfo represents DiskVolumeInfo data.
type DiskVolumeInfo struct {
	Label      string
	Path       string
	FreeBytes  uint64
	TotalBytes uint64
}

// HealthDiagnostics represents HealthDiagnostics data.
type HealthDiagnostics struct {
	Binaries     []BinaryVersionInfo
	DiskVolumes  []DiskVolumeInfo
	StaleJobs    int
	FailedJobs   int
	FailedWanted int
	ActiveWanted int
	Slskd        domain.SlskdHealthSnapshot
}

// HealthJobRow describes a failed or stale background job shown on Library Health.
type HealthJobRow struct {
	ID             int64
	Kind           string
	Summary        string
	Status         string
	Attempts       int
	MaxAttempts    int
	Error          string
	RunAt          string
	LeaseExpiresAt string
	UpdatedAt      string
	IsStale        bool
}

// MetadataMatchStatusView summarizes background metadata_match queue state, last run, and cooldowns.
type MetadataMatchStatusView struct {
	QueueState        string // idle | pending | running | deferred
	QueueRunAt        string
	QueueError        string
	HasLastSummary    bool
	LastRunAt         string
	LastMatched       int
	LastLowConfidence int
	LastIgnored       int
	LastDeferred      int
	LastTagFailures   int
	ActiveCooldowns   int
}

// QueueBadgeClass returns the CSS badge modifier class for the current queue state.
func (s MetadataMatchStatusView) QueueBadgeClass() string {
	switch s.QueueState {
	case "running", "pending":
		return "badge-ok"
	case "deferred":
		return "badge-warn"
	default:
		return ""
	}
}

// IsDeferred reports whether the auto-match job is currently deferred.
func (s MetadataMatchStatusView) IsDeferred() bool {
	return s.QueueState == "deferred"
}

// MissingMBIDAlbumGroup groups tracks missing a Release MBID by album.
type MissingMBIDAlbumGroup struct {
	Key              string
	ArtistName       string
	AlbumTitle       string
	FirstTrackID     int64
	TrackCount       int
	ReadOnly         bool
	TrackIDs         []int64
	CooldownActive   bool
	CooldownAttempts int
	CooldownUntil    string
	CooldownReason   string
}

// MissingCoverCounts summarizes cover-art states across missing-cover rows.
type MissingCoverCounts struct {
	NoCover      int
	EmbeddedOnly int
	SidecarOnly  int
	CachedOnly   int
}

// LibraryHealthView represents LibraryHealthView data.
type LibraryHealthView struct {
	CorruptTracks       []LibraryTrackRow
	MissingTags         []LibraryTrackRow
	MissingMBIDs        []LibraryTrackRow
	MissingMBIDAlbums   []MissingMBIDAlbumGroup
	MissingMBIDView     string // albums | tracks
	MetadataMatchStatus MetadataMatchStatusView
	MissingCovers       []LibraryAlbumRow
	MissingCoverCounts  MissingCoverCounts
	CoverFilter         string // "" | embedded_only | cached_only | sidecar_only
	CorruptTotal        int
	MissingTagsTotal    int
	MissingMBIDsTotal   int
	MissingCoversTotal  int
	JobsTotal           int
	Jobs                []HealthJobRow
	Diagnostics         HealthDiagnostics
}

// StorageLargeAlbumBytes is the threshold (500 MiB) for the "Hi-Res / Large" storage filter.
const StorageLargeAlbumBytes int64 = 500 << 20

// StorageQuery holds query parameters for the Storage visualizer tab.
type StorageQuery struct {
	Mode   string // artists | albums
	Sort   string // size | tracks | plays
	Filter string // all | large | never_played | dead_weight
}

// StorageArtistRow holds display metrics for an artist in the Storage visualizer.
type StorageArtistRow struct {
	Name           string
	ArtistMBID     string
	DetailURL      string
	TotalBytes     int64
	Percent        float64
	AlbumCount     int
	TrackCount     int
	DominantFormat string
	QualityLabel   string
	Color          string
}

// StorageAlbumRow holds display metrics for an album in the Storage visualizer.
type StorageAlbumRow struct {
	AlbumKey         string
	Title            string
	AlbumArtist      string
	ArtistMBID       string
	ReleaseMBID      string
	ReleaseGroupMBID string
	FirstTrackID     int64
	DetailURL        string
	TotalBytes       int64
	Percent          float64
	TrackCount       int
	QualityLabel     string
	DirPath          string
	ReadOnly         bool
	PlayCount        int64
	HasPlayCount     bool
}

// StorageBarSegment represents one slice of the horizontal stacked bar chart.
type StorageBarSegment struct {
	Label      string
	DetailURL  string
	TotalBytes int64
	Percent    float64
	Color      string
	IsOther    bool
}

// StorageDirRow summarizes disk usage and free/total space for a configured directory.
type StorageDirRow struct {
	Label      string
	Path       string
	SizeBytes  int64
	FreeBytes  uint64
	TotalBytes uint64
	HasDisk    bool
	Exists     bool
}

// StorageView aggregates all data for the /maintenance/health?tab=storage tab.
type StorageView struct {
	Mode              string
	Sort              string
	Filter            string
	TotalBytes        int64
	TrackCount        int
	AlbumCount        int
	ArtistCount       int
	Artists           []StorageArtistRow
	Albums            []StorageAlbumRow
	StackedSegments   []StorageBarSegment
	Dirs              []StorageDirRow
	DirsCachedAt      string
	PlayCountsEnabled bool
	PlayCountsOK      bool
	PlayCountsStatus  string
	LargeCount        int
	NeverPlayedCount  int
	DeadWeightCount   int
}

// TrackAssignment represents TrackAssignment data.
type TrackAssignment struct {
	TrackID          int64
	Path             string
	DiscNumber       int
	TrackNumber      int
	RecordingMBID    string
	ReleaseTrackMBID string
	Title            string
}

// TrackReplaceInput represents TrackReplaceInput data.
type TrackReplaceInput struct {
	Mode        string
	PreferYtdlp bool
	UploadPath  string
	Filename    string
	Peer        string
}

// AlbumReplaceInput represents album-level replacement or upgrade request parameters.
type AlbumReplaceInput struct {
	Mode        string
	Query       string
	Peer        string
	Dir         string
	PreferYtdlp bool
}

// AlbumReplaceCandidate describes a Soulseek folder candidate returned by manual album replace search.
type AlbumReplaceCandidate struct {
	Source            string
	Peer              string
	Dir               string
	FileCount         int
	AvgBitrateKbps    int
	Ext               string
	SampleFiles       []string
	UploadSpeed       int64
	QueueLength       int
	HasFreeUploadSlot bool
}

// ReplaceCandidate represents ReplaceCandidate data.
type ReplaceCandidate struct {
	Source      string
	Peer        string
	Filename    string
	BitrateKbps int
	DurationMS  int
	Ext         string
}

// LabelReleaseRow represents LabelReleaseRow data.
type LabelReleaseRow struct {
	MBID         string
	Title        string
	ArtistCredit string
	PrimaryType  string
	ReleaseDate  string
	StatusLabel  string // Owned | Wanted | Missing
}

// LabelView represents LabelView data.
type LabelView struct {
	MBID           string
	Name           string
	Type           string
	Country        string
	Disambiguation string
	Status         string // idle | loading | ready | error
	UpdatedAt      string
	Error          string
	Links          []mb.ExternalLink
	Releases       []LabelReleaseRow
}

// UserRow represents UserRow data.
type UserRow struct {
	ID        int64
	Username  string
	Role      string
	CreatedAt string
}

// UserPreferences stores per-user UI preferences persisted in Postgres for multi-device sync.
type UserPreferences struct {
	ThemeMode   string            `json:"theme_mode,omitempty"`
	ThemePreset string            `json:"theme_preset,omitempty"`
	ThemeCustom map[string]string `json:"theme_custom,omitempty"`
	Density     string            `json:"density,omitempty"`
	LibraryTab  string            `json:"library_tab,omitempty"`
	LibrarySort string            `json:"library_sort,omitempty"`
	LibraryDir  string            `json:"library_dir,omitempty"`
	LibraryView string            `json:"library_view,omitempty"`
	SearchScope string            `json:"search_scope,omitempty"`
}
