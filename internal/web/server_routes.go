package web

import (
	"context"
	"net/http"
	"strconv"
)

// Handler implements Handler.
func (s *Server) Handler() http.Handler {
	return s.wrapHandler(s.routesMux())
}

func (s *Server) streamDone() <-chan struct{} {
	s.sseMu.Lock()
	defer s.sseMu.Unlock()
	if s.sseDone == nil {
		s.sseDone = make(chan struct{})
	}
	return s.sseDone
}

// CancelStreams closes active SSE log streams so http.Server.Shutdown can drain promptly.
func (s *Server) CancelStreams() {
	if s == nil {
		return
	}
	s.sseMu.Lock()
	if s.sseDone == nil {
		s.sseDone = make(chan struct{})
	}
	if !s.sseClosed {
		s.sseClosed = true
		close(s.sseDone)
	}
	s.sseMu.Unlock()
}

// Shutdown gracefully stops any background tasks owned by the server's backend.
func (s *Server) Shutdown(ctx context.Context) error {
	s.CancelStreams()
	done := make(chan struct{})
	go func() {
		thumbWriteWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
	if s == nil || s.backend == nil {
		return nil
	}
	if sd, ok := s.backend.(interface{ Shutdown(context.Context) error }); ok {
		return sd.Shutdown(ctx)
	}
	return nil
}

func (s *Server) routesMux() *http.ServeMux {
	mux := http.NewServeMux()
	s.registerCoreRoutes(mux)
	s.registerCatalogRoutes(mux)
	s.registerSettingsRoutes(mux)
	return mux
}

func (s *Server) registerCoreRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", s.handleHealth)
	mux.HandleFunc("GET /ping", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if seqProvider, ok := s.backend.(interface{ LibrarySeq() uint64 }); ok {
			w.Header().Set("X-Library-Seq", strconv.FormatUint(seqProvider.LibrarySeq(), 10))
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /status/footer", s.handleFooterStatus)
	mux.HandleFunc("GET /status/scan", s.handleScanProgressStatus)
	mux.HandleFunc("GET /static/{file}", s.handleStaticAsset)
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /setup", s.handleSetupPage)
	mux.HandleFunc("POST /setup", s.handleSetupSubmit)

	// Library
	mux.HandleFunc("GET /library", s.handleLibraryPage)
	mux.HandleFunc("POST /library/scan", s.requireScannable(s.handleLibraryScan))
	mux.HandleFunc("GET /library/merge/preview", s.handleMergePreview)
	mux.HandleFunc("POST /library/merge", s.requireWritable(s.handleMergeAlbums))
	mux.HandleFunc("POST /library/tracks/split", s.handleSplitTracks)
	mux.HandleFunc("POST /library/albums/batch", s.handleBatchAlbums)
	mux.HandleFunc("POST /library/tracks/batch", s.handleBatchTracks)
	mux.HandleFunc("POST /library/sync-starred", s.handleSyncSubsonicStarred)

	// Queue & Activity
	mux.HandleFunc("GET /{$}", s.handleHomePage)
	mux.HandleFunc("GET /activity", s.handleQueuePage)
	mux.HandleFunc("GET /queue", s.handleQueuePage)
	mux.HandleFunc("GET /queue/rows", s.handleQueueRows)
	mux.HandleFunc("GET /activity/mbz/rows", s.handleMBZRows)
	mux.HandleFunc("POST /queue/pause", s.handlePauseQueue)
	mux.HandleFunc("POST /queue/resume", s.handleResumeQueue)
	mux.HandleFunc("POST /queue/{id}/delete", s.handleDeleteWanted)
	mux.HandleFunc("POST /queue/clear", s.handleClearWanted)
	mux.HandleFunc("POST /queue/clear-invalid", s.handleClearInvalidFailedWanted)
	mux.HandleFunc("POST /queue/retry-failed", s.requireWritable(s.handleRetryFailedWanted))
	mux.HandleFunc("POST /activity/missing/grab-all", s.requireWritable(s.handleGrabAllMissing))
	mux.HandleFunc("POST /wanted", s.requireWritable(s.handleAddWanted))
	mux.HandleFunc("POST /wanted/albums/bulk", s.requireWritable(s.handleBulkWantedAlbums))
	mux.HandleFunc("POST /wanted/tracks", s.requireWritable(s.handleAddWantedTracks))
	mux.HandleFunc("POST /wanted/{id}/release-mbid", s.requireWritable(s.handleOverrideReleaseMBID))
	mux.HandleFunc("POST /wanted/{id}/blacklist-retry", s.requireWritable(s.handleBlacklistRetry))
	mux.HandleFunc("POST /wanted/{id}/retry", s.requireWritable(s.handleRetryWanted))
	mux.HandleFunc("POST /wanted/{id}/ytdlp", s.requireWritable(s.handleGrabYtdlp))

	// Search
	mux.HandleFunc("GET /search", s.handleSearchPage)
	mux.HandleFunc("GET /search/results", s.handleSearchResults)
	mux.HandleFunc("POST /search/refresh", s.handleSearchRefresh)
}

func (s *Server) registerCatalogRoutes(mux *http.ServeMux) {
	s.registerArtistRoutes(mux)

	// Labels
	mux.HandleFunc("GET /labels/{mbid}", s.handleLabelDetailPage)
	mux.HandleFunc("GET /labels/{mbid}/results", s.handleLabelResults)
	mux.HandleFunc("POST /labels/{mbid}/refresh", s.handleRefreshLabel)

	// Releases, Release Groups, Tag/Cover Editors & Matching
	mux.HandleFunc("GET /release-groups/mbz/{mbid}", s.handleReleaseGroupDetailPage)
	mux.HandleFunc("GET /releases/mbz/{mbid}", s.handleReleaseDetailPage)
	mux.HandleFunc("GET /api/releases/mbz/{mbid}/tracks", s.handleAPIReleaseTracks)
	mux.HandleFunc("POST /releases/mbz/{mbid}/refresh", s.handleRefreshRelease)
	mux.HandleFunc("GET /releases/{mbid}", s.handleLegacyReleaseRedirect)
	mux.HandleFunc("POST /releases/{mbid}/refresh", s.handleRefreshRelease)
	mux.HandleFunc("GET /albums/meta", s.handleGetAlbumMeta)
	mux.HandleFunc("GET /albums/local/{id}", s.handleLocalAlbumDetailPage)
	mux.HandleFunc("GET /api/albums/local/{id}/tracks", s.handleAPILocalAlbumTracks)
	mux.HandleFunc("POST /albums/local/{id}/tags", s.requireWritable(s.handleUpdateLocalAlbumTags))
	mux.HandleFunc("POST /albums/local/{id}/cover", s.requireWritable(s.handleUpdateLocalAlbumCover))
	mux.HandleFunc("POST /albums/local/{id}/match", s.handleMatchLocalAlbum)
	mux.HandleFunc("GET /albums/local/{id}/replace/candidates", s.handleReplaceLocalAlbumCandidates)
	mux.HandleFunc("POST /albums/local/{id}/replace", s.requireWritable(s.handleReplaceLocalAlbum))
	mux.HandleFunc("POST /releases/mbz/{mbid}/tags", s.requireWritable(s.handleUpdateAlbumTags))
	mux.HandleFunc("POST /releases/mbz/{mbid}/cover", s.requireWritable(s.handleUpdateAlbumCover))
	mux.HandleFunc("POST /releases/mbz/{mbid}/match", s.handleMatchAlbum)
	mux.HandleFunc("GET /releases/mbz/{mbid}/replace/candidates", s.handleReplaceAlbumCandidates)
	mux.HandleFunc("POST /releases/mbz/{mbid}/replace", s.requireWritable(s.handleReplaceAlbum))
	mux.HandleFunc("POST /releases/mbz/{mbid}/unmatch", s.handleUnmatchAlbum)
	mux.HandleFunc("POST /releases/mbz/{mbid}/seed", s.handleSeedRelease)
	mux.HandleFunc("POST /releases/mbz/{mbid}/switch-edition", s.handleSwitchEdition)
	mux.HandleFunc("POST /releases/mbz/{mbid}/grab-missing", s.requireWritable(s.handleGrabMissingReleaseTracks))
	mux.HandleFunc("POST /releases/mbz/{mbid}/reassign", s.requireWritable(s.handleReassignReleaseTracks))
	mux.HandleFunc("POST /releases/{mbid}/tags", s.requireWritable(s.handleUpdateAlbumTags))
	mux.HandleFunc("POST /releases/{mbid}/cover", s.requireWritable(s.handleUpdateAlbumCover))
	mux.HandleFunc("POST /releases/{mbid}/match", s.handleMatchAlbum)
	mux.HandleFunc("GET /releases/{mbid}/replace/candidates", s.handleReplaceAlbumCandidates)
	mux.HandleFunc("POST /releases/{mbid}/replace", s.requireWritable(s.handleReplaceAlbum))
	mux.HandleFunc("POST /releases/{mbid}/unmatch", s.handleUnmatchAlbum)
	mux.HandleFunc("POST /releases/{mbid}/seed", s.handleSeedRelease)
	mux.HandleFunc("POST /releases/{mbid}/switch-edition", s.handleSwitchEdition)
	mux.HandleFunc("POST /releases/{mbid}/grab-missing", s.requireWritable(s.handleGrabMissingReleaseTracks))
	mux.HandleFunc("POST /releases/{mbid}/reassign", s.requireWritable(s.handleReassignReleaseTracks))
	mux.HandleFunc("POST /tracks/{id}/tags", s.requireWritable(s.handleUpdateTrackTags))
	mux.HandleFunc("POST /tracks/{id}/lyrics", s.requireWritable(s.handleSaveTrackLyrics))
	mux.HandleFunc("POST /tracks/{id}/cover", s.requireWritable(s.handleUpdateTrackCover))
	mux.HandleFunc("POST /tracks/{id}/match", s.handleMatchTrack)
	mux.HandleFunc("POST /tracks/{id}/fingerprint", s.handleFingerprintTrack)
	mux.HandleFunc("POST /albums/fingerprint", s.handleFingerprintAlbum)
	mux.HandleFunc("GET /tracks/{id}/replace/candidates", s.handleReplaceTrackCandidates)
	mux.HandleFunc("POST /tracks/{id}/replace", s.requireWritable(s.handleReplaceTrack))
	mux.HandleFunc("POST /tracks/{id}/toggle-cutoff-lock", s.handleToggleTrackCutoffLock)
	mux.HandleFunc("POST /tracks/{id}/toggle-ignore-mb", s.handleToggleTrackIgnoreMBMatching)
	mux.HandleFunc("POST /albums/local/{id}/toggle-ignore-mb", s.handleToggleLocalAlbumIgnoreMBMatching)
	mux.HandleFunc("POST /tracks/{id}/delete", s.requireWritable(s.handleDeleteTrack))
	mux.HandleFunc("GET /match/search", s.handleMatchSearch)

	// Duplicates & Review
	mux.HandleFunc("GET /duplicates", s.handleDuplicatesPage)
	mux.HandleFunc("POST /duplicates/rescan", s.handleRescanDuplicates)
	mux.HandleFunc("POST /duplicates/delete", s.requireWritable(s.handleDeleteDuplicate))
	mux.HandleFunc("POST /duplicates/bulk-delete", s.requireWritable(s.handleBulkDeleteDuplicates))
	mux.HandleFunc("GET /review", s.handleReviewPage)
	mux.HandleFunc("GET /review/cleanup/status", s.handleReviewCleanupStatus)
	mux.HandleFunc("POST /quarantine/fingerprint", s.handleFingerprintQuarantine)

	// Covers, Streams & Diagnostics
	mux.HandleFunc("GET /covers/candidates", s.handleCoverCandidates)
	mux.HandleFunc("GET /covers/local-files", s.handleLocalCoverFiles)
	mux.HandleFunc("GET /covers/local-file", s.handleServeLocalCoverFile)
	mux.HandleFunc("GET /covers/artist", s.handleServeArtistCover)
	mux.HandleFunc("GET /covers/{mbid}", s.handleServeCover)
	mux.HandleFunc("GET /covers/track/{id}", s.handleServeTrackCover)
	mux.HandleFunc("GET /stream/track/{id}", s.handleStreamTrack)
	mux.HandleFunc("GET /stream/quarantine", s.handleStreamQuarantine)
	mux.HandleFunc("GET /tracks/{id}/spectrogram.png", s.handleTrackSpectrogram)
	mux.HandleFunc("GET /tracks/{id}/transcode-check", s.handleTrackTranscodeCheck)
	mux.HandleFunc("GET /tracks/{id}/inspect", s.handleInspectTrack)
}

func (s *Server) registerArtistRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /artists", s.handleArtistsPage)
	mux.HandleFunc("GET /artists/calendar", s.handleArtistsCalendarPage)
	mux.HandleFunc("GET /artists/lookup", s.handleArtistLookup)
	mux.HandleFunc("GET /artists/local", s.handleLocalArtistDetailPage)
	mux.HandleFunc("POST /artists/local/cover", s.requireWritable(s.handleUploadArtistCover))
	mux.HandleFunc("POST /artists/local/match", s.handleMatchLocalArtist)
	mux.HandleFunc("POST /artists/merge", s.handleMergeArtists)
	mux.HandleFunc("POST /artists", s.requireWritable(s.handleAddArtist))
	mux.HandleFunc("POST /artists/import-file", s.requireWritable(s.handleImportArtistList))
	mux.HandleFunc("GET /artists/export", s.handleExportArtistList)
	mux.HandleFunc("POST /artists/bulk-monitoring", s.handleBulkMonitoring)
	mux.HandleFunc("GET /artists/mbz/{mbid}", s.handleArtistDetailPage)
	mux.HandleFunc("POST /artists/mbz/{mbid}/cover", s.requireWritable(s.handleUploadArtistCover))
	mux.HandleFunc("POST /artists/mbz/{mbid}/delete", s.handleDeleteArtist)
	mux.HandleFunc("GET /artists/mbz/{mbid}/discography", s.handleArtistDetailDiscography)
	mux.HandleFunc("POST /artists/mbz/{mbid}/refresh", s.handleArtistRefresh)
	mux.HandleFunc("POST /artists/mbz/{mbid}/auto-match-mismatched", s.requireWritable(s.handleAutoMatchArtistMismatched))
	mux.HandleFunc("POST /artists/mbz/{mbid}/monitoring", s.handleArtistMonitoring)
	mux.HandleFunc("POST /artists/mbz/{mbid}/toggle", s.handleToggleArtist)
	mux.HandleFunc("POST /artists/mbz/{mbid}/check", s.requireWritable(s.handleCheckArtist))
	mux.HandleFunc("GET /artists/{mbid}", s.handleLegacyArtistRedirect)
	mux.HandleFunc("POST /artists/{mbid}/cover", s.requireWritable(s.handleUploadArtistCover))
	mux.HandleFunc("POST /artists/{mbid}/delete", s.handleDeleteArtist)
	mux.HandleFunc("POST /artists/{mbid}/refresh", s.handleArtistRefresh)
	mux.HandleFunc("POST /artists/{mbid}/monitoring", s.handleArtistMonitoring)
	mux.HandleFunc("POST /artists/{mbid}/toggle", s.handleToggleArtist)
	mux.HandleFunc("POST /artists/{mbid}/check", s.requireWritable(s.handleCheckArtist))
}

func (s *Server) registerImportRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /import", s.handleImportPage)
	mux.HandleFunc("POST /import/defaults", s.handleSaveImportDefaults)
	mux.HandleFunc("GET /import/sessions", s.handleImportSessionsPartial)
	mux.HandleFunc("GET /import/sessions/{id}", s.handleImportSessionPage)
	mux.HandleFunc("GET /upload/sessions", s.handleListUploadSessions)
	mux.HandleFunc("POST /upload/session", s.requireWritable(s.handleCreateUploadSession))
	mux.HandleFunc("GET /upload/session/{id}", s.handleGetUploadSession)
	mux.HandleFunc("PUT /upload/session/{id}/chunk", s.requireWritable(s.handleUploadChunk))
	mux.HandleFunc("POST /upload/session/{id}/extract", s.requireWritable(s.handleExtractUploadSession))
	mux.HandleFunc("POST /upload/session/{id}/fingerprint", s.handleFingerprintUploadSession)
	mux.HandleFunc("POST /upload/session/{id}/import", s.requireWritable(s.handleImportUploadSession))
	mux.HandleFunc("POST /upload/session/{id}/remove-album", s.requireWritable(s.handleRemoveUploadAlbum))
	mux.HandleFunc("DELETE /upload/session/{id}", s.handleDeleteUploadSession)
	mux.HandleFunc("POST /upload/session/{id}/delete", s.handleDeleteUploadSession)
}

