package app

import (
	"context"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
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
	reqFolder := strings.TrimSpace(q.FolderPath)
	if reqFolder != "" {
		reqFolder = filepath.Clean(reqFolder)
	}
	targetDir, breadcrumbs := resolveFolderTargetAndBreadcrumbs(roots, reqFolder)
	view.Query.FolderPath = targetDir
	view.FolderBreadcrumbs = breadcrumbs

	childMap, directAlbumKeys := collectFolderChildren(roots, targetDir, allTracks, trackAlbumKeys, albumMap)
	folders := make([]LibraryFolderRow, 0, len(childMap))
	for _, f := range childMap {
		if matchesQueryFold(q.Query, f.Name) {
			f.SampleCoverURL = "" // Keep Folders view lightweight without cover art.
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

func (b *StoreBackend) populateLibraryFoldersSQL(ctx, qCtx context.Context, q LibraryQuery, view *LibraryView) error {
	roots := b.collectLibraryFolderRoots(ctx, nil)
	reqFolder := strings.TrimSpace(q.FolderPath)
	if reqFolder != "" {
		reqFolder = filepath.Clean(reqFolder)
	}
	targetDir, _ := resolveFolderTargetAndBreadcrumbs(roots, reqFolder)
	dirs, err := b.st.Tracks().ListFolderDirCounts(qCtx, targetDir)
	if err != nil {
		return err
	}
	b.PopulateLibraryFoldersFromDirCounts(ctx, view, q, dirs)
	return nil
}

// PopulateLibraryFoldersFromDirCounts derives the folder tree and direct albums from grouped DB directory counts.
func (b *StoreBackend) PopulateLibraryFoldersFromDirCounts(ctx context.Context, view *LibraryView, q LibraryQuery, dirs []store.FolderDirCount) {
	roots := b.collectLibraryFolderRoots(ctx, nil)
	if len(roots) == 0 {
		for _, d := range dirs {
			if d.Dir != "" {
				roots = append(roots, filepath.Clean(d.Dir))
				break
			}
		}
	}
	reqFolder := strings.TrimSpace(q.FolderPath)
	if reqFolder != "" {
		reqFolder = filepath.Clean(reqFolder)
	}
	targetDir, breadcrumbs := resolveFolderTargetAndBreadcrumbs(roots, reqFolder)
	view.Query.FolderPath = targetDir
	view.FolderBreadcrumbs = breadcrumbs

	var childMap map[string]*LibraryFolderRow
	var directAlbums []LibraryAlbumRow
	if targetDir == "" {
		childMap = collectRootFoldersFromDirCounts(roots, dirs)
	} else {
		childMap, directAlbums = collectNestedFoldersFromDirCounts(targetDir, q.Query, dirs)
	}

	folders := make([]LibraryFolderRow, 0, len(childMap))
	for _, f := range childMap {
		if matchesQueryFold(q.Query, f.Name) {
			folders = append(folders, *f)
		}
	}
	sort.Slice(folders, func(i, j int) bool {
		return cmpFold(folders[i].Name, folders[j].Name) < 0
	})
	if len(folders) > 0 {
		folders, view.Pagination = PaginateSlice(folders, q.Page, q.Limit, 100)
	}
	view.Folders = folders

	SortLibraryAlbums(directAlbums, q.Sort, q.Dir)
	if len(directAlbums) > 0 && len(folders) == 0 {
		directAlbums, view.Pagination = PaginateSlice(directAlbums, q.Page, q.Limit, 100)
	}
	view.Albums = directAlbums
}

func collectRootFoldersFromDirCounts(roots []string, dirs []store.FolderDirCount) map[string]*LibraryFolderRow {
	childMap := make(map[string]*LibraryFolderRow, len(roots))
	for _, r := range roots {
		name := filepath.Base(r)
		if name == "." || name == string(filepath.Separator) || name == "" {
			name = r
		}
		childMap[r] = &LibraryFolderRow{Name: name, Path: r}
	}
	for _, d := range dirs {
		cleanDir := filepath.Clean(d.Dir)
		for _, r := range roots {
			if pathIsWithinRoot(cleanDir, r) {
				f := childMap[r]
				f.TrackCount += d.TrackCount
				f.AlbumCount++
			}
		}
	}
	return childMap
}

func collectNestedFoldersFromDirCounts(targetDir, query string, dirs []store.FolderDirCount) (map[string]*LibraryFolderRow, []LibraryAlbumRow) {
	childMap := make(map[string]*LibraryFolderRow)
	var directAlbums []LibraryAlbumRow
	for _, d := range dirs {
		cleanDir := filepath.Clean(d.Dir)
		if !pathIsWithinRoot(cleanDir, targetDir) {
			continue
		}
		if cleanDir == targetDir {
			title := domain.FirstNonEmpty(d.SampleAlbum, filepath.Base(cleanDir))
			artist := domain.FirstNonEmpty(d.SampleArtist, "Unknown Artist")
			if matchesQueryFold(query, title, artist) {
				directAlbums = append(directAlbums, LibraryAlbumRow{
					FirstTrackID: d.FirstTrackID,
					DetailURL:    "/albums/local/" + strconv.FormatInt(d.FirstTrackID, 10),
					AlbumArtist:  artist,
					Title:        title,
					TrackCount:   d.TrackCount,
				})
			}
			continue
		}
		childName := firstChildDirName(targetDir, cleanDir)
		if childName == "" {
			continue
		}
		childPath := filepath.Join(targetDir, childName)
		f, ok := childMap[childPath]
		if !ok {
			f = &LibraryFolderRow{Name: childName, Path: childPath}
			childMap[childPath] = f
		}
		f.TrackCount += d.TrackCount
		f.AlbumCount++
	}
	return childMap, directAlbums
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
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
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
