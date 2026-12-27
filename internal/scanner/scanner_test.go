package scanner

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type stubTagReader struct {
	byPath map[string]tagger.AudioTags
}

func (r *stubTagReader) ReadTags(_ context.Context, path string) (tagger.AudioTags, error) {
	if t, ok := r.byPath[path]; ok {
		return t, nil
	}
	return tagger.AudioTags{}, nil
}

func TestScanFiltersClutterDetectsReadOnlyAndRanksDuplicates(t *testing.T) {
	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	vgOstDir := filepath.Join(root, "vg-ost")

	writeFile := func(rel string) string {
		full := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
		abs, _ := filepath.Abs(full)
		return abs
	}

	// Non-audio clutter and excluded directories must be ignored.
	writeFile(filepath.Join("music", "Artist", "Album", "album.cue"))
	writeFile(filepath.Join("music", "Artist", "Album", "rip.log"))
	writeFile(filepath.Join("music", "Artist", "Album", "playlist.m3u"))
	writeFile(filepath.Join("music", "Artist", "Album", "info.nfo"))
	writeFile(filepath.Join("music", "Artist", "Album", "cover.jpg"))
	writeFile(filepath.Join("music", "_staging", "temp", "01.flac"))
	writeFile(filepath.Join("music", ".git", "01.flac"))

	// Identical-title tracks at different positions on the same album must NOT collide as duplicates.
	interlude1 := writeFile(filepath.Join("music", "Artist", "Album", "01 - Interlude.flac"))
	interlude2 := writeFile(filepath.Join("music", "Artist", "Album", "02 - Interlude.flac"))

	// Duplicate pair: FLAC vs MP3 320 for the same RecordingMBID + position.
	dupFlac := writeFile(filepath.Join("music", "Band", "Record", "03 - Song.flac"))
	dupMp3 := writeFile(filepath.Join("music", "Band", "Record (MP3)", "03 - Song.mp3"))

	// Read-only /vg-ost track + symlink inside /music pointing to /vg-ost.
	ostTrack := writeFile(filepath.Join("vg-ost", "Game OST", "2-04 - Boss Theme.flac"))
	symlinkToOst := filepath.Join(musicDir, "LinkedOST")
	if err := os.MkdirAll(symlinkToOst, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(ostTrack, filepath.Join(symlinkToOst, "2-04 - Boss Theme.flac")); err != nil {
		t.Fatal(err)
	}

	reader := &stubTagReader{
		byPath: map[string]tagger.AudioTags{
			interlude1: {Title: "Interlude", Artist: "Artist", Album: "Album", TrackNumber: 1, DiscNumber: 1},
			interlude2: {Title: "Interlude", Artist: "Artist", Album: "Album", TrackNumber: 2, DiscNumber: 1},
			dupFlac: {
				Title:         "Song",
				Artist:        "Band",
				Album:         "Record",
				TrackNumber:   3,
				DiscNumber:    1,
				RecordingMBID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				BitDepth:      16,
				SampleRate:    44100,
			},
			dupMp3: {
				Title:         "Song",
				Artist:        "Band",
				Album:         "Record",
				TrackNumber:   3,
				DiscNumber:    1,
				RecordingMBID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				BitrateKbps:   320,
			},
		},
	}

	sc := New(RootConfig{
		WritableRoots: []string{musicDir},
		ReadOnlyRoots: []string{vgOstDir},
	}, reader)

	res, err := sc.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan() error: %v", err)
	}
	if res.SkippedNonAudio != 5 {
		t.Fatalf("SkippedNonAudio = %d, want 5 (.cue/.log/.m3u/.nfo/.jpg)", res.SkippedNonAudio)
	}

	// Expect 6 indexed audio files: interlude1, interlude2, dupFlac, dupMp3, symlinked ostTrack, ostTrack.
	if len(res.Tracks) != 6 {
		t.Fatalf("len(Tracks) = %d, want 6", len(res.Tracks))
	}

	byPath := make(map[string]ScannedTrack, len(res.Tracks))
	for _, tr := range res.Tracks {
		byPath[tr.Path] = tr
		lf := tr.ListingFile()
		if lf.Path == "" || lf.Filename == "" {
			t.Fatalf("ListingFile missing Path or Filename for %+v", tr)
		}
	}

	if byPath[interlude1].ReadOnly {
		t.Fatal("interlude1 in /music marked ReadOnly")
	}
	if !byPath[ostTrack].ReadOnly {
		t.Fatal("ostTrack in /vg-ost not marked ReadOnly")
	}
	if got := byPath[ostTrack]; got.DiscNumber != 2 || got.TrackNumber != 4 || got.TrackTitle != "Boss Theme" {
		t.Fatalf("path fallback on ostTrack = %+v, want disc=2 track=4 title=Boss Theme", got)
	}
	linkedFile := filepath.Join(symlinkToOst, "2-04 - Boss Theme.flac")
	if !byPath[linkedFile].ReadOnly {
		t.Fatal("symlinked /vg-ost track inside /music must be marked ReadOnly")
	}

	// Only the dupFlac/dupMp3 pair should be flagged (plus the ostTrack/linkedFile pair if they share fallback key,
	// where the /vg-ost duplicate must have Removable=false).
	var foundSongDup bool
	for _, grp := range res.Duplicates {
		if grp.Keep.Path == dupFlac {
			foundSongDup = true
			if grp.KeepTier != judge.TierFLACStandard {
				t.Fatalf("KeepTier = %q, want flac-standard", grp.KeepTier)
			}
			if len(grp.Duplicates) != 1 || grp.Duplicates[0].Track.Path != dupMp3 {
				t.Fatalf("unexpected duplicates in song group: %+v", grp.Duplicates)
			}
			if !grp.Duplicates[0].Removable {
				t.Fatal("writable mp3 duplicate should be Removable=true")
			}
		}
		for _, d := range grp.Duplicates {
			if d.Track.ReadOnly && d.Removable {
				t.Fatalf("read-only duplicate %s marked Removable=true", d.Track.Path)
			}
		}
	}
	if !foundSongDup {
		t.Fatalf("expected duplicate group keeping %s, got %+v", dupFlac, res.Duplicates)
	}

	// Verify scan never auto-deleted the duplicate mp3 file.
	if _, err := os.Stat(dupMp3); err != nil {
		t.Fatalf("duplicate file %s was unexpectedly deleted: %v", dupMp3, err)
	}
}