func (s *Server) registerSettingsRoutes(mux *http.ServeMux) {
	// Settings, Path Rules, Organize & Backup/Restore
	mux.HandleFunc("GET /settings", s.handleSettingsPage)
	mux.HandleFunc("POST /settings/paths", s.handleSavePathRules)
	mux.HandleFunc("POST /settings/upgrades", s.handleSaveUpgradePolicy)
	mux.HandleFunc("POST /settings/downloaders", s.handleSaveDownloaders)
	mux.HandleFunc("POST /settings/covers", s.handleSaveCoverSettings)
	mux.HandleFunc("POST /settings/lyrics", s.handleSaveLyricsSettings)
	mux.HandleFunc("POST /settings/directories", s.handleSaveDirectories)
	mux.HandleFunc("GET /api/fs/browse", s.handleFSBrowse)
	s.registerImportRoutes(mux)
	mux.HandleFunc("GET /settings/preview", s.handlePathPreview)
	mux.HandleFunc("POST /settings/organize/preview", s.handleOrganizePreview)
	mux.HandleFunc("POST /settings/organize/execute", s.requireWritable(s.handleOrganizeExecute))
	mux.HandleFunc("GET /settings/backup", s.handleExportBackup)
	mux.HandleFunc("POST /settings/backup/schedule", s.handleSaveDailyBackup)
	mux.HandleFunc("POST /settings/restore", s.handleImportBackup)
	mux.HandleFunc("POST /settings/test-webhook", s.handleTestWebhook)
	mux.HandleFunc("GET /metrics", s.handleMetrics)
	mux.HandleFunc("POST /settings/extended", s.handleSaveExtendedSettings)
	mux.HandleFunc("POST /settings/sleep", s.handleToggleSleep)
	mux.HandleFunc("POST /settings/replaygain/run", s.handleTriggerReplayGainPass)
	mux.HandleFunc("POST /settings/test-connection", s.handleTestConnection)
	mux.HandleFunc("POST /maintenance/health/slskd/refresh", s.handleRefreshSlskdShares)
	mux.HandleFunc("POST /settings/subsonic/scan", s.handleTriggerSubsonicScan)
	mux.HandleFunc("POST /settings/import-lists", s.handleAddImportList)
	mux.HandleFunc("POST /settings/import-lists/{id}/delete", s.handleDeleteImportList)
	mux.HandleFunc("POST /settings/import-lists/{id}/sync", s.requireWritable(s.handleSyncImportList))
	mux.HandleFunc("POST /settings/presets", s.handleSaveMonitoringPreset)
	mux.HandleFunc("POST /settings/presets/{id}/delete", s.handleDeleteMonitoringPreset)
	mux.HandleFunc("POST /settings/monitoring/reset-legacy", s.handleResetLegacyMonitoringRules)
	mux.HandleFunc("GET /api/preferences", s.handleGetUserPreferences)
	mux.HandleFunc("POST /api/preferences", s.handleSaveUserPreferences)
	mux.HandleFunc("PUT /api/preferences", s.handleSaveUserPreferences)
	mux.HandleFunc("GET /stats", s.handleStatsPage)
	mux.HandleFunc("GET /export/playlist.m3u", s.handleExportM3U)
	mux.HandleFunc("GET /export/album.zip", s.handleDownloadAlbumZIP)
	mux.HandleFunc("GET /export/track/{id}", s.handleDownloadTrack)
	mux.HandleFunc("POST /library/push-playlist", s.handlePushNavidromePlaylist)
	mux.HandleFunc("GET /export/library.csv", s.handleExportCSV)
	mux.HandleFunc("GET /audit", s.handleAuditPage)
	mux.HandleFunc("POST /audit/{id}/undo", s.requireWritable(s.handleUndoAudit))
	mux.HandleFunc("POST /audit/revert-actor", s.requireWritable(s.handleRevertActorAudit))
	mux.HandleFunc("GET /health", s.handleLibraryHealthPage)
	mux.HandleFunc("GET /maintenance/health", s.handleLibraryHealthPage)
	mux.HandleFunc("POST /maintenance/health/storage/refresh", s.handleRefreshStorageDirs)
	mux.HandleFunc("POST /maintenance/health/corrupt/delete-all", s.requireWritable(s.handleDeleteAllCorruptTracks))
	mux.HandleFunc("POST /maintenance/health/corrupt/retry-all", s.requireWritable(s.handleRetryAllCorruptTracks))
	mux.HandleFunc("POST /maintenance/health/corrupt/{id}/retry", s.requireWritable(s.handleRetryCorruptTrack))
	mux.HandleFunc("POST /maintenance/health/jobs/{id}/retry", s.handleRetryHealthJob)
	mux.HandleFunc("POST /maintenance/health/jobs/retry-all", s.handleRetryAllHealthJobs)
	mux.HandleFunc("POST /maintenance/health/jobs/{id}/dismiss", s.handleDismissHealthJob)
	mux.HandleFunc("POST /maintenance/health/jobs/clear", s.handleClearHealthJobs)
	mux.HandleFunc("POST /releases/mbz/{mbid}/delete", s.requireWritable(s.handleDeleteRelease))
	mux.HandleFunc("POST /releases/mbz/{mbid}/lyrics", s.handleBackfillReleaseLyrics)
	mux.HandleFunc("POST /releases/{mbid}/delete", s.requireWritable(s.handleDeleteRelease))
	mux.HandleFunc("POST /releases/{mbid}/lyrics", s.handleBackfillReleaseLyrics)
	mux.HandleFunc("GET /quarantine", s.handleQuarantinePage)
	mux.HandleFunc("POST /quarantine/purge", s.requireWritable(s.handlePurgeQuarantine))
	mux.HandleFunc("POST /quarantine/retry", s.requireWritable(s.handleRetryQuarantine))
	mux.HandleFunc("POST /quarantine/force-import", s.requireWritable(s.handleForceImportQuarantine))
	mux.HandleFunc("POST /stats/queue-upgrades", s.requireWritable(s.handleQueueUpgrades))
	mux.HandleFunc("POST /maintenance/auto-match", s.handleEnqueueMetadataMatch)
	mux.HandleFunc("POST /maintenance/auto-match/reset-cooldowns", s.handleResetMetadataMatchCooldowns)
	mux.HandleFunc("GET /logs", s.handleLogsPage)
	mux.HandleFunc("GET /logs/rows", s.handleLogsRows)
	mux.HandleFunc("GET /logs/stream", s.handleLogsStream)
	mux.HandleFunc("GET /logs/export", s.handleLogsExport)
	mux.HandleFunc("POST /logs/clear", s.handleLogsClear)
	mux.HandleFunc("POST /logs/problems/ack", s.handleLogsProblemsAck)
	mux.HandleFunc("POST /logs/debug", s.handleToggleDebugLogs)
}
