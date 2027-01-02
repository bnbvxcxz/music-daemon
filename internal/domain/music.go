// Package domain defines pure MusicBrainz, wanted-queue, and library entities
// shared across packages without coupling to persistence or transport.
package domain

import "strings"

// PrimaryReleaseTypes enumerates the canonical MusicBrainz primary release group types.
var PrimaryReleaseTypes = []string{"Album", "EP", "Single", "Broadcast", "Other"}

// SecondaryReleaseTypes enumerates MusicBrainz secondary release group types excluded by default monitoring.
var SecondaryReleaseTypes = []string{
	"Compilation",
	"Live",
	"Soundtrack",
	"Remix",
	"DJ-mix",
	"Mixtape/Street",
	"Demo",
	"Spokenword",
	"Interview",
	"Audiobook",
	"Audio drama",
	"Field recording",
}

// WantedKind distinguishes full-album releases from standalone recordings (loosies).
type WantedKind string

// Domain status and kind constants.
const (
	// WantedKindRelease defines the WantedKindRelease constant.
	WantedKindRelease      WantedKind = "release"
	WantedKindReleaseGroup WantedKind = "release_group"
	WantedKindRecording    WantedKind = "recording"
)

// AllWantedKinds enumerates all valid wanted_items.kind values matching schema CHECK.
var AllWantedKinds = []WantedKind{
	WantedKindRelease,
	WantedKindReleaseGroup,
	WantedKindRecording,
}

// WantedStatus tracks an item's progression from queue entry to library import.
type WantedStatus string

// Domain status and kind constants.
const (
	// WantedStatusPending defines the WantedStatusPending constant.
	WantedStatusPending     WantedStatus = "pending"
	WantedStatusSearching   WantedStatus = "searching"
	WantedStatusDownloading WantedStatus = "downloading"
	WantedStatusStaged      WantedStatus = "staged"
	WantedStatusImported    WantedStatus = "imported"
	WantedStatusFailed      WantedStatus = "failed"
	WantedStatusCanceled    WantedStatus = "canceled"
	WantedStatusSkipped     WantedStatus = "skipped"
)

// AllWantedStatuses enumerates every valid wanted_items.status value in PostgreSQL.
var AllWantedStatuses = []WantedStatus{
	WantedStatusPending,
	WantedStatusSearching,
	WantedStatusDownloading,
	WantedStatusStaged,
	WantedStatusImported,
	WantedStatusFailed,
	WantedStatusCanceled,
	WantedStatusSkipped,
}

// WantedActiveStatuses enumerates non-terminal wanted_items statuses.
var WantedActiveStatuses = []WantedStatus{
	WantedStatusPending,
	WantedStatusSearching,
	WantedStatusDownloading,
	WantedStatusStaged,
}

// AllowedPriorWantedStatuses returns the prior statuses allowed to transition into target.
func AllowedPriorWantedStatuses(to WantedStatus) []WantedStatus {
	switch to {
	case WantedStatusPending:
		return []WantedStatus{
			WantedStatusPending,
			WantedStatusSearching,
			WantedStatusDownloading,
			WantedStatusFailed,
			WantedStatusCanceled,
			WantedStatusSkipped,
		}
	case WantedStatusSearching:
		return []WantedStatus{WantedStatusPending, WantedStatusSearching, WantedStatusFailed}
	case WantedStatusDownloading:
		return []WantedStatus{WantedStatusPending, WantedStatusSearching, WantedStatusDownloading}
	case WantedStatusStaged:
		return []WantedStatus{WantedStatusPending, WantedStatusSearching, WantedStatusDownloading, WantedStatusStaged}
	case WantedStatusImported:
		return []WantedStatus{WantedStatusPending, WantedStatusSearching, WantedStatusDownloading, WantedStatusStaged, WantedStatusImported}
	case WantedStatusFailed:
		return []WantedStatus{WantedStatusPending, WantedStatusSearching, WantedStatusDownloading, WantedStatusStaged, WantedStatusFailed}
	case WantedStatusCanceled:
		return []WantedStatus{WantedStatusPending, WantedStatusSearching, WantedStatusDownloading, WantedStatusStaged, WantedStatusFailed, WantedStatusSkipped, WantedStatusCanceled}
	case WantedStatusSkipped:
		return []WantedStatus{WantedStatusPending, WantedStatusSearching, WantedStatusDownloading, WantedStatusFailed, WantedStatusSkipped}
	default:
		return nil
	}
}