func TestScanSeparatesCrossReleaseDuplicatesFromWithinRelease(t *testing.T) {
	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	recMBID := "1783d9bf-e42f-44cd-9631-7e8fdc5c1e58"
	relA := "aaaaaaaa-1111-4111-8111-111111111111"
	relB := "bbbbbbbb-2222-4222-8222-222222222222"

	mk := func(rel string) string {
		full := filepath.Join(musicDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("fLaC"), 0o644); err != nil {
			t.Fatal(err)
		}
		return full
	}
	fanfare := mk(filepath.Join("advantage Lucy", "Fanfare", "07 - Good Bye (Fanfare mix).flac"))
	journey := mk(filepath.Join("advantage Lucy", "Have a Good Journey", "07 - グッバイ.flac"))
	fanfareMP3 := mk(filepath.Join("advantage Lucy", "Fanfare", "07 - Good Bye (Fanfare mix).mp3"))

	sc := New(RootConfig{WritableRoots: []string{musicDir}}, &stubTagReader{
		byPath: map[string]tagger.AudioTags{
			fanfare:    {Title: "Good Bye", Artist: "advantage Lucy", Album: "Fanfare", TrackNumber: 7, DiscNumber: 1, ReleaseMBID: relA, RecordingMBID: recMBID, SampleRate: 44100, BitDepth: 16},
			journey:    {Title: "グッバイ", Artist: "advantage Lucy", Album: "Have a Good Journey", TrackNumber: 7, DiscNumber: 1, ReleaseMBID: relB, RecordingMBID: recMBID, SampleRate: 44100, BitDepth: 16},
			fanfareMP3: {Title: "Good Bye", Artist: "advantage Lucy", Album: "Fanfare", TrackNumber: 7, DiscNumber: 1, ReleaseMBID: relA, RecordingMBID: recMBID, BitrateKbps: 320},
		},
	})
	res, err := sc.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan err: %v", err)
	}
	if len(res.Duplicates) != 1 || res.Duplicates[0].Keep.Path != fanfare || res.Duplicates[0].Duplicates[0].Track.Path != fanfareMP3 {
		t.Fatalf("expected only within-release duplicate (fanfare flac/mp3), got %+v", res.Duplicates)
	}
	if len(res.CrossReleaseDuplicates) != 1 || len(res.CrossReleaseDuplicates[0].Duplicates) != 2 {
		t.Fatalf("expected cross-release shared recording group with 3 copies across relA/relB, got %+v", res.CrossReleaseDuplicates)
	}
}

