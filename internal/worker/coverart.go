// Package worker implements background acquisition, tagging, and maintenance pipelines.
package worker

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/coverart"
	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/httpclient"
	"github.com/bnbvxcxz/music-daemon/internal/mb"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

const defaultCoverArtBaseURL = "https://coverartarchive.org"

func (w *Worker) coverHTTPClient() *http.Client {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.coverHTTP == nil {
		w.coverHTTP = httpclient.NewClient(10 * time.Second)
	}
	return w.coverHTTP
}

func (w *Worker) buildPrimaryCoverCandidates(baseURL string, rel domain.Release) ([]string, map[string]bool) {
	var candidates []string
	seenRel := make(map[string]bool)
	if normRel := domain.NormalizeMBID(rel.MBID); domain.IsValidMBID(normRel) {
		seenRel[normRel] = true
		candidates = append(candidates, fmt.Sprintf("%s/release/%s/front", baseURL, normRel))
	}
	if domain.IsValidMBID(rel.ReleaseGroupMBID) {
		candidates = append(candidates, fmt.Sprintf("%s/release-group/%s/front", baseURL, domain.NormalizeMBID(rel.ReleaseGroupMBID)))
	}
	return candidates, seenRel
}

func (w *Worker) buildFallbackCoverCandidates(ctx context.Context, baseURL string, rel domain.Release, seenRel map[string]bool) []string {
	lister, ok := w.mb.(ReleaseGroupLister)
	if !ok || lister == nil || !domain.IsValidMBID(rel.ReleaseGroupMBID) {
		return nil
	}
	rgCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	rels, err := w.cachedGetReleaseGroupReleases(rgCtx, lister, rel.ReleaseGroupMBID, releaseGroupCacheTTL)
	cancel()
	if err != nil {
		return nil
	}
	var candidates []string
	added := 0
	for _, r := range mb.SortReleasesForCoverArt(rels) {
		id := domain.NormalizeMBID(r.MBID)
		if !domain.IsValidMBID(id) || seenRel[id] {
			continue
		}
		seenRel[id] = true
		candidates = append(candidates, fmt.Sprintf("%s/release/%s/front", baseURL, id))
		added++
		if added >= 5 {
			break
		}
	}
	return candidates
}

func isFatalCoverHTTPErr(err error) bool {
	var co *httpclient.CircuitOpenError
	if errors.As(err, &co) {
		return true
	}
	var se *httpclient.HTTPStatusError
	return errors.As(err, &se) && (se.IsForbidden() || se.IsRateLimited() || se.StatusCode >= 500)
}

func isNotFoundCoverErr(err error) bool {
	var se *httpclient.HTTPStatusError
	return errors.As(err, &se) && se.StatusCode == http.StatusNotFound
}

func tryFetchCoverEndpoints(ctx context.Context, hc *http.Client, budget httpclient.ProviderBudget, endpoints []string) ([]byte, string, bool, error) {
	var lastErr error
	allNotFound := true
	for _, endpoint := range endpoints {
		body, err := httpclient.DoBytes(ctx, hc, httpclient.JSONRequest{
			URL:      endpoint,
			MaxBytes: 10 << 20,
			Budget:   budget,
			Provider: "caa",
			Spacing:  500 * time.Millisecond,
		})
		if err != nil {
			lastErr = err
			if isFatalCoverHTTPErr(err) {
				return nil, "", false, lastErr
			}
			if !isNotFoundCoverErr(err) {
				allNotFound = false
			}
			continue
		}
		if len(body) == 0 {
			lastErr = fmt.Errorf("cover art %s returned empty body", endpoint)
			allNotFound = false
			continue
		}
		ext := coverart.DetectImageExt(body, http.DetectContentType(body))
		return body, ext, false, nil
	}
	return nil, "", allNotFound, lastErr
}

func (w *Worker) readDiskCachedCover(rel domain.Release) ([]byte, string, bool) {
	_, stagingRoot, _ := w.dirs()
	cacheDir := coverart.DiskCacheDir(stagingRoot)
	if cacheDir == "" {
		return nil, "", false
	}
	for _, id := range []string{domain.NormalizeMBID(rel.MBID), domain.NormalizeMBID(rel.ReleaseGroupMBID)} {
		if !domain.IsValidMBID(id) {
			continue
		}
		if lp, ext := coverart.ReadDiskCachedCover(cacheDir, "cover-"+id); lp != "" {
			if raw, err := os.ReadFile(lp); err == nil && len(raw) > 0 {
				return raw, coverart.DetectImageExt(raw, ext), true
			}
		}
	}
	return nil, "", false
}

