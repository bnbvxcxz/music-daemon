package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func TestSelectStratifiedAcoustIDSampleCapsAndSkipsShort(t *testing.T) {
	var tracks []UploadTrackPreview
	for disc := 1; disc <= 4; disc++ {
		// Short intro (< 30s) should be skipped.
		tracks = append(tracks, UploadTrackPreview{
			RelPath:    fmt.Sprintf("D%d/00-intro.flac", disc),
			Disc:       disc,
			Track:      0,
			DurationMS: 12000,
		})
		for trk := 1; trk <= 5; trk++ {
			tracks = append(tracks, UploadTrackPreview{
				RelPath:    fmt.Sprintf("D%d/%02d.flac", disc, trk),
				Disc:       disc,
				Track:      trk,
				DurationMS: 180000,
			})
		}
	}
	sample := SelectStratifiedAcoustIDSample(tracks)
	if len(sample) != 6 {
		t.Fatalf("multi-disc sample len = %d, want 6", len(sample))
	}
	for _, tr := range sample {
		if tr.DurationMS < 30000 {
			t.Fatalf("expected short track skipped, got %+v", tr)
		}
	}

	single := tracks[1:6]
	singleSample := SelectStratifiedAcoustIDSample(single)
	if len(singleSample) != 3 {
		t.Fatalf("single-disc sample len = %d, want 3", len(singleSample))
	}
}

func TestDetectSharedEmbeddedReleaseMBID(t *testing.T) {
	const relID = "11111111-1111-4111-8111-111111111111"
	tracks := []UploadTrackPreview{
		{ReleaseMBID: relID},
		{ReleaseMBID: relID},
		{ReleaseMBID: relID},
		{ReleaseMBID: relID},
		{ReleaseMBID: "22222222-2222-4222-8222-222222222222"},
	}
	got, ok := DetectSharedEmbeddedReleaseMBID(tracks)
	if !ok || got != relID {
		t.Fatalf("DetectSharedEmbeddedReleaseMBID = (%q, %v), want (%q, true)", got, ok, relID)
	}
}

type flaky503Catalog struct {
	CatalogFetcher
	calls int
	rel   domain.Release
	fail  bool
}

func (f *flaky503Catalog) GetRelease(_ context.Context, _ string) (domain.Release, error) {
	f.calls++
	if f.fail {
		return domain.Release{}, &mb.APIError{StatusCode: http.StatusServiceUnavailable}
	}
	return f.rel, nil
}

func TestRunUploadMatchJobResumesAtCachedGetReleaseAfter503(t *testing.T) {
	ctx := context.Background()
	st := openTestPostgres(t)

	const (
		sessID   = "deadbeef12349999"
		groupKey = "composer||ost"
		relMBID  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		rgMBID   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	)
	_ = st.Uploads().UpsertSession(ctx, store.UploadSessionRow{ID: sessID, Status: "ready", Phase: "ready_for_review"})
	_ = st.Uploads().ReplaceAlbumGroups(ctx, sessID, []store.UploadAlbumGroupRow{
		{
			GroupKey:         groupKey,
			AlbumTitle:       "OST",
			AlbumArtist:      "Composer",
			MatchStepFlags:   json.RawMessage(`{"acoustid_done":true}`),
			AcoustIDHitsJSON: json.RawMessage(`[{"relpath":"01.flac","release_mbid":"` + relMBID + `","score":0.95}]`),
		},
	})
	_ = st.Uploads().UpsertSessionTracks(ctx, sessID, []store.UploadSessionTrackRow{
		{
			GroupKey:     groupKey,
			RelPath:      "01.flac",
			Title:        "Track 1",
			Artist:       "Composer",
			Album:        "OST",
			AlbumArtist:  "Composer",
			DiscNumber:   1,
			TrackNumber:  1,
			DurationMS:   180000,
			AcoustIDDone: true,
			ImportState:  "pending",
		},
	})

	b := NewStoreBackend(ctx, st, nil, nil, nil)
	cat := &flaky503Catalog{
		fail: true,
		rel:  domain.Release{MBID: relMBID, ReleaseGroupMBID: rgMBID, Title: "OST"},
	}
	b.SetCatalogFetcher(cat)

	// First run hits 503 -> defers cleanly with match_deferred, can_retry=true, can_import_unmatched=true.
	if err := b.RunUploadMatchJob(ctx, sessID, groupKey); err != nil {
		t.Fatalf("first RunUploadMatchJob returned error on 503 deferral: %v", err)
	}
	grp, ok, err := st.Uploads().GetAlbumGroup(ctx, sessID, groupKey)
	if err != nil || !ok {
		t.Fatalf("GetAlbumGroup: ok=%v err=%v", ok, err)
	}
	if grp.MatchPhase != "match_deferred" || !grp.CanRetry || !grp.CanImportUnmatched || grp.RetryAt == nil {
		t.Fatalf("unexpected deferred group state: %+v", grp)
	}
	if grp.RetryAt.Sub(time.Now()) > 3*time.Minute {
		t.Fatalf("expected short active-upload deferral <= 2m, got retry_at=%v", grp.RetryAt)
	}

	// Second run succeeds immediately at cachedGetRelease without re-running AcoustID.
	cat.fail = false
	if err := b.RunUploadMatchJob(ctx, sessID, groupKey); err != nil {
		t.Fatalf("second RunUploadMatchJob: %v", err)
	}
	grp2, _, _ := st.Uploads().GetAlbumGroup(ctx, sessID, groupKey)
	if grp2.MatchPhase != "matched" || grp2.ReleaseMBID != relMBID {
		t.Fatalf("expected matched group after retry, got %+v", grp2)
	}
}
