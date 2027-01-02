package worker

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
	m := make(map[string]MetadataMatchCooldownEntry)

	recordMetadataMatchCooldown(m, "k", now, "no MB hits")
	if got := m["k"].CooldownUntil.Sub(now); got != 7*24*time.Hour {
		t.Fatalf("attempt 1 cooldown = %v, want 7d", got)
	}
	if m["k"].LastReason != "no MB hits" {
		t.Fatalf("attempt 1 LastReason = %q, want %q", m["k"].LastReason, "no MB hits")
	}
	recordMetadataMatchCooldown(m, "k", now, "low confidence")
	if got := m["k"].CooldownUntil.Sub(now); got != 14*24*time.Hour {
		t.Fatalf("attempt 2 cooldown = %v, want 14d", got)
	}
	if m["k"].LastReason != "low confidence" {
		t.Fatalf("attempt 2 LastReason = %q, want %q", m["k"].LastReason, "low confidence")
	}
	recordMetadataMatchCooldown(m, "k", now, "")
	if got := m["k"].CooldownUntil.Sub(now); got != 28*24*time.Hour {
		t.Fatalf("attempt 3 cooldown = %v, want 28d", got)
	}
	recordMetadataMatchCooldown(m, "k", now, "")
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

func TestEscapeMBQueryTerm(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`Plain Title`, `Plain Title`},
		{`Title "Quoted"`, `Title \"Quoted\"`},
		{`Path\With\Backslash`, `Path\\With\\Backslash`},
		{`Mix \"Both\" \End`, `Mix \\\"Both\\\" \\End`},
		{`  padded  `, `padded`},
	}
	for _, tc := range cases {
		if got := escapeMBQueryTerm(tc.in); got != tc.want {
			t.Fatalf("escapeMBQueryTerm(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

type matchTestMBClient struct {
	rgReleases map[string][]domain.Release
	releases   map[string]domain.Release
	getCalls   int
}

func (m *matchTestMBClient) ListArtistReleaseGroups(context.Context, string) ([]domain.ReleaseGroup, error) {
	return nil, nil
}

func (m *matchTestMBClient) GetRelease(_ context.Context, mbid string) (domain.Release, error) {
	m.getCalls++
	return m.releases[mbid], nil
}

func (m *matchTestMBClient) ResolveBestRelease(context.Context, string) (domain.Release, error) {
	return domain.Release{}, nil
}

func (m *matchTestMBClient) GetReleaseGroupReleases(_ context.Context, rgMBID string) ([]domain.Release, error) {
	return m.rgReleases[rgMBID], nil
}

func TestRunMetadataMatch_PaginatesPastCooldownAndMergesBoundaryAlbum(t *testing.T) {
	const (
		rgSplit  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		relSplit = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
		rec1     = "11111111-1111-4111-8111-111111111111"
		rec2     = "22222222-2222-4222-8222-222222222222"
		rec3     = "33333333-3333-4333-8333-333333333333"
	)

	ctx := context.Background()
	st := openTestPostgres(t)
	now := time.Now().UTC()
	cooldowns := make(map[string]MetadataMatchCooldownEntry)

	// 499 cooled-down tracks (each its own album).
	for i := 1; i <= 499; i++ {
		dir := filepath.Join("/music", fmt.Sprintf("Cool%03d", i))
		title := fmt.Sprintf("Cool Album %03d", i)
		p := filepath.Join(dir, "01.flac")
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO library_tracks (path, artist_credit, album_title, track_title, disc_number, track_number, duration_ms) VALUES ($1, $2, $3, $4, 1, 1, 180000)`, p, "Cool Artist", title, "Track 1"); err != nil {
			t.Fatalf("seed cool track %d: %v", i, err)
		}
		cooldowns[dir+"|"+strings.ToLower(title)] = MetadataMatchCooldownEntry{
			Attempts:      1,
			CooldownUntil: now.Add(24 * time.Hour),
			UpdatedAt:     now,
		}
	}

	// Album spanning page boundary: track 1 is row 500, tracks 2-3 are rows 501-502.
	splitDir := "/music/SplitAlbum"
	splitPaths := []string{
		filepath.Join(splitDir, "01.flac"),
		filepath.Join(splitDir, "02.flac"),
		filepath.Join(splitDir, "03.flac"),
	}
	for idx, p := range splitPaths {
		if _, err := st.DB().ExecContext(ctx, `INSERT INTO library_tracks (path, artist_credit, album_title, track_title, disc_number, track_number, duration_ms) VALUES ($1, $2, $3, $4, 1, $5, $6)`, p, "Split Artist", "Split Album", fmt.Sprintf("Track %d", idx+1), idx+1, (180+idx*30)*1000); err != nil {
			t.Fatalf("seed split track %d: %v", idx+1, err)
		}
		if err := st.Tracks().UpsertTrackMeta(ctx, store.TrackMetaRow{
			Path:             p,
			AlbumArtist:      "Split Artist",
			ReleaseGroupMBID: rgSplit,
		}); err != nil {
			t.Fatalf("seed split track meta %d: %v", idx+1, err)
		}
	}

	if err := st.State().SetJSON(ctx, MetadataMatchCooldownsStateKey, cooldowns); err != nil {
		t.Fatalf("seed cooldowns: %v", err)
	}

	mbCli := &matchTestMBClient{
		rgReleases: map[string][]domain.Release{
			rgSplit: {
				{
					MBID:             relSplit,
					ReleaseGroupMBID: rgSplit,
					Title:            "Split Album",
					ArtistCredit:     "Split Artist",
					Tracks: []domain.TrackManifest{
						{RecordingMBID: rec1, DurationMS: 180000},
						{RecordingMBID: rec2, DurationMS: 210000},
						{RecordingMBID: rec3, DurationMS: 240000},
					},
				},
			},
		},
	}

	w := &Worker{st: st, mb: mbCli}
	sum, err := w.RunMetadataMatch(ctx, MetadataMatchPayload{Limit: 12})
	if err != nil {
		t.Fatalf("RunMetadataMatch error: %v", err)
	}
	if sum.Matched != 1 {
		t.Fatalf("expected 1 matched album past cooldown & split across page boundary, got sum=%+v", sum)
	}
	for _, p := range splitPaths {
		var relMBID string
		if err := st.DB().QueryRowContext(ctx, `SELECT release_mbid FROM library_tracks WHERE path = $1`, p).Scan(&relMBID); err != nil {
			t.Fatalf("query %s: %v", p, err)
		}
		if relMBID != relSplit {
			t.Fatalf("expected %s matched to %s, got %q", p, relSplit, relMBID)
		}
	}
	var savedSum MetadataMatchLastSummary
	ok, err := st.State().GetJSON(ctx, MetadataMatchLastSummaryStateKey, &savedSum)
	if err != nil || !ok {
		t.Fatalf("expected persisted last summary JSON, got ok=%v err=%v", ok, err)
	}
	if savedSum.FinishedAt.IsZero() || savedSum.Matched != 1 {
		t.Fatalf("unexpected persisted last summary: %+v", savedSum)
	}
}

func TestRunMetadataMatch_PersistsSummaryOnBreakerDefer(t *testing.T) {
	ctx := context.Background()
	st := openTestPostgres(t)

	w := &Worker{st: st, mb: &matchTestMBClient{}}
	w.mbCooldownUntilUnix.Store(time.Now().UTC().Add(30 * time.Second).UnixNano())

	sum, err := w.RunMetadataMatch(ctx, MetadataMatchPayload{Limit: 12})
	if err == nil || sum.DeferredMBOutage != 1 {
		t.Fatalf("expected circuit open defer, got sum=%+v err=%v", sum, err)
	}
	var savedSum MetadataMatchLastSummary
	ok, uErr := st.State().GetJSON(ctx, MetadataMatchLastSummaryStateKey, &savedSum)
	if uErr != nil || !ok {
		t.Fatalf("expected persisted last summary JSON on breaker defer, got ok=%v err=%v", ok, uErr)
	}
	if savedSum.FinishedAt.IsZero() || savedSum.DeferredMBOutage != 1 {
		t.Fatalf("unexpected breaker defer summary: %+v", savedSum)
	}
}

func TestResolveReleaseForAcquireUsesCachedGetRelease(t *testing.T) {
	const (
		relMBID = "33333333-3333-4333-8333-333333333333"
		rgMBID  = "22222222-2222-4222-8222-222222222222"
	)
	ctx := context.Background()
	st := openTestPostgres(t)
	mbCli := &countingCacheMBClient{
		rel: domain.Release{
			MBID:             relMBID,
			ReleaseGroupMBID: rgMBID,
			Title:            "Cached Acquire Release",
			Status:           "Official",
			Tracks:           []domain.TrackManifest{{Title: "Track 1", RecordingMBID: "44444444-4444-4444-8444-444444444444", DurationMS: 180000}},
		},
	}
	w := &Worker{st: st, mb: mbCli}

	if _, _, err := w.resolveReleaseForAcquire(ctx, ReleaseAcquirePayload{ReleaseMBID: relMBID}); err != nil {
		t.Fatalf("first resolveReleaseForAcquire: %v", err)
	}
	if _, _, err := w.resolveReleaseForAcquire(ctx, ReleaseAcquirePayload{ReleaseMBID: relMBID}); err != nil {
		t.Fatalf("second resolveReleaseForAcquire: %v", err)
	}
	if mbCli.relCalls != 1 {
		t.Fatalf("expected 1 outbound GetRelease call via cache, got %d", mbCli.relCalls)
	}
}

type searchTestMBClient struct {
	matchTestMBClient
	queries     []string
	searchFn    func(query string, limit int) ([]domain.Release, error)
	releases    map[string]domain.Release
	getRelErr   error
	searchErr   error
	lastLimit   int
	getRelCalls int
}

func (s *searchTestMBClient) SearchReleases(_ context.Context, query string, limit int) ([]domain.Release, error) {
	s.queries = append(s.queries, query)
	s.lastLimit = limit
	if s.searchErr != nil {
		return nil, s.searchErr
	}
	if s.searchFn != nil {
		return s.searchFn(query, limit)
	}
	return nil, nil
}

func (s *searchTestMBClient) GetRelease(_ context.Context, mbid string) (domain.Release, error) {
	s.getRelCalls++
	if s.getRelErr != nil {
		return domain.Release{}, s.getRelErr
	}
	if r, ok := s.releases[mbid]; ok {
		return r, nil
	}
	return domain.Release{}, fmt.Errorf("release %s not found", mbid)
}

func TestMetadataMatch_EditionSuffixFallbackSearch(t *testing.T) {
	const (
		relID = "11111111-1111-4111-8111-111111111111"
		rgID  = "22222222-2222-4222-8222-222222222222"
		rec1  = "33333333-3333-4333-8333-333333333333"
		rec2  = "44444444-4444-4444-8444-444444444444"
		rec3  = "55555555-5555-4555-8555-555555555555"
	)

	mbCli := &searchTestMBClient{
		searchFn: func(query string, limit int) ([]domain.Release, error) {
			if limit != metadataMatchSearchLimit {
				t.Fatalf("expected search limit %d, got %d", metadataMatchSearchLimit, limit)
			}
			// Exact query with "(Deluxe Edition)" returns no hits.
			if strings.Contains(query, "Deluxe Edition") {
				return nil, nil
			}
			// Stripped core title query returns the base release.
			return []domain.Release{{
				MBID:             relID,
				ReleaseGroupMBID: rgID,
				Title:            "Midnight City",
				ArtistCredit:     "Test Artist",
				TrackCount:       3,
			}}, nil
		},
		releases: map[string]domain.Release{
			relID: {
				MBID:             relID,
				ReleaseGroupMBID: rgID,
				Title:            "Midnight City",
				ArtistCredit:     "Test Artist",
				Tracks: []domain.TrackManifest{
					{RecordingMBID: rec1, DurationMS: 180000},
					{RecordingMBID: rec2, DurationMS: 200000},
					{RecordingMBID: rec3, DurationMS: 220000},
				},
			},
		},
	}

	grp := localAlbumGroup{
		key:    "/music/Test Artist/Midnight City (Deluxe Edition) [FLAC]|midnight city (deluxe edition) [flac]",
		dir:    "/music/Test Artist/Midnight City (Deluxe Edition) [FLAC]",
		title:  "Midnight City (Deluxe Edition) [FLAC]",
		artist: "Test Artist",
		tracks: []store.LibraryTrackRow{
			{ID: 1, Path: "/music/Test Artist/Midnight City (Deluxe Edition) [FLAC]/01.flac", TrackNumber: 1, DurationMS: 180500},
			{ID: 2, Path: "/music/Test Artist/Midnight City (Deluxe Edition) [FLAC]/02.flac", TrackNumber: 2, DurationMS: 199500},
			{ID: 3, Path: "/music/Test Artist/Midnight City (Deluxe Edition) [FLAC]/03.flac", TrackNumber: 3, DurationMS: 220300},
		},
	}

	w := &Worker{mb: mbCli}
	cand, ok, reason, err := w.findMatchViaTextSearch(context.Background(), grp)
	if err != nil || !ok || cand.rel.MBID != relID {
		t.Fatalf("expected edition-suffix fallback match to %s, got ok=%v mbid=%s reason=%q err=%v queries=%v",
			relID, ok, cand.rel.MBID, reason, err, mbCli.queries)
	}
	if len(mbCli.queries) != 2 {
		t.Fatalf("expected 2 queries (exact + core fallback), got %d: %v", len(mbCli.queries), mbCli.queries)
	}
}

func TestMetadataNameSimilarity_CJKAndDiacritics(t *testing.T) {
	if sim := metadataNameSimilarity("東京事変・大人", "東京事変 大人"); sim < 0.85 {
		t.Fatalf("expected high CJK punctuation-variant similarity, got %.3f", sim)
	}
	if sim := metadataNameSimilarity("青い空の下で", "青い空の下"); sim <= 0.0 {
		t.Fatalf("expected non-zero CJK substring similarity, got %.3f", sim)
	}
	if sim := metadataNameSimilarity("Björk", "Bjork"); sim != 1.0 {
		t.Fatalf("expected diacritic-folded exact match 1.0, got %.3f", sim)
	}
	if sim := albumTitleSimilarity("Album (Deluxe Edition) [FLAC]", "Album"); sim != 1.0 {
		t.Fatalf("expected core album title match 1.0, got %.3f", sim)
	}
}

func TestMetadataMatch_DurationToleranceAndTrackCountReject(t *testing.T) {
	const (
		relID = "11111111-1111-4111-8111-111111111111"
		rgID  = "22222222-2222-4222-8222-222222222222"
	)
	grp := localAlbumGroup{
		title:  "Tolerance Album",
		artist: "Tolerance Artist",
		tracks: []store.LibraryTrackRow{
			{ID: 1, TrackNumber: 1, DurationMS: 184000}, // +4s
			{ID: 2, TrackNumber: 2, DurationMS: 206000}, // -4s
			{ID: 3, TrackNumber: 3, DurationMS: 244000}, // +4s
		},
	}
	rel := domain.Release{
		MBID:             relID,
		ReleaseGroupMBID: rgID,
		Title:            "Tolerance Album",
		ArtistCredit:     "Tolerance Artist",
		Tracks: []domain.TrackManifest{
			{RecordingMBID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", DurationMS: 180000},
			{RecordingMBID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", DurationMS: 210000},
			{RecordingMBID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", DurationMS: 240000},
		},
	}
	if _, ok := selectStrictBestCandidate(grp, []domain.Release{rel}, false, 0); !ok {
		t.Fatal("expected ±4s duration drift to pass with 5s tolerance")
	}

	// Mismatched track count must still be rejected.
	relShort := rel
	relShort.Tracks = rel.Tracks[:2]
	if _, ok, reason := selectStrictBestCandidateWithReason(grp, []domain.Release{relShort}, false, 0); ok || reason != skipReasonTrackCountMismatch {
		t.Fatalf("expected track_count_mismatch rejection, got ok=%v reason=%q", ok, reason)
	}
}

func TestMetadataMatch_AcoustIDTwoOfThreeConsensus(t *testing.T) {
	const (
		relGood = "11111111-1111-4111-8111-111111111111"
		relBad  = "99999999-9999-4999-8999-999999999999"
		rgGood  = "22222222-2222-4222-8222-222222222222"
	)

	dir := t.TempDir()
	fakeFP := filepath.Join(dir, "fpcalc")
	// Emit deterministic fingerprint keyed off the audio filename (last arg).
	script := "#!/bin/sh\nfor last; do :; done\nname=$(basename \"$last\")\necho \"DURATION=180\"\necho \"FINGERPRINT=fp-$name\"\n"
	if err := os.WriteFile(fakeFP, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake fpcalc: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fp := r.FormValue("fingerprint")
		w.Header().Set("Content-Type", "application/json")
		switch fp {
		case "fp-01.flac", "fp-02.flac":
			_, _ = fmt.Fprintf(w, `{"status":"ok","results":[{"score":0.95,"recordings":[{"id":"33333333-3333-4333-8333-333333333333","releasegroups":[{"id":"%s","releases":[{"id":"%s"}]}]}]}]}`, rgGood, relGood)
		default:
			// Last sampled track disagrees.
			_, _ = fmt.Fprintf(w, `{"status":"ok","results":[{"score":0.91,"recordings":[{"id":"44444444-4444-4444-8444-444444444444","releasegroups":[{"id":"88888888-8888-4888-8888-888888888888","releases":[{"id":"%s"}]}]}]}]}`, relBad)
		}
	}))
	defer srv.Close()

	ac := NewAcoustIDClient("test-key", fakeFP)
	ac.BaseURL = srv.URL
	ac.HTTPClient = srv.Client()
	ac.Spacing = time.Millisecond

	mbCli := &searchTestMBClient{
		releases: map[string]domain.Release{
			relGood: {
				MBID:             relGood,
				ReleaseGroupMBID: rgGood,
				Title:            "Original Japanese Title",
				ArtistCredit:     "Original Artist",
				Tracks: []domain.TrackManifest{
					{RecordingMBID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", DurationMS: 180000},
					{RecordingMBID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", DurationMS: 180000},
					{RecordingMBID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", DurationMS: 180000},
				},
			},
		},
	}

	grp := localAlbumGroup{
		title:  "Mistranslated Romanized Title",
		artist: "Romanized Artist",
		tracks: []store.LibraryTrackRow{
			{ID: 1, Path: filepath.Join(dir, "01.flac"), TrackNumber: 1, DurationMS: 180500},
			{ID: 2, Path: filepath.Join(dir, "02.flac"), TrackNumber: 2, DurationMS: 179500},
			{ID: 3, Path: filepath.Join(dir, "03.flac"), TrackNumber: 3, DurationMS: 180200},
		},
	}

	w := &Worker{mb: mbCli, acoustid: ac}
	cand, ok, reason, err := w.findMatchViaAcoustID(context.Background(), grp)
	if err != nil || !ok || cand.rel.MBID != relGood || !cand.viaAcoustID {
		t.Fatalf("expected AcoustID 2-of-3 consensus match to %s, got ok=%v mbid=%s via=%v reason=%q err=%v",
			relGood, ok, cand.rel.MBID, cand.viaAcoustID, reason, err)
	}
}

func TestProcessMetadataMatchGroup_NonBreakerErrorDoesNotCooldown(t *testing.T) {
	mbCli := &searchTestMBClient{
		searchErr: fmt.Errorf("temporary socket EOF"),
	}
	w := &Worker{mb: mbCli}
	cooldowns := make(map[string]MetadataMatchCooldownEntry)
	sum := &MetadataMatchSummary{}
	grp := localAlbumGroup{
		key:    "/music/A/B|b",
		dir:    "/music/A/B",
		title:  "B",
		artist: "A",
		tracks: []store.LibraryTrackRow{{ID: 1, Path: "/music/A/B/01.flac", TrackNumber: 1}},
	}

	matched, dirty, bErr := w.processMetadataMatchGroup(context.Background(), grp, cooldowns, time.Now().UTC(), sum)
	if matched || dirty || bErr != nil {
		t.Fatalf("expected matched=false dirty=false bErr=nil, got matched=%v dirty=%v bErr=%v", matched, dirty, bErr)
	}
	if _, exists := cooldowns[grp.key]; exists {
		t.Fatalf("non-breaker lookup error must not insert cooldown entry: %+v", cooldowns)
	}
}
