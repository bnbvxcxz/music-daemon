package app

import (
	"context"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/lyrics"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/subsonic"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

// CatalogFetcher represents CatalogFetcher data.
type CatalogFetcher interface {
	SearchCatalog(ctx context.Context, query string) (mb.CatalogSearchResult, error)
	GetArtistProfile(ctx context.Context, mbid string) (mb.ArtistProfile, error)
	GetRelease(ctx context.Context, mbid string) (domain.Release, error)
	GetReleaseGroupReleases(ctx context.Context, rgMBID string) ([]domain.Release, error)
	ResolveBestRelease(ctx context.Context, rgMBID string) (domain.Release, error)
	SearchReleases(ctx context.Context, query string, limit int) ([]domain.Release, error)
	SearchRecordings(ctx context.Context, query string, limit int) ([]mb.RecordingSearchHit, error)
}

// HealthQueueBackend groups queue, home, quarantine, and duplicate status operations.
type HealthQueueBackend interface {
	ListWanted(ctx context.Context, statusFilter string) ([]WantedRow, error)
	AddWanted(ctx context.Context, kind domain.WantedKind, mbid, artistName, title string) (int64, error)
	AddReleaseWanted(ctx context.Context, mbid, artistName, title, mode string) (int64, error)
	OverrideReleaseMBID(ctx context.Context, wantedID int64, releaseMBID string) error
	BlacklistPeerAndRetry(ctx context.Context, wantedID int64) error
	PruneDisallowedWanted(ctx context.Context) (int, error)
	GrabViaYtdlp(ctx context.Context, wantedID int64) error
	IsQueuePaused(ctx context.Context) (bool, error)
	SetQueuePaused(ctx context.Context, paused bool) error
	FooterStatus(ctx context.Context) FooterStatus
	RecordUIActivity(now time.Time)
	GetHome(ctx context.Context) (HomeView, error)
	GetActivity(ctx context.Context, tab, filter string) (ActivityView, error)
	GetDuplicatesView(ctx context.Context) (DuplicatesView, error)
	TriggerDuplicatesRescan(ctx context.Context) error
	ListDuplicates(ctx context.Context) ([]scanner.DuplicateGroup, error)
	RescanDuplicates(ctx context.Context) ([]scanner.DuplicateGroup, error)
	DeleteDuplicate(ctx context.Context, path string) error
	DeleteDuplicatesBulk(ctx context.Context, paths []string) (int, error)
	QueueQualityUpgrades(ctx context.Context) (int, error)
	ListQuarantine(ctx context.Context) ([]QuarantineItem, error)
	PurgeQuarantine(ctx context.Context, path string) error
	RetryQuarantine(ctx context.Context, path string) error
}

// CatalogBackend groups artist monitoring, search, calendar, and MusicBrainz catalog views.
type CatalogBackend interface {
	ListArtists(ctx context.Context) ([]ArtistRow, error)
	AddArtist(ctx context.Context, mbid, name string) error
	AddArtistWithRule(ctx context.Context, mbid, name string, rule MonitoringRule) error
	AddArtistWithAssignment(ctx context.Context, mbid, name string, assignment domain.ArtistRuleAssignment) error
	ImportArtistList(ctx context.Context, entries []ArtistListEntry, rule MonitoringRule) (ArtistListImportResult, error)
	ToggleArtist(ctx context.Context, mbid string) error
	UpdateArtistRule(ctx context.Context, mbid string, rule MonitoringRule) error
	UpdateArtistRuleAssignment(ctx context.Context, mbid string, assignment domain.ArtistRuleAssignment) error
	BulkUpdateArtistRules(ctx context.Context, mbids []string, rule MonitoringRule) error
	BulkUpdateArtistRuleAssignments(ctx context.Context, mbids []string, assignment domain.ArtistRuleAssignment) error
	TriggerArtistCheck(ctx context.Context, mbid string) error
	GetArtistDetail(ctx context.Context, mbid string) (ArtistDetailView, error)
	GetLocalArtistDetail(ctx context.Context, name string, triggerRemote bool) (ArtistDetailView, error)
	RefreshArtistDetail(ctx context.Context, mbid string) error
	ResolveArtistCover(ctx context.Context, mbid, name string) (localPath string, imageBytes []byte, ext string)
	SaveArtistCover(ctx context.Context, mbid, name string, data []byte, ext string) error
	GetReleaseCalendar(ctx context.Context) ([]ReleaseCalendarItem, error)
	GetSearch(ctx context.Context, query string) (SearchView, error)
	RefreshSearch(ctx context.Context, query string) error
	GetReleaseDetail(ctx context.Context, mbid string) (ReleaseDetailView, error)
	GetReleaseGroupDetail(ctx context.Context, rgMBID, selectedReleaseMBID string) (ReleaseDetailView, error)
	GetLocalAlbumDetail(ctx context.Context, trackID int64) (ReleaseDetailView, error)
	RefreshReleaseDetail(ctx context.Context, mbid string) error
	GenerateReleaseSeed(ctx context.Context, releaseMBID string) (worker.TracklistSeed, error)
	SwitchReleaseEdition(ctx context.Context, currentReleaseMBID, newReleaseMBID string) error
	SearchMatchCandidates(ctx context.Context, kind, query string) ([]domain.Release, []mb.RecordingSearchHit, error)
}

// LibraryBackend groups local library browsing, scanning, tagging, covers, and exports.
type LibraryBackend interface {
	GetLibrary(ctx context.Context, q LibraryQuery) (LibraryView, error)
	TriggerLibraryScan(ctx context.Context) error
	GetStats(ctx context.Context, smartView string) (StatsView, error)
	ExportPlaylistM3U(ctx context.Context, smartView string) (string, error)
	ExportInventoryCSV(ctx context.Context) (string, error)
	ResolveCover(ctx context.Context, mbid string) (localPath string, imageBytes []byte, ext string)
	ResolveTrackCover(ctx context.Context, trackID int64) (localPath string, imageBytes []byte, ext string)
	UpdateAlbumTags(ctx context.Context, releaseMBID string, upd AlbumTagUpdate) error
	UpdateAlbumCover(ctx context.Context, releaseMBID string, data []byte, ext string, embed bool) error
	UpdateLocalAlbumTags(ctx context.Context, trackID int64, upd AlbumTagUpdate) error
	UpdateLocalAlbumCover(ctx context.Context, trackID int64, data []byte, ext string, embed bool) error
	MatchAlbum(ctx context.Context, currentReleaseMBID, newReleaseMBID string) error
	MatchLocalAlbum(ctx context.Context, firstTrackID int64, newReleaseMBID string) error
	UpdateTrackTags(ctx context.Context, trackID int64, upd TrackTagUpdate) error
	UpdateTrackCover(ctx context.Context, trackID int64, data []byte, ext string) error
	MatchTrack(ctx context.Context, trackID int64, recordingMBID, releaseMBID, releaseTrackMBID string) error
	DeleteRelease(ctx context.Context, releaseMBID string) (int, error)
	BackfillReleaseLyrics(ctx context.Context, releaseMBID string) error
}

// SettingsBackend groups configuration, backup, audit, and initial setup operations.
type SettingsBackend interface {
	GetSettings(ctx context.Context) (SettingsView, error)
	SavePathRules(ctx context.Context, rules tagger.PathRulesConfig, defaultRule MonitoringRule) error
	ListMonitoringPresets(ctx context.Context) ([]domain.MonitoringPreset, error)
	SaveMonitoringPreset(ctx context.Context, preset domain.MonitoringPreset) (domain.MonitoringPreset, error)
	DeleteMonitoringPreset(ctx context.Context, id int64) error
	ResetLegacyCustomArtistsToDefault(ctx context.Context, albumEPOnly bool) (int, error)
	PreviewOrganize(ctx context.Context) (tagger.OrganizePlan, error)
	ExecuteOrganize(ctx context.Context) (int, error)
	ExportBackup(ctx context.Context) (BackupSnapshot, error)
	ImportBackup(ctx context.Context, snap BackupSnapshot) error
	ListAudit(ctx context.Context, actionFilter string) ([]worker.AuditEntry, error)
	UndoAudit(ctx context.Context, id int64) error
	SaveExtendedSettings(ctx context.Context, sleepCfg worker.SleepConfig, hygieneCfg worker.HygieneConfig, prefs worker.ReleasePreferences) error
	ToggleSleepMode(ctx context.Context, manualSleep bool) error
	TriggerReplayGainPass(ctx context.Context) (int, error)
	SaveDownloaderConfig(ctx context.Context, cfg DownloaderConfig) error
	SaveUpgradePolicy(ctx context.Context, policy UpgradePolicy) error
	SaveDirectoryConfig(ctx context.Context, cfg DirectoryConfig) error
	IsInitialSetupDone(ctx context.Context) bool
	MarkInitialSetupDone(ctx context.Context) error
}

// Backend composes all domain-scoped web backend interfaces.
type Backend interface {
	HealthQueueBackend
	CatalogBackend
	LibraryBackend
	SettingsBackend

	LibraryService
	CatalogService
	AcquisitionService
	MaintenanceService
	SettingsService
	UploadService
}

// LibraryService groups extended library mutation, inspection, merge, and batch operations.
type LibraryService interface {
	MergeAlbums(ctx context.Context, firstTrackIDs []int64, targetTitle, targetAlbumArtist, targetReleaseMBID string) (int, error)
	MergeAlbumsEx(ctx context.Context, firstTrackIDs []int64, targetTitle, targetAlbumArtist, targetReleaseMBID string, autoDiscs bool) (int, error)
	MergePreview(ctx context.Context, firstTrackIDs []int64, compareMBID string) (MergePreview, error)
	ProposeAlbumCovers(ctx context.Context, releaseMBID string, trackID int64) []CoverCandidate
	ListLocalDirectoryImages(ctx context.Context, releaseMBID string, trackID int64) []string
	ResolveLocalDirectoryImage(ctx context.Context, releaseMBID string, trackID int64, name string) (string, error)
	SaveTrackLyrics(ctx context.Context, trackID int64, lyrics, mode string) error
	ToggleTrackCutoffLock(ctx context.Context, trackID int64) (bool, error)
	ToggleTrackIgnoreMBMatching(ctx context.Context, trackID int64) (bool, error)
	ToggleLocalAlbumIgnoreMBMatching(ctx context.Context, firstTrackID int64) (bool, error)
	BatchAlbumAction(ctx context.Context, firstTrackIDs []int64, action string) (int, error)
	BatchTrackAction(ctx context.Context, trackIDs []int64, action string, patch BatchTrackPatch) (int, error)
	DeleteTrack(ctx context.Context, trackID int64) error
	ExportMultiM3U(ctx context.Context, trackIDs, albumFirstTrackIDs []int64) (string, error)
	InspectTrack(ctx context.Context, trackID int64) (FileInspectInfo, error)
	GetLibraryHealth(ctx context.Context) (LibraryHealthView, error)
	GetLibraryHealthTab(ctx context.Context, tab string, page, limit int) (LibraryHealthView, error)
	RetryHealthJob(ctx context.Context, jobID int64) error
	RetryAllHealthJobs(ctx context.Context) (int64, error)
	DismissHealthJob(ctx context.Context, jobID int64) error
	ClearHealthJobs(ctx context.Context) (int64, error)
	UnmatchAlbum(ctx context.Context, releaseMBID string) (int, error)
	SplitTracksToAlbum(ctx context.Context, trackIDs []int64, newTitle, newArtist string) (int, error)
	GrabMissingReleaseTracks(ctx context.Context, releaseMBID string) (int, error)
	ReplaceTrack(ctx context.Context, trackID int64, in TrackReplaceInput) (string, error)
	ReassignReleaseTracks(ctx context.Context, releaseMBID string, assignments []TrackAssignment) (int, error)
	SearchReplaceCandidates(ctx context.Context, trackID int64) ([]ReplaceCandidate, error)
	SearchAlbumReplaceCandidates(ctx context.Context, releaseMBID string, firstTrackID int64, query string) ([]AlbumReplaceCandidate, error)
	ReplaceAlbum(ctx context.Context, releaseMBID string, firstTrackID int64, in AlbumReplaceInput) (string, error)
	FetchRemoteCover(ctx context.Context, mbid string) ([]byte, string)
	TrackStreamPath(ctx context.Context, trackID int64) (string, DownloaderConfig, string, error)
	QuarantineStreamPath(path string) (string, error)
	SetNowPlaying(active bool)
	TrackSpectrogramPNG(ctx context.Context, trackID int64) ([]byte, error)
	CheckTrackTranscode(ctx context.Context, trackID int64) (TranscodeCheckResult, error)
}

// CatalogService groups extended artist and label catalog operations.
type CatalogService interface {
	DeleteArtist(ctx context.Context, mbid string) error
	GetLabelDetail(ctx context.Context, mbid string) (LabelView, error)
	RefreshLabelDetail(ctx context.Context, mbid string) error
}

// AcquisitionService groups extended queue, quarantine, and import-list operations.
type AcquisitionService interface {
	DeleteWanted(ctx context.Context, id int64) error
	ClearWanted(ctx context.Context, scope string) (int, error)
	GrabAllMissing(ctx context.Context) (int, error)
	RetryFailedWanted(ctx context.Context) (int, error)
	ForceImportQuarantine(ctx context.Context, path, releaseMBID string) error
	ListImportLists(ctx context.Context) ([]ImportListRow, error)
	AddImportList(ctx context.Context, name, kind, source string) error
	DeleteImportList(ctx context.Context, id int64) error
	SyncImportListNow(ctx context.Context, id int64) (int, error)
	FingerprintQuarantine(ctx context.Context, path string) ([]worker.AcoustIDMatch, error)
	FingerprintTrack(ctx context.Context, trackID int64) ([]worker.AcoustIDMatch, error)
	FingerprintAlbumTracks(ctx context.Context, trackIDs []int64) ([]worker.AcoustIDMatch, error)
}

// MaintenanceService groups diagnostics, root status, and OpenSubsonic sync operations.
type MaintenanceService interface {
	PingDB(ctx context.Context) error
	RootsWritableStatus(ctx context.Context) (ok bool, reason string)
	TestConnections(ctx context.Context) []HealthCheckItem
	RefreshSlskdShares(ctx context.Context) error
	TriggerSubsonicScan(ctx context.Context) (subsonic.ScanStatus, error)
	GetSubsonicStatus(ctx context.Context) (subsonic.ScanStatus, error)
	PushPlaylistToNavidrome(ctx context.Context, name string, trackIDs, albumFirstTrackIDs []int64) (int, error)
	SyncSubsonicStarred(ctx context.Context) (int, error)
	ListAuditFiltered(ctx context.Context, actionFilter, actorFilter string) ([]worker.AuditEntry, []string, error)
	ListAuditPage(ctx context.Context, actionFilter, actorFilter string, limit int, cursorID int64) ([]worker.AuditEntry, []string, int, int64, error)
	RevertAuditByActor(ctx context.Context, actor string) (worker.ActorRevertSummary, error)
	DeleteAllCorruptTracks(ctx context.Context) (deleted int, skippedRO int, err error)
	RetryCorruptTrack(ctx context.Context, trackID int64) (fixed bool, err error)
	RetryAllCorruptTracks(ctx context.Context) (checked int, fixed int, err error)
}

// SettingsService groups extended configuration operations.
type SettingsService interface {
	GetCoverArtConfig(ctx context.Context) coverart.Config
	SaveCoverArtConfig(ctx context.Context, cfg coverart.Config) error
	GetLyricsConfig(ctx context.Context) lyrics.Config
	SaveLyricsConfig(ctx context.Context, cfg lyrics.Config) error
}

// UploadService groups chunked upload session management, extraction, and import.
type UploadService interface {
	UploadRoot(ctx context.Context) string
	SaveUploadSession(ctx context.Context, sess *UploadSession) error
	LoadUploadSession(ctx context.Context, id string) (*UploadSession, error)
	CleanupExpiredUploadSessions(ctx context.Context) int
	ListUploadSessions(ctx context.Context) []UploadSession
	StartUploadExtract(id string)
	RunUploadExtract(id string)
	ResolveUploadTrackPath(sessDir, relPath string) string
	StartUploadImport(id string, req UploadImportRequest)
	RunUploadImport(id string, req UploadImportRequest)
	AcoustIDClient(ctx context.Context) *worker.AcoustIDClient
}
