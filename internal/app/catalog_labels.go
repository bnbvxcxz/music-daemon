package app

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
)

// LabelProfileFetcher fetches label metadata from MusicBrainz.
type LabelProfileFetcher interface {
	GetLabelProfile(ctx context.Context, mbid string) (mb.LabelProfile, error)
}

// GetLabelDetail returns metadata and releases for a MusicBrainz label.
func (b *StoreBackend) GetLabelDetail(ctx context.Context, rawMBID string) (LabelView, error) {
	mbid := domain.NormalizeMBID(rawMBID)
	if !domain.IsValidMBID(mbid) {
		return LabelView{}, fmt.Errorf("invalid label mbid %q", rawMBID)
	}
	view := LabelView{MBID: mbid, Name: "Label " + mbid, Status: "idle"}
	var prof mb.LabelProfile
	if ok, _ := b.getCachedStateJSON(ctx, "mb_label:"+mbid, 24*time.Hour, &prof); ok && prof.MBID != "" {
		view = b.buildLabelView(ctx, prof, "ready", "")
		return view, nil
	}
	b.cat.mu.RLock()
	if st, ok := b.cat.labels[mbid]; ok {
		view = st
	}
	b.cat.mu.RUnlock()
	if view.Status == "idle" {
		_ = b.RefreshLabelDetail(ctx, mbid)
		b.cat.mu.RLock()
		if st, ok := b.cat.labels[mbid]; ok {
			view = st
		}
		b.cat.mu.RUnlock()
	}
	return view, nil
}

// RefreshLabelDetail implements RefreshLabelDetail.
func (b *StoreBackend) RefreshLabelDetail(ctx context.Context, rawMBID string) error {
	mbid := domain.NormalizeMBID(rawMBID)
	if !domain.IsValidMBID(mbid) {
		return fmt.Errorf("invalid label mbid %q", rawMBID)
	}
	b.mu.RLock()
	fetcher, _ := b.catalog.(LabelProfileFetcher)
	b.mu.RUnlock()
	b.cat.mu.Lock()
	if b.cat.labels == nil {
		b.cat.labels = make(map[string]LabelView)
	}
	prev := b.cat.labels[mbid]
	if fetcher == nil {
		b.cat.labels[mbid] = LabelView{MBID: mbid, Name: prev.Name, Status: "error", Error: "label fetcher not configured"}
		b.cat.mu.Unlock()
		return nil
	}
	if prev.Status == "loading" && b.cat.isLoading("label:"+mbid, time.Now()) {
		b.cat.mu.Unlock()
		return nil
	}
	b.cat.setLoadingNow("label:"+mbid, time.Now())
	b.cat.labels[mbid] = LabelView{MBID: mbid, Name: domain.FirstNonEmpty(prev.Name, "Label "+mbid), Status: "loading", Releases: prev.Releases, Links: prev.Links}
	b.cat.mu.Unlock()

	b.goTracked(ctx, func(bgCtx context.Context) {
		defer func() {
			b.cat.mu.Lock()
			b.cat.clearLoading("label:" + mbid)
			b.cat.mu.Unlock()
		}()
		v, err, _ := b.cat.labelSF.Do(mbid, func() (any, error) {
			ctx, cancel := context.WithTimeout(httpclient.WithInteractivePriority(bgCtx), remoteFetchTimeout)
			defer cancel()
			return fetcher.GetLabelProfile(ctx, mbid)
		})
		if err != nil {
			b.cat.mu.Lock()
			b.cat.clearLoading("label:" + mbid)
			b.cat.labels[mbid] = LabelView{MBID: mbid, Name: domain.FirstNonEmpty(prev.Name, "Label "+mbid), Status: "error", Error: err.Error(), Releases: prev.Releases}
			pruneStateMap(b.cat.labels, remoteCacheCapacity, mbid)
			b.cat.mu.Unlock()
			return
		}
		prof := v.(mb.LabelProfile)
		ctx, cancel := context.WithTimeout(bgCtx, 5*time.Second)
		defer cancel()
		_ = stateSet(ctx, b, "mb_label:"+mbid, prof)
		view := b.buildLabelView(ctx, prof, "ready", "")
		b.cat.mu.Lock()
		b.cat.clearLoading("label:" + mbid)
		b.cat.labels[mbid] = view
		pruneStateMap(b.cat.labels, remoteCacheCapacity, mbid)
		b.cat.mu.Unlock()
	})
	return nil
}

func (b *StoreBackend) loadLabelReleaseStatusSets(ctx context.Context, releases []domain.Release) (owned, wanted map[string]bool) {
	owned = make(map[string]bool)
	wanted = make(map[string]bool)
	if !b.st.HasDB() || len(releases) == 0 {
		return owned, wanted
	}
	mbids := make([]string, 0, len(releases))
	for _, r := range releases {
		if norm := domain.NormalizeMBID(r.MBID); domain.IsValidMBID(norm) {
			mbids = append(mbids, norm)
		}
	}
	if len(mbids) == 0 {
		return owned, wanted
	}
	if tracks, err := b.st.Tracks().ListTracksByReleaseMBIDs(ctx, mbids); err == nil {
		for _, tr := range tracks {
			if tr.ReleaseMBID != "" {
				owned[domain.NormalizeMBID(tr.ReleaseMBID)] = true
			}
		}
	}
	if items, err := b.st.Wanted().ListWantedByReleaseMBIDs(ctx, mbids); err == nil {
		for _, w := range items {
			if w.ReleaseMBID != "" && domain.WantedStatus(w.Status).IsActive() {
				wanted[domain.NormalizeMBID(w.ReleaseMBID)] = true
			}
		}
	}
	return owned, wanted
}

func (b *StoreBackend) buildLabelView(ctx context.Context, prof mb.LabelProfile, status, errMsg string) LabelView {
	owned, wanted := b.loadLabelReleaseStatusSets(ctx, prof.Releases)

	var rels []LabelReleaseRow
	for _, r := range prof.Releases {
		rm := domain.NormalizeMBID(r.MBID)
		stLabel := "Missing"
		if owned[rm] {
			stLabel = "Owned"
		} else if wanted[rm] {
			stLabel = "Wanted"
		}
		rels = append(rels, LabelReleaseRow{
			MBID:         rm,
			Title:        r.Title,
			ArtistCredit: r.ArtistCredit,
			PrimaryType:  domain.FirstNonEmpty(r.Format, r.Status),
			ReleaseDate:  r.ReleaseDate,
			StatusLabel:  stLabel,
		})
	}
	return LabelView{
		MBID:           prof.MBID,
		Name:           prof.Name,
		Type:           prof.Type,
		Country:        prof.Country,
		Disambiguation: prof.Disambiguation,
		Status:         status,
		UpdatedAt:      time.Now().UTC().Format(time.RFC3339),
		Error:          errMsg,
		Links:          prof.Links,
		Releases:       rels,
	}
}

// FilterAndSortLabelView filters and sorts a LabelView by release type and sort key.
func FilterAndSortLabelView(v LabelView, rtype, sortBy string) LabelView {
	rtype = strings.TrimSpace(rtype)
	sortBy = strings.TrimSpace(sortBy)
	out := make([]LabelReleaseRow, 0, len(v.Releases))
	for _, r := range v.Releases {
		if rtype != "" && !strings.EqualFold(r.PrimaryType, rtype) {
			continue
		}
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool {
		if sortBy == "title" {
			return strings.ToLower(out[i].Title) < strings.ToLower(out[j].Title)
		}
		return out[i].ReleaseDate > out[j].ReleaseDate
	})
	v.Releases = out
	return v
}
