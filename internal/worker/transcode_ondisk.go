package worker

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// Post-quarantine on-disk transcode modes.
const (
	TranscodeModeOff          = ""
	TranscodeModeFLACStandard = "flac-standard"
	TranscodeModeOpus         = "opus"
	TranscodeModeMP3          = "mp3"
)

// NormalizeOnDiskTranscodeMode normalizes the post-quarantine transcode setting.
func NormalizeOnDiskTranscodeMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case TranscodeModeFLACStandard:
		return TranscodeModeFLACStandard
	case TranscodeModeOpus:
		return TranscodeModeOpus
	case TranscodeModeMP3:
		return TranscodeModeMP3
	default:
		return TranscodeModeOff
	}
}

// TranscodeStagedAudio optionally downsamples hi-res FLAC or transcodes FLAC to Opus/MP3
// in-place inside staging after quarantine validation and before promoteStagedTrack.
func TranscodeStagedAudio(ctx context.Context, ffmpegBin, srcPath, mode string, tags tagger.AudioTags, guard *tagger.PathGuard) (string, error) {
	mode = NormalizeOnDiskTranscodeMode(mode)
	if mode == TranscodeModeOff {
		return srcPath, nil
	}
	ext := strings.ToLower(filepath.Ext(srcPath))
	if ext != ".flac" {
		return srcPath, nil
	}
	if mode == TranscodeModeFLACStandard && tags.BitDepth <= 16 && tags.SampleRate <= 48000 {
		return srcPath, nil
	}
	if guard != nil {
		if _, err := guard.AssertWritablePath(srcPath); err != nil {
			return "", fmt.Errorf("transcode staged guard: %w", err)
		}
	}
	if strings.TrimSpace(ffmpegBin) == "" {
		ffmpegBin = "ffmpeg"
	}

	var targetExt string
	var codecArgs []string
	switch mode {
	case TranscodeModeFLACStandard:
		targetExt = ".flac"
		codecArgs = []string{"-c:a", "flac", "-sample_fmt", "s16", "-ar", "44100"}
	case TranscodeModeOpus:
		targetExt = ".opus"
		codecArgs = []string{"-c:a", "libopus", "-b:a", "192k"}
	case TranscodeModeMP3:
		targetExt = ".mp3"
		codecArgs = []string{"-c:a", "libmp3lame", "-b:a", "320k", "-id3v2_version", "3"}
	default:
		return srcPath, nil
	}

	dir := filepath.Dir(srcPath)
	base := strings.TrimSuffix(filepath.Base(srcPath), filepath.Ext(srcPath))
	tmpFile, err := os.CreateTemp(dir, "."+base+".ffmpeg-transcode-*"+targetExt)
	if err != nil {
		return "", fmt.Errorf("create temp transcode file: %w", err)
	}
	tmpPath := tmpFile.Name()
	_ = tmpFile.Close()

	args := make([]string, 0, 12+len(codecArgs))
	args = append(args, "-v", "error", "-y", "-i", srcPath, "-vn", "-map_metadata", "0")
	args = append(args, codecArgs...)
	args = append(args, tmpPath)

	var stderr bytes.Buffer
	callCtx, cancel := context.WithTimeout(ctx, ffmpegCallTimeout)
	defer cancel()
	cmd := exec.CommandContext(callCtx, ffmpegBin, args...)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if rmErr := os.Remove(tmpPath); rmErr != nil && !os.IsNotExist(rmErr) {
			domain.Debugf("transcode remove temp %s: %v", tmpPath, rmErr)
		}
		return "", fmt.Errorf("ffmpeg transcode (%s): %w (%s)", mode, err, strings.TrimSpace(stderr.String()))
	}
	info, sErr := os.Stat(tmpPath)
	if sErr != nil || info.Size() == 0 {
		if rmErr := os.Remove(tmpPath); rmErr != nil && !os.IsNotExist(rmErr) {
			domain.Debugf("transcode remove empty temp %s: %v", tmpPath, rmErr)
		}
		return "", fmt.Errorf("ffmpeg transcode (%s) produced empty output", mode)
	}

	outPath := strings.TrimSuffix(srcPath, filepath.Ext(srcPath)) + targetExt
	if err := tagger.MoveFileOverwrite(ctx, tmpPath, outPath, guard); err != nil {
		if rmErr := os.Remove(tmpPath); rmErr != nil && !os.IsNotExist(rmErr) {
			domain.Debugf("transcode remove temp %s: %v", tmpPath, rmErr)
		}
		return "", fmt.Errorf("move transcoded staged file: %w", err)
	}
	if outPath != srcPath {
		if guard == nil {
			if rmErr := os.Remove(srcPath); rmErr != nil && !os.IsNotExist(rmErr) {
				domain.Debugf("transcode remove source %s: %v", srcPath, rmErr)
			}
		} else if _, err := guard.AssertWritablePath(srcPath); err == nil {
			if rmErr := os.Remove(srcPath); rmErr != nil && !os.IsNotExist(rmErr) {
				domain.Debugf("transcode remove source %s: %v", srcPath, rmErr)
			}
		}
	}
	return outPath, nil
}
