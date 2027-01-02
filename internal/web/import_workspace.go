package web

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/app"
)

const importHistoryLimit = 20

type importDiscGroup struct {
	DiscNumber int
	Tracks     []app.UploadTrackPreview
	TotalBytes int64
}

type importBatchRef struct {
	SessionID string
	GroupKey  string
	Label     string
}

type importBatchCard struct {
	SessionID          string
	SessionStatus      string
	Source             string
	SourceLabel        string
	SourcePath         string
	GroupKey           string
	AlbumTitle         string
	AlbumArtist        string
	ArtistChips        []string
	Year               int
	Genres             string
	TrackCount         int
	DiscCount          int
	MultiDisc          bool
	Discs              []importDiscGroup
	ReleaseMBID        string
	MatchPhase         string
	ConfidenceBadge    string // "ok" | "warn" | "err"
	ConfidenceLabel    string
	NeedsAttention     bool
	HasDuplicates      bool
	DuplicateCount     int
	CanRetry           bool
	CanImportUnmatched bool
	LastError          string
	FolderSummary      string
	TotalBytes         int64
	BestQuality        string
	RelPaths           []string
	FailedTracks       map[string]bool
	OtherBatches       []importBatchRef
	CoverURL           string
}

type importWorkspaceView struct {
	StagedSessions  []UploadSession
	ReviewCards     []importBatchCard
	ActiveImports   []UploadSession
	HistorySessions []UploadSession
	StagedCount     int
	ReviewCount     int
	ImportingCount  int
	HistoryCount    int
	HistoryTotal    int
	AllEmpty        bool
	HasActive       bool
	ErrCount        int
	StatusSummary   string
	StatusKind      string // "" | "ok" | "warn" | "err"
}

func normalizeImportSource(src string) (string, string) {
	if strings.EqualFold(strings.TrimSpace(src), "inbox") {
		return "inbox", "Inbox"
	}
	return "browser", "Browser"
}

func splitArtistCreditChips(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return []string{"Unknown Artist"}
	}
	replacer := strings.NewReplacer(
		" feat. ", "\x00",
		" Feat. ", "\x00",
		" ft. ", "\x00",
		" Ft. ", "\x00",
		"; ", "\x00",
		";", "\x00",
		" / ", "\x00",
		" & ", "\x00",
	)
	parts := strings.Split(replacer.Replace(raw), "\x00")
	out := make([]string, 0, len(parts))
	seen := make(map[string]bool, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		k := strings.ToLower(p)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, p)
	}
	if len(out) == 0 {
		return []string{raw}
	}
	return out
}

func pickDisplayMeta(primary, secondary, fallback string, placeholders ...string) string {
	isPlaceholder := func(v string) bool {
		v = strings.TrimSpace(v)
		if v == "" {
			return true
		}
		for _, p := range placeholders {
			if strings.EqualFold(v, p) {
				return true
			}
		}
		return false
	}
	if !isPlaceholder(primary) {
		return strings.TrimSpace(primary)
	}
	if !isPlaceholder(secondary) {
		return strings.TrimSpace(secondary)
	}
	if strings.TrimSpace(fallback) != "" {
		return strings.TrimSpace(fallback)
	}
	if strings.TrimSpace(primary) != "" {
		return strings.TrimSpace(primary)
	}
	return strings.TrimSpace(secondary)
}

func groupTracksByDisc(tracks []app.UploadTrackPreview) []importDiscGroup {
	byDisc := make(map[int][]app.UploadTrackPreview)
	bytesByDisc := make(map[int]int64)
	for _, tr := range tracks {
		d := tr.Disc
		if d <= 0 {
			d = 1
		}
		byDisc[d] = append(byDisc[d], tr)
		bytesByDisc[d] += tr.SizeBytes
	}
	keys := make([]int, 0, len(byDisc))
	for d := range byDisc {
		keys = append(keys, d)
	}
	sort.Ints(keys)
	out := make([]importDiscGroup, 0, len(keys))
	for _, d := range keys {
		tList := byDisc[d]
		sort.SliceStable(tList, func(i, j int) bool {
			if tList[i].Track != tList[j].Track {
				return tList[i].Track < tList[j].Track
			}
			return tList[i].RelPath < tList[j].RelPath
		})
		out = append(out, importDiscGroup{
			DiscNumber: d,
			Tracks:     tList,
			TotalBytes: bytesByDisc[d],
		})
	}
	return out
}

