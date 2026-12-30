package worker

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func TestSelectStrictBestCandidate_ConfidenceAndAmbiguity(t *testing.T) {
	const (
		rel1 = "11111111-1111-4111-8111-111111111111"
		rel2 = "22222222-2222-4222-8222-222222222222"
		rg1  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		rg2  = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		rec1 = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
		rec2 = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	)

	grp := localAlbumGroup{
		key:    "/music/Artist/Album|album",
		dir:    "/music/Artist/Album",
		title:  "Test Album",
		artist: "Test Artist",
		tracks: []store.LibraryTrackRow{
			{ID: 1, Path: "/music/Artist/Album/01.flac", TrackNumber: 1, DurationMS: 180000},
			{ID: 2, Path: "/music/Artist/Album/02.flac", TrackNumber: 2, DurationMS: 210000},
			{ID: 3, Path: "/music/Artist/Album/03.flac", TrackNumber: 3, DurationMS: 240000},
		},
	}

	good := domain.Release{
		MBID:             rel1,
		ReleaseGroupMBID: rg1,
		Title:            "Test Album",
		ArtistCredit:     "Test Artist",
		Tracks: []domain.TrackManifest{
			{RecordingMBID: rec1, DurationMS: 180500},
			{RecordingMBID: rec2, DurationMS: 209000},
			{RecordingMBID: "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", DurationMS: 240200},
		},
	}

	// High-confidence exact match passes.
	best, ok := selectStrictBestCandidate(grp, []domain.Release{good}, false, 0)
	if !ok || best.rel.MBID != rel1 || best.score < metadataMatchMinScore {
		t.Fatalf("expected high-confidence match, got ok=%v mbid=%s score=%d", ok, best.rel.MBID, best.score)
	}

	// Duration mismatch > 10s rejected.
	badDur := good
	badDur.Tracks = append([]domain.TrackManifest(nil), good.Tracks...)
	badDur.Tracks[0].DurationMS = 210000 // +30s
	if _, ok := selectStrictBestCandidate(grp, []domain.Release{badDur}, false, 0); ok {
		t.Fatal("expected duration-mismatched release to be rejected")
	}

	// Track count mismatch rejected.
	short := good
	short.Tracks = good.Tracks[:2]
	if _, ok := selectStrictBestCandidate(grp, []domain.Release{short}, false, 0); ok {
		t.Fatal("expected track-count-mismatched release to be rejected")
	}

	// Ambiguous tie across different release groups rejected.
	rival := good
	rival.MBID = rel2
	rival.ReleaseGroupMBID = rg2
	if _, ok := selectStrictBestCandidate(grp, []domain.Release{good, rival}, false, 0); ok {
		t.Fatal("expected ambiguous cross-release-group tie to be rejected")
	}

	// Same release group editions pick best deterministically (not treated as ambiguous).
	sameRG := good
	sameRG.MBID = rel2
	sameRG.ReleaseGroupMBID = rg1
	if best2, ok := selectStrictBestCandidate(grp, []domain.Release{good, sameRG}, false, 0); !ok || best2.rel.MBID == "" {
		t.Fatalf("expected same-RG edition selection to succeed, got ok=%v", ok)
	}
}

func TestBuildMissingMBIDTagPatch_NeverOverwritesExisting(t *testing.T) {
	const (
		existingRel = "11111111-1111-4111-8111-111111111111"
		newRel      = "22222222-2222-4222-8222-222222222222"
		newRG       = "33333333-3333-4333-8333-333333333333"
		existingArt = "44444444-4444-4444-8444-444444444444"
		newArt      = "55555555-5555-4555-8555-555555555555"
		newRec      = "66666666-6666-4666-8666-666666666666"
	)

	lt := store.LibraryTrackRow{ReleaseMBID: existingRel}
	existing := tagger.AudioTags{
		ReleaseMBID: existingRel,
		ArtistMBIDs: []string{existingArt},
	}

	patch := buildMissingMBIDTagPatch(lt, existing, newRel, newRG, newArt, newRec)
	if patch == nil {
		t.Fatal("expected patch for missing fields")
	}
	if patch.ReleaseMBID != nil {
		t.Fatalf("ReleaseMBID must not be overwritten, got %q", *patch.ReleaseMBID)
	}
	if patch.ArtistMBIDs != nil {
		t.Fatalf("ArtistMBIDs must not be overwritten, got %v", *patch.ArtistMBIDs)
	}
	if patch.ReleaseGroupMBID == nil || *patch.ReleaseGroupMBID != newRG {
		t.Fatalf("expected ReleaseGroupMBID=%s, got %v", newRG, patch.ReleaseGroupMBID)
	}
	if patch.AlbumArtistMBIDs == nil || len(*patch.AlbumArtistMBIDs) != 1 || (*patch.AlbumArtistMBIDs)[0] != newArt {
		t.Fatalf("expected AlbumArtistMBIDs=[%s], got %v", newArt, patch.AlbumArtistMBIDs)
	}
	if patch.RecordingMBID == nil || *patch.RecordingMBID != newRec {
		t.Fatalf("expected RecordingMBID=%s, got %v", newRec, patch.RecordingMBID)
	}
}

