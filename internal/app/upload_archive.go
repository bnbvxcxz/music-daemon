package app

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// StartUploadExtract runs RunUploadExtract asynchronously under StoreBackend's tracked lifecycle.
func (b *StoreBackend) StartUploadExtract(id string) {
	b.goTracked(context.Background(), func(ctx context.Context) {
		domain.RunSafe("upload extract", func() { b.runUploadExtract(ctx, id) })
	})
}

// RunUploadExtract implements RunUploadExtract.
func (b *StoreBackend) RunUploadExtract(id string) {
	b.runUploadExtract(b.bgCtxOr(context.Background()), id)
}

func (b *StoreBackend) runUploadExtract(parent context.Context, id string) {
	ctx, cancel := context.WithTimeout(b.bgCtxOr(parent), 10*time.Minute)
	unreg := b.registerUploadCancel(id, cancel)
	defer unreg()
	defer cancel()

	sessDir := filepath.Join(b.UploadRoot(ctx), id)
	rawDir := filepath.Join(sessDir, "raw")
	extDir := filepath.Join(sessDir, "extracted")
	_ = os.MkdirAll(extDir, 0o755)

	b.UpdateUploadSessionProgress(ctx, id, "extracting", "Extracting archive...", 0, 0)
	// Extract any archives found in rawDir.
	if extractErr := extractUploadArchives(rawDir, extDir); extractErr != nil {
		b.handleUploadExtractErr(ctx, id, extractErr)
		return
	}

	// Collect all audio files from rawDir and extDir first so progress reports exact counts.
	type audioCandidate struct {
		path string
		root string
		rel  string
	}
	var candidates []audioCandidate
	for _, root := range []string{rawDir, extDir} {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr == nil && d != nil {
				if d.IsDir() {
					if d.Name() == "__MACOSX" {
						return filepath.SkipDir
					}
					return nil
				}
				if !strings.HasPrefix(d.Name(), ".") && matcher.IsAudioFile(p) {
					rel, _ := filepath.Rel(root, p)
					candidates = append(candidates, audioCandidate{path: p, root: root, rel: filepath.ToSlash(rel)})
				}
			}
			return nil
		})
	}
	tracks := make([]UploadTrackPreview, 0, len(candidates))
	totalCand := len(candidates)
	for i, c := range candidates {
		if totalCand <= 50 || i == 0 || (i+1)%5 == 0 || i+1 == totalCand {
			b.UpdateUploadSessionProgress(ctx, id, "extracting", fmt.Sprintf("Probing tags (%d/%d)...", i+1, totalCand), 0, totalCand)
		}
		tracks = append(tracks, b.InspectUploadedAudio(ctx, c.path, c.root, c.rel))
	}
	sort.Slice(tracks, func(i, j int) bool {
		if tracks[i].Disc != tracks[j].Disc {
			return tracks[i].Disc < tracks[j].Disc
		}
		if tracks[i].Track != tracks[j].Track {
			return tracks[i].Track < tracks[j].Track
		}
		return tracks[i].RelPath < tracks[j].RelPath
	})

	unlock := LockUploadSession(id)
	if sess, err := b.LoadUploadSession(ctx, id); err == nil {
		sess.Tracks = tracks
		sess.TotalTracks = len(tracks)
		if len(tracks) == 0 {
			log.Printf("ERROR upload[%s] stage=probe: no supported audio files found", id)
			sess.Status = "error"
			sess.Message = "Probe failed"
			sess.Error = "No supported audio files (.flac, .mp3, .opus, .ogg, .m4a, .wav) found."
		} else {
			sess.AlbumGroups = GroupUploadTracksByAlbum(tracks)
			sess.Status = "ready"
			sess.Message = fmt.Sprintf("Uploaded — ready for review (%d track(s) across %d album(s))", len(tracks), len(sess.AlbumGroups))
			log.Printf("upload[%s] stage=ready: %s", id, sess.Message)
		}
		_ = b.SaveUploadSession(ctx, sess)
	}
	unlock()
}