func (w *Worker) writeDiskCachedCover(ctx context.Context, rel domain.Release, raw []byte, ext string) {
	if len(raw) == 0 {
		return
	}
	_, stagingRoot, _ := w.dirs()
	cacheDir := coverart.DiskCacheDir(stagingRoot)
	if cacheDir == "" {
		return
	}
	id := domain.NormalizeMBID(rel.MBID)
	if !domain.IsValidMBID(id) {
		id = domain.NormalizeMBID(rel.ReleaseGroupMBID)
	}
	if !domain.IsValidMBID(id) {
		return
	}
	dst := filepath.Join(cacheDir, "cover-"+id+coverart.CoverCacheExt(ext))
	if w.guard != nil {
		if ro, err := w.guard.IsReadOnlyPath(dst); err != nil || ro {
			return
		}
	}
	_ = tagger.AtomicWriteFile(ctx, dst, raw, 0o644, nil)
}

func (w *Worker) fetchCoverArt(ctx context.Context, rel domain.Release) ([]byte, string, error) {
	if w.coverFetcher != nil {
		return w.coverFetcher.FetchCoverArt(ctx, rel)
	}
	if raw, ext, ok := w.readDiskCachedCover(rel); ok {
		return raw, ext, nil
	}
	baseURL := strings.TrimRight(domain.FirstNonEmpty(w.cfg.CoverArtBaseURL, defaultCoverArtBaseURL), "/")
	hc := w.coverHTTPClient()
	var budget httpclient.ProviderBudget
	if w.st.HasDB() {
		budget = w.st.ProviderBudget()
	}

	primary, seenRel := w.buildPrimaryCoverCandidates(baseURL, rel)
	if len(primary) == 0 {
		return nil, "", fmt.Errorf("no valid release or release-group mbid for cover art")
	}

	body, ext, allNotFound, lastErr := tryFetchCoverEndpoints(ctx, hc, budget, primary)
	if len(body) > 0 {
		w.writeDiskCachedCover(ctx, rel, body, ext)
		return body, ext, nil
	}
	if !allNotFound {
		return nil, "", lastErr
	}
	fallbacks := w.buildFallbackCoverCandidates(ctx, baseURL, rel, seenRel)
	if len(fallbacks) == 0 {
		return nil, "", lastErr
	}
	body, ext, _, fbErr := tryFetchCoverEndpoints(ctx, hc, budget, fallbacks)
	if len(body) > 0 {
		w.writeDiskCachedCover(ctx, rel, body, ext)
		return body, ext, nil
	}
	if fbErr != nil {
		return nil, "", fbErr
	}
	return nil, "", lastErr
}

func (w *Worker) ensureAlbumCoverBytes(ctx context.Context, rel domain.Release, albumDir string) ([]byte, string) {
	if _, existing, rErr := readExistingAlbumCover(albumDir, w.guard); rErr == nil && len(existing) > 0 {
		return existing, coverart.DetectImageExt(existing, ".jpg")
	}
	fetched, ext, fErr := w.fetchCoverArt(ctx, rel)
	if fErr != nil || len(fetched) == 0 {
		if fErr != nil {
			var se *httpclient.HTTPStatusError
			if errors.As(fErr, &se) && se.StatusCode == http.StatusNotFound {
				domain.Debugf("coverart: not found for %s (%s)", rel.MBID, se.Error())
			} else {
				log.Printf("WARN cover art fetch failed for %s: %v", rel.MBID, fErr)
			}
		}
		return nil, ""
	}
	if ext == "" {
		ext = ".jpg"
	}
	coverPath, err := w.guard.AssertWritablePath(filepath.Join(albumDir, "cover"+ext))
	if err != nil {
		return nil, ""
	}
	if wErr := tagger.AtomicWriteFile(ctx, coverPath, fetched, 0o644, w.guard); wErr != nil {
		log.Printf("WARN write cover%s %s: %v", ext, coverPath, wErr)
	}
	return fetched, ext
}

func (w *Worker) applyLoosieCoverArt(ctx context.Context, rel domain.Release, trackPath string, hyg HygieneConfig) {
	var coverData []byte
	var ext string
	if existingPath, existingExt := tagger.FindLoosieSidecarCover(trackPath); existingPath != "" {
		if info, err := os.Stat(existingPath); err == nil && info.Size() > 0 {
			if data, rErr := os.ReadFile(existingPath); rErr == nil && len(data) > 0 {
				coverData = data
				ext = domain.FirstNonEmpty(existingExt, coverart.DetectImageExt(data, ".jpg"))
			}
		}
	}
	if len(coverData) == 0 {
		var fErr error
		coverData, ext, fErr = w.fetchCoverArt(ctx, rel)
		if fErr != nil || len(coverData) == 0 {
			return
		}
		if ext == "" {
			ext = ".jpg"
		}
		sidecarPath := tagger.LoosieSidecarCoverPath(trackPath, ext)
		if _, err := os.Stat(sidecarPath); os.IsNotExist(err) {
			if wErr := tagger.AtomicWriteFile(ctx, sidecarPath, coverData, 0o644, w.guard); wErr != nil {
				log.Printf("WARN write loosie cover %s: %v", sidecarPath, wErr)
			}
		}
	}
	if !hyg.EmbedCoverArt || w.tagger == nil {
		return
	}
	cw, ok := w.tagger.Backend().(tagger.CoverArtWriter)
	if !ok {
		return
	}
	if resolved, gErr := w.guard.AssertWritablePath(trackPath); gErr == nil {
		if eErr := cw.WriteCoverArt(ctx, resolved, coverData, ext); eErr == nil && w.st != nil && w.st.HasDB() {
			if info, sErr := os.Stat(resolved); sErr == nil {
				_ = w.st.Tracks().UpdateTrackFileSnapshot(ctx, resolved, info.Size(), info.ModTime().UnixNano())
			}
		}
	}
}