func TestMetadataMatchCooldownExponentialBackoff(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	m := make(map[string]metadataMatchCooldownEntry)

	recordMetadataMatchCooldown(m, "k", now)
	if got := m["k"].CooldownUntil.Sub(now); got != 7*24*time.Hour {
		t.Fatalf("attempt 1 cooldown = %v, want 7d", got)
	}
	recordMetadataMatchCooldown(m, "k", now)
	if got := m["k"].CooldownUntil.Sub(now); got != 14*24*time.Hour {
		t.Fatalf("attempt 2 cooldown = %v, want 14d", got)
	}
	recordMetadataMatchCooldown(m, "k", now)
	if got := m["k"].CooldownUntil.Sub(now); got != 28*24*time.Hour {
		t.Fatalf("attempt 3 cooldown = %v, want 28d", got)
	}
	recordMetadataMatchCooldown(m, "k", now)
	if got := m["k"].CooldownUntil.Sub(now); got != 30*24*time.Hour {
		t.Fatalf("attempt 4 cooldown = %v, want 30d cap", got)
	}
}

func TestMetadataMatchBreakerDeferral(t *testing.T) {
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for _, status := range []int{http.StatusServiceUnavailable, http.StatusTooManyRequests, http.StatusInternalServerError} {
		dec := ClassifyAcquireError(JobKindMetadataMatch, &mb.APIError{StatusCode: status}, 1, 3, now)
		if dec.Action != AcquireActionDefer || dec.Reason != "musicbrainz_breaker" {
			t.Fatalf("status %d: dec = %+v, want defer/musicbrainz_breaker", status, dec)
		}
	}
}

type fakeMetaTagBackend struct {
	tags     map[string]tagger.AudioTags
	writes   []string
	writeErr error
}

func (f *fakeMetaTagBackend) ReadTags(_ context.Context, path string) (tagger.AudioTags, error) {
	return f.tags[path], nil
}

func (f *fakeMetaTagBackend) WriteTags(_ context.Context, path string, patch tagger.TagPatch) error {
	f.writes = append(f.writes, path)
	if f.writeErr != nil {
		return f.writeErr
	}
	t := f.tags[path]
	if patch.ReleaseMBID != nil {
		t.ReleaseMBID = *patch.ReleaseMBID
	}
	if patch.ReleaseGroupMBID != nil {
		t.ReleaseGroupMBID = *patch.ReleaseGroupMBID
	}
	if patch.RecordingMBID != nil {
		t.RecordingMBID = *patch.RecordingMBID
	}
	if patch.ArtistMBIDs != nil {
		t.ArtistMBIDs = append([]string(nil), (*patch.ArtistMBIDs)...)
	}
	if patch.AlbumArtistMBIDs != nil {
		t.AlbumArtistMBIDs = append([]string(nil), (*patch.AlbumArtistMBIDs)...)
	}
	f.tags[path] = t
	return nil
}