// InspectUploadedAudio inspects an uploaded audio file and builds an UploadTrackPreview.
func (b *StoreBackend) InspectUploadedAudio(ctx context.Context, fullPath, _, rel string) UploadTrackPreview {
	var tags tagger.AudioTags
	if b.tagBackend != nil {
		tags, _ = b.tagBackend.ReadTags(ctx, fullPath)
	}
	title := strings.TrimSpace(tags.Title)
	artist := strings.TrimSpace(tags.Artist)
	album := strings.TrimSpace(tags.Album)
	albumArtist := strings.TrimSpace(tags.AlbumArtist)
	trkNum := tags.TrackNumber
	pTrk, pArt, pTit := tagger.ParseAudioFilename(filepath.Base(fullPath))
	pRelArt, pRelAlb, pRelYr, pRelDisc := inferMetadataFromUploadRelPath(rel)
	if trkNum <= 0 && pTrk > 0 {
		trkNum = pTrk
	}
	if title == "" {
		if pTit != "" {
			title = pTit
		} else {
			title = strings.TrimSuffix(filepath.Base(fullPath), filepath.Ext(fullPath))
		}
	}
	if artist == "" && pArt != "" {
		artist = pArt
	}
	if artist == "" && pRelArt != "" {
		artist = pRelArt
	}
	if artist == "" {
		artist = albumArtist
	}
	if albumArtist == "" {
		albumArtist = pRelArt
	}
	if albumArtist == "" {
		albumArtist = artist
	}
	if album == "" {
		if pRelAlb != "" {
			album = pRelAlb
		} else {
			album = "Uploaded Album"
		}
	}
	if artist == "" {
		artist = "Unknown Artist"
	}
	if albumArtist == "" {
		albumArtist = artist
	}
	disc := max(1, tags.DiscNumber)
	if tags.DiscNumber <= 0 && pRelDisc > 0 {
		disc = pRelDisc
	}
	yr := tags.Year
	if yr == 0 && len(tags.Date) >= 4 {
		_, _ = fmt.Sscanf(tags.Date[:4], "%d", &yr)
	}
	if yr == 0 && pRelYr > 0 {
		yr = pRelYr
	}
	qual := string(judge.ClassifyAdvertisedQuality(fullPath, tags.BitrateKbps, tags.BitDepth, tags.SampleRate))
	return UploadTrackPreview{
		RelPath:          rel,
		Title:            title,
		Artist:           artist,
		Album:            album,
		AlbumArtist:      albumArtist,
		Disc:             disc,
		Track:            trkNum,
		Year:             yr,
		Genres:           strings.Join(tags.Genres, "; "),
		DurationMS:       tags.DurationMS,
		Quality:          qual,
		ReleaseMBID:      domain.NormalizeMBID(tags.ReleaseMBID),
		RecordingMBID:    domain.NormalizeMBID(tags.RecordingMBID),
		ReleaseGroupMBID: domain.NormalizeMBID(tags.ReleaseGroupMBID),
		ReleaseTrackMBID: domain.NormalizeMBID(tags.ReleaseTrackMBID),
		ArtistMBIDs:      normalizeMBIDSlice(tags.ArtistMBIDs),
		AlbumArtistMBIDs: normalizeMBIDSlice(tags.AlbumArtistMBIDs),
		FullPath:         fullPath,
		BitrateKbps:      tags.BitrateKbps,
		BitDepth:         tags.BitDepth,
		SampleRate:       tags.SampleRate,
	}
}

func normalizeMBIDSlice(vals []string) []string {
	var out []string
	for _, raw := range vals {
		if norm := domain.NormalizeMBID(raw); domain.IsValidMBID(norm) {
			out = append(out, norm)
		}
	}
	return out
}

type archiveBudget struct {
	remainingBytes   int64
	remainingEntries int
}

func newDefaultArchiveBudget() *archiveBudget {
	return &archiveBudget{
		remainingBytes:   4 << 30,
		remainingEntries: 2000,
	}
}

func extractZipSafe(zipPath, dstDir string) error {
	return extractZipSafeWithBudget(zipPath, dstDir, newDefaultArchiveBudget())
}