func TestPersistTracksRecordsReadOnlyFlag(t *testing.T) {
	state := &scannerStubDBState{}
	db := openScannerStubDB(t, state)
	st := store.New(db)

	tracks := []ScannedTrack{
		{
			Path:         "/music/Artist/Album/01.flac",
			ArtistCredit: "Artist",
			AlbumTitle:   "Album",
			TrackTitle:   "Track 1",
			DiscNumber:   1,
			TrackNumber:  1,
			DurationMS:   180000,
			ReadOnly:     false,
		},
		{
			Path:         "/vg-ost/OST/01.flac",
			ArtistCredit: "Composer",
			AlbumTitle:   "OST",
			TrackTitle:   "Main Theme",
			DiscNumber:   1,
			TrackNumber:  1,
			DurationMS:   200000,
			ReadOnly:     true,
		},
	}

	if err := PersistTracks(context.Background(), st, tracks); err != nil {
		t.Fatalf("PersistTracks error: %v", err)
	}
	if len(state.rows) != 2 {
		t.Fatalf("persisted rows = %d, want 2", len(state.rows))
	}
	if state.rows["/music/Artist/Album/01.flac"] != false {
		t.Fatal("expected /music track read_only=false")
	}
	if state.rows["/vg-ost/OST/01.flac"] != true {
		t.Fatal("expected /vg-ost track read_only=true")
	}
}

type scannerStubDBState struct {
	mu        sync.Mutex
	rows      map[string]bool
	queries   []string
	relGroups map[string]bool
	releases  map[string]bool
}

var (
	scDriverOnce sync.Once
	scStatesMu   sync.Mutex
	scStates     = map[string]*scannerStubDBState{}
)

func openScannerStubDB(t *testing.T, state *scannerStubDBState) *sql.DB {
	t.Helper()
	scDriverOnce.Do(func() {
		sql.Register("scanner-stub", &scDriver{})
	})
	dsn := t.Name()
	scStatesMu.Lock()
	scStates[dsn] = state
	scStatesMu.Unlock()

	db, err := sql.Open("scanner-stub", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		scStatesMu.Lock()
		delete(scStates, dsn)
		scStatesMu.Unlock()
	})
	return db
}

type scDriver struct{}

func (d *scDriver) Open(name string) (driver.Conn, error) {
	scStatesMu.Lock()
	st := scStates[name]
	scStatesMu.Unlock()
	if st == nil {
		return nil, errors.New("missing state")
	}
	return &scConn{state: st}, nil
}

type scConn struct {
	state *scannerStubDBState
}

type scStubStmt struct{}

