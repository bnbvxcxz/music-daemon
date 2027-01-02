package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/judge"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/scanner"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

// StartUploadImport enqueues a durable upload_import job when a queue is attached,
// falling back to a tracked goroutine only when running without a job queue.
func (b *StoreBackend) StartUploadImport(id string, req UploadImportRequest) {
	if b.queue != nil {
		rawReq, _ := json.Marshal(req)
		payload := worker.UploadJobPayload{SessionID: id, Request: rawReq}
		_, err := b.queue.EnqueueIdempotent(b.bgCtxOr(context.Background()), worker.JobKindUploadImport, payload, "session_id", id, time.Now().UTC())
		if err == nil {
			return
		}
		log.Printf("WARN upload[%s] enqueue upload_import failed, falling back to tracked goroutine: %v", id, err)
	}
	b.goTracked(context.Background(), func(ctx context.Context) {
		domain.RunSafe("upload import", func() { b.runUploadImport(ctx, id, req) })
	})
}

// RunUploadImportJob executes a durable upload_import job from its JSON request payload.
func (b *StoreBackend) RunUploadImportJob(ctx context.Context, id string, rawReq json.RawMessage) error {
	var req UploadImportRequest
	if len(rawReq) > 0 {
		if err := json.Unmarshal(rawReq, &req); err != nil {
			return fmt.Errorf("decode upload import request: %w", err)
		}
	}
	b.runUploadImport(ctx, id, req)
	return nil
}

// CleanupOrphanPartFiles removes stale .part temporary files left behind by interrupted copies.
func CleanupOrphanPartFiles(dirs ...string) int {
	removed := 0
	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d == nil || d.IsDir() {
				return nil //nolint:nilerr // best-effort orphan .part cleanup
			}
			if strings.HasSuffix(strings.ToLower(d.Name()), ".part") {
				if rmErr := os.Remove(p); rmErr == nil {
					removed++
				}
			}
			return nil
		})
	}
	return removed
}

// RunUploadImport implements RunUploadImport.
func (b *StoreBackend) RunUploadImport(id string, req UploadImportRequest) {
	b.runUploadImport(b.bgCtxOr(context.Background()), id, req)
}

