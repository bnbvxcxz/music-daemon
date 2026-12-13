package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/matcher"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

// Sentinel errors returned during quarantine validation.
var (
	// ErrQuarantined holds the ErrQuarantined value.
	ErrQuarantined        = errors.New("downloaded file quarantined")
	ErrUnsupportedMedia   = errors.New("disguised or unsupported media container")
	ErrCorruptAudio       = errors.New("corrupt or truncated audio stream")
	ErrDurationMismatch   = errors.New("duration mismatch exceeds tolerance")
	ErrImplausibleBitrate = errors.New("implausible audio bitrate")
	ErrFakeLossless       = errors.New("suspected lossy-to-lossless transcode")
)

// StreamProbe holds verified duration and stream metadata from ffprobe/ffmpeg.
type StreamProbe struct {
	HasAudioStream       bool
	DurationMS           int
	Codec                string
	BitrateKbps          int
	EffectiveBitrateKbps int
	Channels             int
	SampleRate           int
	SpectralLowDB        float64
	SpectralMidDB        float64
	SpectralHighDB       float64
	HasSpectral          bool
}

// StreamChecker represents StreamChecker data.
type StreamChecker interface {
	VerifyStream(ctx context.Context, path string) (StreamProbe, error)
}

// FFmpegStreamChecker represents FFmpegStreamChecker data.
type FFmpegStreamChecker struct {
	FFprobeBin string
	FFmpegBin  string
}

