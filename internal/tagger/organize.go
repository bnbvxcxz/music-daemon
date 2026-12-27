package tagger

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

// PathRulesConfig holds configurable path templates and sidecar cleanup extensions.
type PathRulesConfig struct {
	StandardTemplate    string   `json:"standard_template"`
	CompilationTemplate string   `json:"compilation_template"`
	SingleTemplate      string   `json:"single_template"`
	JunkSidecars        []string `json:"junk_sidecars"`
	AllowUnscoped       bool     `json:"allow_unscoped,omitempty"`
}

// DefaultPathRulesConfig performs DefaultPathRulesConfig.
func DefaultPathRulesConfig() PathRulesConfig {
	return PathRulesConfig{
		StandardTemplate:    "{{AlbumArtist}}/{{Album}}/{{DiscTrack}} - {{Title}}",
		CompilationTemplate: "Various Artists/{{Album}}/{{DiscTrack}} - {{Artist}} - {{Title}}",
		SingleTemplate:      "{{Artist}}/Singles/{{Title}}",
		JunkSidecars:        []string{".cue", ".log", ".m3u", ".m3u8", ".nfo", ".sfv"},
	}
}

// PathTemplateData supplies metadata tokens for configurable path rendering.
type PathTemplateData struct {
	AlbumArtist string
	Artist      string
	Album       string
	Title       string
	DiscNumber  int
	TrackNumber int
	MultiDisc   bool
	Year        int
	ReleaseType string
	ReleaseMBID string
}

var preservedSidecarExts = map[string]bool{
	".lrc":  true,
	".jpg":  true,
	".jpeg": true,
	".png":  true,
	".webp": true,
}

// FormatPathTemplate renders a relative path template under root, sanitizing each
// path segment to NFC + <=255 UTF-8 bytes and flattening multi-disc subfolders.
func FormatPathTemplate(root, tmpl string, meta PathTemplateData, ext string) string {
	tmpl = strings.TrimSpace(tmpl)
	if tmpl == "" {
		tmpl = DefaultPathRulesConfig().StandardTemplate
	}

	albumArtist := fallbackStr(meta.AlbumArtist, meta.Artist, "Unknown Artist")
	artist := fallbackStr(meta.Artist, meta.AlbumArtist, "Unknown Artist")
	album := fallbackStr(meta.Album, "Unknown Album")
	title := fallbackStr(meta.Title, "Unknown Track")

	disc := meta.DiscNumber
	if disc <= 0 {
		disc = 1
	}
	track := max(0, meta.TrackNumber)
	trackNumStr := fmt.Sprintf("%02d", track)
	discTrack := trackNumStr
	if meta.MultiDisc && meta.DiscNumber > 0 {
		discTrack = fmt.Sprintf("%d-%02d", disc, track)
	}
	yearStr := ""
	if meta.Year > 0 {
		yearStr = fmt.Sprintf("%04d", meta.Year)
	}

	replacer := strings.NewReplacer(
		"{{AlbumArtist}}", SanitizePathComponent(albumArtist),
		"{{Artist}}", SanitizePathComponent(artist),
		"{{Album}}", SanitizePathComponent(album),
		"{{Title}}", SanitizePathComponent(title),
		"{{Disc}}", fmt.Sprintf("%d", disc),
		"{{TrackNum}}", trackNumStr,
		"{{DiscTrack}}", discTrack,
		"{{Year}}", yearStr,
		"{{ReleaseType}}", SanitizePathComponent(meta.ReleaseType),
		"{{ReleaseMBID}}", SanitizePathComponent(meta.ReleaseMBID),
	)

	rendered := strings.ReplaceAll(replacer.Replace(tmpl), "\\", "/")
	rawParts := strings.Split(rendered, "/")
	parts := make([]string, 0, len(rawParts))
	for i, part := range rawParts {
		clean := SanitizePathComponent(part)
		if clean == "" {
			continue
		}
		if i < len(rawParts)-1 && matcher.IsDiscSubfolderLabel(clean) {
			continue
		}
		parts = append(parts, clean)
	}
	if len(parts) == 0 {
		parts = []string{SanitizePathComponent(title)}
	}

	cleanExt := strings.ToLower(strings.TrimSpace(ext))
	if cleanExt != "" && !strings.HasPrefix(cleanExt, ".") {
		cleanExt = "." + cleanExt
	}
	reserve := max(len(cleanExt), 5) + maxSidecarTempReserveBytes
	last := truncateUTF8Bytes(parts[len(parts)-1], maxPathComponentBytes-reserve)
	if last == "" {
		last = "track"
	}
	parts[len(parts)-1] = last + cleanExt

	return filepath.Join(append([]string{root}, parts...)...)
}

