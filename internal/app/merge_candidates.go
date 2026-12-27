package app

import (
	"context"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

// MergeCandidateAlbum represents one local album entry inside a MergeCandidateGroup.
type MergeCandidateAlbum struct {
	FirstTrackID     int64
	Title            string
	Artist           string
	ReleaseMBID      string
	ReleaseGroupMBID string
	TrackCount       int
	DiscCount        int
	Quality          string
	DirPath          string
	ReadOnly         bool
}

// MergeCandidateGroup groups likely duplicate or split local albums for one-click preview/merge.
type MergeCandidateGroup struct {
	Key             string
	Reason          string
	Artist          string
	Title           string
	SuggestedTitle  string
	SuggestedArtist string
	SuggestedMBID   string
	AlbumIDsCSV     string
	AutoDiscs       bool
	TotalTracks     int
	TotalDiscs      int
	HasReadOnly     bool
	HasMatched      bool
	HasUnmatched    bool
	PreferPreview   bool
	Albums          []MergeCandidateAlbum
}

var discSuffixRe = regexp.MustCompile(`(?i)(?:\s*[\(\[\-–—]?\s*(?:disc|disk|cd|vol\.?)\s*\d+\s*[\)\]]?)+$`)

func normalizeMergeBaseTitle(title string) (base string, hadDisc bool) {
	trimmed := strings.TrimSpace(title)
	stripped := strings.TrimSpace(discSuffixRe.ReplaceAllString(trimmed, ""))
	if stripped != "" && !strings.EqualFold(stripped, trimmed) {
		return domain.FoldSearchText(stripped), true
	}
	return domain.FoldSearchText(trimmed), false
}

func cleanDisplayBaseTitle(title string) string {
	trimmed := strings.TrimSpace(title)
	if stripped := strings.TrimSpace(discSuffixRe.ReplaceAllString(trimmed, "")); stripped != "" {
		return stripped
	}
	return trimmed
}

func formatAlbumQualityLabel(r store.AlbumPageRow) string {
	if r.BitDepth >= 24 && r.SampleRate > 0 {
		return "24-bit/" + strconv.Itoa(r.SampleRate/1000) + "kHz"
	}
	if r.BitDepth > 0 {
		return strconv.Itoa(r.BitDepth) + "-bit"
	}
	if r.BitrateKbps > 0 {
		return strconv.Itoa(r.BitrateKbps) + " kbps"
	}
	return ""
}

func albumPageRowToCandidate(r store.AlbumPageRow) MergeCandidateAlbum {
	dir := ""
	if strings.TrimSpace(r.FirstTrackPath) != "" {
		dir = filepath.Dir(r.FirstTrackPath)
	}
	return MergeCandidateAlbum{
		FirstTrackID:     r.FirstTrackID,
		Title:            r.Title,
		Artist:           r.AlbumArtist,
		ReleaseMBID:      domain.NormalizeMBID(r.ReleaseMBID),
		ReleaseGroupMBID: domain.NormalizeMBID(r.ReleaseGroupMBID),
		TrackCount:       r.TrackCount,
		DiscCount:        r.DiscCount,
		Quality:          formatAlbumQualityLabel(r),
		DirPath:          dir,
		ReadOnly:         r.ReadOnly,
	}
}

func groupMergeCandidatesByMBID(rows []store.AlbumPageRow, used map[int64]bool) []MergeCandidateGroup {
	byMBID := make(map[string][]store.AlbumPageRow)
	for _, r := range rows {
		if m := domain.NormalizeMBID(r.ReleaseMBID); domain.IsValidMBID(m) {
			byMBID[m] = append(byMBID[m], r)
		}
	}
	var groups []MergeCandidateGroup
	for mbid, list := range byMBID {
		if len(list) < 2 {
			continue
		}
		cands := make([]MergeCandidateAlbum, 0, len(list))
		ids := make([]string, 0, len(list))
		for _, r := range list {
			used[r.FirstTrackID] = true
			cands = append(cands, albumPageRowToCandidate(r))
			ids = append(ids, strconv.FormatInt(r.FirstTrackID, 10))
		}
		g := MergeCandidateGroup{
			Key:             "mbid:" + mbid,
			Reason:          "Matching Release MBID",
			Artist:          list[0].AlbumArtist,
			Title:           cleanDisplayBaseTitle(list[0].Title),
			SuggestedTitle:  cleanDisplayBaseTitle(list[0].Title),
			SuggestedArtist: list[0].AlbumArtist,
			SuggestedMBID:   mbid,
			AlbumIDsCSV:     strings.Join(ids, ","),
			Albums:          cands,
		}
		finalizeMergeGroupMetrics(&g)
		groups = append(groups, g)
	}
	return groups
}

func buildTitleMergeGroup(artistKey, titleKey string, list []store.AlbumPageRow, isDisc bool) MergeCandidateGroup {
	cands := make([]MergeCandidateAlbum, 0, len(list))
	ids := make([]string, 0, len(list))
	var hasMatched, hasUnmatched bool
	var suggestedMBID, suggestedTitle, suggestedArtist string
	for _, r := range list {
		c := albumPageRowToCandidate(r)
		cands = append(cands, c)
		ids = append(ids, strconv.FormatInt(r.FirstTrackID, 10))
		if domain.IsValidMBID(c.ReleaseMBID) {
			hasMatched = true
			if suggestedMBID == "" {
				suggestedMBID = c.ReleaseMBID
				suggestedTitle = cleanDisplayBaseTitle(c.Title)
				suggestedArtist = c.Artist
			}
		} else {
			hasUnmatched = true
		}
	}
	if suggestedTitle == "" {
		suggestedTitle = cleanDisplayBaseTitle(list[0].Title)
		suggestedArtist = list[0].AlbumArtist
	}
	reason := "Same Artist + Normalized Title"
	if isDisc {
		reason = "Split Multi-Disc"
	} else if hasMatched && hasUnmatched {
		reason = "Mixed Matched & Unmatched"
	}
	g := MergeCandidateGroup{
		Key:             "title:" + artistKey + ":" + titleKey,
		Reason:          reason,
		Artist:          suggestedArtist,
		Title:           suggestedTitle,
		SuggestedTitle:  suggestedTitle,
		SuggestedArtist: suggestedArtist,
		SuggestedMBID:   suggestedMBID,
		AlbumIDsCSV:     strings.Join(ids, ","),
		AutoDiscs:       isDisc,
		Albums:          cands,
	}
	finalizeMergeGroupMetrics(&g)
	return g
}

func finalizeMergeGroupMetrics(g *MergeCandidateGroup) {
	for _, a := range g.Albums {
		g.TotalTracks += a.TrackCount
		if g.AutoDiscs {
			d := a.DiscCount
			if d < 1 {
				d = 1
			}
			g.TotalDiscs += d
		} else if a.DiscCount > g.TotalDiscs {
			g.TotalDiscs = a.DiscCount
		}
		if a.ReadOnly {
			g.HasReadOnly = true
		}
		if domain.IsValidMBID(a.ReleaseMBID) {
			g.HasMatched = true
		} else {
			g.HasUnmatched = true
		}
	}
	g.PreferPreview = (g.HasMatched && g.HasUnmatched) || g.HasReadOnly
}

// GroupAlbumMergeCandidates groups local album rows into merge candidates by:
// 1) matching Release MBID, 2) same artist + normalized base title (including split multi-disc folders
// and mixed matched+unmatched editions).
func GroupAlbumMergeCandidates(rows []store.AlbumPageRow) []MergeCandidateGroup {
	if len(rows) < 2 {
		return nil
	}
	used := make(map[int64]bool, len(rows))
	groups := groupMergeCandidatesByMBID(rows, used)

	type titleKey struct {
		artist string
		title  string
	}
	byTitle := make(map[titleKey][]store.AlbumPageRow)
	discFlags := make(map[titleKey]bool)
	for _, r := range rows {
		if used[r.FirstTrackID] {
			continue
		}
		ak := domain.FoldSearchText(r.AlbumArtist)
		tk, hadDisc := normalizeMergeBaseTitle(r.Title)
		if ak == "" || tk == "" {
			continue
		}
		k := titleKey{artist: ak, title: tk}
		byTitle[k] = append(byTitle[k], r)
		if hadDisc {
			discFlags[k] = true
		}
	}
	for k, list := range byTitle {
		if len(list) >= 2 {
			groups = append(groups, buildTitleMergeGroup(k.artist, k.title, list, discFlags[k]))
		}
	}

	sort.Slice(groups, func(i, j int) bool {
		ai, aj := strings.ToLower(groups[i].Artist), strings.ToLower(groups[j].Artist)
		if ai != aj {
			return ai < aj
		}
		return strings.ToLower(groups[i].Title) < strings.ToLower(groups[j].Title)
	})
	return groups
}

func (b *StoreBackend) loadAlbumMergeCandidates(ctx context.Context, query string) ([]MergeCandidateGroup, error) {
	if b.st == nil || !b.st.HasDB() {
		return nil, nil
	}
	rows, _, err := b.st.Tracks().ListAlbumsPage(ctx, store.AlbumPageQuery{
		Query:  query,
		Sort:   "alb_artist",
		Dir:    "asc",
		Limit:  5000,
		Offset: 0,
	})
	if err != nil {
		return nil, err
	}
	return GroupAlbumMergeCandidates(rows), nil
}