func (b *StoreBackend) runUploadImport(parent context.Context, id string, req UploadImportRequest) {
	ctx, cancel := context.WithCancel(b.bgCtxOr(parent))
	unreg := b.registerUploadCancel(id, cancel)
	defer unreg()
	defer cancel()
	if actor := strings.TrimSpace(req.Actor); actor != "" {
		ctx = domain.WithActor(ctx, actor)
	}

	sessDir := filepath.Join(b.UploadRoot(ctx), id)
	rawDir := filepath.Join(sessDir, "raw")
	extDir := filepath.Join(sessDir, "extracted")
	CleanupOrphanPartFiles(rawDir, extDir)

	log.Printf("upload[%s] stage=import_start mode=%q albums=%d", id, req.Mode, len(req.Albums))
	audioPaths, coverSrc, cleanupSplit := collectUploadMedia(ctx, sessDir, rawDir, extDir)
	defer cleanupSplit()
	if len(audioPaths) == 0 {
		log.Printf("ERROR upload[%s] stage=collect: no audio files found to import", id)
		if IsValidUploadSessionID(id) {
			logRemoveErr("upload collect remove raw", rawDir, os.RemoveAll(rawDir))
			logRemoveErr("upload collect remove extracted", extDir, os.RemoveAll(extDir))
		}
		b.failUploadSession(ctx, id, "Collect failed: no audio files found to import.")
		return
	}

	dirs := b.loadDirectoryConfig(ctx)
	stView, _ := b.GetSettings(ctx)
	defaultGenres := splitGenreList(req.Genres)
	sessTrackByRel := b.loadUploadSessionTrackMap(ctx, id)
	relToSrc := mapUploadRelPaths(audioPaths, rawDir, extDir)
	targets := normalizeUploadTargets(req)

	qv := worker.NewQuarantineValidator()
	var scanned []scanner.ScannedTrack
	imported := 0
	targetedTotal := 0
	targetedSet := make(map[string]bool)
	importedRelSet := make(map[string]bool)
	type resolvedTarget struct {
		tgt   UploadAlbumImportTarget
		paths []string
	}
	resolvedTargets := make([]resolvedTarget, 0, len(targets))
	for _, tgt := range targets {
		grpPaths := resolveTargetPaths(tgt, targets, audioPaths, relToSrc)
		if len(grpPaths) == 0 {
			continue
		}
		targetedTotal += len(grpPaths)
		for _, gp := range grpPaths {
			targetedSet[gp] = true
			if relP, ok := uploadRelForSrc(gp, rawDir, extDir); ok {
				importedRelSet[relP] = true
			}
		}
		resolvedTargets = append(resolvedTargets, resolvedTarget{tgt: tgt, paths: grpPaths})
	}
	progressIdx := 0
	var importErrs []string
	seenImportErr := make(map[string]bool)
	succeededSet := make(map[string]bool)
	for _, rt := range resolvedTargets {
		grpScanned, grpImported, grpSucceeded, grpErrs := b.importUploadTargetWithSession(ctx, id, req, rt.tgt, rt.paths, coverSrc, len(targets) == 1, defaultGenres, rawDir, extDir, sessDir, dirs, stView.PathRules, qv, sessTrackByRel, &progressIdx, &imported, targetedTotal)
		scanned = append(scanned, grpScanned...)
		imported += grpImported
		for _, sp := range grpSucceeded {
			succeededSet[sp] = true
		}
		for _, grpErr := range grpErrs {
			if grpErr != "" && !seenImportErr[grpErr] {
				seenImportErr[grpErr] = true
				importErrs = append(importErrs, grpErr)
			}
		}
	}
	if len(scanned) > 0 && !strings.EqualFold(req.Mode, "staging") {
		b.UpdateUploadSessionProgress(ctx, id, "importing", "Scanning library...", imported, targetedTotal)
	}
	if scanErr := b.persistUploadScan(ctx, id, req.Mode, scanned); scanErr != nil {
		msg := fmt.Sprintf("Scan library failed: %v", scanErr)
		if !seenImportErr[msg] {
			seenImportErr[msg] = true
			importErrs = append(importErrs, msg)
		}
	}
	errSummary := formatImportErrSummary(importErrs)
	partialTargets := len(req.Albums) > 0 && len(targetedSet) < len(audioPaths)
	cleanupUploadImportSources(id, rawDir, extDir, partialTargets, len(importErrs) > 0, succeededSet)
	resultURL, resultLabel := b.resolveUploadResultLink(ctx, req.Mode, scanned)
	if targetedTotal == 0 {
		targetedTotal = len(audioPaths)
	}
	if b.st != nil && b.st.HasDB() && len(importErrs) > 0 && imported > 0 {
		_ = b.st.Uploads().UpsertSession(ctx, store.UploadSessionRow{
			ID:                 id,
			Status:             "partial_failed",
			Phase:              "partial_failed",
			Message:            fmt.Sprintf("Imported %d of %d track(s); %d failed", imported, targetedTotal, len(importErrs)),
			LastError:          errSummary,
			ImportedCount:      imported,
			TotalTracks:        targetedTotal,
			Done:               imported,
			Total:              targetedTotal,
			CanRetry:           true,
			CanImportUnmatched: true,
		})
	}
	b.finishUploadSession(ctx, id, imported, targetedTotal, errSummary, partialTargets, importedRelSet, resultURL, resultLabel)
}

func formatImportErrSummary(importErrs []string) string {
	if len(importErrs) == 0 {
		return ""
	}
	const maxShown = 5
	if len(importErrs) > maxShown {
		return fmt.Sprintf("%s (+%d more)", strings.Join(importErrs[:maxShown], "; "), len(importErrs)-maxShown)
	}
	return strings.Join(importErrs, "; ")
}