// SelectTemplateForTags picks compilation, single, or standard template for tags.
func SelectTemplateForTags(rules PathRulesConfig, tags AudioTags) string {
	aa := strings.ToLower(strings.TrimSpace(tags.AlbumArtist))
	rt := strings.ToLower(strings.TrimSpace(tags.ReleaseType))
	if aa == "various artists" || strings.Contains(rt, "compilation") {
		if strings.TrimSpace(rules.CompilationTemplate) != "" {
			return rules.CompilationTemplate
		}
	}
	if rt == "single" || (strings.TrimSpace(tags.Album) == "" && tags.TrackNumber == 0) {
		if strings.TrimSpace(rules.SingleTemplate) != "" {
			return rules.SingleTemplate
		}
	}
	if strings.TrimSpace(rules.StandardTemplate) != "" {
		return rules.StandardTemplate
	}
	return DefaultPathRulesConfig().StandardTemplate
}

// CleanupJunkSidecars removes configured noise sidecars inside dir while preserving
// cover art, .lrc lyrics, and enforcing PathGuard on every deletion.
func CleanupJunkSidecars(dir string, junkExts []string, guard *PathGuard) ([]string, error) {
	if _, err := guard.AssertWritablePath(dir); err != nil {
		return nil, err
	}
	if len(junkExts) == 0 {
		junkExts = DefaultPathRulesConfig().JunkSidecars
	}
	junkSet := make(map[string]bool, len(junkExts))
	for _, ext := range junkExts {
		e := strings.ToLower(strings.TrimSpace(ext))
		if e != "" && !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		if e != "" && !preservedSidecarExts[e] {
			junkSet[e] = true
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read dir %s: %w", dir, err)
	}

	var removed []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if !junkSet[ext] {
			continue
		}
		target := filepath.Join(dir, entry.Name())
		resolved, err := guard.AssertWritablePath(target)
		if err != nil {
			return removed, err
		}
		if err := os.Remove(resolved); err != nil && !errors.Is(err, os.ErrNotExist) {
			return removed, fmt.Errorf("remove junk sidecar %s: %w", resolved, err)
		}
		removed = append(removed, resolved)
	}
	return removed, nil
}

// OrganizeAction represents OrganizeAction data.
type OrganizeAction struct {
	Src    string `json:"src"`
	Dst    string `json:"dst"`
	Root   string `json:"root"`
	Status string `json:"status"` // move | collision | unchanged | skip_readonly
	Reason string `json:"reason,omitempty"`
}

// OrganizePlan represents OrganizePlan data.
type OrganizePlan struct {
	Actions []OrganizeAction `json:"actions"`
}