func extractZipSafeWithBudget(zipPath, dstDir string, budget *archiveBudget) error {
	if budget == nil {
		budget = newDefaultArchiveBudget()
	}
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open zip: %w", err)
	}
	defer r.Close()
	cleanDst := filepath.Clean(dstDir) + string(os.PathSeparator)
	for _, f := range r.File {
		budget.remainingEntries--
		if budget.remainingEntries < 0 {
			return fmt.Errorf("archive exceeds max entry count")
		}
		if f.Mode()&os.ModeSymlink != 0 {
			continue
		}
		target := filepath.Join(dstDir, filepath.FromSlash(f.Name))
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), cleanDst) && filepath.Clean(target) != filepath.Clean(dstDir) {
			return fmt.Errorf("illegal zip entry path: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			_ = os.MkdirAll(target, 0o755)
			continue
		}
		if budget.remainingBytes <= 0 || f.UncompressedSize64 > uint64(budget.remainingBytes) {
			return fmt.Errorf("archive exceeds max extracted size")
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("mkdir zip target: %w", err)
		}
		rc, err := f.Open()
		if err != nil {
			return fmt.Errorf("open zip entry: %w", err)
		}
		out, err := os.Create(target)
		if err != nil {
			_ = rc.Close()
			return fmt.Errorf("create extracted file: %w", err)
		}
		n, err := io.Copy(out, io.LimitReader(rc, budget.remainingBytes+1))
		closeErr := out.Close()
		_ = rc.Close()
		if err != nil {
			logRemoveErr("upload zip remove", target, os.Remove(target))
			return fmt.Errorf("extract zip entry: %w", err)
		}
		if closeErr != nil {
			logRemoveErr("upload zip remove", target, os.Remove(target))
			return fmt.Errorf("close zip entry: %w", closeErr)
		}
		if n > budget.remainingBytes {
			logRemoveErr("upload zip remove", target, os.Remove(target))
			return fmt.Errorf("archive exceeds max extracted size")
		}
		budget.remainingBytes -= n
	}
	return nil
}

// ExtractTarSafe safely extracts a tar or tar.gz archive into dstDir.
func ExtractTarSafe(tarPath, dstDir string, gz bool) error {
	return ExtractTarSafeWithBudget(tarPath, dstDir, gz, newDefaultArchiveBudget())
}

// ExtractTarSafeWithBudget safely extracts a tar or tar.gz archive into dstDir under a shared byte/entry budget.
func ExtractTarSafeWithBudget(tarPath, dstDir string, gz bool, budget *archiveBudget) error {
	if budget == nil {
		budget = newDefaultArchiveBudget()
	}
	f, err := os.Open(tarPath)
	if err != nil {
		return fmt.Errorf("open tar archive: %w", err)
	}
	defer f.Close()
	var rd io.Reader = f
	if gz {
		gr, err := gzip.NewReader(f)
		if err != nil {
			return fmt.Errorf("open gzip reader: %w", err)
		}
		defer gr.Close()
		rd = io.LimitReader(gr, budget.remainingBytes+1)
	}
	tr := tar.NewReader(rd)
	cleanDst := filepath.Clean(dstDir) + string(os.PathSeparator)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar header: %w", err)
		}
		budget.remainingEntries--
		if budget.remainingEntries < 0 {
			return fmt.Errorf("archive exceeds max entry count")
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink {
			continue
		}
		target := filepath.Join(dstDir, filepath.FromSlash(hdr.Name))
		if !strings.HasPrefix(filepath.Clean(target)+string(os.PathSeparator), cleanDst) && filepath.Clean(target) != filepath.Clean(dstDir) {
			return fmt.Errorf("illegal tar entry path: %s", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			_ = os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			n, err := extractTarRegEntry(tr, target, budget.remainingBytes)
			if err != nil {
				return err
			}
			budget.remainingBytes -= n
		}
	}
	return nil
}

func extractTarRegEntry(tr *tar.Reader, target string, remaining int64) (int64, error) {
	if remaining <= 0 {
		return 0, fmt.Errorf("archive exceeds max extracted size")
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return 0, fmt.Errorf("mkdir tar target: %w", err)
	}
	out, err := os.Create(target)
	if err != nil {
		return 0, fmt.Errorf("create extracted tar file: %w", err)
	}
	n, err := io.Copy(out, io.LimitReader(tr, remaining+1))
	closeErr := out.Close()
	if err != nil {
		logRemoveErr("upload tar remove", target, os.Remove(target))
		return 0, fmt.Errorf("extract tar entry: %w", err)
	}
	if closeErr != nil {
		logRemoveErr("upload tar remove", target, os.Remove(target))
		return 0, fmt.Errorf("close tar entry: %w", closeErr)
	}
	if n > remaining {
		logRemoveErr("upload tar remove", target, os.Remove(target))
		return 0, fmt.Errorf("archive exceeds max extracted size")
	}
	return n, nil
}

func logRemoveErr(op, path string, err error) {
	if err != nil && !os.IsNotExist(err) {
		domain.Debugf("%s %s: %v", op, path, err)
	}
}

