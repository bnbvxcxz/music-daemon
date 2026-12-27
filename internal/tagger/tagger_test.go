package tagger

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

type memoryBackend struct {
	tags   map[string]AudioTags
	writes []string
}

func (m *memoryBackend) ReadTags(_ context.Context, path string) (AudioTags, error) {
	t, ok := m.tags[path]
	if !ok {
		return AudioTags{}, os.ErrNotExist
	}
	return t, nil
}

func (m *memoryBackend) WriteTags(_ context.Context, path string, patch TagPatch) error {
	m.writes = append(m.writes, path)
	cur := m.tags[path]
	if patch.Title != nil {
		cur.Title = *patch.Title
	}
	if patch.Artist != nil {
		cur.Artist = *patch.Artist
	}
	if patch.AlbumArtist != nil {
		cur.AlbumArtist = *patch.AlbumArtist
	}
	if patch.Album != nil {
		cur.Album = *patch.Album
	}
	if patch.TrackNumber != nil {
		cur.TrackNumber = *patch.TrackNumber
	}
	if patch.DiscNumber != nil {
		cur.DiscNumber = *patch.DiscNumber
	}
	if patch.ReleaseMBID != nil {
		cur.ReleaseMBID = *patch.ReleaseMBID
	}
	if patch.ReleaseGroupMBID != nil {
		cur.ReleaseGroupMBID = *patch.ReleaseGroupMBID
	}
	if patch.RecordingMBID != nil {
		cur.RecordingMBID = *patch.RecordingMBID
	}
	for _, field := range patch.Clear {
		switch field {
		case "releaseMbid":
			cur.ReleaseMBID = ""
		case "releaseGroupMbid":
			cur.ReleaseGroupMBID = ""
		case "barcode":
			cur.Barcode = ""
		case "catalogNumber":
			cur.CatalogNumber = nil
		}
	}
	m.tags[path] = cur
	return nil
}