// CanTransitionWanted reports whether a wanted item in status from may transition to status to.
func CanTransitionWanted(from, to WantedStatus) bool {
	for _, allowed := range AllowedPriorWantedStatuses(to) {
		if from == allowed {
			return true
		}
	}
	return false
}

// WantedTerminalStatuses enumerates terminal wanted_items statuses.
var WantedTerminalStatuses = []WantedStatus{
	WantedStatusImported,
	WantedStatusFailed,
	WantedStatusCanceled,
	WantedStatusSkipped,
}

// WantedPrunableStatuses enumerates terminal wanted_items statuses pruned by history retention.
var WantedPrunableStatuses = []WantedStatus{
	WantedStatusImported,
	WantedStatusCanceled,
	WantedStatusSkipped,
}

// WantedStatusStrings converts a slice of WantedStatus values into strings for SQL array parameters.
func WantedStatusStrings(statuses []WantedStatus) []string {
	out := make([]string, len(statuses))
	for i, s := range statuses {
		out[i] = string(s)
	}
	return out
}

// IsTerminal reports whether the wanted status is a terminal state.
func (s WantedStatus) IsTerminal() bool {
	for _, ts := range WantedTerminalStatuses {
		if s == ts {
			return true
		}
	}
	return false
}

// IsActive reports whether the wanted status is a non-terminal active state.
func (s WantedStatus) IsActive() bool {
	for _, as := range WantedActiveStatuses {
		if s == as {
			return true
		}
	}
	return false
}

// JobStatus tracks lease-based background worker execution state.
type JobStatus string

// Domain status and kind constants.
const (
	// JobStatusPending defines the JobStatusPending constant.
	JobStatusPending   JobStatus = "pending"
	JobStatusRunning   JobStatus = "running"
	JobStatusCompleted JobStatus = "completed"
	JobStatusFailed    JobStatus = "failed"
)

// AllJobStatuses enumerates every valid jobs.status value in PostgreSQL.
var AllJobStatuses = []JobStatus{
	JobStatusPending,
	JobStatusRunning,
	JobStatusCompleted,
	JobStatusFailed,
}

// LyricStatus records LRCLIB lookup outcomes to prevent repeated backfill loops on missing tracks.
type LyricStatus string

// Domain status and kind constants.
const (
	// LyricStatusSynced defines the LyricStatusSynced constant.
	LyricStatusSynced       LyricStatus = "synced"
	LyricStatusPlain        LyricStatus = "plain"
	LyricStatusInstrumental LyricStatus = "instrumental"
	LyricStatusNotFound     LyricStatus = "not_found"
)

// AllLyricStatuses enumerates all valid library_tracks.lyric_status values matching schema CHECK.
var AllLyricStatuses = []LyricStatus{
	LyricStatusSynced,
	LyricStatusPlain,
	LyricStatusInstrumental,
	LyricStatusNotFound,
}

// ImportListKind identifies supported import_lists.kind sources.
type ImportListKind string

// Domain import list kind constants.
const (
	ImportListKindListenBrainz ImportListKind = "listenbrainz"
	ImportListKindLastFM       ImportListKind = "lastfm"
	ImportListKindM3U          ImportListKind = "m3u"
)

// AllImportListKinds enumerates all valid import_lists.kind values matching schema CHECK.
var AllImportListKinds = []ImportListKind{
	ImportListKindListenBrainz,
	ImportListKindLastFM,
	ImportListKindM3U,
}

// LyricTier identifies track_lyrics_meta.lyric_tier values.
type LyricTier string