func (scStubStmt) Close() error                               { return nil }
func (scStubStmt) NumInput() int                              { return -1 }
func (scStubStmt) Exec([]driver.Value) (driver.Result, error) { return driver.RowsAffected(0), nil }
func (scStubStmt) Query([]driver.Value) (driver.Rows, error)  { return nil, errors.New("unused") }

func (c *scConn) Prepare(string) (driver.Stmt, error) { return scStubStmt{}, nil }
func (c *scConn) Close() error                        { return nil }
func (c *scConn) Begin() (driver.Tx, error)           { return &scTx{}, nil }
func (c *scConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	return &scTx{}, nil
}

func parsePGArrayArg(v any) []string {
	s, ok := v.(string)
	if !ok {
		return nil
	}
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return []string{s}
	}
	inner := s[1 : len(s)-1]
	if inner == "" {
		return nil
	}
	parts := strings.Split(inner, ",")
	for i := range parts {
		parts[i] = strings.Trim(parts[i], `"`)
	}
	return parts
}

func (c *scConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	if c.state.rows == nil {
		c.state.rows = make(map[string]bool)
	}
	if c.state.relGroups == nil {
		c.state.relGroups = make(map[string]bool)
	}
	if c.state.releases == nil {
		c.state.releases = make(map[string]bool)
	}
	c.state.queries = append(c.state.queries, query)
	switch {
	case strings.Contains(query, "INSERT INTO release_groups") && len(args) >= 1:
		for _, mbid := range parsePGArrayArg(args[0].Value) {
			if mbid != "" && mbid != "NULL" {
				c.state.relGroups[mbid] = true
			}
		}
	case strings.Contains(query, "INSERT INTO releases") && len(args) >= 1:
		for _, mbid := range parsePGArrayArg(args[0].Value) {
			if mbid != "" && mbid != "NULL" {
				c.state.releases[mbid] = true
			}
		}
	case strings.Contains(query, "INSERT INTO library_tracks") && len(args) >= 10:
		paths := parsePGArrayArg(args[0].Value)
		roVals := parsePGArrayArg(args[9].Value)
		for i, p := range paths {
			ro := i < len(roVals) && (roVals[i] == "true" || roVals[i] == "t")
			c.state.rows[p] = ro
		}
	}
	return driver.RowsAffected(1), nil
}

type scTx struct{}

func (t *scTx) Commit() error   { return nil }
func (t *scTx) Rollback() error { return nil }

func TestPersistTracksEnsuresReleaseForeignKeys(t *testing.T) {
	state := &scannerStubDBState{}
	db := openScannerStubDB(t, state)
	st := store.New(db)

	relMBID := "11111111-1111-1111-1111-111111111111"
	rgMBID := "22222222-2222-2222-2222-222222222222"
	tracks := []ScannedTrack{
		{
			Path:         "/music/Excursions/01 - Excursions.flac",
			ReleaseMBID:  relMBID,
			ArtistCredit: "Artist",
			AlbumTitle:   "Excursions",
			TrackTitle:   "Excursions",
			DiscNumber:   1,
			TrackNumber:  1,
		},
		{
			Path:             "/music/Excursions/02 - Cold Summer.flac",
			ReleaseMBID:      relMBID,
			ReleaseGroupMBID: rgMBID,
			ArtistCredit:     "Artist",
			AlbumTitle:       "Excursions",
			TrackTitle:       "Cold Summer",
			DiscNumber:       1,
			TrackNumber:      2,
		},
	}

	if err := PersistTracks(context.Background(), st, tracks); err != nil {
		t.Fatalf("PersistTracks error: %v", err)
	}
	if state.relGroups[relMBID] {
		t.Fatalf("did not expect bogus stub release_group equal to release MBID %s", relMBID)
	}
	if !state.relGroups[rgMBID] {
		t.Fatalf("expected valid release_group %s to be ensured", rgMBID)
	}
	if !state.releases[relMBID] {
		t.Fatalf("expected stub release %s to be ensured", relMBID)
	}
	if len(state.rows) != 2 {
		t.Fatalf("persisted rows = %d, want 2", len(state.rows))
	}
}