func TestMetadataMatchApply_WritableAndReadOnlyTagWrites(t *testing.T) {
	tmp := t.TempDir()
	rwRoot := filepath.Join(tmp, "rw")
	roRoot := filepath.Join(tmp, "ro")
	_ = os.MkdirAll(rwRoot, 0o755)
	_ = os.MkdirAll(roRoot, 0o755)
	rwFile := filepath.Join(rwRoot, "01.flac")
	roFile := filepath.Join(roRoot, "01.flac")
	_ = os.WriteFile(rwFile, []byte("audio"), 0o644)
	_ = os.WriteFile(roFile, []byte("audio"), 0o644)

	const (
		relMBID = "11111111-1111-4111-8111-111111111111"
		rgMBID  = "22222222-2222-4222-8222-222222222222"
		artMBID = "33333333-3333-4333-8333-333333333333"
		recMBID = "44444444-4444-4444-8444-444444444444"
	)

	tb := &fakeMetaTagBackend{
		tags: map[string]tagger.AudioTags{
			rwFile: {Title: "Track 1", Lyrics: "keep me"},
			roFile: {Title: "Track 1"},
		},
	}
	guard := tagger.NewPathGuard([]string{rwRoot}, []string{roRoot})
	w := &Worker{
		st:     store.New(nil),
		guard:  guard,
		tagger: tagger.New(guard, tb),
	}

	rel := domain.Release{
		MBID:             relMBID,
		ReleaseGroupMBID: rgMBID,
		ArtistMBIDs:      []string{artMBID},
		Tracks:           []domain.TrackManifest{{RecordingMBID: recMBID, DurationMS: 180000}},
	}

	// Writable root writes missing MBID tags while preserving unrelated fields.
	rwGrp := localAlbumGroup{
		dir:    rwRoot,
		title:  "Album",
		artist: "Artist",
		tracks: []store.LibraryTrackRow{{ID: 1, Path: rwFile, TrackNumber: 1, DurationMS: 180000}},
	}
	fails, err := w.applyMetadataMatch(context.Background(), rwGrp, rel)
	if err != nil || fails != 0 {
		t.Fatalf("writable applyMetadataMatch = (%d, %v), want (0, nil)", fails, err)
	}
	if len(tb.writes) != 1 || tb.writes[0] != rwFile {
		t.Fatalf("expected 1 write to rwFile, got %v", tb.writes)
	}
	gotRW := tb.tags[rwFile]
	if gotRW.ReleaseMBID != relMBID || gotRW.ReleaseGroupMBID != rgMBID || gotRW.RecordingMBID != recMBID || gotRW.Lyrics != "keep me" {
		t.Fatalf("unexpected writable tags after match: %+v", gotRW)
	}

	// Read-only root stays DB-only: zero tag writes, zero errors.
	tb.writes = nil
	roGrp := localAlbumGroup{
		dir:    roRoot,
		title:  "Album",
		artist: "Artist",
		tracks: []store.LibraryTrackRow{{ID: 2, Path: roFile, TrackNumber: 1, DurationMS: 180000, ReadOnly: true}},
	}
	fails, err = w.applyMetadataMatch(context.Background(), roGrp, rel)
	if err != nil || fails != 0 {
		t.Fatalf("read-only applyMetadataMatch = (%d, %v), want (0, nil)", fails, err)
	}
	if len(tb.writes) != 0 {
		t.Fatalf("expected 0 writes to read-only file, got %v", tb.writes)
	}

	// Tag write failure on writable root logs failure without rolling back / returning error.
	tb.tags[rwFile] = tagger.AudioTags{Title: "Track 1", Lyrics: "keep me"}
	tb.writeErr = os.ErrPermission
	fails, err = w.applyMetadataMatch(context.Background(), rwGrp, rel)
	if err != nil || fails != 1 {
		t.Fatalf("failing tag write applyMetadataMatch = (%d, %v), want (1, nil)", fails, err)
	}
}

func TestGroupUnmatchedLocalAlbums_SkipsIgnoredAndMatched(t *testing.T) {
	rows := []store.LibraryTrackRow{
		{ID: 1, Path: "/music/Ignored/01.flac", AlbumTitle: "Ignored", IgnoreMBMatching: true},
		{ID: 2, Path: "/music/Matched/01.flac", AlbumTitle: "Matched", ReleaseMBID: "11111111-1111-4111-8111-111111111111", RecordingMBID: "22222222-2222-4222-8222-222222222222"},
		{ID: 3, Path: "/music/NeedMatch/01.flac", AlbumTitle: "NeedMatch", ArtistCredit: "A"},
	}
	groups := groupUnmatchedLocalAlbums(rows)
	if len(groups) != 3 {
		t.Fatalf("len(groups) = %d, want 3", len(groups))
	}
	if !groups[0].allIgnored {
		t.Fatal("expected first group allIgnored=true")
	}
	if !isAlbumAlreadyFullyMatched(groups[1].tracks) {
		t.Fatal("expected second group already fully matched")
	}
	if isAlbumAlreadyFullyMatched(groups[2].tracks) {
		t.Fatal("expected third group unmatched")
	}
}
