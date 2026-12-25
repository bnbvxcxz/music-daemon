package tagger

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestUnicodeNFCBidiAnd255ByteTruncation(t *testing.T) {
	// NFD decomposed Cyrillic + bidi control marks + Arabic + CJK.
	nfd := "И\u0306\u200F\u202E日本語テスト / اختبار"
	got := SanitizePathComponent(nfd)
	if strings.ContainsRune(got, '\u200F') || strings.ContainsRune(got, '\u202E') {
		t.Fatalf("invisible bidi control marks were not stripped: %q", got)
	}
	if !strings.Contains(got, "Й") || !strings.Contains(got, "日本語") || !strings.Contains(got, "اختبار") {
		t.Fatalf("non-Latin script corrupted: %q", got)
	}

	// Long multi-byte CJK title must truncate cleanly to <= 255 UTF-8 bytes without invalid UTF-8
	// and reserve room for extensions and temp/sidecar suffixes.
	longTitle := strings.Repeat("あ", 120) // 360 bytes
	p := BuildTrackPath("/music", "Artist", "Album", 1, 1, longTitle, ".flac", false)
	base := filepath.Base(p)
	if len(base) > maxPathComponentBytes {
		t.Fatalf("filename exceeds %d UTF-8 bytes: %d", maxPathComponentBytes, len(base))
	}
	if len(base)+maxSidecarTempReserveBytes > maxPathComponentBytes {
		t.Fatalf("filename %d leaves insufficient suffix reserve (<%d)", len(base), maxSidecarTempReserveBytes)
	}
	if !utf8.ValidString(base) {
		t.Fatalf("filename is not valid UTF-8: %q", base)
	}

	// Deterministic hash suffix prevents collisions for >300-byte CJK/emoji/classical titles.
	prefix260 := strings.Repeat("交響曲", 30) // 270 bytes
	titleA := prefix260 + " 第1番 🎵"
	titleB := prefix260 + " 第2番 🎶"
	pathA1 := FormatPathTemplate("/music", DefaultPathRulesConfig().StandardTemplate, PathTemplateData{
		AlbumArtist: prefix260 + " 管弦楽団",
		Album:       prefix260 + " 全集 💿",
		TrackNumber: 1,
		Title:       titleA,
	}, ".flac")
	pathA2 := FormatPathTemplate("/music", DefaultPathRulesConfig().StandardTemplate, PathTemplateData{
		AlbumArtist: prefix260 + " 管弦楽団",
		Album:       prefix260 + " 全集 💿",
		TrackNumber: 1,
		Title:       titleA,
	}, ".flac")
	pathB := FormatPathTemplate("/music", DefaultPathRulesConfig().StandardTemplate, PathTemplateData{
		AlbumArtist: prefix260 + " 管弦楽団",
		Album:       prefix260 + " 全集 💿",
		TrackNumber: 1,
		Title:       titleB,
	}, ".flac")
	if pathA1 != pathA2 {
		t.Fatalf("truncation not deterministic: %q != %q", pathA1, pathA2)
	}
	if pathA1 == pathB {
		t.Fatalf("distinct >300-byte titles collided at %q", pathA1)
	}
	for _, seg := range strings.Split(strings.TrimPrefix(pathA1, "/music/"), string(filepath.Separator)) {
		if len(seg) > maxPathComponentBytes {
			t.Fatalf("path component exceeds %d bytes: %d (%q)", maxPathComponentBytes, len(seg), seg)
		}
		if !utf8.ValidString(seg) {
			t.Fatalf("path component is not valid UTF-8: %q", seg)
		}
	}
}