func (w *Worker) applyReleaseCoverArt(ctx context.Context, rel domain.Release, importedPaths []string, hyg HygieneConfig) {
	if !hyg.FetchCoverArt || len(importedPaths) == 0 {
		return
	}
	albumDir := commonAlbumDir(importedPaths, w.guard)
	if albumDir == "" {
		return
	}
	unlockAlbum := w.lockAlbumDir(albumDir)
	defer unlockAlbum()

	if len(importedPaths) == 1 && tagger.IsLoosiePath(importedPaths[0]) {
		w.applyLoosieCoverArt(ctx, rel, importedPaths[0], hyg)
		return
	}

	coverData, ext := w.ensureAlbumCoverBytes(ctx, rel, albumDir)

	if !hyg.EmbedCoverArt || len(coverData) == 0 || w.tagger == nil {
		return
	}
	_ = ext
	cw, ok := w.tagger.Backend().(tagger.CoverArtWriter)
	if !ok {
		return
	}
	ffprobeBin := "ffprobe"
	if fb, isFF := w.tagger.Backend().(*FFmpegTagBackend); isFF && fb.FFprobeBin != "" {
		ffprobeBin = fb.FFprobeBin
	}
	for _, p := range importedPaths {
		resolved, gErr := w.guard.AssertWritablePath(p)
		if gErr != nil {
			continue
		}
		if hasEmbeddedCover(ctx, ffprobeBin, resolved) {
			continue
		}
		if eErr := cw.WriteCoverArt(ctx, resolved, coverData, ext); eErr != nil {
			log.Printf("WARN embed cover art into %s: %v", resolved, eErr)
		} else if w.st != nil && w.st.HasDB() {
			if info, sErr := os.Stat(resolved); sErr == nil {
				_ = w.st.Tracks().UpdateTrackFileSnapshot(ctx, resolved, info.Size(), info.ModTime().UnixNano())
			}
		}
	}
}

func readExistingAlbumCover(albumDir string, guard *tagger.PathGuard) (string, []byte, error) {
	for _, name := range []string{"cover.jpg", "cover.jpeg", "cover.png", "cover.webp"} {
		p := filepath.Join(albumDir, name)
		if guard != nil {
			rp, err := guard.AssertWritablePath(p)
			if err != nil {
				continue
			}
			p = rp
		}
		if data, err := os.ReadFile(p); err == nil && len(data) > 0 {
			return p, data, nil
		}
	}
	return "", nil, os.ErrNotExist
}

func commonAlbumDir(paths []string, guard *tagger.PathGuard) string {
	if len(paths) == 0 {
		return ""
	}
	dir := filepath.Dir(filepath.Clean(paths[0]))
	for _, p := range paths[1:] {
		cur := filepath.Dir(filepath.Clean(p))
		for cur != dir {
			switch {
			case len(cur) > len(dir):
				cur = filepath.Dir(cur)
			case len(dir) > len(cur):
				dir = filepath.Dir(dir)
			default:
				cur = filepath.Dir(cur)
				dir = filepath.Dir(dir)
			}
		}
	}
	if dir == "" || dir == "." || dir == string(filepath.Separator) {
		return ""
	}
	if guard != nil {
		wRoots, rRoots := guard.Roots()
		cleanDir := filepath.Clean(dir)
		for _, r := range append(wRoots, rRoots...) {
			if strings.TrimSpace(r) == "" {
				continue
			}
			cleanRoot := filepath.Clean(r)
			if evalRoot, err := filepath.EvalSymlinks(cleanRoot); err == nil {
				cleanRoot = filepath.Clean(evalRoot)
			}
			cleanTarget := cleanDir
			if evalDir, err := filepath.EvalSymlinks(cleanDir); err == nil {
				cleanTarget = filepath.Clean(evalDir)
			}
			if cleanTarget == cleanRoot || cleanDir == filepath.Clean(r) {
				return ""
			}
		}
	}
	return dir
}

func hasEmbeddedCover(ctx context.Context, ffprobeBin, path string) bool {
	if has, ok := tagger.HasEmbeddedCoverFast(path); ok {
		return has
	}
	if ffprobeBin == "" {
		ffprobeBin = "ffprobe"
	}
	callCtx, cancel := context.WithTimeout(ctx, ffprobeCallTimeout)
	defer cancel()
	out, err := exec.CommandContext(callCtx, ffprobeBin,
		"-v", "quiet",
		"-select_streams", "v",
		"-show_entries", "stream=codec_type",
		"-of", "csv=p=0",
		"--",
		path,
	).Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) != ""
}

// ensure tagger import is referenced cleanly
var _ = (*tagger.PathGuard)(nil)