func cleanupUploadImportSources(id, rawDir, extDir string, partialTargets, hasErrs bool, succeededSet map[string]bool) {
	if !IsValidUploadSessionID(id) {
		return
	}
	if partialTargets || hasErrs {
		for p := range succeededSet {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				log.Printf("WARN upload[%s] remove imported source %s: %v", id, p, err)
			}
		}
		return
	}
	if err := os.RemoveAll(rawDir); err != nil {
		log.Printf("WARN upload[%s] remove raw dir: %v", id, err)
	}
	if err := os.RemoveAll(extDir); err != nil {
		log.Printf("WARN upload[%s] remove extracted dir: %v", id, err)
	}
}

func isSubpathRel(rel string) bool {
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func uploadRelForSrc(src, rawDir, extDir string) (string, bool) {
	if rel, err := filepath.Rel(extDir, src); err == nil && isSubpathRel(rel) {
		return filepath.ToSlash(rel), true
	}
	if rel, err := filepath.Rel(rawDir, src); err == nil && isSubpathRel(rel) {
		return filepath.ToSlash(rel), true
	}
	return "", false
}

func collectUploadMedia(ctx context.Context, sessDir, rawDir, extDir string) ([]string, string, func()) {
	var audioPaths, cuePaths []string
	var coverSrc string
	for _, root := range []string{rawDir, extDir} {
		_ = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr == nil && !d.IsDir() {
				switch {
				case matcher.IsAudioFile(p):
					audioPaths = append(audioPaths, p)
				case strings.EqualFold(filepath.Ext(p), ".cue"):
					cuePaths = append(cuePaths, p)
				case coverSrc == "" && isUploadCoverExt(filepath.Ext(p)):
					coverSrc = p
				}
			}
			return nil
		})
	}
	cleanup := func() {}
	if len(audioPaths) == 1 && len(cuePaths) >= 1 {
		splitDir := filepath.Join(sessDir, "cue-split")
		if split, sErr := worker.SplitCueImage(ctx, "", cuePaths[0], audioPaths[0], splitDir); sErr == nil && len(split) > 0 {
			audioPaths = split
			cleanup = func() { _ = os.RemoveAll(splitDir) }
		}
	}
	sort.Strings(audioPaths)
	return audioPaths, coverSrc, cleanup
}

func isUploadCoverExt(ext string) bool {
	switch strings.ToLower(ext) {
	case ".jpg", ".jpeg", ".png", ".webp":
		return true
	default:
		return false
	}
}

