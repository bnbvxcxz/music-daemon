package worker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

type pagedMissingDriver struct {
	mu          sync.Mutex
	tracks      []store.LibraryTrackRow
	cooldowns   string
	lastSummary string
	pageCalls   int
	matchedIDs  map[int64]string
}

func (d *pagedMissingDriver) Open(string) (driver.Conn, error) { return &pagedMissingConn{d: d}, nil }

type pagedMissingConnector struct{ d *pagedMissingDriver }

func (c *pagedMissingConnector) Connect(context.Context) (driver.Conn, error) {
	return &pagedMissingConn{d: c.d}, nil
}
func (c *pagedMissingConnector) Driver() driver.Driver { return c.d }

type pagedMissingConn struct{ d *pagedMissingDriver }

func (c *pagedMissingConn) Prepare(string) (driver.Stmt, error) {
	return nil, os.ErrInvalid
}
func (c *pagedMissingConn) Close() error              { return nil }
func (c *pagedMissingConn) Begin() (driver.Tx, error) { return &pagedMissingTx{}, nil }

type pagedMissingTx struct{}

func (pagedMissingTx) Commit() error   { return nil }
func (pagedMissingTx) Rollback() error { return nil }

func (c *pagedMissingConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if strings.Contains(query, "daemon_state") && len(args) >= 2 {
		k, _ := args[0].Value.(string)
		v, _ := args[1].Value.(string)
		switch k {
		case MetadataMatchCooldownsStateKey:
			c.d.cooldowns = v
		case MetadataMatchLastSummaryStateKey:
			c.d.lastSummary = v
		}
	}
	if strings.Contains(query, "UPDATE library_tracks") && strings.Contains(query, "release_mbid") && len(args) >= 2 {
		relMBID, _ := args[0].Value.(string)
		pathArg, _ := args[1].Value.(string)
		for i := range c.d.tracks {
			if c.d.tracks[i].Path == pathArg {
				c.d.tracks[i].ReleaseMBID = relMBID
				if c.d.matchedIDs != nil {
					c.d.matchedIDs[c.d.tracks[i].ID] = relMBID
				}
			}
		}
	}
	return driver.RowsAffected(1), nil
}

func (c *pagedMissingConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if strings.Contains(query, "FROM daemon_state") {
		if c.d.cooldowns == "" {
			return &pagedRows{cols: []string{"value", "updated_at"}}, nil
		}
		return &pagedRows{
			cols: []string{"value", "updated_at"},
			rows: [][]driver.Value{{c.d.cooldowns, time.Now().UTC()}},
		}, nil
	}
	if strings.Contains(query, "FROM library_tracks") {
		c.d.pageCalls++
		limit, offset := 500, 0
		if len(args) >= 2 {
			if v, ok := args[0].Value.(int64); ok {
				limit = int(v)
			}
			if v, ok := args[1].Value.(int64); ok {
				offset = int(v)
			}
		}
		var filtered []store.LibraryTrackRow
		for _, tr := range c.d.tracks {
			if tr.ReleaseMBID == "" && !tr.IgnoreMBMatching {
				filtered = append(filtered, tr)
			}
		}
		if offset >= len(filtered) {
			return &pagedRows{cols: trackQueryCols}, nil
		}
		end := offset + limit
		if end > len(filtered) {
			end = len(filtered)
		}
		slice := filtered[offset:end]
		data := make([][]driver.Value, len(slice))
		for i, tr := range slice {
			data[i] = []driver.Value{
				tr.ID, tr.Path, tr.ReleaseMBID, tr.RecordingMBID,
				tr.ArtistCredit, tr.AlbumTitle, tr.TrackTitle,
				tr.DiscNumber, tr.TrackNumber, tr.DurationMS,
				tr.ReadOnly, tr.IgnoreCutoff, tr.Starred, tr.LyricStatus, nil,
				tr.SearchNorm, tr.CreatedAt,
				tr.Format, tr.BitrateKbps, tr.BitDepth,
				tr.SampleRate, tr.SizeBytes, tr.Genres,
				tr.ReleaseGroupMBID, tr.ReleaseTrackMBID,
				tr.AlbumArtist, tr.Year, tr.Ctime, tr.IgnoreMBMatching,
			}
		}
		return &pagedRows{cols: trackQueryCols, rows: data}, nil
	}
	return &pagedRows{cols: []string{"ok"}}, nil
}

var trackQueryCols = []string{
	"id", "path", "release_mbid", "recording_mbid",
	"artist_credit", "album_title", "track_title",
	"disc_number", "track_number", "duration_ms",
	"read_only", "ignore_cutoff", "starred", "lyric_status", "lyric_checked_at",
	"search_norm", "created_at",
	"format", "bitrate_kbps", "bit_depth",
	"sample_rate", "size_bytes", "genres",
	"release_group_mbid", "release_track_mbid",
	"album_artist", "year", "ctime", "ignore_mb_matching",
}

type pagedRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *pagedRows) Columns() []string { return r.cols }
func (r *pagedRows) Close() error      { return nil }
func (r *pagedRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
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

	now := time.Now().UTC()
	var tracks []store.LibraryTrackRow
	cooldowns := make(map[string]MetadataMatchCooldownEntry)

	// 499 cooled-down tracks (each its own album).
	for i := 1; i <= 499; i++ {
		dir := filepath.Join("/music", fmt.Sprintf("Cool%03d", i))
		title := fmt.Sprintf("Cool Album %03d", i)
		tracks = append(tracks, store.LibraryTrackRow{
			ID:          int64(i),
			Path:        filepath.Join(dir, "01.flac"),
			AlbumTitle:  title,
			AlbumArtist: "Cool Artist",
			TrackNumber: 1,
			DiscNumber:  1,
			DurationMS:  180000,
		})
		cooldowns[dir+"|"+strings.ToLower(title)] = MetadataMatchCooldownEntry{
			Attempts:      1,
			CooldownUntil: now.Add(24 * time.Hour),
			UpdatedAt:     now,
		}
	}

	// Album spanning page boundary: track 1 is row 500, tracks 2-3 are rows 501-502.
	splitDir := "/music/SplitAlbum"
	tracks = append(tracks,
		store.LibraryTrackRow{
			ID:               500,
			Path:             filepath.Join(splitDir, "01.flac"),
			AlbumTitle:       "Split Album",
			AlbumArtist:      "Split Artist",
			ReleaseGroupMBID: rgSplit,
			TrackNumber:      1,
			DiscNumber:       1,
			DurationMS:       180000,
		},
		store.LibraryTrackRow{
			ID:               501,
			Path:             filepath.Join(splitDir, "02.flac"),
			AlbumTitle:       "Split Album",
			AlbumArtist:      "Split Artist",
			ReleaseGroupMBID: rgSplit,
			TrackNumber:      2,
			DiscNumber:       1,
			DurationMS:       210000,
		},
		store.LibraryTrackRow{
			ID:               502,
			Path:             filepath.Join(splitDir, "03.flac"),
			AlbumTitle:       "Split Album",
			AlbumArtist:      "Split Artist",
			ReleaseGroupMBID: rgSplit,
			TrackNumber:      3,
			DiscNumber:       1,
			DurationMS:       240000,
		},
	)

	cdJSON, _ := json.Marshal(cooldowns)
	drv := &pagedMissingDriver{
		tracks:     tracks,
		cooldowns:  string(cdJSON),
		matchedIDs: make(map[int64]string),
	}
	db := sql.OpenDB(&pagedMissingConnector{d: drv})
	t.Cleanup(func() { _ = db.Close() })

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

	w := &Worker{st: store.New(db), mb: mbCli}
	sum, err := w.RunMetadataMatch(context.Background(), MetadataMatchPayload{Limit: 12})
	if err != nil {
		t.Fatalf("RunMetadataMatch error: %v", err)
	}
	if sum.Matched != 1 {
		t.Fatalf("expected 1 matched album past cooldown & split across page boundary, got sum=%+v (pageCalls=%d)", sum, drv.pageCalls)
	}
	if drv.matchedIDs[500] != relSplit || drv.matchedIDs[501] != relSplit || drv.matchedIDs[502] != relSplit {
		t.Fatalf("expected all split tracks (500, 501, 502) matched to %s, got %v", relSplit, drv.matchedIDs)
	}
	var savedSum MetadataMatchLastSummary
	if err := json.Unmarshal([]byte(drv.lastSummary), &savedSum); err != nil {
		t.Fatalf("expected persisted last summary JSON, got %q (err=%v)", drv.lastSummary, err)
	}
	if savedSum.FinishedAt.IsZero() || savedSum.Matched != 1 {
		t.Fatalf("unexpected persisted last summary: %+v", savedSum)
	}
}

func TestRunMetadataMatch_PersistsSummaryOnBreakerDefer(t *testing.T) {
	drv := &pagedMissingDriver{}
	db := sql.OpenDB(&pagedMissingConnector{d: drv})
	t.Cleanup(func() { _ = db.Close() })

	w := &Worker{st: store.New(db), mb: &matchTestMBClient{}}
	w.mbCooldownUntilUnix.Store(time.Now().UTC().Add(30 * time.Second).UnixNano())

	sum, err := w.RunMetadataMatch(context.Background(), MetadataMatchPayload{Limit: 12})
	if err == nil || sum.DeferredMBOutage != 1 {
		t.Fatalf("expected circuit open defer, got sum=%+v err=%v", sum, err)
	}
	var savedSum MetadataMatchLastSummary
	if uErr := json.Unmarshal([]byte(drv.lastSummary), &savedSum); uErr != nil {
		t.Fatalf("expected persisted last summary JSON on breaker defer, got %q (err=%v)", drv.lastSummary, uErr)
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
	st, _ := newMemEntityCacheStore(t)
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
