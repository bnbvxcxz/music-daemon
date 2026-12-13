package tagger

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

var artistCoverNames = []string{
	"folder.jpg", "folder.jpeg", "folder.png", "folder.webp",
	"artist.jpg", "artist.jpeg", "artist.png", "artist.webp",
	"Folder.jpg", "Artist.jpg",
}

// IsLoosiePath reports whether path sits inside a `<Artist>/loosies/...` folder
// (case-insensitive) and should be preserved as a standalone loosie track.
func IsLoosiePath(path string) bool {
	cleaned := filepath.Clean(strings.TrimSpace(path))
	if cleaned == "" || cleaned == "." {
		return false
	}
	dir := filepath.Dir(cleaned)
	for dir != "" && dir != "." && dir != string(filepath.Separator) {
		if matcher.ArtistExactFoldKey(filepath.Base(dir)) == "loosies" {
			return true
		}
		next := filepath.Dir(dir)
		if next == dir {
			break
		}
		dir = next
	}
	return false
}

// LoosieSidecarCoverPath returns a per-track image sidecar path (`<track_stem><ext>`)
// so updating a loosie track cover never overwrites `<Artist>/folder.jpg` or another track's cover.
func LoosieSidecarCoverPath(trackPath, ext string) string {
	cleanExt := strings.ToLower(strings.TrimSpace(ext))
	if cleanExt == "" {
		cleanExt = ".jpg"
	} else if !strings.HasPrefix(cleanExt, ".") {
		cleanExt = "." + cleanExt
	}
	return strings.TrimSuffix(trackPath, filepath.Ext(trackPath)) + cleanExt
}

// FindLoosieSidecarCover checks for a per-track image sidecar (`<track_stem>.jpg/.png/...`).
func FindLoosieSidecarCover(trackPath string) (string, string) {
	stem := strings.TrimSuffix(trackPath, filepath.Ext(trackPath))
	for _, ext := range []string{".jpg", ".jpeg", ".png", ".webp"} {
		cand := stem + ext
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Size() > 0 {
			return cand, ext
		}
	}
	return "", ""
}

// FindMatchingChildDir scans parentDir with os.ReadDir (without inspecting filesystem type)
// and reuses an existing child directory matching desiredName or aliases under Unicode NFKC,
// case-folding, bilingual parenthetical, token-order, or kana-romaji equivalence.
func FindMatchingChildDir(parentDir, desiredName string, aliases ...string) (string, bool) {
	entries, err := os.ReadDir(parentDir)
	if err != nil {
		return "", false
	}
	targets := make([]string, 0, 1+len(aliases))
	if strings.TrimSpace(desiredName) != "" {
		targets = append(targets, desiredName)
	}
	targets = append(targets, aliases...)
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		for _, want := range targets {
			if matcher.ArtistNamesEquivalent(name, want) {
				return filepath.Join(parentDir, name), true
			}
		}
	}
	return "", false
}

// ResolveArtistDir returns an existing case/NFKC-matched directory under musicRoot for
// artistName (or aliases), or the sanitized default directory path if none exists yet.
func ResolveArtistDir(musicRoot, artistName string, aliases ...string) string {
	cleanRoot := filepath.Clean(strings.TrimSpace(musicRoot))
	if existing, ok := FindMatchingChildDir(cleanRoot, artistName, aliases...); ok {
		return existing
	}
	dirName := SanitizePathComponent(domain.FirstNonEmpty(artistName, "Unknown Artist"))
	if dirName == "" {
		dirName = "Unknown Artist"
	}
	return filepath.Join(cleanRoot, dirName)
}

// ResolveExistingLibraryDir walks root/parts, reusing existing NFKC/case-matched
// directories along each segment instead of creating case duplicates on case-sensitive mounts.
func ResolveExistingLibraryDir(root string, segments ...string) string {
	cur := filepath.Clean(strings.TrimSpace(root))
	for _, seg := range segments {
		cleanSeg := SanitizePathComponent(seg)
		if cleanSeg == "" {
			continue
		}
		if existing, ok := FindMatchingChildDir(cur, seg, cleanSeg); ok {
			cur = existing
		} else {
			cur = filepath.Join(cur, cleanSeg)
		}
	}
	return cur
}

// FindArtistCover returns `<MusicRoot>/<Artist>/folder.jpg` (or `artist.jpg`) when present.
func FindArtistCover(musicRoot, artistName string, aliases ...string) (string, string) {
	if strings.TrimSpace(musicRoot) == "" || strings.TrimSpace(artistName) == "" {
		return "", ""
	}
	artistDir, ok := FindMatchingChildDir(musicRoot, artistName, aliases...)
	if !ok {
		return "", ""
	}
	for _, name := range artistCoverNames {
		cand := filepath.Join(artistDir, name)
		if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Size() > 0 {
			return cand, filepath.Ext(cand)
		}
	}
	return "", ""
}

// SaveArtistCover writes `<MusicRoot>/<Artist>/folder<ext>` atomically using Write+Sync+Rename+SyncDir.
func SaveArtistCover(ctx context.Context, musicRoot, artistName string, data []byte, ext string, guard *PathGuard, aliases ...string) (string, error) {
	cleanExt := strings.ToLower(strings.TrimSpace(ext))
	if cleanExt == "" {
		cleanExt = ".jpg"
	} else if !strings.HasPrefix(cleanExt, ".") {
		cleanExt = "." + cleanExt
	}
	artistDir := ResolveArtistDir(musicRoot, artistName, aliases...)
	dst := filepath.Join(artistDir, "folder"+cleanExt)
	if err := AtomicWriteFile(ctx, dst, data, 0o644, guard); err != nil {
		return "", err
	}
	return dst, nil
}
