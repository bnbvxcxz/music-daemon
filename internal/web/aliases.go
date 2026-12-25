package web

import (
	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

type (
	// AcquisitionService aliases app.AcquisitionService.
	AcquisitionService = app.AcquisitionService
	// Backend aliases app.Backend.
	Backend = app.Backend
	// CatalogBackend aliases app.CatalogBackend.
	CatalogBackend = app.CatalogBackend
	// CatalogFetcher aliases app.CatalogFetcher.
	CatalogFetcher = app.CatalogFetcher
	// CatalogService aliases app.CatalogService.
	CatalogService = app.CatalogService
	// HealthQueueBackend aliases app.HealthQueueBackend.
	HealthQueueBackend = app.HealthQueueBackend
	// LibraryBackend aliases app.LibraryBackend.
	LibraryBackend = app.LibraryBackend
	// LibraryService aliases app.LibraryService.
	LibraryService = app.LibraryService
	// MaintenanceService aliases app.MaintenanceService.
	MaintenanceService = app.MaintenanceService
	// SettingsBackend aliases app.SettingsBackend.
	SettingsBackend = app.SettingsBackend
	// SettingsService aliases app.SettingsService.
	SettingsService = app.SettingsService
	// StoreBackend aliases app.StoreBackend.
	StoreBackend = app.StoreBackend
	// UploadService aliases app.UploadService.
	UploadService = app.UploadService
)

type (
	// ActivityView aliases app.ActivityView.
	ActivityView = app.ActivityView
	// AlbumReplaceCandidate aliases app.AlbumReplaceCandidate.
	AlbumReplaceCandidate = app.AlbumReplaceCandidate
	// AlbumReplaceInput aliases app.AlbumReplaceInput.
	AlbumReplaceInput = app.AlbumReplaceInput
	// AlbumTagUpdate aliases app.AlbumTagUpdate.
	AlbumTagUpdate = app.AlbumTagUpdate
	// ArtistDetailView aliases app.ArtistDetailView.
	ArtistDetailView = app.ArtistDetailView
	// ArtistListEntry aliases app.ArtistListEntry.
	ArtistListEntry = app.ArtistListEntry
	// ArtistListImportResult aliases app.ArtistListImportResult.
	ArtistListImportResult = app.ArtistListImportResult
	// ArtistMismatchedAlbum aliases app.ArtistMismatchedAlbum.
	ArtistMismatchedAlbum = app.ArtistMismatchedAlbum
	// ArtistRow aliases app.ArtistRow.
	ArtistRow = app.ArtistRow
	// AuditView aliases app.AuditView.
	AuditView = app.AuditView
	// BackupPreview aliases app.BackupPreview.
	BackupPreview = app.BackupPreview
	// BackupSnapshot aliases app.BackupSnapshot.
	BackupSnapshot = app.BackupSnapshot
	// BatchTrackPatch aliases app.BatchTrackPatch.
	BatchTrackPatch = app.BatchTrackPatch
	// BinaryVersionInfo aliases app.BinaryVersionInfo.
	BinaryVersionInfo = app.BinaryVersionInfo
	// CoverCandidate aliases app.CoverCandidate.
	CoverCandidate = app.CoverCandidate
	// DirectoryConfig aliases app.DirectoryConfig.
	DirectoryConfig = app.DirectoryConfig
	// DiscographyCard aliases app.DiscographyCard.
	DiscographyCard = app.DiscographyCard
	// DiskVolumeInfo aliases app.DiskVolumeInfo.
	DiskVolumeInfo = app.DiskVolumeInfo
	// DownloaderConfig aliases app.DownloaderConfig.
	DownloaderConfig = app.DownloaderConfig
	// DuplicatesView aliases app.DuplicatesView.
	DuplicatesView = app.DuplicatesView
	// FileInspectInfo aliases app.FileInspectInfo.
	FileInspectInfo = app.FileInspectInfo
	// FolderBreadcrumb aliases app.FolderBreadcrumb.
	FolderBreadcrumb = app.FolderBreadcrumb
	// FooterStatus aliases app.FooterStatus.
	FooterStatus = app.FooterStatus
	// HealthCheckItem aliases app.HealthCheckItem.
	HealthCheckItem = app.HealthCheckItem
	// HealthDiagnostics aliases app.HealthDiagnostics.
	HealthDiagnostics = app.HealthDiagnostics
	// HealthJobRow aliases app.HealthJobRow.
	HealthJobRow = app.HealthJobRow
	// HomeView aliases app.HomeView.
	HomeView = app.HomeView
	// ImportListRow aliases app.ImportListRow.
	ImportListRow = app.ImportListRow
	// LabelProfileFetcher aliases app.LabelProfileFetcher.
	LabelProfileFetcher = app.LabelProfileFetcher
	// LabelReleaseRow aliases app.LabelReleaseRow.
	LabelReleaseRow = app.LabelReleaseRow
	// LabelView aliases app.LabelView.
	LabelView = app.LabelView
	// LibraryAlbumRow aliases app.LibraryAlbumRow.
	LibraryAlbumRow = app.LibraryAlbumRow
	// LibraryArtistRow aliases app.LibraryArtistRow.
	LibraryArtistRow = app.LibraryArtistRow
	// LibraryFolderRow aliases app.LibraryFolderRow.
	LibraryFolderRow = app.LibraryFolderRow
	// LibraryGenreRow aliases app.LibraryGenreRow.
	LibraryGenreRow = app.LibraryGenreRow
	// LibraryHealthView aliases app.LibraryHealthView.
	LibraryHealthView = app.LibraryHealthView
	// LibraryQuery aliases app.LibraryQuery.
	LibraryQuery = app.LibraryQuery
	// LibraryScanStatus aliases app.LibraryScanStatus.
	LibraryScanStatus = app.LibraryScanStatus
	// LibraryTrackRow aliases app.LibraryTrackRow.
	LibraryTrackRow = app.LibraryTrackRow
	// LibraryView aliases app.LibraryView.
	LibraryView = app.LibraryView
	// LogEntry aliases app.LogEntry.
	LogEntry = app.LogEntry
	// LogsView aliases app.LogsView.
	LogsView = app.LogsView
	// MergeAlbumSummary aliases app.MergeAlbumSummary.
	MergeAlbumSummary = app.MergeAlbumSummary
	// MergeCollision aliases app.MergeCollision.
	MergeCollision = app.MergeCollision
	// MergePreview aliases app.MergePreview.
	MergePreview = app.MergePreview
	// MissingItemRow aliases app.MissingItemRow.
	MissingItemRow = app.MissingItemRow
	// MonitoringRule aliases domain.MonitoringRule.
	MonitoringRule = domain.MonitoringRule
	// PageMeta aliases app.PageMeta.
	PageMeta = app.PageMeta
	// QuarantineItem aliases app.QuarantineItem.
	QuarantineItem = app.QuarantineItem
	// RecordingFetcher aliases app.RecordingFetcher.
	RecordingFetcher = app.RecordingFetcher
	// ReleaseCalendarItem aliases app.ReleaseCalendarItem.
	ReleaseCalendarItem = app.ReleaseCalendarItem
	// ReleaseDetailView aliases app.ReleaseDetailView.
	ReleaseDetailView = app.ReleaseDetailView
	// ReplaceCandidate aliases app.ReplaceCandidate.
	ReplaceCandidate = app.ReplaceCandidate
	// RootStatus aliases app.RootStatus.
	RootStatus = app.RootStatus
	// SearchView aliases app.SearchView.
	SearchView = app.SearchView
	// SettingsView aliases app.SettingsView.
	SettingsView = app.SettingsView
	// StatsView aliases app.StatsView.
	StatsView = app.StatsView
	// TrackAssignment aliases app.TrackAssignment.
	TrackAssignment = app.TrackAssignment
	// TrackReplaceInput aliases app.TrackReplaceInput.
	TrackReplaceInput = app.TrackReplaceInput
	// TrackRow aliases app.TrackRow.
	TrackRow = app.TrackRow
	// TrackTagUpdate aliases app.TrackTagUpdate.
	TrackTagUpdate = app.TrackTagUpdate
	// TranscodeCheckResult aliases app.TranscodeCheckResult.
	TranscodeCheckResult = app.TranscodeCheckResult
	// UnifiedAlbumHit aliases app.UnifiedAlbumHit.
	UnifiedAlbumHit = app.UnifiedAlbumHit
	// UnifiedArtistHit aliases app.UnifiedArtistHit.
	UnifiedArtistHit = app.UnifiedArtistHit
	// UnifiedTrackHit aliases app.UnifiedTrackHit.
	UnifiedTrackHit = app.UnifiedTrackHit
	// UpgradePolicy aliases app.UpgradePolicy.
	UpgradePolicy = app.UpgradePolicy
	// UploadAlbumGroup aliases app.UploadAlbumGroup.
	UploadAlbumGroup = app.UploadAlbumGroup
	// UploadByteRange aliases app.UploadByteRange.
	UploadByteRange = app.UploadByteRange
	// UploadFileEntry aliases app.UploadFileEntry.
	UploadFileEntry = app.UploadFileEntry
	// UploadSession aliases app.UploadSession.
	UploadSession = app.UploadSession
	// UploadTrackPreview aliases app.UploadTrackPreview.
	UploadTrackPreview = app.UploadTrackPreview
	// UserRow aliases app.UserRow.
	UserRow = app.UserRow
	// UserPreferences aliases app.UserPreferences.
	UserPreferences = app.UserPreferences
	// WantedRow aliases app.WantedRow.
	WantedRow = app.WantedRow
)

var (
	// ErrAlreadyInLibrary aliases app.ErrAlreadyInLibrary.
	ErrAlreadyInLibrary = app.ErrAlreadyInLibrary
	// DefaultDownloaderConfig aliases app.DefaultDownloaderConfig.
	DefaultDownloaderConfig = app.DefaultDownloaderConfig
	// DefaultMonitoringRule aliases app.DefaultMonitoringRule.
	DefaultMonitoringRule = app.DefaultMonitoringRule
	// DefaultUpgradePolicy aliases app.DefaultUpgradePolicy.
	DefaultUpgradePolicy = app.DefaultUpgradePolicy
	// ExportArtistList aliases app.ExportArtistList.
	ExportArtistList = app.ExportArtistList
	// MeetsQualityCutoff aliases app.MeetsQualityCutoff.
	MeetsQualityCutoff = app.MeetsQualityCutoff
	// MergeUnifiedSearch aliases app.MergeUnifiedSearch.
	MergeUnifiedSearch = app.MergeUnifiedSearch
	// NewStoreBackend aliases app.NewStoreBackend.
	NewStoreBackend = app.NewStoreBackend
	// NormalizeDownloaderConfig aliases app.NormalizeDownloaderConfig.
	NormalizeDownloaderConfig = app.NormalizeDownloaderConfig
	// ParseArtistListInput aliases app.ParseArtistListInput.
	ParseArtistListInput = app.ParseArtistListInput
	// QualityProfileForRule aliases app.QualityProfileForRule.
	QualityProfileForRule = app.QualityProfileForRule
	// ShouldMonitorReleaseGroup aliases app.ShouldMonitorReleaseGroup.
	ShouldMonitorReleaseGroup = app.ShouldMonitorReleaseGroup
)

type (
	// UploadImportRequest aliases app.UploadImportRequest.
	UploadImportRequest = app.UploadImportRequest
	// UploadAlbumImportTarget aliases app.UploadAlbumImportTarget.
	UploadAlbumImportTarget = app.UploadAlbumImportTarget
	// UploadTrackOverride aliases app.UploadTrackOverride.
	UploadTrackOverride = app.UploadTrackOverride
)

var (
	// CheckFreeDiskSpace aliases app.CheckFreeDiskSpace.
	CheckFreeDiskSpace = app.CheckFreeDiskSpace
	// DedupeArtistEntries aliases app.DedupeArtistEntries.
	DedupeArtistEntries = app.DedupeArtistEntries
	// GroupUploadTracksByAlbum aliases app.GroupUploadTracksByAlbum.
	GroupUploadTracksByAlbum = app.GroupUploadTracksByAlbum
	// IsValidLogLevel aliases app.IsValidLogLevel.
	IsValidLogLevel = app.IsValidLogLevel
	// IsValidUploadSessionID aliases app.IsValidUploadSessionID.
	IsValidUploadSessionID = app.IsValidUploadSessionID
	// MergeUploadByteRange aliases app.MergeUploadByteRange.
	MergeUploadByteRange = app.MergeUploadByteRange
	// NewUploadSessionID aliases app.NewUploadSessionID.
	NewUploadSessionID = app.NewUploadSessionID
	// ProbeRootStatus aliases app.ProbeRootStatus.
	ProbeRootStatus = app.ProbeRootStatus
	// SanitizeUploadRelPath aliases app.SanitizeUploadRelPath.
	SanitizeUploadRelPath = app.SanitizeUploadRelPath
	// UploadMu aliases app.UploadMu.
	UploadMu = &app.UploadMu
	// LockUploadSession aliases app.LockUploadSession.
	LockUploadSession = app.LockUploadSession
)

// PaginateSlice delegates to app.PaginateSlice.
func PaginateSlice[T any](items []T, page, limit, defaultLimit int) ([]T, PageMeta) {
	return app.PaginateSlice(items, page, limit, defaultLimit)
}

// BuildPageMeta delegates to app.BuildPageMeta.
func BuildPageMeta(page, limit, total int) PageMeta {
	return app.BuildPageMeta(page, limit, total)
}

// ClampPageLimit delegates to app.ClampPageLimit.
func ClampPageLimit(page, limit, defaultLimit, maxLimit int) (int, int) {
	return app.ClampPageLimit(page, limit, defaultLimit, maxLimit)
}

// DeduplicateMissingCoverAlbums delegates to app.DeduplicateMissingCoverAlbums.
func DeduplicateMissingCoverAlbums(rows []LibraryAlbumRow) []LibraryAlbumRow {
	return app.DeduplicateMissingCoverAlbums(rows)
}

// FilterMissingCoverAlbums delegates to app.FilterMissingCoverAlbums.
func FilterMissingCoverAlbums(rows []LibraryAlbumRow, coverFilter string) []LibraryAlbumRow {
	return app.FilterMissingCoverAlbums(rows, coverFilter)
}

// GroupMissingMBIDTracksByAlbum delegates to app.GroupMissingMBIDTracksByAlbum.
func GroupMissingMBIDTracksByAlbum(tracks []LibraryTrackRow) []app.MissingMBIDAlbumGroup {
	return app.GroupMissingMBIDTracksByAlbum(tracks)
}