func (b *StoreBackend) handleUploadExtractErr(ctx context.Context, id string, extractErr error) {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		log.Printf("ERROR upload[%s] stage=extract: timed out: %v", id, extractErr)
		saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer saveCancel()
		unlock := LockUploadSession(id)
		if sess, err := b.LoadUploadSession(saveCtx, id); err == nil {
			sess.Status = "error"
			sess.Message = "Extract timed out"
			sess.Error = "Extract timed out: please split large archives and retry"
			_ = b.SaveUploadSession(saveCtx, sess)
		}
		unlock()
		return
	}
	if ctx.Err() != nil {
		return
	}
	log.Printf("ERROR upload[%s] stage=extract: %v", id, extractErr)
	unlock := LockUploadSession(id)
	if sess, err := b.LoadUploadSession(ctx, id); err == nil {
		sess.Status = "error"
		sess.Message = "Extract failed"
		sess.Error = fmt.Sprintf("Extract failed: %v", extractErr)
		_ = b.SaveUploadSession(ctx, sess)
	}
	unlock()
}

func extractUploadArchives(rawDir, extDir string) error {
	budget := newDefaultArchiveBudget()
	var errs []error
	_ = filepath.WalkDir(rawDir, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr == nil && d != nil {
			return visitUploadArchiveEntry(p, d, extDir, budget, &errs)
		}
		return nil
	})
	return errors.Join(errs...)
}

func visitUploadArchiveEntry(p string, d os.DirEntry, extDir string, budget *archiveBudget, errs *[]error) error {
	if d.IsDir() {
		if d.Name() == "__MACOSX" {
			return filepath.SkipDir
		}
		return nil
	}
	if strings.HasPrefix(d.Name(), ".") {
		return nil
	}
	if e := extractSingleUploadArchive(p, extDir, budget); e != nil {
		*errs = append(*errs, e)
	}
	return nil
}

func extractSingleUploadArchive(p, extDir string, budget *archiveBudget) error {
	low := strings.ToLower(p)
	switch {
	case strings.HasSuffix(low, ".zip"):
		return extractZipSafeWithBudget(p, extDir, budget)
	case strings.HasSuffix(low, ".tar.gz") || strings.HasSuffix(low, ".tgz"):
		return ExtractTarSafeWithBudget(p, extDir, true, budget)
	case strings.HasSuffix(low, ".tar"):
		return ExtractTarSafeWithBudget(p, extDir, false, budget)
	case strings.HasSuffix(low, ".rar") || strings.HasSuffix(low, ".7z"):
		return fmt.Errorf("unsupported archive %s: .rar and .7z are not supported directly; please extract locally or re-pack as .zip, .tar, or .tar.gz", filepath.Base(p))
	default:
		return nil
	}
}

var (
	reUploadDiscFolder = regexp.MustCompile(`(?i)^(?:disc|cd|disk)[\s._-]*(\d{1,2})$`)
	reUploadYearToken  = regexp.MustCompile(`(?:^|[\s._-])[\(\[]?((?:19|20)\d{2})[\)\]]?(?:$|[\s._-])`)
)

func inferMetadataFromUploadRelPath(rel string) (artist, album string, year, disc int) {
	dir := filepath.ToSlash(filepath.Dir(filepath.ToSlash(strings.TrimSpace(rel))))
	if dir == "" || dir == "." {
		return "", "", 0, 0
	}
	var segs []string
	for _, seg := range strings.Split(dir, "/") {
		seg = strings.TrimSpace(seg)
		if seg == "" || seg == "." || seg == "raw" || seg == "extracted" {
			continue
		}
		segs = append(segs, seg)
	}
	if len(segs) == 0 {
		return "", "", 0, 0
	}
	if m := reUploadDiscFolder.FindStringSubmatch(segs[len(segs)-1]); len(m) == 2 {
		if d, err := strconv.Atoi(m[1]); err == nil && d > 0 {
			disc = d
		}
		segs = segs[:len(segs)-1]
	}
	if len(segs) == 0 {
		return "", "", 0, disc
	}
	alb := segs[len(segs)-1]
	if len(segs) >= 2 {
		artist = segs[len(segs)-2]
	}
	if m := reUploadYearToken.FindStringSubmatchIndex(alb); len(m) >= 4 {
		if y, err := strconv.Atoi(alb[m[2]:m[3]]); err == nil && y >= 1900 && y <= 2099 {
			year = y
			cleaned := strings.TrimSpace(alb[:m[0]] + " " + alb[m[1]:])
			cleaned = strings.Trim(cleaned, " -._[]()")
			if cleaned != "" {
				alb = cleaned
			}
		}
	}
	if artist == "" {
		if parts := strings.SplitN(alb, " - ", 2); len(parts) == 2 {
			a, b := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			if a != "" && b != "" {
				artist = a
				alb = b
			}
		}
	}
	return artist, alb, year, disc
}