// PlanOrganize computes a dry-run retroactive file move plan across writable roots.
func PlanOrganize(ctx context.Context, writableRoots []string, rules PathRulesConfig, reader TagBackend, guard *PathGuard, isAudio func(string) bool) (OrganizePlan, error) {
	var plan OrganizePlan
	plannedDst := make(map[string]bool)

	for _, root := range writableRoots {
		if strings.TrimSpace(root) == "" {
			continue
		}
		if ro, err := guard.IsReadOnlyPath(root); err == nil && ro {
			continue
		}
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() || !isAudio(path) {
				return nil
			}
			if _, gErr := guard.AssertWritablePath(path); gErr != nil {
				plan.Actions = append(plan.Actions, OrganizeAction{
					Src: path, Root: root, Status: "skip_readonly", Reason: gErr.Error(),
				})
			} else if tags, tagErr := reader.ReadTags(ctx, path); tagErr == nil {
				multiDisc := tags.DiscTotal > 1 || tags.DiscNumber > 1
				var dst string
				if IsLoosiePath(path) {
					artistName := fallbackStr(tags.AlbumArtist, tags.Artist, "Unknown Artist")
					loosieDir := ResolveExistingLibraryDir(root, artistName, "loosies")
					dst = filepath.Join(loosieDir, filepath.Base(FormatPathTemplate(root, "{{Title}}", PathTemplateData{
						AlbumArtist: artistName,
						Artist:      tags.Artist,
						Title:       fallbackStr(tags.Title, strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))),
					}, filepath.Ext(path))))
				} else {
					tmpl := SelectTemplateForTags(rules, tags)
					rendered := FormatPathTemplate(root, tmpl, PathTemplateData{
						AlbumArtist: tags.AlbumArtist,
						Artist:      tags.Artist,
						Album:       tags.Album,
						Title:       tags.Title,
						DiscNumber:  tags.DiscNumber,
						TrackNumber: tags.TrackNumber,
						MultiDisc:   multiDisc,
						Year:        tags.Year,
						ReleaseType: tags.ReleaseType,
						ReleaseMBID: tags.ReleaseMBID,
					}, filepath.Ext(path))
					dst = ReuseNormalizedParentDirs(root, rendered)
				}

				cleanSrc := filepath.Clean(path)
				cleanDst := filepath.Clean(dst)
				switch {
				case cleanSrc == cleanDst:
					plan.Actions = append(plan.Actions, OrganizeAction{
						Src: cleanSrc, Dst: cleanDst, Root: root, Status: "unchanged",
					})
				case plannedDst[cleanDst]:
					plan.Actions = append(plan.Actions, OrganizeAction{
						Src: cleanSrc, Dst: cleanDst, Root: root, Status: "collision", Reason: "destination claimed by another file in batch",
					})
				case organizeDestExistsDifferentFile(cleanSrc, cleanDst):
					plan.Actions = append(plan.Actions, OrganizeAction{
						Src: cleanSrc, Dst: cleanDst, Root: root, Status: "collision", Reason: "destination file already exists",
					})
				default:
					plannedDst[cleanDst] = true
					plan.Actions = append(plan.Actions, OrganizeAction{
						Src: cleanSrc, Dst: cleanDst, Root: root, Status: "move",
					})
				}
			}
			return nil
		})
		if err != nil {
			return plan, fmt.Errorf("walk %s: %w", root, err)
		}
	}
	return plan, nil
}

// PlanOrganizeCollisions returns any actions in plan that resolve to a colliding destination.
func PlanOrganizeCollisions(plan OrganizePlan) []OrganizeAction {
	var out []OrganizeAction
	for _, act := range plan.Actions {
		if act.Status == "collision" {
			out = append(out, act)
		}
	}
	return out
}

// ValidatePathTemplate checks a single path template for traversal, empty segments,
// and required distinguishing tokens.
func ValidatePathTemplate(tmpl string, requireAlbumToken, allowUnscoped bool) error {
	clean := strings.TrimSpace(strings.ReplaceAll(tmpl, "\\", "/"))
	if clean == "" {
		return fmt.Errorf("path template must not be empty")
	}
	if strings.HasPrefix(clean, "/") || strings.HasSuffix(clean, "/") {
		return fmt.Errorf("path template %q must be relative without leading or trailing slash", tmpl)
	}
	for _, seg := range strings.Split(clean, "/") {
		if seg == "" {
			return fmt.Errorf("path template %q contains an empty path segment", tmpl)
		}
		if seg == "." || seg == ".." {
			return fmt.Errorf("path template %q must not contain '.' or '..' traversal", tmpl)
		}
		if strings.ContainsAny(seg, `<>:"|?*`) {
			return fmt.Errorf("path template %q contains illegal filename characters (<>:\"|?*)", tmpl)
		}
	}
	hasTrackToken := strings.Contains(clean, "{{Title}}") ||
		strings.Contains(clean, "{{TrackNum}}") ||
		strings.Contains(clean, "{{DiscTrack}}")
	if !hasTrackToken {
		return fmt.Errorf("path template %q must include {{Title}}, {{TrackNum}}, or {{DiscTrack}}", tmpl)
	}
	if requireAlbumToken && !allowUnscoped {
		hasAlbumToken := strings.Contains(clean, "{{Album}}") || strings.Contains(clean, "{{ReleaseMBID}}")
		if !hasAlbumToken {
			return fmt.Errorf("path template %q must include {{Album}} or {{ReleaseMBID}} to prevent album collisions", tmpl)
		}
	}
	return nil
}