func buildBatchCard(sess UploadSession, grp app.UploadAlbumGroup, groupIdx int) importBatchCard {
	srcKey, srcLabel := normalizeImportSource(sess.Source)
	tracks := grp.Tracks
	var firstTrack app.UploadTrackPreview
	if len(tracks) > 0 {
		firstTrack = tracks[0]
	}
	title := pickDisplayMeta(grp.AlbumTitle, firstTrack.Album, "Untitled Album", "Uploaded Album", "Unknown Album")
	artist := pickDisplayMeta(grp.AlbumArtist, firstTrack.AlbumArtist, "Unknown Artist", "Unknown Artist")
	year := grp.Year
	if year == 0 {
		year = firstTrack.Year
	}
	genres := strings.TrimSpace(grp.Genres)
	if genres == "" {
		genres = strings.TrimSpace(firstTrack.Genres)
	}
	relMBID := strings.TrimSpace(grp.ReleaseMBID)
	if relMBID == "" {
		relMBID = strings.TrimSpace(firstTrack.ReleaseMBID)
	}
	folderSummary := ""
	if firstTrack.RelPath != "" {
		dir := filepath.ToSlash(filepath.Dir(firstTrack.RelPath))
		if dir != "." && dir != "/" {
			folderSummary = dir
		}
	}
	discs := groupTracksByDisc(tracks)
	var totalBytes int64
	bestQual := ""
	relPaths := make([]string, 0, len(tracks))
	failedTracks := make(map[string]bool)
	dupCount := grp.DuplicateCount
	for _, tr := range tracks {
		totalBytes += tr.SizeBytes
		if tr.RelPath != "" {
			relPaths = append(relPaths, tr.RelPath)
		}
		if tr.ImportState == "failed" {
			failedTracks[tr.RelPath] = true
		}
		if bestQual == "" && strings.TrimSpace(tr.Quality) != "" {
			bestQual = strings.TrimSpace(tr.Quality)
		}
		if grp.DuplicateCount == 0 && tr.Duplicate {
			dupCount++
		}
	}

	confBadge := "warn"
	confLabel := "Unmatched — review or import local tags"
	if strings.TrimSpace(sess.Message) != "" {
		confLabel = strings.TrimSpace(sess.Message)
	}
	switch {
	case grp.LastError != "" || sess.Status == "partial_failed":
		confBadge = "err"
		confLabel = "Needs attention"
		if grp.LastError != "" {
			confLabel = grp.LastError
		} else if sess.Error != "" {
			confLabel = sess.Error
		}
	case grp.MatchPhase == "match_deferred":
		confBadge = "warn"
		confLabel = "MB lookup deferred — retry or import unmatched"
	case dupCount > 0:
		confBadge = "warn"
		confLabel = fmt.Sprintf("%d duplicate track(s) in library", dupCount)
	case relMBID != "":
		confBadge = "ok"
		confLabel = "Matched to MusicBrainz"
	}

	key := strings.TrimSpace(grp.Key)
	if key == "" {
		key = fmt.Sprintf("grp-%d", groupIdx)
	}
	return importBatchCard{
		SessionID:          sess.ID,
		SessionStatus:      sess.Status,
		Source:             srcKey,
		SourceLabel:        srcLabel,
		SourcePath:         sess.SourcePath,
		GroupKey:           key,
		AlbumTitle:         title,
		AlbumArtist:        artist,
		ArtistChips:        splitArtistCreditChips(artist),
		Year:               year,
		Genres:             genres,
		TrackCount:         len(tracks),
		DiscCount:          len(discs),
		MultiDisc:          grp.MultiDisc || len(discs) > 1,
		Discs:              discs,
		ReleaseMBID:        relMBID,
		MatchPhase:         grp.MatchPhase,
		ConfidenceBadge:    confBadge,
		ConfidenceLabel:    confLabel,
		NeedsAttention:     confBadge != "ok",
		HasDuplicates:      dupCount > 0,
		DuplicateCount:     dupCount,
		CanRetry:           grp.CanRetry || sess.CanRetry,
		CanImportUnmatched: grp.CanImportUnmatched || sess.CanImportUnmatched,
		LastError:          grp.LastError,
		FolderSummary:      folderSummary,
		TotalBytes:         totalBytes,
		BestQuality:        bestQual,
		RelPaths:           relPaths,
		FailedTracks:       failedTracks,
	}
}

