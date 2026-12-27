// Package worker provides CUE sheet parsing and single-file lossless image splitting in STAGING_ROOT.
package worker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/japanese"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
)

// CueTrack represents CueTrack data.
type CueTrack struct {
	Number    int
	Title     string
	Performer string
	File      string
	PreGapSec float64
	StartSec  float64
	EndSec    float64
}

var (
	cueFileRe    = regexp.MustCompile(`(?i)^\s*FILE\s+"([^"]+)"`)
	cueTrackRe   = regexp.MustCompile(`(?i)^\s*TRACK\s+(\d+)\s+AUDIO\b`)
	cueIndex00Re = regexp.MustCompile(`(?i)^\s*INDEX\s+00\s+(\d+):(\d+):(\d+)`)
	cueIndexRe   = regexp.MustCompile(`(?i)^\s*INDEX\s+01\s+(\d+):(\d+):(\d+)`)
	cueTitleRe   = regexp.MustCompile(`(?i)^\s*TITLE\s+"?(.+?)"?\s*$`)
	cuePerfRe    = regexp.MustCompile(`(?i)^\s*PERFORMER\s+"?(.+?)"?\s*$`)
)

func decodeCUEBytes(raw []byte) string {
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if utf8.Valid(raw) {
		return string(raw)
	}
	decoders := []encoding.Encoding{
		japanese.ShiftJIS,
		simplifiedchinese.GBK,
		charmap.Windows1251,
		charmap.Windows1252,
	}
	for _, enc := range decoders {
		decoded, _, err := transform.Bytes(enc.NewDecoder(), raw)
		if err == nil && utf8.Valid(decoded) && !bytes.ContainsRune(decoded, '\uFFFD') {
			return string(decoded)
		}
	}
	return string(raw)
}

func parseCUETimestamp(mmStr, ssStr, ffStr string) float64 {
	mm, _ := strconv.Atoi(mmStr)
	ss, _ := strconv.Atoi(ssStr)
	ff, _ := strconv.Atoi(ffStr)
	return float64(mm*60+ss) + float64(ff)/75.0
}

// ParseCueSheet performs ParseCueSheet.
func ParseCueSheet(cuePath string) ([]CueTrack, error) {
	const maxCueBytes = 1 << 20 // 1 MiB
	f, err := os.Open(cuePath)
	if err != nil {
		return nil, fmt.Errorf("read cue file: %w", err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxCueBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read cue file: %w", err)
	}
	if len(raw) > maxCueBytes {
		return nil, fmt.Errorf("cue file exceeds %d bytes", maxCueBytes)
	}

	var tracks []CueTrack
	seenNums := make(map[int]bool)
	var cur *CueTrack
	var curFile string
	sc := bufio.NewScanner(strings.NewReader(decodeCUEBytes(raw)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if m := cueFileRe.FindStringSubmatch(line); len(m) == 2 {
			curFile = strings.TrimSpace(m[1])
			continue
		}
		if m := cueTrackRe.FindStringSubmatch(line); len(m) == 2 {
			if cur != nil {
				tracks = append(tracks, *cur)
			}
			n, _ := strconv.Atoi(m[1])
			if n <= 0 {
				return nil, fmt.Errorf("invalid cue track number %d", n)
			}
			if seenNums[n] {
				return nil, fmt.Errorf("duplicate cue track number %d", n)
			}
			seenNums[n] = true
			cur = &CueTrack{Number: n, File: curFile}
			continue
		}
		if cur == nil {
			continue
		}
		switch {
		case cueTitleRe.MatchString(line):
			m := cueTitleRe.FindStringSubmatch(line)
			cur.Title = strings.Trim(m[1], `"`)
		case cuePerfRe.MatchString(line):
			m := cuePerfRe.FindStringSubmatch(line)
			cur.Performer = strings.Trim(m[1], `"`)
		case cueIndex00Re.MatchString(line):
			m := cueIndex00Re.FindStringSubmatch(line)
			cur.PreGapSec = parseCUETimestamp(m[1], m[2], m[3])
		case cueIndexRe.MatchString(line):
			m := cueIndexRe.FindStringSubmatch(line)
			cur.StartSec = parseCUETimestamp(m[1], m[2], m[3])
		}
	}
	if cur != nil {
		tracks = append(tracks, *cur)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("scan cue file: %w", err)
	}
	for i := 0; i+1 < len(tracks); i++ {
		if tracks[i].File != tracks[i+1].File {
			continue
		}
		endAt := tracks[i+1].StartSec
		if tracks[i+1].PreGapSec > tracks[i].StartSec && tracks[i+1].PreGapSec < endAt {
			endAt = tracks[i+1].PreGapSec
		}
		if endAt > tracks[i].StartSec {
			tracks[i].EndSec = endAt
		}
	}
	return tracks, nil
}

func resolveCueTrackSource(cueDir, realCueDir, trackFile, fallback string) string {
	if trackFile == "" {
		return fallback
	}
	cand := filepath.Clean(filepath.Join(cueDir, trackFile))
	realCand, err := filepath.EvalSymlinks(cand)
	if err != nil {
		return fallback
	}
	rel, relErr := filepath.Rel(realCueDir, realCand)
	if relErr != nil || filepath.IsAbs(rel) || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fallback
	}
	info, sErr := os.Stat(realCand)
	if sErr != nil || !info.Mode().IsRegular() {
		return fallback
	}
	return realCand
}

// SplitCueImage performs SplitCueImage.
func SplitCueImage(ctx context.Context, ffmpegBin, cuePath, imagePath, outDir string) ([]string, error) {
	if strings.TrimSpace(ffmpegBin) == "" {
		ffmpegBin = "ffmpeg"
	}
	tracks, err := ParseCueSheet(cuePath)
	if err != nil {
		return nil, err
	}
	if len(tracks) == 0 {
		return nil, fmt.Errorf("no tracks found in cue sheet %s", cuePath)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("mkdir cuesplit output: %w", err)
	}
	cueDir := filepath.Clean(filepath.Dir(cuePath))
	realCueDir, err := filepath.EvalSymlinks(cueDir)
	if err != nil {
		return nil, fmt.Errorf("resolve cue dir: %w", err)
	}
	var outPaths []string
	for _, tr := range tracks {
		src := resolveCueTrackSource(cueDir, realCueDir, tr.File, imagePath)
		outFile := filepath.Join(outDir, fmt.Sprintf("%02d.flac", tr.Number))
		args := []string{"-v", "error", "-y", "-ss", fmt.Sprintf("%.3f", tr.StartSec)}
		if tr.EndSec > tr.StartSec {
			args = append(args, "-to", fmt.Sprintf("%.3f", tr.EndSec))
		}
		args = append(args, "-i", src, "-vn", "-c:a", "flac", outFile)
		callCtx, cancel := context.WithTimeout(ctx, ffmpegCallTimeout)
		cmd := exec.CommandContext(callCtx, ffmpegBin, args...)
		outBuf := &boundedBuffer{limit: maxSubprocessOutputBytes}
		cmd.Stdout = outBuf
		cmd.Stderr = outBuf
		err := cmd.Run()
		cancel()
		if err != nil {
			_ = os.Remove(outFile)
			for _, p := range outPaths {
				_ = os.Remove(p)
			}
			return nil, fmt.Errorf("split cue track %d: %w (%s)", tr.Number, err, strings.TrimSpace(outBuf.String()))
		}
		outPaths = append(outPaths, outFile)
	}
	return outPaths, nil
}