func TestConfigurablePathTemplatesAndJunkSidecars(t *testing.T) {
	rules := DefaultPathRulesConfig()
	std := FormatPathTemplate("/lib", rules.StandardTemplate, PathTemplateData{
		AlbumArtist: "Artist A", Album: "Album X", DiscNumber: 2, TrackNumber: 3, MultiDisc: true, Title: "Song",
	}, ".flac")
	if std != filepath.Join("/lib", "Artist A", "Album X", "2-03 - Song.flac") {
		t.Fatalf("unexpected standard multi-disc path: %s", std)
	}

	comp := FormatPathTemplate("/lib", rules.CompilationTemplate, PathTemplateData{
		AlbumArtist: "Various Artists", Artist: "Guest", Album: "OST", DiscNumber: 1, TrackNumber: 5, Title: "Theme", ReleaseType: "Compilation",
	}, ".opus")
	if comp != filepath.Join("/lib", "Various Artists", "OST", "05 - Guest - Theme.opus") {
		t.Fatalf("unexpected compilation path: %s", comp)
	}

	single := FormatPathTemplate("/lib", rules.SingleTemplate, PathTemplateData{
		Artist: "Solo", Title: "Loosie", ReleaseType: "Single",
	}, ".mp3")
	if single != filepath.Join("/lib", "Solo", "Singles", "Loosie.mp3") {
		t.Fatalf("unexpected single path: %s", single)
	}

	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	albumDir := filepath.Join(musicDir, "Artist", "Album")
	if err := os.MkdirAll(albumDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"01.flac", "rip.cue", "rip.log", "album.nfo", "01.lrc", "cover.jpg"} {
		if err := os.WriteFile(filepath.Join(albumDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	guard := NewPathGuard([]string{musicDir}, nil)
	removed, err := CleanupJunkSidecars(albumDir, rules.JunkSidecars, guard)
	if err != nil {
		t.Fatalf("CleanupJunkSidecars: %v", err)
	}
	if len(removed) != 3 {
		t.Fatalf("expected 3 junk sidecars removed, got %d (%v)", len(removed), removed)
	}
	for _, keep := range []string{"01.flac", "01.lrc", "cover.jpg"} {
		if _, err := os.Stat(filepath.Join(albumDir, keep)); err != nil {
			t.Fatalf("expected %s preserved: %v", keep, err)
		}
	}
}

func TestOrganizePlanDryRunCollisionAndReadOnlySkip(t *testing.T) {
	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	roDir := filepath.Join(root, "readonly-ost")
	discSub := filepath.Join(musicDir, "Old", "Disc 1")
	if err := os.MkdirAll(discSub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}

	src1 := filepath.Join(discSub, "track1.flac")
	src2 := filepath.Join(discSub, "track2.flac")
	if err := os.WriteFile(src1, []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src2, []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Pre-create collision destination for track2.
	collisionDst := filepath.Join(musicDir, "Artist", "Album", "02 - Two.flac")
	if err := os.MkdirAll(filepath.Dir(collisionDst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(collisionDst, []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}

	backend := &memoryBackend{
		tags: map[string]AudioTags{
			src1: {AlbumArtist: "Artist", Artist: "Artist", Album: "Album", DiscNumber: 1, TrackNumber: 1, Title: "One"},
			src2: {AlbumArtist: "Artist", Artist: "Artist", Album: "Album", DiscNumber: 1, TrackNumber: 2, Title: "Two"},
		},
	}
	guard := NewPathGuard([]string{musicDir}, []string{roDir})
	plan, err := PlanOrganize(context.Background(), []string{musicDir, roDir}, DefaultPathRulesConfig(), backend, guard, func(p string) bool {
		return filepath.Ext(p) == ".flac"
	})
	if err != nil {
		t.Fatalf("PlanOrganize: %v", err)
	}

	var moves, collisions int
	for _, a := range plan.Actions {
		switch a.Status {
		case "move":
			moves++
		case "collision":
			collisions++
		}
	}
	if moves != 1 || collisions != 1 {
		t.Fatalf("expected 1 move and 1 collision, got moves=%d collisions=%d (%+v)", moves, collisions, plan.Actions)
	}

	moved, err := ExecuteOrganize(context.Background(), plan, guard)
	if err != nil {
		t.Fatalf("ExecuteOrganize: %v", err)
	}
	if moved != 1 {
		t.Fatalf("expected 1 moved file, got %d", moved)
	}
	if _, err := os.Stat(filepath.Join(musicDir, "Artist", "Album", "01 - One.flac")); err != nil {
		t.Fatalf("expected moved track1 at destination: %v", err)
	}
	// Existing collision file must remain untouched.
	data, _ := os.ReadFile(collisionDst)
	if string(data) != "existing" {
		t.Fatalf("collision destination was overwritten!")
	}
}

func TestExecuteOrganizeMovesSidecarsAndCoverArt(t *testing.T) {
	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	oldDir := filepath.Join(musicDir, "Old", "Album")
	if err := os.MkdirAll(oldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(oldDir, "01.flac")
	srcLRC := filepath.Join(oldDir, "01.lrc")
	srcCover := filepath.Join(oldDir, "cover.jpg")
	for _, f := range []string{src, srcLRC, srcCover} {
		if err := os.WriteFile(f, []byte("data-"+filepath.Base(f)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dst := filepath.Join(musicDir, "Artist", "Album", "01 - Track.flac")
	plan := OrganizePlan{
		Actions: []OrganizeAction{{
			Src:    src,
			Dst:    dst,
			Root:   musicDir,
			Status: "move",
		}},
	}
	guard := NewPathGuard([]string{musicDir}, nil)
	moved, err := ExecuteOrganize(context.Background(), plan, guard)
	if err != nil {
		t.Fatalf("ExecuteOrganize: %v", err)
	}
	if moved != 1 {
		t.Fatalf("moved = %d, want 1", moved)
	}
	dstLRC := filepath.Join(musicDir, "Artist", "Album", "01 - Track.lrc")
	dstCover := filepath.Join(musicDir, "Artist", "Album", "cover.jpg")
	if _, err := os.Stat(dstLRC); err != nil {
		t.Fatalf("expected .lrc sidecar moved to %s: %v", dstLRC, err)
	}
	if _, err := os.Stat(dstCover); err != nil {
		t.Fatalf("expected cover.jpg moved to %s: %v", dstCover, err)
	}
	if _, err := os.Stat(srcLRC); !os.IsNotExist(err) {
		t.Fatalf("expected old .lrc removed")
	}
	if _, err := os.Stat(srcCover); !os.IsNotExist(err) {
		t.Fatalf("expected old cover removed")
	}
}

func TestParseAudioFilenameDatePrefixNotDiscTrack(t *testing.T) {
	track, _, _ := ParseAudioFilename("2024-05-01 - Live Bootleg.flac")
	if track == 2024 || track == 501 {
		t.Fatalf("expected date prefix not to be parsed as track, got %d", track)
	}
}