// Domain lyric tier constants.
const (
	LyricTierNone     LyricTier = "none"
	LyricTierPlain    LyricTier = "plain"
	LyricTierSynced   LyricTier = "synced"
	LyricTierEnhanced LyricTier = "enhanced"
)

// AllLyricTiers enumerates all valid track_lyrics_meta.lyric_tier values matching schema CHECK.
var AllLyricTiers = []LyricTier{
	LyricTierNone,
	LyricTierPlain,
	LyricTierSynced,
	LyricTierEnhanced,
}

// ProbeStatus identifies library_track_meta.probe_status values.
type ProbeStatus string

// Domain probe status constants.
const (
	ProbeStatusEmpty      ProbeStatus = ""
	ProbeStatusOK         ProbeStatus = "ok"
	ProbeStatusCorrupt    ProbeStatus = "corrupt"
	ProbeStatusUnreadable ProbeStatus = "unreadable"
)

// AllProbeStatuses enumerates all valid library_track_meta.probe_status values matching schema CHECK.
var AllProbeStatuses = []ProbeStatus{
	ProbeStatusEmpty,
	ProbeStatusOK,
	ProbeStatusCorrupt,
	ProbeStatusUnreadable,
}

// ArtistAlias stores an alternate or localized MusicBrainz artist name/sort-name.
type ArtistAlias struct {
	Name     string `json:"name"`
	SortName string `json:"sort_name,omitempty"`
	Locale   string `json:"locale,omitempty"`
	Type     string `json:"type,omitempty"`
	Primary  bool   `json:"primary,omitempty"`
}

// Artist represents a MusicBrainz artist tracked for release group monitoring.
type Artist struct {
	MBID      string
	Name      string
	SortName  string
	Aliases   []ArtistAlias
	Monitored bool
}

// ArtistCreditPart is one segment of a MusicBrainz artist credit, preserving join phrases
// such as " & " or " feat. ".
type ArtistCreditPart struct {
	ArtistMBID string
	Name       string
	JoinPhrase string
}

// FormatArtistCredit renders structured MusicBrainz credit parts into a single display string.
func FormatArtistCredit(parts []ArtistCreditPart) string {
	if len(parts) == 0 {
		return ""
	}
	var buf strings.Builder
	for _, p := range parts {
		if p.Name == "" {
			continue
		}
		buf.WriteString(p.Name)
		buf.WriteString(p.JoinPhrase)
	}
	return strings.TrimSpace(buf.String())
}

// ReleaseGroup represents a logical album/EP/single tracked by artist monitoring.
type ReleaseGroup struct {
	MBID              string
	ArtistMBID        string
	Title             string
	PrimaryType       string
	SecondaryTypes    []string
	FirstReleaseDate  string
	ArtistCredit      string
	ArtistCreditParts []ArtistCreditPart
	Monitored         bool
}

// TrackManifest describes an expected track on a resolved MusicBrainz pressing.
// Alternate or romanized titles from transl-tracklisting pseudo-releases live in Aliases,
// and track-level ArtistCredit is preserved for Various Artists compilations.
type TrackManifest struct {
	DiscNumber       int
	Position         int
	ReleaseTrackMBID string
	RecordingMBID    string
	Title            string
	Aliases          []string
	ArtistCredit     string
	ArtistMBIDs      []string
	DurationMS       int
	ISRCs            []string
}

// Release represents a specific MusicBrainz pressing and its resolved tracklist.
type Release struct {
	MBID              string
	ReleaseGroupMBID  string
	Title             string
	ArtistCredit      string
	ArtistMBIDs       []string
	Country           string
	Status            string
	Format            string
	Disambiguation    string
	ReleaseDate       string
	CatalogNumber     string
	Label             string
	LabelMBID         string
	PseudoReleaseMBID string
	DiscCount         int
	TrackCount        int
	Tracks            []TrackManifest
}

// TagArtistSearchResult holds one page of MusicBrainz tag-based artist search results.
type TagArtistSearchResult struct {
	Total      int
	NextOffset int
	Artists    []Artist
}