func TestScanSymlinkedRootAndRelativePrune(t *testing.T) {
	tmp := t.TempDir()
	realRoot := filepath.Join(tmp, "real")
	linkRoot := filepath.Join(tmp, "link")
	_ = os.MkdirAll(realRoot, 0o755)
	_ = os.Symlink(realRoot, linkRoot)

	realFile := filepath.Join(realRoot, "01.flac")
	_ = os.WriteFile(realFile, []byte("flac"), 0o644)

	scn := New(RootConfig{WritableRoots: []string{linkRoot}}, &stubTagReader{})
	res, err := scn.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan(symlink root): %v", err)
	}
	if len(res.Tracks) != 1 {
		t.Fatalf("expected 1 track from symlinked root, got %d (%+v)", len(res.Tracks), res.Tracks)
	}

	// Relative root in PruneMissingTracksForRoots must match absolute ScannedTrack paths.
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(tmp); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	state := &scannerStubDBState{}
	st := store.New(openScannerStubDB(t, state))
	if _, err := PruneMissingTracksForRoots(context.Background(), st, []string{"link"}, res.Tracks); err != nil {
		t.Fatalf("PruneMissingTracksForRoots: %v", err)
	}
	if len(state.queries) == 0 {
		t.Fatal("expected PruneMissingTracksForRoots to execute prune query for relative symlink root")
	}
}

type countingTagReader struct {
	mu    sync.Mutex
	calls int
}

func (r *countingTagReader) ReadTags(_ context.Context, path string) (tagger.AudioTags, error) {
	r.mu.Lock()
	r.calls++
	r.mu.Unlock()
	return tagger.AudioTags{Artist: "Artist", Album: "Album", Title: filepath.Base(path), TrackNumber: 1, DiscNumber: 1}, nil
}