// ValidatePathRules validates all configured path templates.
func ValidatePathRules(rules PathRulesConfig) error {
	if err := ValidatePathTemplate(rules.StandardTemplate, true, rules.AllowUnscoped); err != nil {
		return fmt.Errorf("standard template: %w", err)
	}
	if err := ValidatePathTemplate(rules.CompilationTemplate, true, rules.AllowUnscoped); err != nil {
		return fmt.Errorf("compilation template: %w", err)
	}
	if strings.TrimSpace(rules.SingleTemplate) != "" {
		if err := ValidatePathTemplate(rules.SingleTemplate, false, true); err != nil {
			return fmt.Errorf("single template: %w", err)
		}
	}
	return nil
}

// ExecuteOrganize performs ExecuteOrganize.
func ExecuteOrganize(ctx context.Context, plan OrganizePlan, guard *PathGuard) (moved int, err error) {
	seenDst := make(map[string]bool)
	for _, act := range plan.Actions {
		if act.Status != "move" {
			continue
		}
		cleanDst := filepath.Clean(act.Dst)
		if seenDst[cleanDst] {
			return 0, fmt.Errorf("organize aborted: duplicate destination %s for %s", cleanDst, act.Src)
		}
		seenDst[cleanDst] = true
	}
	for _, act := range plan.Actions {
		if act.Status != "move" {
			continue
		}
		if !strings.EqualFold(filepath.Clean(act.Src), filepath.Clean(act.Dst)) {
			if _, statErr := os.Stat(act.Dst); statErr == nil {
				continue
			}
		}
		srcDir := filepath.Dir(act.Src)
		dstDir := filepath.Dir(act.Dst)
		if err := MoveFile(ctx, act.Src, act.Dst, guard); err != nil {
			return moved, err
		}
		moveMatchingLRCSidecar(ctx, act.Src, act.Dst, guard)
		moveMatchingLoosieCoverSidecar(ctx, act.Src, act.Dst, guard)
		if !IsLoosiePath(act.Src) {
			moveOrphanCoverArt(ctx, srcDir, dstDir, guard)
		}
		_ = CleanupEmptyDirs(srcDir, act.Root, guard)
		moved++
	}
	return moved, nil
}

func organizeDestExistsDifferentFile(cleanSrc, cleanDst string) bool {
	if cleanDst == "" {
		return false
	}
	if strings.EqualFold(cleanSrc, cleanDst) && cleanSrc != cleanDst {
		return false
	}
	_, err := os.Stat(cleanDst)
	return err == nil
}

// ReuseNormalizedParentDirs resolves existing NFKC/case-matched parent directories under root
// for a rendered destination path so new files land in existing artist/album folders instead of
// creating case-variant duplicates on case-sensitive mounts.
func ReuseNormalizedParentDirs(root, rendered string) string {
	rel, err := filepath.Rel(root, rendered)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return rendered
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) <= 1 {
		return rendered
	}
	dir := ResolveExistingLibraryDir(root, parts[:len(parts)-1]...)
	return filepath.Join(dir, parts[len(parts)-1])
}

func moveMatchingLoosieCoverSidecar(ctx context.Context, srcAudio, dstAudio string, guard *PathGuard) {
	if !IsLoosiePath(srcAudio) && !IsLoosiePath(dstAudio) {
		return
	}
	cand, ext := FindLoosieSidecarCover(srcAudio)
	if cand == "" {
		return
	}
	dstCover := LoosieSidecarCoverPath(dstAudio, ext)
	if _, err := os.Stat(dstCover); err == nil {
		return
	}
	if err := MoveFile(ctx, cand, dstCover, guard); err != nil {
		log.Printf("WARN organize move loosie cover %s -> %s: %v", cand, dstCover, err)
	}
}