func splitGenreList(raw string) []string {
	var out []string
	for _, g := range strings.FieldsFunc(raw, func(r rune) bool { return r == ';' || r == ',' }) {
		if t := strings.TrimSpace(g); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func mapUploadRelPaths(audioPaths []string, rawDir, extDir string) map[string]string {
	relToSrc := make(map[string]string, len(audioPaths))
	for _, src := range audioPaths {
		if relRaw, err := filepath.Rel(rawDir, src); err == nil && isSubpathRel(relRaw) {
			relToSrc[filepath.ToSlash(relRaw)] = src
		} else if relExt, err := filepath.Rel(extDir, src); err == nil && isSubpathRel(relExt) {
			relToSrc[filepath.ToSlash(relExt)] = src
		}
	}
	return relToSrc
}

func normalizeUploadTargets(req UploadImportRequest) []UploadAlbumImportTarget {
	if len(req.Albums) > 0 {
		return req.Albums
	}
	return []UploadAlbumImportTarget{{
		AlbumTitle:  req.AlbumTitle,
		AlbumArtist: req.AlbumArtist,
		Year:        req.Year,
		Genres:      req.Genres,
		ReleaseMBID: req.ReleaseMBID,
		Tracks:      req.Tracks,
	}}
}

func resolveTargetPaths(tgt UploadAlbumImportTarget, targets []UploadAlbumImportTarget, audioPaths []string, relToSrc map[string]string) []string {
	var grpPaths []string
	switch {
	case len(tgt.RelPaths) > 0:
		for _, rp := range tgt.RelPaths {
			if p, ok := relToSrc[filepath.ToSlash(rp)]; ok {
				grpPaths = append(grpPaths, p)
			}
		}
	case len(targets) == 1:
		return audioPaths
	case len(tgt.Tracks) > 0:
		for _, ov := range tgt.Tracks {
			if p, ok := relToSrc[filepath.ToSlash(ov.RelPath)]; ok {
				grpPaths = append(grpPaths, p)
			}
		}
	}
	return grpPaths
}

func (b *StoreBackend) importUploadTargetWithSession(
	ctx context.Context,
	sessID string,
	req UploadImportRequest,
	tgt UploadAlbumImportTarget,
	grpPaths []string,
	coverSrc string,
	singleTarget bool,
	defaultGenres []string,
	rawDir, extDir, sessDir string,
	dirs DirectoryConfig,
	rules tagger.PathRulesConfig,
	qv *worker.QuarantineValidator,
	sessTrackByRel map[string]UploadTrackPreview,
	progressIdx, totalImported *int,
	targetedTotal int,
) ([]scanner.ScannedTrack, int, []string, []string) {
	overrides := make(map[string]UploadTrackOverride, len(tgt.Tracks))
	for _, ov := range tgt.Tracks {
		if ov.RelPath != "" {
			overrides[filepath.ToSlash(ov.RelPath)] = ov
		}
	}
	tgtMBID := domain.FirstNonEmpty(domain.NormalizeMBID(tgt.ReleaseMBID), domain.NormalizeMBID(req.ReleaseMBID))
	tgtGenres := splitGenreList(tgt.Genres)
	if len(tgtGenres) == 0 {
		tgtGenres = defaultGenres
	}
	multiDisc := b.detectUploadMultiDisc(ctx, grpPaths, rawDir, extDir, sessDir, sessTrackByRel, overrides)

	var scanned []scanner.ScannedTrack
	var grpAlbumDir string
	var errs []string
	var succeeded []string
	imported := 0
	for i, src := range grpPaths {
		var sessPrev UploadTrackPreview
		relP, hasRel := uploadRelForSrc(src, rawDir, extDir)
		if hasRel && sessTrackByRel != nil {
			sessPrev = sessTrackByRel[relP]
		}
		*progressIdx++
		trCtx, trCancel := context.WithTimeout(ctx, b.effectiveUploadConfig().ImportTrackTimeout)
		tr, dstDir, errMsg := b.ImportSingleUploadTrackWithSession(trCtx, sessID, req.Mode, tgt, src, i, len(grpPaths), multiDisc, tgtMBID, tgtGenres, rawDir, extDir, sessDir, overrides, dirs, rules, qv, sessPrev, *progressIdx, *totalImported, targetedTotal)
		trCancel()
		if errMsg != "" {
			if hasRel && b.st != nil && b.st.HasDB() {
				_ = b.st.Uploads().UpdateTrackImportState(ctx, sessID, relP, "failed", "", errMsg)
			}
			errs = append(errs, errMsg)
			continue
		}
		if dstDir == "" {
			continue
		}
		if hasRel && b.st != nil && b.st.HasDB() {
			_ = b.st.Uploads().UpdateTrackImportState(ctx, sessID, relP, "moved", tr.Path, "")
		}
		if grpAlbumDir == "" {
			grpAlbumDir = dstDir
		}
		imported++
		*totalImported++
		succeeded = append(succeeded, src)
		scanned = append(scanned, tr)
	}
	if grpAlbumDir != "" && !strings.EqualFold(req.Mode, "staging") {
		fallbackCover := ""
		if singleTarget {
			fallbackCover = coverSrc
		}
		b.moveUploadGroupCover(ctx, filepath.Dir(grpPaths[0]), grpAlbumDir, fallbackCover)
	}
	return scanned, imported, succeeded, errs
}

func (b *StoreBackend) detectUploadMultiDisc(ctx context.Context, grpPaths []string, rawDir, extDir, sessDir string, sessTrackByRel map[string]UploadTrackPreview, overrides map[string]UploadTrackOverride) bool {
	for _, p := range grpPaths {
		if relP, ok := uploadRelForSrc(p, rawDir, extDir); ok && sessTrackByRel != nil {
			if prev, found := sessTrackByRel[relP]; found && prev.Title != "" {
				if prev.Disc > 1 {
					return true
				}
				continue
			}
		}
		if b.InspectUploadedAudio(ctx, p, sessDir, filepath.Base(p)).Disc > 1 {
			return true
		}
	}
	for _, ov := range overrides {
		if ov.Disc > 1 {
			return true
		}
	}
	return false
}

func findUploadOverride(src, rawDir, extDir string, overrides map[string]UploadTrackOverride) UploadTrackOverride {
	if relRaw, err := filepath.Rel(rawDir, src); err == nil && isSubpathRel(relRaw) {
		if found, ok := overrides[filepath.ToSlash(relRaw)]; ok {
			return found
		}
	}
	if relExt, err := filepath.Rel(extDir, src); err == nil && isSubpathRel(relExt) {
		if found, ok := overrides[filepath.ToSlash(relExt)]; ok {
			return found
		}
	}
	return UploadTrackOverride{}
}

// ImportSingleUploadTrackWithSession imports a single staged upload track into the library.
func (b *StoreBackend) ImportSingleUploadTrackWithSession(
	ctx context.Context,
	sessID string,
	mode string,
	tgt UploadAlbumImportTarget,
	src string,
	idx, groupSize int,
	multiDisc bool,
	tgtMBID string,
	tgtGenres []string,
	rawDir, extDir, sessDir string,
	overrides map[string]UploadTrackOverride,
	dirs DirectoryConfig,
	rules tagger.PathRulesConfig,
	qv *worker.QuarantineValidator,
	sessPrev UploadTrackPreview,
	progressNum, totalImported, targetedTotal int,
) (scanner.ScannedTrack, string, string) {
	b.UpdateUploadSessionProgress(ctx, sessID, "importing", fmt.Sprintf("Validating metadata (%d/%d)...", progressNum, targetedTotal), totalImported, targetedTotal)
	if !strings.EqualFold(mode, "staging") {
		if _, err := qv.Validate(ctx, src, 0); err != nil {
			log.Printf("ERROR upload[%s] stage=validate file=%q album=%q: %v", sessID, filepath.Base(src), tgt.AlbumTitle, err)
			return scanner.ScannedTrack{}, "", fmt.Sprintf("Validation failed (%s): %v", filepath.Base(src), err)
		}
	}
	prev := sessPrev
	if prev.Title == "" && prev.DurationMS == 0 {
		prev = b.InspectUploadedAudio(ctx, src, sessDir, filepath.Base(src))
	} else {
		prev.FullPath = src
	}
	ov := findUploadOverride(src, rawDir, extDir, overrides)
	// Trust the uploaded file's own embedded ReleaseMBID/tags ahead of group autofill
	// unless the user explicitly confirmed/edited the release MBID in the wizard.
	var effectiveReleaseMBID string
	if tgt.ReleaseMBIDExplicit && tgtMBID != "" {
		effectiveReleaseMBID = tgtMBID
	} else {
		effectiveReleaseMBID = domain.FirstNonEmpty(prev.ReleaseMBID, domain.NormalizeMBID(sessPrev.ReleaseMBID), tgtMBID)
	}
	effectiveRecMBID := domain.FirstNonEmpty(domain.NormalizeMBID(ov.RecordingMBID), prev.RecordingMBID, domain.NormalizeMBID(sessPrev.RecordingMBID))
	effectiveRGMBID := domain.FirstNonEmpty(domain.NormalizeMBID(ov.ReleaseGroupMBID), prev.ReleaseGroupMBID, domain.NormalizeMBID(sessPrev.ReleaseGroupMBID))
	effectiveRTMBID := domain.FirstNonEmpty(domain.NormalizeMBID(ov.ReleaseTrackMBID), prev.ReleaseTrackMBID, domain.NormalizeMBID(sessPrev.ReleaseTrackMBID))
	prev.ReleaseMBID = effectiveReleaseMBID
	prev.RecordingMBID = effectiveRecMBID
	prev.ReleaseGroupMBID = effectiveRGMBID
	prev.ReleaseTrackMBID = effectiveRTMBID

	albTitle := firstNonPlaceholderUploadMeta(tgt.AlbumTitle, prev.Album, "Uploaded Album", "Unknown Album")
	albArtist := firstNonPlaceholderUploadMeta(tgt.AlbumArtist, prev.AlbumArtist, "Unknown Artist")
	yr := tgt.Year
	if yr <= 0 {
		yr = prev.Year
	}
	trkNum := prev.Track
	if ov.Track > 0 {
		trkNum = ov.Track
	} else if trkNum <= 0 {
		trkNum = idx + 1
	}
	discNum := prev.Disc
	if ov.Disc > 0 {
		discNum = ov.Disc
	}
	prev.Title = domain.FirstNonEmpty(ov.Title, prev.Title)
	prev.Artist = domain.FirstNonEmpty(ov.Artist, prev.Artist)
	prev.Disc = discNum

	isLoosie := groupSize == 1 && effectiveReleaseMBID == "" && (albTitle == "" || strings.EqualFold(albTitle, "Uploaded Album") || strings.EqualFold(albTitle, "Unknown Album") || strings.EqualFold(albTitle, "Singles"))
	if isLoosie && (albTitle == "" || strings.EqualFold(albTitle, "Uploaded Album") || strings.EqualFold(albTitle, "Unknown Album")) {
		albTitle = "Singles"
	}

	b.UpdateUploadSessionProgress(ctx, sessID, "importing", fmt.Sprintf("Writing tags (%d/%d)...", progressNum, targetedTotal), totalImported, targetedTotal)
	if err := b.WriteUploadTrackTagsWithMBIDs(ctx, src, prev, albTitle, albArtist, trkNum, discNum, yr, tgtGenres); err != nil {
		log.Printf("ERROR upload[%s] stage=write_tags file=%q album=%q: %v", sessID, filepath.Base(src), albTitle, err)
		return scanner.ScannedTrack{}, "", fmt.Sprintf("Write tags failed (%s): %v", filepath.Base(src), err)
	}

	b.UpdateUploadSessionProgress(ctx, sessID, "importing", fmt.Sprintf("Moving to library (%d/%d)...", progressNum, targetedTotal), totalImported, targetedTotal)
	dst := b.resolveUploadDestPath(mode, dirs, rules, albArtist, albTitle, prev, trkNum, yr, multiDisc, isLoosie, src)
	domain.Debugf("upload_import: src=%s -> dst=%s artist=%q album=%q title=%q rel_mbid=%s rec_mbid=%s loosie=%t",
		filepath.Base(src), dst, prev.Artist, albTitle, prev.Title, effectiveReleaseMBID, effectiveRecMBID, isLoosie)
	if b.scanner != nil {
		unlockScan := b.scanner.RLockMutation()
		defer unlockScan()
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		log.Printf("ERROR upload[%s] stage=move mkdir dst=%q album=%q: %v", sessID, dst, albTitle, err)
		return scanner.ScannedTrack{}, "", fmt.Sprintf("Move failed (%s): %v", filepath.Base(src), err)
	}
	if err := tagger.MoveFile(ctx, src, dst, b.guard); err != nil {
		log.Printf("ERROR upload[%s] stage=move file=%q dst=%q album=%q: %v", sessID, filepath.Base(src), dst, albTitle, err)
		return scanner.ScannedTrack{}, "", fmt.Sprintf("Move failed (%s): %v", filepath.Base(src), err)
	}
	if b.audit != nil {
		hash, _ := worker.FileSHA256(dst)
		if _, err := b.audit.Record(ctx, "upload_import", dst, "imported uploaded track", worker.UndoKindFileRestore, worker.FileRestorePayload{
			TargetPath:     dst,
			ExistedBefore:  false,
			ExpectedSHA256: hash,
		}); err != nil {
			log.Printf("WARN audit record failed action=upload_import target=%s: %v", dst, err)
		}
	}

	gList := tgtGenres
	if len(gList) == 0 && prev.Genres != "" {
		for _, g := range strings.Split(prev.Genres, ";") {
			if t := strings.TrimSpace(g); t != "" {
				gList = append(gList, t)
			}
		}
	}
	return scanner.ScannedTrack{
		Path:             dst,
		Filename:         filepath.Base(dst),
		ReleaseMBID:      effectiveReleaseMBID,
		RecordingMBID:    effectiveRecMBID,
		ReleaseGroupMBID: effectiveRGMBID,
		ReleaseTrackMBID: effectiveRTMBID,
		ArtistCredit:     prev.Artist,
		AlbumArtist:      albArtist,
		AlbumTitle:       albTitle,
		TrackTitle:       prev.Title,
		DiscNumber:       prev.Disc,
		TrackNumber:      trkNum,
		DurationMS:       prev.DurationMS,
		Tier:             judge.ClassifyAdvertisedQuality(dst, prev.BitrateKbps, prev.BitDepth, prev.SampleRate),
		BitrateKbps:      prev.BitrateKbps,
		BitDepth:         prev.BitDepth,
		SampleRate:       prev.SampleRate,
		Genres:           gList,
		Year:             yr,
	}, filepath.Dir(dst), ""
}

// WriteUploadTrackTagsWithMBIDs writes normalized tags and MBIDs to an uploaded track.
func (b *StoreBackend) WriteUploadTrackTagsWithMBIDs(ctx context.Context, src string, prev UploadTrackPreview, album, albumArtist string, trk, disc, yr int, genres []string) error {
	if b.tagBackend == nil {
		return nil
	}
	title, artist := prev.Title, prev.Artist
	patch := tagger.TagPatch{
		Title: &title, Artist: &artist, Album: &album, AlbumArtist: &albumArtist,
		TrackNumber: &trk, DiscNumber: &disc,
	}
	if prev.ReleaseMBID != "" {
		v := prev.ReleaseMBID
		patch.ReleaseMBID = &v
	}
	if prev.RecordingMBID != "" {
		v := prev.RecordingMBID
		patch.RecordingMBID = &v
	}
	if prev.ReleaseGroupMBID != "" {
		v := prev.ReleaseGroupMBID
		patch.ReleaseGroupMBID = &v
	}
	if prev.ReleaseTrackMBID != "" {
		v := prev.ReleaseTrackMBID
		patch.ReleaseTrackMBID = &v
	}
	if len(prev.ArtistMBIDs) > 0 {
		v := append([]string(nil), prev.ArtistMBIDs...)
		patch.ArtistMBIDs = &v
	}
	if len(prev.AlbumArtistMBIDs) > 0 {
		v := append([]string(nil), prev.AlbumArtistMBIDs...)
		patch.AlbumArtistMBIDs = &v
	}
	if len(genres) > 0 {
		patch.Genres = &genres
	}
	if yr > 0 {
		dateStr := fmt.Sprintf("%04d", yr)
		patch.Date = &dateStr
	}
	return b.tagBackend.WriteTags(ctx, src, patch)
}

func (b *StoreBackend) resolveUploadDestPath(mode string, dirs DirectoryConfig, rules tagger.PathRulesConfig, albArtist, albTitle string, prev UploadTrackPreview, trkNum, yr int, multiDisc, isLoosie bool, src string) string {
	if strings.EqualFold(mode, "staging") && dirs.StagingRoot != "" {
		folder := tagger.SanitizePathComponent(albArtist + " - " + albTitle)
		return filepath.Join(dirs.StagingRoot, folder, filepath.Base(src))
	}
	musicRoot := dirs.MusicRoot
	if musicRoot == "" && b.guard != nil {
		if wRoots, _ := b.guard.Roots(); len(wRoots) > 0 {
			musicRoot = wRoots[0]
		}
	}
	tmpl := rules.StandardTemplate
	if strings.EqualFold(albArtist, "Various Artists") {
		tmpl = rules.CompilationTemplate
	} else if isLoosie && strings.TrimSpace(rules.SingleTemplate) != "" {
		tmpl = rules.SingleTemplate
	}
	dst := tagger.ReuseNormalizedParentDirs(musicRoot, tagger.FormatPathTemplate(musicRoot, tmpl, tagger.PathTemplateData{
		AlbumArtist: albArtist, Artist: prev.Artist, Album: albTitle, Title: prev.Title,
		DiscNumber: prev.Disc, TrackNumber: trkNum, MultiDisc: multiDisc, Year: yr,
	}, filepath.Ext(src)))
	return tagger.DisambiguatePath(dst)
}

func (b *StoreBackend) moveUploadGroupCover(ctx context.Context, srcDir, grpAlbumDir, fallbackCover string) {
	grpCover := ""
	if ents, err := os.ReadDir(srcDir); err == nil {
		for _, e := range ents {
			if !e.IsDir() && isUploadCoverExt(filepath.Ext(e.Name())) {
				grpCover = filepath.Join(srcDir, e.Name())
				break
			}
		}
	}
	if grpCover == "" {
		grpCover = fallbackCover
	}
	if grpCover != "" {
		coverDst := filepath.Join(grpAlbumDir, "cover"+strings.ToLower(filepath.Ext(grpCover)))
		_ = tagger.MoveFile(ctx, grpCover, coverDst, b.guard)
	}
}

func (b *StoreBackend) persistUploadScan(ctx context.Context, sessID, mode string, scanned []scanner.ScannedTrack) error {
	if len(scanned) == 0 || !b.st.HasDB() || strings.EqualFold(mode, "staging") {
		return nil
	}
	if err := scanner.PersistTracks(ctx, b.st, scanned); err != nil {
		log.Printf("ERROR upload[%s] stage=scan_library PersistTracks: %v", sessID, err)
		return err
	}
	if err := scanner.PersistTrackMeta(ctx, b.st, scanned); err != nil {
		log.Printf("ERROR upload[%s] stage=scan_library PersistTrackMeta: %v", sessID, err)
		return err
	}
	if err := b.st.Tracks().RefreshLibrarySummaries(ctx); err != nil {
		log.Printf("WARN upload[%s] stage=scan_library RefreshLibrarySummaries: %v", sessID, err)
	}
	_, _ = b.st.Wanted().ReconcileWantedWithLibrary(ctx)
	b.InvalidateCatalogCaches()
	b.triggerSubsonicScan(ctx)
	return nil
}

func firstNonPlaceholderUploadMeta(preferred, fallback string, placeholders ...string) string {
	pref := strings.TrimSpace(preferred)
	fb := strings.TrimSpace(fallback)
	isPlaceholder := func(s string) bool {
		for _, ph := range placeholders {
			if strings.EqualFold(s, ph) {
				return true
			}
		}
		return false
	}
	if pref != "" && !isPlaceholder(pref) {
		return pref
	}
	if fb != "" && !isPlaceholder(fb) {
		return fb
	}
	return domain.FirstNonEmpty(pref, fb)
}

func (b *StoreBackend) resolveUploadResultLink(ctx context.Context, mode string, scanned []scanner.ScannedTrack) (string, string) {
	if strings.EqualFold(mode, "staging") {
		return "/quarantine", "Open Quarantine"
	}
	if len(scanned) == 0 {
		return "/library?tab=albums", "Open Library"
	}
	first := scanned[0]
	label := domain.FirstNonEmpty(first.AlbumTitle, first.AlbumArtist, first.TrackTitle, "Open Album")
	if domain.IsValidMBID(first.ReleaseGroupMBID) || domain.IsValidMBID(first.ReleaseMBID) {
		return canonicalAlbumURL(first.ReleaseGroupMBID, first.ReleaseMBID, 0), label
	}
	if b.st.HasDB() && first.Path != "" {
		if tr, ok, err := b.st.Tracks().GetTrackByPath(ctx, first.Path); err == nil && ok && tr.ID > 0 {
			return fmt.Sprintf("/albums/local/%d", tr.ID), label
		}
	}
	if art := domain.FirstNonEmpty(first.AlbumArtist, first.ArtistCredit); art != "" && !strings.EqualFold(art, "Unknown Artist") {
		return "/artists/local?name=" + url.QueryEscape(art), art
	}
	return "/library?tab=albums", "Open Library"
}