func buildReviewCardsForSession(sess UploadSession) []importBatchCard {
	groups := sess.AlbumGroups
	if len(groups) == 0 && len(sess.Tracks) > 0 {
		groups = []app.UploadAlbumGroup{{
			Key:         "default",
			AlbumTitle:  sess.Tracks[0].Album,
			AlbumArtist: sess.Tracks[0].AlbumArtist,
			Year:        sess.Tracks[0].Year,
			Genres:      sess.Tracks[0].Genres,
			Tracks:      sess.Tracks,
		}}
	}
	if len(groups) == 0 {
		return []importBatchCard{buildBatchCard(sess, app.UploadAlbumGroup{
			Key:        "default",
			AlbumTitle: sess.ID,
		}, 0)}
	}
	cards := make([]importBatchCard, 0, len(groups))
	for idx, grp := range groups {
		cards = append(cards, buildBatchCard(sess, grp, idx))
	}
	if len(cards) > 1 {
		for i := range cards {
			var others []importBatchRef
			for j := range cards {
				if i == j {
					continue
				}
				others = append(others, importBatchRef{
					SessionID: cards[j].SessionID,
					GroupKey:  cards[j].GroupKey,
					Label:     cards[j].AlbumTitle,
				})
			}
			cards[i].OtherBatches = others
		}
	}
	return cards
}

func summarizeImportWorkspace(v *importWorkspaceView) {
	v.StagedCount = len(v.StagedSessions)
	v.ReviewCount = len(v.ReviewCards)
	v.ImportingCount = len(v.ActiveImports)
	v.HistoryTotal = v.ImportingCount + len(v.HistorySessions)
	if len(v.HistorySessions) > importHistoryLimit {
		v.HistorySessions = v.HistorySessions[:importHistoryLimit]
	}
	v.HistoryCount = v.ImportingCount + len(v.HistorySessions)
	v.HasActive = v.StagedCount > 0 || v.ImportingCount > 0
	v.AllEmpty = v.StagedCount == 0 && v.ReviewCount == 0 && v.ImportingCount == 0 && len(v.HistorySessions) == 0

	var parts []string
	if v.ErrCount > 0 {
		parts = append(parts, fmt.Sprintf("%d error", v.ErrCount))
	}
	if v.ReviewCount > 0 {
		parts = append(parts, fmt.Sprintf("%d waiting", v.ReviewCount))
	}
	if v.ImportingCount > 0 {
		parts = append(parts, fmt.Sprintf("%d importing", v.ImportingCount))
	}
	if v.StagedCount > 0 {
		parts = append(parts, fmt.Sprintf("%d staged", v.StagedCount))
	}
	if len(parts) == 0 {
		v.StatusSummary = "Idle"
		v.StatusKind = ""
		return
	}
	v.StatusSummary = strings.Join(parts, " · ")
	switch {
	case v.ErrCount > 0:
		v.StatusKind = "err"
	case v.ReviewCount > 0 || v.StagedCount > 0 || v.ImportingCount > 0:
		v.StatusKind = "warn"
	default:
		v.StatusKind = "ok"
	}
}

func buildImportWorkspaceView(sessions []UploadSession) importWorkspaceView {
	var v importWorkspaceView
	for _, sess := range sessions {
		switch sess.Status {
		case "uploading", "paused", "extracting":
			v.StagedSessions = append(v.StagedSessions, sess)
			if sess.Status == "paused" {
				v.ErrCount++
			}
		case "ready", "partial_failed":
			v.ReviewCards = append(v.ReviewCards, buildReviewCardsForSession(sess)...)
		case "importing":
			v.ActiveImports = append(v.ActiveImports, sess)
		case "error":
			v.ErrCount++
			v.HistorySessions = append(v.HistorySessions, sess)
		default:
			v.HistorySessions = append(v.HistorySessions, sess)
		}
	}
	summarizeImportWorkspace(&v)
	return v
}
