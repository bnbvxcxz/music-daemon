package app

import (
	"context"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

func pathIsWithinRoot(p, root string) bool {
	p = filepath.Clean(p)
	root = filepath.Clean(root)
	if p == root {
		return true
	}
	if root == string(filepath.Separator) {
		return strings.HasPrefix(p, root)
	}
	return strings.HasPrefix(p, root+string(filepath.Separator))
}

// PopulateLibraryFolders populates directory-tree entries for the library folders view.
func (b *StoreBackend) PopulateLibraryFolders(
	ctx context.Context,
	view *LibraryView,
	q LibraryQuery,
	allTracks []LibraryTrackRow,
	trackAlbumKeys []string,
	albumMap map[string]*LibraryAlbumRow,
) {
	roots := b.collectLibraryFolderRoots(ctx, allTracks)
	targetDir, breadcrumbs := resolveFolderTargetAndBreadcrumbs(roots, q.FolderPath)
	view.Query.FolderPath = targetDir
	view.FolderBreadcrumbs = breadcrumbs

	childMap, directAlbumKeys := collectFolderChildren(roots, targetDir, allTracks, trackAlbumKeys, albumMap)
	folders := make([]LibraryFolderRow, 0, len(childMap))
	for _, f := range childMap {
		if matchesQueryFold(q.Query, f.Name) {
			folders = append(folders, *f)
		}
	}
	sort.Slice(folders, func(i, j int) bool {
		return cmpFold(folders[i].Name, folders[j].Name) < 0
	})
	view.Folders = folders

	var directAlbums []LibraryAlbumRow
	for ak := range directAlbumKeys {
		if alb := albumMap[ak]; alb != nil && matchesQueryFold(q.Query, alb.Title, alb.AlbumArtist) {
			directAlbums = append(directAlbums, *alb)
		}
	}
	SortLibraryAlbums(directAlbums, q.Sort, q.Dir)
	if len(directAlbums) > 0 && len(folders) == 0 {
		directAlbums, view.Pagination = PaginateSlice(directAlbums, q.Page, q.Limit, 48)
	}
	view.Albums = directAlbums
}

func (b *StoreBackend) collectLibraryFolderRoots(ctx context.Context, allTracks []LibraryTrackRow) []string {
	dirCfg := b.loadDirectoryConfig(ctx)
	var roots []string
	seen := make(map[string]bool)
	addRoot := func(r string) {
		r = strings.TrimSpace(r)
		if r == "" {
			return
		}
		r = filepath.Clean(r)
		if !seen[r] {
			seen[r] = true
			roots = append(roots, r)
		}
	}
	addRoot(dirCfg.MusicRoot)
	for _, r := range dirCfg.ReadOnlyRoots {
		addRoot(r)
	}
	if len(roots) == 0 {
		for _, tr := range allTracks {
			if tr.Path != "" {
				addRoot(filepath.Dir(tr.Path))
				break
			}
		}
	}
	return roots
}

func resolveFolderTargetAndBreadcrumbs(roots []string, targetDir string) (string, []FolderBreadcrumb) {
	matchedRoot := ""
	if targetDir != "" {
		for _, r := range roots {
			if pathIsWithinRoot(targetDir, r) && len(r) > len(matchedRoot) {
				matchedRoot = r
			}
		}
		if matchedRoot == "" {
			targetDir = ""
		}
	}
	breadcrumbs := []FolderBreadcrumb{{Name: "Roots", Path: ""}}
	if targetDir == "" {
		return targetDir, breadcrumbs
	}
	rootLabel := filepath.Base(matchedRoot)
	if rootLabel == "." || rootLabel == string(filepath.Separator) || rootLabel == "" {
		rootLabel = matchedRoot
	}
	breadcrumbs = append(breadcrumbs, FolderBreadcrumb{Name: rootLabel, Path: matchedRoot})
	if rel, err := filepath.Rel(matchedRoot, targetDir); err == nil && rel != "." && rel != "" {
		cur := matchedRoot
		for _, seg := range strings.Split(rel, string(filepath.Separator)) {
			if seg == "" || seg == "." {
				continue
			}
			cur = filepath.Join(cur, seg)
			breadcrumbs = append(breadcrumbs, FolderBreadcrumb{Name: seg, Path: cur})
		}
	}
	return targetDir, breadcrumbs
}

func collectFolderChildren(
	roots []string,
	targetDir string,
	allTracks []LibraryTrackRow,
	trackAlbumKeys []string,
	albumMap map[string]*LibraryAlbumRow,
) (map[string]*LibraryFolderRow, map[string]bool) {
	if targetDir == "" {
		return collectRootFolders(roots, allTracks, trackAlbumKeys, albumMap), make(map[string]bool)
	}
	childMap := make(map[string]*LibraryFolderRow)
	childAlbums := make(map[string]map[string]bool)
	directAlbumKeys := make(map[string]bool)

	for idx, tr := range allTracks {
		if tr.Path == "" {
			continue
		}
		trDir := tagger.AlbumGroupDir(tr.Path)
		if !pathIsWithinRoot(trDir, targetDir) {
			continue
		}
		ak := trackAlbumKeys[idx]
		if trDir == targetDir {
			if ak != "" {
				directAlbumKeys[ak] = true
			}
			continue
		}
		childName := firstChildDirName(targetDir, trDir)
		if childName == "" {
			continue
		}
		childPath := filepath.Join(targetDir, childName)
		f, ok := childMap[childPath]
		if !ok {
			f = &LibraryFolderRow{Name: childName, Path: childPath}
			childMap[childPath] = f
			childAlbums[childPath] = make(map[string]bool)
		}
		recordFolderTrack(f, childAlbums[childPath], ak, albumMap)
	}
	return childMap, directAlbumKeys
}

func collectRootFolders(
	roots []string,
	allTracks []LibraryTrackRow,
	trackAlbumKeys []string,
	albumMap map[string]*LibraryAlbumRow,
) map[string]*LibraryFolderRow {
	childMap := make(map[string]*LibraryFolderRow, len(roots))
	childAlbums := make(map[string]map[string]bool, len(roots))
	for _, r := range roots {
		name := filepath.Base(r)
		if name == "." || name == string(filepath.Separator) || name == "" {
			name = r
		}
		childMap[r] = &LibraryFolderRow{Name: name, Path: r}
		childAlbums[r] = make(map[string]bool)
	}
	for idx, tr := range allTracks {
		if tr.Path == "" {
			continue
		}
		trDir := tagger.AlbumGroupDir(tr.Path)
		for _, r := range roots {
			if pathIsWithinRoot(trDir, r) {
				recordFolderTrack(childMap[r], childAlbums[r], trackAlbumKeys[idx], albumMap)
			}
		}
	}
	return childMap
}

func firstChildDirName(targetDir, trDir string) string {
	rel, err := filepath.Rel(targetDir, trDir)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	parts := strings.SplitN(rel, string(filepath.Separator), 2)
	if parts[0] == "" || parts[0] == "." {
		return ""
	}
	return parts[0]
}

func recordFolderTrack(f *LibraryFolderRow, seenAlbums map[string]bool, albumKey string, albumMap map[string]*LibraryAlbumRow) {
	f.TrackCount++
	if albumKey == "" {
		return
	}
	seenAlbums[albumKey] = true
	f.AlbumCount = len(seenAlbums)
	if f.SampleCoverURL == "" {
		if alb := albumMap[albumKey]; alb != nil {
			f.SampleCoverURL = alb.CoverURL
		}
	}
}