func TestIncrementalScanSkipsUnchangedFiles(t *testing.T) {
	root := t.TempDir()
	f1 := filepath.Join(root, "Artist", "Album", "01.flac")
	if err := os.MkdirAll(filepath.Dir(f1), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f1, []byte("flac-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(f1)
	if err != nil {
		t.Fatal(err)
	}

	reader := &countingTagReader{}
	scn := New(RootConfig{WritableRoots: []string{root}}, reader).WithExistingTracks(map[string]store.TrackFileSnapshot{
		f1: {
			Path:         f1,
			SizeBytes:    info.Size(),
			MtimeNs:      info.ModTime().UnixNano(),
			ArtistCredit: "Cached Artist",
			AlbumTitle:   "Cached Album",
			TrackTitle:   "Cached Track",
			DiscNumber:   1,
			TrackNumber:  1,
		},
	})
	res, err := scn.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if reader.calls != 0 {
		t.Fatalf("expected 0 ReadTags calls for unchanged file, got %d", reader.calls)
	}
	if len(res.Tracks) != 1 || res.Tracks[0].ArtistCredit != "Cached Artist" {
		t.Fatalf("unexpected tracks: %+v", res.Tracks)
	}
	if !res.Tracks[0].FromSnapshot || len(filterDirtyTracks(res.Tracks)) != 0 {
		t.Fatalf("expected unchanged snapshot track to be skipped from DB upsert (FromSnapshot=%v, dirty=%d)", res.Tracks[0].FromSnapshot, len(filterDirtyTracks(res.Tracks)))
	}
}

func TestScanProgressiveEmitsBoundedBatchesAndPersists(t *testing.T) {
	root := t.TempDir()
	albDir := filepath.Join(root, "Artist", "Album")
	if err := os.MkdirAll(albDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		p := filepath.Join(albDir, string(rune('0'+i))+".flac")
		if err := os.WriteFile(p, []byte("flac"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	scn := New(RootConfig{WritableRoots: []string{root}}, &countingTagReader{})
	state := &scannerStubDBState{}
	st := store.New(openScannerStubDB(t, state))

	var batchSizes []int
	res, err := scn.ScanProgressive(context.Background(), 2, func(batchCtx context.Context, batch []ScannedTrack) error {
		batchSizes = append(batchSizes, len(batch))
		return PersistTracks(batchCtx, st, batch)
	})
	if err != nil {
		t.Fatalf("ScanProgressive: %v", err)
	}
	if len(res.Tracks) != 5 {
		t.Fatalf("unexpected progressive scan tracks = %d, want 5", len(res.Tracks))
	}
	if len(batchSizes) != 3 || batchSizes[0] != 2 || batchSizes[1] != 2 || batchSizes[2] != 1 {
		t.Fatalf("batchSizes = %v, want [2 2 1]", batchSizes)
	}
	if len(state.rows) != 5 {
		t.Fatalf("persisted rows = %d, want 5", len(state.rows))
	}
}

func TestScannerFolderMtimeSkipCache(t *testing.T) {
	root := t.TempDir()
	albDir := filepath.Join(root, "Artist", "Album")
	if err := os.MkdirAll(albDir, 0o755); err != nil {
		t.Fatal(err)
	}
	f1 := filepath.Join(albDir, "01.flac")
	if err := os.WriteFile(f1, []byte("flac-1"), 0o644); err != nil {
		t.Fatal(err)
	}

	reader := &countingTagReader{}
	scn := New(RootConfig{WritableRoots: []string{root}}, reader).WithBatchPause(0)

	// 1. Initial scan: nothing cached yet.
	res1, err := scn.Scan(context.Background())
	if err != nil {
		t.Fatalf("initial Scan: %v", err)
	}
	if len(res1.Tracks) != 1 || res1.SkippedDirs != 0 {
		t.Fatalf("initial Scan tracks=%d skipped_dirs=%d, want 1, 0", len(res1.Tracks), res1.SkippedDirs)
	}

	// Build snapshots from first scan.
	snaps := make(map[string]store.TrackFileSnapshot, len(res1.Tracks))
	for _, tr := range res1.Tracks {
		snaps[tr.Path] = store.TrackFileSnapshot{
			Path:      tr.Path,
			SizeBytes: tr.SizeBytes,
			MtimeNs:   tr.MtimeNs,
		}
	}
	scn.WithExistingTracks(snaps)

	// 2. Second scan: unchanged leaf album directory is skipped.
	res2, err := scn.Scan(context.Background())
	if err != nil {
		t.Fatalf("second Scan: %v", err)
	}
	if len(res2.Tracks) != 1 || res2.SkippedDirs < 1 {
		t.Fatalf("second Scan tracks=%d skipped_dirs=%d, want 1, >=1", len(res2.Tracks), res2.SkippedDirs)
	}

	// 3. Adding a new file updates folder mtime, invalidating the skip for that folder.
	f2 := filepath.Join(albDir, "02.flac")
	if err := os.WriteFile(f2, []byte("flac-2"), 0o644); err != nil {
		t.Fatal(err)
	}
	res3, err := scn.Scan(context.Background())
	if err != nil {
		t.Fatalf("third Scan: %v", err)
	}
	if len(res3.Tracks) != 2 {
		t.Fatalf("third Scan tracks=%d, want 2", len(res3.Tracks))
	}

	// 4. WithExistingTracks(nil) clears dirCache (full rescan).
	scn.WithExistingTracks(nil)
	res4, err := scn.Scan(context.Background())
	if err != nil {
		t.Fatalf("fourth Scan: %v", err)
	}
	if len(res4.Tracks) != 2 || res4.SkippedDirs != 0 {
		t.Fatalf("fourth Scan tracks=%d skipped_dirs=%d, want 2, 0", len(res4.Tracks), res4.SkippedDirs)
	}
}

func TestLongUTF8TaggerToScannerRoundTrip(t *testing.T) {
	musicRoot := t.TempDir()
	guard := tagger.NewPathGuard([]string{musicRoot}, nil)
	rules := tagger.DefaultPathRulesConfig()

	longCJK := strings.Repeat("夢の浮橋", 30)  // 360 bytes
	longEmoji := strings.Repeat("🎵🎶🎹", 30) // 360 bytes
	cases := []struct {
		artist string
		album  string
		title  string
		track  int
	}{
		{artist: longCJK + " 楽団", album: longCJK + " 交響曲全集", title: longCJK + " 第一楽章", track: 1},
		{artist: longCJK + " 楽団", album: longCJK + " 交響曲全集", title: longCJK + " 第二楽章", track: 2},
		{artist: "DJ " + longEmoji, album: "Live " + longEmoji, title: "Encore " + longEmoji, track: 3},
	}

	tagMap := make(map[string]tagger.AudioTags, len(cases))
	for _, tc := range cases {
		rendered := tagger.FormatPathTemplate(musicRoot, rules.StandardTemplate, tagger.PathTemplateData{
			AlbumArtist: tc.artist,
			Artist:      tc.artist,
			Album:       tc.album,
			TrackNumber: tc.track,
			Title:       tc.title,
		}, ".flac")
		dst := tagger.ReuseNormalizedParentDirs(musicRoot, rendered)
		if err := tagger.AtomicWriteFile(context.Background(), dst, []byte("fake-flac"), 0o644, guard); err != nil {
			t.Fatalf("AtomicWriteFile(%s): %v", dst, err)
		}
		lrc := strings.TrimSuffix(dst, filepath.Ext(dst)) + ".lrc"
		if err := tagger.AtomicWriteFile(context.Background(), lrc, []byte("[00:01.00]test\n"), 0o644, guard); err != nil {
			t.Fatalf("AtomicWriteFile sidecar(%s): %v", lrc, err)
		}
		// Repeat resolution must land on the exact same path on repeat import/rescan.
		repeat := tagger.ReuseNormalizedParentDirs(musicRoot, rendered)
		if repeat != dst {
			t.Fatalf("repeat ReuseNormalizedParentDirs mismatch: %q != %q", repeat, dst)
		}
		tagMap[dst] = tagger.AudioTags{
			AlbumArtist: tc.artist,
			Artist:      tc.artist,
			Album:       tc.album,
			Title:       tc.title,
			TrackNumber: tc.track,
		}
	}

	scn := New(RootConfig{WritableRoots: []string{musicRoot}}, &stubTagReader{byPath: tagMap}).WithBatchPause(0)
	res, err := scn.Scan(context.Background())
	if err != nil {
		t.Fatalf("Scan: %v", err)
	}
	if len(res.Tracks) != len(cases) {
		t.Fatalf("scanned %d tracks, want %d", len(res.Tracks), len(cases))
	}
	seen := make(map[string]bool, len(res.Tracks))
	for _, tr := range res.Tracks {
		if _, ok := tagMap[tr.Path]; !ok {
			t.Fatalf("unexpected scanned path: %q", tr.Path)
		}
		seen[tr.Path] = true
	}
	if len(seen) != len(cases) {
		t.Fatalf("expected %d distinct scanned paths, got %d", len(cases), len(seen))
	}
}

func TestNonMBIDDuplicateKeySeparatesEditions(t *testing.T) {
	tr1 := ScannedTrack{
		Path:        "/music/Artist/Album (Standard)/01 - Track.flac",
		AlbumArtist: "Artist",
		AlbumTitle:  "Album",
		TrackNumber: 1,
	}
	tr2 := ScannedTrack{
		Path:        "/music/Artist/Album (Deluxe)/01 - Track.flac",
		AlbumArtist: "Artist",
		AlbumTitle:  "Album",
		TrackNumber: 1,
	}
	if duplicateKey(tr1) == duplicateKey(tr2) {
		t.Fatalf("expected non-MBID tracks in different edition folders to have distinct duplicateKeys, got %q", duplicateKey(tr1))
	}
}

func TestScannerRLockMutationSerializesAgainstScan(t *testing.T) {
	scn := New(RootConfig{}, nil)
	scn.LockScan()
	entered := make(chan struct{})
	go func() {
		unlock := scn.RLockMutation()
		close(entered)
		unlock()
	}()
	select {
	case <-entered:
		t.Fatal("RLockMutation should block while LockScan is held")
	case <-time.After(30 * time.Millisecond):
	}
	scn.UnlockScan()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("RLockMutation did not proceed after UnlockScan")
	}
}

func TestErroredSubdirPrefixesSkipsWalkErrorSubtree(t *testing.T) {
	errs := []ScanError{
		{Path: "/music/Artist/BrokenAlbum", Err: errors.New("EIO"), IsWalk: true},
		{Path: "/music/Artist/GoodAlbum/01.flac", Err: errors.New("bad tag"), IsWalk: false},
	}
	prefixes := ErroredSubdirPrefixes(errs)
	if len(prefixes) != 1 || prefixes[0] != "/music/Artist/BrokenAlbum" {
		t.Fatalf("ErroredSubdirPrefixes = %v, want [/music/Artist/BrokenAlbum]", prefixes)
	}

	state := &scannerStubDBState{}
	st := store.New(openScannerStubDB(t, state))

	_, err := PruneMissingTracksForRootsExcluding(
		context.Background(),
		st,
		[]string{"/music"},
		[]ScannedTrack{{Path: "/music/Artist/GoodAlbum/01.flac"}},
		prefixes,
	)
	if err != nil {
		t.Fatalf("PruneMissingTracksForRootsExcluding: %v", err)
	}
	var seenExclude bool
	for _, q := range state.queries {
		if strings.Contains(q, "unnest($3::text[], $4::text[])") {
			seenExclude = true
			break
		}
	}
	if !seenExclude {
		t.Fatalf("expected SQL prune query to exclude errored subdir prefix, got %v", state.queries)
	}
}

func TestUpdateScannedAlbumCoverPresenceWebpAndClear(t *testing.T) {
	root := t.TempDir()
	webpDir := filepath.Join(root, "Artist", "WebpAlbum")
	emptyDir := filepath.Join(root, "Artist", "NoCoverAlbum")
	cachedDir := filepath.Join(root, "Artist", "CachedAlbum")
	_ = os.MkdirAll(webpDir, 0o755)
	_ = os.MkdirAll(emptyDir, 0o755)
	_ = os.MkdirAll(cachedDir, 0o755)
	_ = os.WriteFile(filepath.Join(webpDir, "cover.webp"), []byte("webp"), 0o644)

	state := &scannerStubDBState{}
	st := store.New(openScannerStubDB(t, state))
	err := UpdateScannedAlbumCoverPresence(context.Background(), st, []ScannedTrack{
		{Path: filepath.Join(webpDir, "01.flac"), FromSnapshot: false},
		{Path: filepath.Join(emptyDir, "01.flac"), FromSnapshot: false},
		{Path: filepath.Join(cachedDir, "01.flac"), FromSnapshot: true},
	})
	if err != nil {
		t.Fatalf("UpdateScannedAlbumCoverPresence: %v", err)
	}
	var setTrue, setFalse bool
	for _, q := range state.queries {
		if strings.Contains(q, "SET has_cover = TRUE") {
			setTrue = true
		}
		if strings.Contains(q, "SET has_cover = FALSE") {
			setFalse = true
		}
	}
	if !setTrue || !setFalse {
		t.Fatalf("expected both SET has_cover = TRUE and FALSE queries, got %v", state.queries)
	}
}