func TestPathGuardSymlinksAndPrefixBoundaries(t *testing.T) {
	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	vgOstDir := filepath.Join(root, "vg-ost")
	vgOstOther := filepath.Join(root, "vg-ost-other")
	for _, d := range []string{musicDir, vgOstDir, vgOstOther} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	roTrack := filepath.Join(vgOstDir, "OST", "01.flac")
	if err := os.MkdirAll(filepath.Dir(roTrack), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(roTrack, []byte("audio"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Symlink inside /music pointing into /vg-ost must be caught by EvalSymlinks.
	symlinkInMusic := filepath.Join(musicDir, "linked-ost")
	if err := os.Symlink(filepath.Join(vgOstDir, "OST"), symlinkInMusic); err != nil {
		t.Fatal(err)
	}

	guard := NewPathGuard([]string{musicDir, vgOstOther}, []string{vgOstDir})

	if _, err := guard.AssertWritablePath(roTrack); !errors.Is(err, ErrReadOnlyPath) {
		t.Fatalf("direct /vg-ost path err = %v, want ErrReadOnlyPath", err)
	}
	if _, err := guard.AssertWritablePath(filepath.Join(symlinkInMusic, "01.flac")); !errors.Is(err, ErrReadOnlyPath) {
		t.Fatalf("symlinked /vg-ost file err = %v, want ErrReadOnlyPath", err)
	}
	if _, err := guard.AssertWritablePath(filepath.Join(symlinkInMusic, "new-sidecar.lrc")); !errors.Is(err, ErrReadOnlyPath) {
		t.Fatalf("non-existent leaf under symlinked /vg-ost err = %v, want ErrReadOnlyPath", err)
	}

	// Prefix sibling /vg-ost-other must not be confused with /vg-ost.
	if _, err := guard.AssertWritablePath(filepath.Join(vgOstOther, "album", "01.flac")); err != nil {
		t.Fatalf("sibling /vg-ost-other unexpectedly rejected: %v", err)
	}

	// Outside writable roots must fail.
	outside := filepath.Join(root, "staging", "01.flac")
	if _, err := guard.AssertWritablePath(outside); !errors.Is(err, ErrOutsideWritableRoot) {
		t.Fatalf("outside path err = %v, want ErrOutsideWritableRoot", err)
	}
}

func TestMoveFileEXDEVFallbackAndReadOnlyBlock(t *testing.T) {
	root := t.TempDir()
	stagingDir := filepath.Join(root, "staging")
	musicDir := filepath.Join(root, "music")
	vgOstDir := filepath.Join(root, "vg-ost")
	for _, d := range []string{stagingDir, musicDir, vgOstDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	src := filepath.Join(stagingDir, "Album", "01 - Track.flac")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	payload := []byte("flac-bytes-12345")
	if err := os.WriteFile(src, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	guard := NewPathGuard([]string{stagingDir, musicDir}, []string{vgOstDir})

	// Attempting to move into /vg-ost must fail before touching src.
	if err := MoveFile(context.Background(), src, filepath.Join(vgOstDir, "01.flac"), guard); !errors.Is(err, ErrReadOnlyPath) {
		t.Fatalf("move to /vg-ost err = %v, want ErrReadOnlyPath", err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("source removed after blocked move: %v", err)
	}

	// Simulate EXDEV on os.Rename to exercise copy-to-temp + fsync + atomic rename + remove.
	origRename := renameFunc
	renameFunc = func(_, _ string) error { return syscall.EXDEV }
	t.Cleanup(func() { renameFunc = origRename })

	dst := filepath.Join(musicDir, "Artist", "Album", "01 - Track.flac")
	if err := MoveFile(context.Background(), src, dst, guard); err != nil {
		t.Fatalf("MoveFile EXDEV fallback error: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		t.Fatalf("read moved dst: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("moved payload = %q, want %q", got, payload)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source still exists after EXDEV move: %v", err)
	}

	if err := CleanupEmptyDirs(filepath.Dir(src), stagingDir, guard); err != nil {
		t.Fatalf("CleanupEmptyDirs: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(src)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty staging subdir not removed: %v", err)
	}
}

func TestFindManifestTrackAndPlanReleaseTags(t *testing.T) {
	rel := domain.Release{
		MBID:             "11111111-1111-1111-1111-111111111111",
		ReleaseGroupMBID: "22222222-2222-2222-2222-222222222222",
		Title:            "Compilation Vol. 1",
		ArtistCredit:     "Various Artists",
		ArtistMBIDs:      []string{domain.VariousArtistsMBID},
		Format:           "CD",
		ReleaseDate:      "2024-05-01",
		Country:          "JP",
		Label:            "Test Label",
		CatalogNumber:    "CAT-001",
		Tracks: []domain.TrackManifest{
			{
				DiscNumber:    1,
				Position:      1,
				RecordingMBID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa",
				Title:         "Interlude",
				ArtistCredit:  "Artist A",
				ArtistMBIDs:   []string{"33333333-3333-3333-3333-333333333333"},
			},
			{
				DiscNumber:    1,
				Position:      2,
				RecordingMBID: "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb",
				Title:         "Interlude", // Identical title on same disc!
				ArtistCredit:  "Artist B",
				ArtistMBIDs:   []string{"44444444-4444-4444-4444-444444444444"},
			},
			{
				DiscNumber:    2,
				Position:      1,
				RecordingMBID: "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa", // Same recording on Disc 2
				Title:         "Interlude",
				ArtistCredit:  "Artist A",
				ArtistMBIDs:   []string{"33333333-3333-3333-3333-333333333333"},
			},
		},
	}

	// Duplicate RecordingMBID on disc 2 must resolve via {DiscNumber, Position}.
	tr, ok := FindManifestTrack(rel, 2, 1, "aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")
	if !ok || tr.DiscNumber != 2 || tr.Position != 1 {
		t.Fatalf("FindManifestTrack(2, 1) = (%+v, %v), want disc 2 pos 1", tr, ok)
	}

	// Identical-title track 2 on disc 1 resolves by {1, 2} without RecordingMBID.
	tr2, ok := FindManifestTrack(rel, 1, 2, "")
	if !ok || tr2.ArtistCredit != "Artist B" || tr2.RecordingMBID != "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb" {
		t.Fatalf("FindManifestTrack(1, 2) = (%+v, %v), want Artist B", tr2, ok)
	}

	// Various Artists compilation must preserve per-track ArtistCredit and AlbumArtist="Various Artists".
	patchDisc1 := PlanReleaseTags(rel, tr2, nil)
	if patchDisc1.Artist == nil || *patchDisc1.Artist != "Artist B" {
		t.Fatalf("track Artist = %v, want Artist B", patchDisc1.Artist)
	}
	if patchDisc1.AlbumArtist == nil || *patchDisc1.AlbumArtist != "Various Artists" {
		t.Fatalf("AlbumArtist = %v, want Various Artists", patchDisc1.AlbumArtist)
	}
	if patchDisc1.Media == nil || *patchDisc1.Media != "CD" {
		t.Fatalf("disc 1 Media = %v, want CD", patchDisc1.Media)
	}

	// Multi-medium caveat: disc 2 must NOT assume disc 1's Format when mediaByDisc is nil.
	patchDisc2NoMap := PlanReleaseTags(rel, tr, nil)
	if patchDisc2NoMap.Media != nil {
		t.Fatalf("disc 2 Media without per-disc map = %q, want nil", *patchDisc2NoMap.Media)
	}
	// When per-disc media is provided, disc 2 gets its own medium format.
	patchDisc2WithMap := PlanReleaseTags(rel, tr, map[int]string{1: "CD", 2: "DVD-Video"})
	if patchDisc2WithMap.Media == nil || *patchDisc2WithMap.Media != "DVD-Video" {
		t.Fatalf("disc 2 Media with map = %v, want DVD-Video", patchDisc2WithMap.Media)
	}
}

func TestTaggerDryRunFillOnlyAndEditionRetag(t *testing.T) {
	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	vgOstDir := filepath.Join(root, "vg-ost")
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(vgOstDir, 0o755); err != nil {
		t.Fatal(err)
	}

	trackPath := filepath.Join(musicDir, "Artist", "Album", "01.flac")
	if err := os.MkdirAll(filepath.Dir(trackPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(trackPath, []byte("flac"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolvedTrackPath, _ := filepath.EvalSymlinks(trackPath)

	backend := &memoryBackend{
		tags: map[string]AudioTags{
			resolvedTrackPath: {
				Title:            "Existing Title",
				Artist:           "Unknown Artist",
				Album:            "Album",
				ReleaseMBID:      "99999999-9999-9999-9999-999999999999",
				ReleaseGroupMBID: "22222222-2222-2222-2222-222222222222",
				Barcode:          "0123456789",
			},
		},
	}

	guard := NewPathGuard([]string{musicDir}, []string{vgOstDir})
	tg := New(guard, backend)

	newTitle := "New Title"
	newArtist := "Real Artist"
	newRG := "33333333-3333-3333-3333-333333333333"
	patch := TagPatch{
		Title:            &newTitle,
		Artist:           &newArtist,
		ReleaseGroupMBID: &newRG,
	}

	// 1. DryRun + FillOnly: should plan Artist ("Unknown Artist" -> "Real Artist") and ReleaseGroupMBID?
	// ReleaseGroupMBID is already set, so FillOnly skips it and skips Title ("Existing Title").
	diff, err := tg.ApplyTags(context.Background(), trackPath, patch, ApplyOptions{
		DryRun:   true,
		FillOnly: true,
	})
	if err != nil {
		t.Fatalf("dry-run ApplyTags error: %v", err)
	}
	if !diff.DryRun || diff.Applied {
		t.Fatalf("expected DryRun=true Applied=false, got %+v", diff)
	}
	if len(backend.writes) != 0 {
		t.Fatalf("dry-run unexpectedly wrote %d times", len(backend.writes))
	}
	if len(diff.Changes) != 1 || diff.Changes[0].Field != "artist" {
		t.Fatalf("dry-run FillOnly changes = %+v, want only artist", diff.Changes)
	}

	// 2. Full edition retag: updates Title, Artist, ReleaseGroupMBID, and clears mismatched ReleaseMBID + stale Barcode.
	diff2, err := tg.ApplyTags(context.Background(), trackPath, patch, ApplyOptions{
		DryRun:                  false,
		FillOnly:                false,
		ClearStaleEditionFields: true,
	})
	if err != nil {
		t.Fatalf("ApplyTags retag error: %v", err)
	}
	if !diff2.Applied {
		t.Fatal("expected Applied=true")
	}
	updated := backend.tags[resolvedTrackPath]
	if updated.Title != "New Title" || updated.Artist != "Real Artist" {
		t.Fatalf("updated tags = %+v", updated)
	}
	if updated.ReleaseMBID != "" || updated.Barcode != "" {
		t.Fatalf("expected cleared releaseMbid and barcode, got releaseMbid=%q barcode=%q", updated.ReleaseMBID, updated.Barcode)
	}

	// 3. Read-only /vg-ost write must be blocked even in DryRun.
	roFile := filepath.Join(vgOstDir, "01.flac")
	if _, err := tg.ApplyTags(context.Background(), roFile, patch, ApplyOptions{DryRun: true}); !errors.Is(err, ErrReadOnlyPath) {
		t.Fatalf("ApplyTags on /vg-ost err = %v, want ErrReadOnlyPath", err)
	}
	if !strings.HasSuffix(BuildTrackPath(musicDir, "Artist", "Album", 2, 3, "Title?", ".flac", true), filepath.Join("Artist", "Album", "2-03 - Title_.flac")) {
		t.Fatalf("unexpected BuildTrackPath output")
	}
}

func TestMoveFileCJKPunctuationAndCleanupEmptyDirs(t *testing.T) {
	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	stageDir := filepath.Join(root, "staging")
	srcDir := filepath.Join(stageDir, "東京事変 - 教育 (2004)")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(musicDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcAudio := filepath.Join(srcDir, "01 - 群青日和 [Live!].flac")
	srcLRC := filepath.Join(srcDir, "01 - 群青日和 [Live!].lrc")
	if err := os.WriteFile(srcAudio, []byte("fLaC-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcLRC, []byte("[00:01.00]歌詞"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := NewPathGuard([]string{musicDir, stageDir}, nil)
	dstAudio := filepath.Join(musicDir, "東京事変", "教育", "01 - 群青日和 [Live!].flac")
	dstLRC := filepath.Join(musicDir, "東京事変", "教育", "01 - 群青日和 [Live!].lrc")
	if err := MoveFile(context.Background(), srcAudio, dstAudio, guard); err != nil {
		t.Fatalf("MoveFile audio: %v", err)
	}
	if err := MoveFile(context.Background(), srcLRC, dstLRC, guard); err != nil {
		t.Fatalf("MoveFile lrc: %v", err)
	}
	if err := CleanupEmptyDirs(srcDir, stageDir, guard); err != nil {
		t.Fatalf("CleanupEmptyDirs: %v", err)
	}
	if _, err := os.Stat(srcDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected empty staging dir removed, got err=%v", err)
	}
	if _, err := os.Stat(dstLRC); err != nil {
		t.Fatalf("expected LRC sidecar at %s: %v", dstLRC, err)
	}
}

func TestPlanChangesCoupledTotalsMultiArtistAndSparseDate(t *testing.T) {
	cur := AudioTags{
		TrackNumber: 1,
		TrackTotal:  0,
		DiscNumber:  1,
		DiscTotal:   2,
		Artists:     []string{"Artist A", "Artist B"},
		Date:        "2020-05-15",
		Genres:      []string{"Electronic"},
		ISRC:        "USRC17607839",
	}
	trkNum := 1
	trkTot := 10
	discNum := 2
	singleCredit := "Artist A feat. Artist B"
	sparseDate := "2020"
	wanted := TagPatch{
		TrackNumber: &trkNum,
		TrackTotal:  &trkTot,
		DiscNumber:  &discNum,
		Artists:     &[]string{singleCredit},
		Date:        &sparseDate,
	}

	diff, planned := PlanChanges(cur, wanted, ApplyOptions{})
	if diff.IsEmpty() {
		t.Fatal("expected non-empty diff")
	}
	// TrackTotal changed -> TrackNumber must be coupled so TRCK/trkn receives 1/10.
	if planned.TrackNumber == nil || *planned.TrackNumber != 1 {
		t.Fatalf("planned.TrackNumber = %v, want 1", planned.TrackNumber)
	}
	if planned.TrackTotal == nil || *planned.TrackTotal != 10 {
		t.Fatalf("planned.TrackTotal = %v, want 10", planned.TrackTotal)
	}
	// DiscNumber changed -> DiscTotal must be coupled so TPOS/disk does not drop /2.
	if planned.DiscNumber == nil || *planned.DiscNumber != 2 {
		t.Fatalf("planned.DiscNumber = %v, want 2", planned.DiscNumber)
	}
	if planned.DiscTotal == nil || *planned.DiscTotal != 2 {
		t.Fatalf("planned.DiscTotal = %v, want 2", planned.DiscTotal)
	}
	// Single credit string must not clobber existing multi-artist slice.
	if planned.Artists != nil {
		t.Fatalf("planned.Artists = %v, want nil (preserve multi-artist)", *planned.Artists)
	}
	// Year-only date must not clobber full YYYY-MM-DD date.
	if planned.Date != nil {
		t.Fatalf("planned.Date = %v, want nil (preserve full date)", *planned.Date)
	}
}