func moveMatchingLRCSidecar(ctx context.Context, srcAudio, dstAudio string, guard *PathGuard) {
	srcLRC := strings.TrimSuffix(srcAudio, filepath.Ext(srcAudio)) + ".lrc"
	if _, err := os.Stat(srcLRC); err != nil {
		return
	}
	dstLRC := strings.TrimSuffix(dstAudio, filepath.Ext(dstAudio)) + ".lrc"
	if _, err := os.Stat(dstLRC); err == nil {
		return
	}
	if err := MoveFile(ctx, srcLRC, dstLRC, guard); err != nil {
		log.Printf("WARN organize move lrc sidecar %s -> %s: %v", srcLRC, dstLRC, err)
	}
}

func moveOrphanCoverArt(ctx context.Context, srcDir, dstDir string, guard *PathGuard) {
	if filepath.Clean(srcDir) == filepath.Clean(dstDir) {
		return
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return
	}
	var coverFiles []string
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(ent.Name()))
		switch ext {
		case ".flac", ".mp3", ".m4a", ".aac", ".ogg", ".opus", ".wav", ".aiff", ".alac", ".wv":
			return
		}
		low := strings.ToLower(ent.Name())
		if strings.HasPrefix(low, "cover.") || strings.HasPrefix(low, "folder.") {
			switch ext {
			case ".jpg", ".jpeg", ".png", ".webp", ".gif":
				coverFiles = append(coverFiles, ent.Name())
			}
		}
	}
	for _, name := range coverFiles {
		dstCover := filepath.Join(dstDir, name)
		if _, err := os.Stat(dstCover); err == nil {
			continue
		}
		if err := MoveFile(ctx, filepath.Join(srcDir, name), dstCover, guard); err != nil {
			log.Printf("WARN organize move cover %s -> %s: %v", filepath.Join(srcDir, name), dstCover, err)
		}
	}
}

func fallbackStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// AlbumGroupDir returns the album root directory for a track path, stepping up
// one level when the immediate parent folder is a disc subfolder (e.g. "Disc 1").
func AlbumGroupDir(filePath string) string {
	dir := filepath.Dir(filePath)
	if matcher.IsDiscSubfolderLabel(filepath.Base(dir)) {
		return filepath.Dir(dir)
	}
	return dir
}

var (
	fnDatePrefixRe      = regexp.MustCompile(`^\d{4}[-.]\d{2}[-.]\d{2}\b`)
	fnDiscTrackPrefixRe = regexp.MustCompile(`^(\d+)[-.](\d{1,3})\s*[-._]?\s*(.+)$`)
	fnTrackPrefixRe     = regexp.MustCompile(`^(\d{1,3})\s*(?:[-._]|\)\s*)\s*(.+)$`)
)

// ParseAudioFilename extracts optional track number, artist, and title from a filename
// such as "01 - Artist - Title.flac" or "Artist - Title.mp3".
func ParseAudioFilename(name string) (track int, artist, title string) {
	base := strings.TrimSpace(strings.TrimSuffix(filepath.Base(name), filepath.Ext(name)))
	if base == "" {
		return 0, "", ""
	}
	rest := base
	isDate := fnDatePrefixRe.MatchString(rest)
	if m := fnDiscTrackPrefixRe.FindStringSubmatch(rest); !isDate && len(m) == 4 {
		if t, err := strconv.Atoi(m[2]); err == nil && t > 0 {
			track = t
		}
		rest = strings.TrimSpace(m[3])
	} else if m := fnTrackPrefixRe.FindStringSubmatch(rest); !isDate && len(m) == 3 {
		if t, err := strconv.Atoi(m[1]); err == nil && t > 0 {
			track = t
		}
		rest = strings.TrimSpace(m[2])
	}
	if parts := strings.SplitN(rest, " - ", 2); len(parts) == 2 {
		a := strings.TrimSpace(parts[0])
		t := strings.TrimSpace(parts[1])
		if a != "" && t != "" {
			return track, a, t
		}
	}
	return track, "", rest
}

// DisambiguatePath appends " (2)", " (3)", ... before the extension if dst already exists on disk.
func DisambiguatePath(dst string) string {
	if _, err := os.Lstat(dst); os.IsNotExist(err) {
		return dst
	}
	ext := filepath.Ext(dst)
	stem := strings.TrimSuffix(dst, ext)
	for i := 2; i <= 999; i++ {
		cand := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if _, err := os.Lstat(cand); os.IsNotExist(err) {
			return cand
		}
	}
	return dst
}
