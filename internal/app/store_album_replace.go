package app

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func (b *StoreBackend) resolveAlbumForReplace(ctx context.Context, ref domain.AlbumRef) (ReleaseDetailView, []string, error) {
	ref = ref.Normalized()
	var detail ReleaseDetailView
	var err error
	switch {
	case domain.IsValidMBID(ref.ReleaseMBID):
		detail, err = b.GetReleaseDetail(ctx, ref.ReleaseMBID)
	case ref.LocalKey != "" || ref.TrackID > 0:
		detail, err = b.GetLocalAlbumDetail(ctx, ref)
	default:
		return detail, nil, fmt.Errorf("release_mbid or album reference required")
	}
	if err != nil {
		return detail, nil, err
	}
	var paths []string
	for _, tr := range detail.Tracks {
		if tr.Path != "" {
			paths = append(paths, tr.Path)
		}
	}
	return detail, paths, nil
}

// SearchAlbumReplaceCandidates searches Soulseek for candidate album folders to replace/upgrade a local or MB release.
func (b *StoreBackend) SearchAlbumReplaceCandidates(ctx context.Context, ref domain.AlbumRef, query string) ([]AlbumReplaceCandidate, error) {
	detail, _, err := b.resolveAlbumForReplace(ctx, ref)
	if err != nil {
		return nil, err
	}
	q := strings.TrimSpace(query)
	if q == "" {
		q = strings.TrimSpace(detail.Release.ArtistCredit + " " + detail.Release.Title)
	}
	if q == "" {
		return nil, nil
	}
	dc := b.loadDownloaderConfig(ctx)
	if strings.TrimSpace(dc.SlskdURL) == "" {
		return nil, fmt.Errorf("slskd is not configured")
	}
	sc := slskd.NewClient(dc.SlskdURL, slskd.WithAPIKey(dc.SlskdAPIKey))
	sCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	srch, err := sc.SearchAndPoll(sCtx, q, slskd.SearchOptions{})
	if err != nil {
		return nil, err
	}
	groups := slskd.GroupSearchResults(srch.Responses, nil)
	out := make([]AlbumReplaceCandidate, 0, len(groups))
	for _, g := range groups {
		cand, ok := summarizeAlbumReplaceGroup(g)
		if ok {
			out = append(out, cand)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].AvgBitrateKbps != out[j].AvgBitrateKbps {
			return out[i].AvgBitrateKbps > out[j].AvgBitrateKbps
		}
		return out[i].FileCount > out[j].FileCount
	})
	if len(out) > 15 {
		out = out[:15]
	}
	return out, nil
}

func summarizeAlbumReplaceGroup(g slskd.FolderCandidate) (AlbumReplaceCandidate, bool) {
	var count, bpsSum, bpsCnt int
	var ext string
	var samples []string
	for _, f := range g.Files {
		if f.IsLocked || !matcher.IsAudioFile(f.Filename) {
			continue
		}
		count++
		if ext == "" {
			ext = strings.ToLower(filepath.Ext(f.Filename))
		}
		if f.BitRate > 0 {
			bpsSum += f.BitRate
			bpsCnt++
		} else {
			tier := judge.ClassifyAdvertisedQuality(f.Filename, f.BitRate, f.BitDepth, f.SampleRate)
			if tier == judge.TierFLACHiRes || tier == judge.TierFLACStandard || tier == judge.TierOtherLossless {
				bpsSum += 1411
				bpsCnt++
			}
		}
		if len(samples) < 4 {
			samples = append(samples, filepath.Base(f.Filename))
		}
	}
	if count == 0 {
		return AlbumReplaceCandidate{}, false
	}
	avg := 0
	if bpsCnt > 0 {
		avg = bpsSum / bpsCnt
	}
	return AlbumReplaceCandidate{
		Source:            "slskd",
		Peer:              g.Username,
		Dir:               g.DirectoryPath,
		FileCount:         count,
		AvgBitrateKbps:    avg,
		Ext:               ext,
		SampleFiles:       samples,
		UploadSpeed:       g.UploadSpeed,
		QueueLength:       g.QueueLength,
		HasFreeUploadSlot: g.HasFreeUploadSlot,
	}, true
}

// ReplaceAlbum queues an automatic or manual replacement/upgrade download for an entire album.
func (b *StoreBackend) ReplaceAlbum(ctx context.Context, ref domain.AlbumRef, in AlbumReplaceInput) (string, error) {
	if b.st == nil || !b.st.HasDB() {
		return "", fmt.Errorf("database unavailable")
	}
	if b.queue == nil {
		return "", fmt.Errorf("job queue unavailable")
	}
	detail, paths, err := b.resolveAlbumForReplace(ctx, ref)
	if err != nil {
		return "", err
	}
	for _, p := range paths {
		if b.guard != nil {
			if _, gErr := b.guard.AssertWritablePath(p); gErr != nil {
				return "", gErr
			}
		}
	}

	relMBID := domain.NormalizeMBID(detail.Release.MBID)
	artist := domain.FirstNonEmpty(detail.Release.ArtistCredit, "Unknown Artist")
	title := domain.FirstNonEmpty(detail.Release.Title, "Unknown Album")
	var fallbackTracks []domain.TrackManifest
	if !domain.IsValidMBID(relMBID) {
		for _, tr := range detail.Tracks {
			fallbackTracks = append(fallbackTracks, domain.TrackManifest{
				DiscNumber: max(1, tr.DiscNumber),
				Position:   tr.TrackNumber,
				Title:      tr.Title,
				DurationMS: tr.DurationMS,
			})
		}
		if len(fallbackTracks) == 0 {
			return "", tagger.ErrInvalidPath
		}
	}

	wantedID, wErr := b.st.Wanted().InsertWanted(ctx, store.WantedInsert{
		Kind:        "release",
		ReleaseMBID: relMBID,
		ArtistName:  artist,
		Title:       title,
		Status:      string(domain.WantedStatusPending),
		RequestedBy: domain.ActorFromContext(ctx),
	})
	if wErr != nil {
		return "", wErr
	}
	_, err = b.queue.Enqueue(ctx, worker.JobKindReleaseAcquire, worker.ReleaseAcquirePayload{
		WantedID:         wantedID,
		ReleaseMBID:      relMBID,
		ReleaseGroupMBID: detail.Release.ReleaseGroupMBID,
		ArtistName:       artist,
		Title:            title,
		SearchQuery:      strings.TrimSpace(in.Query),
		PreferredPeer:    strings.TrimSpace(in.Peer),
		PreferredDir:     strings.TrimSpace(in.Dir),
		ForceReplace:     true,
		FallbackTracks:   fallbackTracks,
		Origin:           "manual",
		Manual:           true,
	}, time.Now().UTC())
	if err != nil {
		return "", err
	}
	if in.Peer != "" {
		return fmt.Sprintf("Queued replacement download for %s from peer %s", title, in.Peer), nil
	}
	return fmt.Sprintf("Queued upgrade / replacement download for %s", title), nil
}