// VerifyStream implements VerifyStream.
func (c FFmpegStreamChecker) VerifyStream(ctx context.Context, path string) (StreamProbe, error) {
	vCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	ctx = vCtx
	ffprobe := c.FFprobeBin
	if ffprobe == "" {
		ffprobe = "ffprobe"
	}
	cmd := exec.CommandContext(ctx, ffprobe,
		"-v", "error",
		"-print_format", "json",
		"-show_format",
		"-show_streams",
		"--",
		path,
	)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return StreamProbe{}, fmt.Errorf("%w: ffprobe failed: %w (%s)", ErrCorruptAudio, err, strings.TrimSpace(errBuf.String()))
	}

	var parsed struct {
		Format struct {
			Duration string `json:"duration"`
			BitRate  string `json:"bit_rate"`
		} `json:"format"`
		Streams []struct {
			CodecType  string `json:"codec_type"`
			CodecName  string `json:"codec_name"`
			Duration   string `json:"duration"`
			BitRate    string `json:"bit_rate"`
			Channels   int    `json:"channels"`
			SampleRate string `json:"sample_rate"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		return StreamProbe{}, fmt.Errorf("%w: decode ffprobe: %w", ErrCorruptAudio, err)
	}

	var probe StreamProbe
	for _, st := range parsed.Streams {
		if st.CodecType == "audio" {
			probe.HasAudioStream = true
			probe.Codec = st.CodecName
			probe.Channels = st.Channels
			if sr, err := strconv.Atoi(strings.TrimSpace(st.SampleRate)); err == nil && sr > 0 {
				probe.SampleRate = sr
			}
			if d, err := strconv.ParseFloat(st.Duration, 64); err == nil && d > 0 {
				probe.DurationMS = int(d * 1000)
			}
			if br, err := strconv.ParseInt(st.BitRate, 10, 64); err == nil && br > 0 {
				probe.BitrateKbps = int(br / 1000)
			}
			break
		}
	}
	if !probe.HasAudioStream {
		return probe, fmt.Errorf("%w: no audio stream found", ErrCorruptAudio)
	}
	if probe.DurationMS <= 0 {
		if d, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil && d > 0 {
			probe.DurationMS = int(d * 1000)
		}
	}
	if probe.DurationMS <= 0 {
		return probe, fmt.Errorf("%w: zero duration audio stream", ErrCorruptAudio)
	}
	if probe.BitrateKbps <= 0 {
		if br, err := strconv.ParseInt(parsed.Format.BitRate, 10, 64); err == nil && br > 0 {
			probe.BitrateKbps = int(br / 1000)
		}
	}
	if info, statErr := os.Stat(path); statErr == nil && info.Size() > 0 && probe.DurationMS > 0 {
		probe.EffectiveBitrateKbps = int((info.Size() * 8) / int64(probe.DurationMS))
	}

	ffmpeg := c.FFmpegBin
	if ffmpeg == "" {
		ffmpeg = "ffmpeg"
	}
	decCmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-i", path, "-f", "null", "-")
	var decErr bytes.Buffer
	decCmd.Stderr = &decErr
	if err := decCmd.Run(); err != nil {
		return probe, fmt.Errorf("%w: ffmpeg decode failed: %w (%s)", ErrCorruptAudio, err, strings.TrimSpace(decErr.String()))
	}
	if strings.TrimSpace(decErr.String()) != "" {
		return probe, fmt.Errorf("%w: ffmpeg decode error (%s)", ErrCorruptAudio, strings.TrimSpace(decErr.String()))
	}
	if isLosslessCodecOrExt(probe.Codec, path) && probe.DurationMS >= 10000 {
		populateLosslessSpectralProbe(ctx, ffmpeg, path, &probe)
	}
	return probe, nil
}

func populateLosslessSpectralProbe(ctx context.Context, ffmpegBin, path string, probe *StreamProbe) {
	lowDB, ok1 := measureAudioBandRMS(ctx, ffmpegBin, path, "lowpass=f=15000")
	midDB, ok2 := measureAudioBandRMS(ctx, ffmpegBin, path, "highpass=f=10000,lowpass=f=15000")
	highDB, ok3 := measureAudioBandRMS(ctx, ffmpegBin, path, "highpass=f=16500")
	if ok1 && ok2 && ok3 {
		probe.SpectralLowDB = lowDB
		probe.SpectralMidDB = midDB
		probe.SpectralHighDB = highDB
		probe.HasSpectral = true
	}
}

func measureAudioBandRMS(ctx context.Context, ffmpegBin, path, filter string) (float64, bool) {
	cmd := exec.CommandContext(ctx, ffmpegBin, "-hide_banner", "-nostats", "-t", "30", "-i", path, "-af", filter+",astats=metadata=0:reset=0", "-f", "null", "-")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return -90, false
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "RMS level dB:") {
			parts := strings.Split(line, "RMS level dB:")
			if len(parts) > 1 {
				raw := strings.TrimSpace(parts[1])
				if raw == "-inf" {
					return -120, true
				}
				if v, pErr := strconv.ParseFloat(raw, 64); pErr == nil {
					return v, true
				}
			}
		}
	}
	return -90, false
}

func isSilenceExempt(path, titleHint string) bool {
	return strings.Contains(strings.ToLower(titleHint), "[silence]") ||
		strings.Contains(strings.ToLower(filepath.Base(path)), "[silence]")
}

func isLosslessCodecOrExt(codec, path string) bool {
	c := strings.ToLower(strings.TrimSpace(codec))
	switch c {
	case "flac", "alac", "wavpack", "ape":
		return true
	}
	if strings.HasPrefix(c, "pcm_") {
		return true
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".flac", ".alac", ".wav", ".aiff", ".aif", ".wv":
		return true
	}
	return false
}

// QuarantineValidator enforces multi-layer integrity checks on untrusted staged files.
type QuarantineValidator struct {
	Checker StreamChecker
}

// NewQuarantineValidator performs NewQuarantineValidator.
func NewQuarantineValidator() *QuarantineValidator {
	return &QuarantineValidator{Checker: FFmpegStreamChecker{}}
}

// Validate implements Validate.
func (v *QuarantineValidator) Validate(ctx context.Context, path string, expectedDurationMS int) (StreamProbe, error) {
	return v.ValidateWithContext(ctx, path, expectedDurationMS, "")
}

// ValidateWithContext implements ValidateWithContext.
func (v *QuarantineValidator) ValidateWithContext(ctx context.Context, path string, expectedDurationMS int, titleHint string) (StreamProbe, error) {
	info, err := os.Stat(path)
	if err != nil {
		return StreamProbe{}, fmt.Errorf("%w: %w", ErrQuarantined, err)
	}
	if info.Size() == 0 {
		return StreamProbe{}, fmt.Errorf("%w: zero-byte file", ErrCorruptAudio)
	}
	if !matcher.IsAudioFile(path) {
		return StreamProbe{}, fmt.Errorf("%w: extension %s not allowed", ErrUnsupportedMedia, filepath.Ext(path))
	}
	if err := checkMagicHeader(path); err != nil {
		return StreamProbe{}, err
	}

	checker := v.Checker
	if checker == nil {
		checker = FFmpegStreamChecker{}
	}
	probe, err := checker.VerifyStream(ctx, path)
	if err != nil {
		return probe, err
	}

	if expectedDurationMS > 0 && probe.DurationMS > 0 {
		diff := probe.DurationMS - expectedDurationMS
		if diff < 0 {
			diff = -diff
		}
		tol := max(30000, expectedDurationMS/2)
		if diff > tol {
			return probe, fmt.Errorf("%w: got %dms, expected %dms", ErrDurationMismatch, probe.DurationMS, expectedDurationMS)
		}
	}
	if err := validateAudioBitrateAndTranscode(probe, info.Size(), path, titleHint); err != nil {
		return probe, err
	}
	return probe, nil
}

func validateAudioBitrateAndTranscode(probe StreamProbe, sizeBytes int64, path, titleHint string) error {
	if isSilenceExempt(path, titleHint) {
		return nil
	}
	if bitrate := probe.BitrateKbps; bitrate > 0 {
		floor := 32
		if isLosslessCodecOrExt(probe.Codec, path) {
			floor = 64
		}
		if bitrate < floor {
			return fmt.Errorf("%w: %d kbps below %d kbps floor", ErrImplausibleBitrate, bitrate, floor)
		}
	}
	return AssessLosslessTranscode(probe, sizeBytes, path, titleHint)
}

// AssessLosslessTranscode checks lossless audio files for obvious lossy-to-lossless
// transcodes using effective stereo bitrate and high-frequency spectral shelf energy.
// Quiet, acoustic, mono, or lo-fi recordings without strong upper-mid energy pass cleanly.
func AssessLosslessTranscode(probe StreamProbe, fileSizeBytes int64, path, titleHint string) error {
	if isSilenceExempt(path, titleHint) || !isLosslessCodecOrExt(probe.Codec, path) {
		return nil
	}
	bitrate := probe.BitrateKbps
	if bitrate <= 0 {
		bitrate = probe.EffectiveBitrateKbps
	}
	if bitrate <= 0 && fileSizeBytes > 0 && probe.DurationMS > 0 {
		bitrate = int((fileSizeBytes * 8) / int64(probe.DurationMS))
	}
	isQuietRecording := probe.HasSpectral && probe.SpectralLowDB < -45.0
	if probe.Channels >= 2 && probe.SampleRate >= 44100 && probe.DurationMS >= 15000 && bitrate > 0 && bitrate < 128 && !isQuietRecording {
		return fmt.Errorf("%w: stereo lossless track has implausible effective bitrate (%d kbps)", ErrFakeLossless, bitrate)
	}
	if probe.HasSpectral && (probe.SampleRate == 0 || probe.SampleRate >= 40000) {
		// Require active energy right below 15kHz so quiet/acoustic/lo-fi tracks never false-trigger.
		if probe.SpectralMidDB > -52.0 && probe.SpectralHighDB < -74.0 && (probe.SpectralMidDB-probe.SpectralHighDB) > 32.0 {
			return fmt.Errorf("%w: sharp >16.5kHz spectral cutoff (10-15kHz %.1f dB vs >16.5kHz %.1f dB)",
				ErrFakeLossless, probe.SpectralMidDB, probe.SpectralHighDB)
		}
	}
	return nil
}

func checkMagicHeader(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open audio file %s: %w", path, err)
	}
	defer f.Close()

	var buf [64]byte
	n, err := io.ReadFull(f, buf[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read audio header: %w", err)
	}
	head := buf[:n]
	if len(head) < 4 {
		return fmt.Errorf("%w: file too small (%d bytes)", ErrCorruptAudio, len(head))
	}

	lower := strings.ToLower(strings.TrimSpace(string(head)))
	for _, bad := range []string{"<!doctype", "<html", "<head", "<body", "<?xml", "#!/", "%pdf-"} {
		if strings.HasPrefix(lower, bad) {
			return fmt.Errorf("%w: disguised text/document payload (%s)", ErrUnsupportedMedia, bad)
		}
	}
	if bytes.HasPrefix(head, []byte("MZ")) || bytes.HasPrefix(head, []byte("\x7fELF")) ||
		bytes.HasPrefix(head, []byte("PK\x03\x04")) || bytes.HasPrefix(head, []byte("Rar!")) ||
		bytes.HasPrefix(head, []byte("7z\xbc\xaf")) || bytes.HasPrefix(head, []byte("\x1f\x8b")) {
		return fmt.Errorf("%w: executable or archive payload disguised as audio", ErrUnsupportedMedia)
	}

	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".flac":
		if !bytes.HasPrefix(head, []byte("fLaC")) && !bytes.HasPrefix(head, []byte("ID3")) {
			return fmt.Errorf("%w: invalid FLAC header", ErrUnsupportedMedia)
		}
	case ".ogg", ".opus":
		if !bytes.HasPrefix(head, []byte("OggS")) {
			return fmt.Errorf("%w: invalid Ogg/Opus header", ErrUnsupportedMedia)
		}
	case ".wav":
		if !bytes.HasPrefix(head, []byte("RIFF")) || (len(head) >= 12 && !bytes.Equal(head[8:12], []byte("WAVE"))) {
			return fmt.Errorf("%w: invalid WAV header", ErrUnsupportedMedia)
		}
	case ".aiff", ".aif":
		if !bytes.HasPrefix(head, []byte("FORM")) || (len(head) >= 12 && !bytes.Equal(head[8:12], []byte("AIFF")) && !bytes.Equal(head[8:12], []byte("AIFC"))) {
			return fmt.Errorf("%w: invalid AIFF header", ErrUnsupportedMedia)
		}
	case ".wv":
		if !bytes.HasPrefix(head, []byte("wvpk")) {
			return fmt.Errorf("%w: invalid WavPack header", ErrUnsupportedMedia)
		}
	case ".m4a", ".alac":
		if len(head) < 8 || !bytes.Equal(head[4:8], []byte("ftyp")) {
			return fmt.Errorf("%w: invalid M4A/ALAC header", ErrUnsupportedMedia)
		}
	case ".mp3":
		hasID3 := bytes.HasPrefix(head, []byte("ID3"))
		hasSync := head[0] == 0xFF && (head[1]&0xE0) == 0xE0
		if !hasID3 && !hasSync {
			return fmt.Errorf("%w: invalid MP3 header", ErrUnsupportedMedia)
		}
	}
	return nil
}

var quarantineRename = os.Rename

func uniqueQuarantinePath(quarantineDir, baseName string) string {
	dst := filepath.Join(quarantineDir, baseName+".quarantined")
	if _, err := os.Stat(dst); errors.Is(err, os.ErrNotExist) {
		return dst
	}
	for i := 0; i < 64; i++ {
		cand := filepath.Join(quarantineDir, fmt.Sprintf("%s.%d.%d.quarantined", baseName, time.Now().UnixNano(), i))
		if _, err := os.Stat(cand); errors.Is(err, os.ErrNotExist) {
			return cand
		}
	}
	return filepath.Join(quarantineDir, fmt.Sprintf("%s.%d.quarantined", baseName, time.Now().UnixNano()))
}

func copyQuarantineFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open source file %s: %w", src, err)
	}
	defer in.Close()

	mode := os.FileMode(0o644)
	if info, statErr := in.Stat(); statErr == nil {
		mode = info.Mode().Perm()
	}

	tmp, err := os.CreateTemp(filepath.Dir(dst), ".quarantine-copy-*")
	if err != nil {
		return fmt.Errorf("create temp download file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("copy to temp download file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp download file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp download file: %w", err)
	}
	_ = os.Chmod(tmpPath, mode)
	if err := os.Rename(tmpPath, dst); err != nil {
		return fmt.Errorf("move download to destination: %w", err)
	}
	_ = tagger.SyncDir(filepath.Dir(dst))
	cleanup = false
	return nil
}

// QuarantineArtifact moves a rejected staged file into quarantineDir (or deletes it if empty).
func QuarantineArtifact(path, quarantineDir string) (string, error) {
	if strings.TrimSpace(quarantineDir) == "" {
		_ = os.Remove(path)
		return "", nil
	}
	if err := os.MkdirAll(quarantineDir, 0o755); err != nil {
		return "", fmt.Errorf("mkdir quarantine dir: %w", err)
	}
	dst := uniqueQuarantinePath(quarantineDir, filepath.Base(path))
	if err := quarantineRename(path, dst); err != nil {
		if errors.Is(err, syscall.EXDEV) {
			if copyErr := copyQuarantineFile(path, dst); copyErr != nil {
				return "", copyErr
			}
			if rmErr := os.Remove(path); rmErr != nil {
				return dst, fmt.Errorf("remove quarantine source %s: %w", path, rmErr)
			}
			return dst, nil
		}
		return "", err
	}
	return dst, nil
}
