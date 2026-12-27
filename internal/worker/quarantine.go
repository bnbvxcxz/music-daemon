package worker

import (
	"bytes"
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	ErrDurationReview     = errors.New("duration mismatch within review band")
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

const streamVerdictCacheMax = 512

type streamVerdictKey struct {
	path    string
	size    int64
	mtimeNs int64
}

type streamVerdictVal struct {
	key   streamVerdictKey
	probe StreamProbe
	err   error
}

type streamVerdictCache struct {
	mu    sync.Mutex
	items map[streamVerdictKey]*list.Element
	order *list.List
}

var globalStreamVerdictCache = &streamVerdictCache{
	items: make(map[streamVerdictKey]*list.Element, 64),
	order: list.New(),
}

func (c *streamVerdictCache) get(path string, size, mtimeNs int64) (StreamProbe, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := streamVerdictKey{path: path, size: size, mtimeNs: mtimeNs}
	el, ok := c.items[k]
	if !ok {
		return StreamProbe{}, false, nil
	}
	c.order.MoveToFront(el)
	val := el.Value.(streamVerdictVal)
	return val.probe, true, val.err
}

func (c *streamVerdictCache) put(path string, size, mtimeNs int64, probe StreamProbe, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := streamVerdictKey{path: path, size: size, mtimeNs: mtimeNs}
	if el, ok := c.items[k]; ok {
		el.Value = streamVerdictVal{key: k, probe: probe, err: err}
		c.order.MoveToFront(el)
		return
	}
	el := c.order.PushFront(streamVerdictVal{key: k, probe: probe, err: err})
	c.items[k] = el
	for c.order.Len() > streamVerdictCacheMax {
		back := c.order.Back()
		if back == nil {
			break
		}
		c.order.Remove(back)
		delete(c.items, back.Value.(streamVerdictVal).key)
	}
}

// VerifyStream implements VerifyStream.
func (c FFmpegStreamChecker) VerifyStream(ctx context.Context, path string) (StreamProbe, error) {
	var fileSize, fileMtimeNs int64
	var hasStat bool
	if info, statErr := os.Stat(path); statErr == nil {
		fileSize = info.Size()
		fileMtimeNs = info.ModTime().UnixNano()
		hasStat = true
		if cachedProbe, ok, cachedErr := globalStreamVerdictCache.get(path, fileSize, fileMtimeNs); ok {
			return cachedProbe, cachedErr
		}
	}

	vCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	ctx = vCtx
	ffprobe := c.FFprobeBin
	if ffprobe == "" {
		ffprobe = "ffprobe"
	}
	probe, checked, err := runFFprobeStream(ctx, ffprobe, path, hasStat, fileSize)
	if err != nil || !checked {
		return probe, err
	}

	ffmpeg := c.FFmpegBin
	if ffmpeg == "" {
		ffmpeg = "ffmpeg"
	}
	checked, decErr := verifyFFmpegDecode(ctx, ffmpeg, path, probe.DurationMS)
	if decErr != nil {
		if hasStat && errors.Is(decErr, ErrCorruptAudio) {
			globalStreamVerdictCache.put(path, fileSize, fileMtimeNs, probe, decErr)
		}
		return probe, decErr
	}
	if !checked {
		return probe, nil
	}
	if isLosslessCodecOrExt(probe.Codec, path) && probe.DurationMS >= 10000 {
		populateLosslessSpectralProbe(ctx, ffmpeg, path, &probe)
	}
	if hasStat {
		globalStreamVerdictCache.put(path, fileSize, fileMtimeNs, probe, nil)
	}
	return probe, nil
}

func runFFprobeStream(ctx context.Context, ffprobe, path string, hasStat bool, fileSize int64) (StreamProbe, bool, error) {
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
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) || ctx.Err() != nil {
			return StreamProbe{}, false, nil //nolint:nilerr // treat missing/timed-out ffprobe as unchecked
		}
		return StreamProbe{}, false, fmt.Errorf("%w: ffprobe failed: %w (%s)", ErrCorruptAudio, err, strings.TrimSpace(errBuf.String()))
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
		return StreamProbe{}, false, fmt.Errorf("%w: decode ffprobe: %w", ErrCorruptAudio, err)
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
		return probe, false, fmt.Errorf("%w: no audio stream found", ErrCorruptAudio)
	}
	if probe.DurationMS <= 0 {
		if d, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil && d > 0 {
			probe.DurationMS = int(d * 1000)
		}
	}
	if probe.DurationMS <= 0 {
		return probe, false, fmt.Errorf("%w: zero duration audio stream", ErrCorruptAudio)
	}
	if probe.BitrateKbps <= 0 {
		if br, err := strconv.ParseInt(parsed.Format.BitRate, 10, 64); err == nil && br > 0 {
			probe.BitrateKbps = int(br / 1000)
		}
	}
	if hasStat && fileSize > 0 && probe.DurationMS > 0 {
		probe.EffectiveBitrateKbps = int((fileSize * 8) / int64(probe.DurationMS))
	}
	return probe, true, nil
}

func parseAstatsRMSLine(line string) (float64, bool) {
	if !strings.Contains(line, "RMS level dB:") {
		return 0, false
	}
	parts := strings.Split(line, "RMS level dB:")
	if len(parts) <= 1 {
		return 0, false
	}
	raw := strings.TrimSpace(parts[1])
	if raw == "-inf" {
		return -120, true
	}
	if v, err := strconv.ParseFloat(raw, 64); err == nil {
		return v, true
	}
	return 0, false
}

var activeFFmpegDecodes atomic.Int64

func canSplitFFmpegDecode(durationMS int) bool {
	if durationMS < 90000 {
		return false
	}
	cpus := runtime.GOMAXPROCS(0)
	if cpus < 2 {
		return false
	}
	return activeFFmpegDecodes.Load()+2 <= int64(cpus)
}

func verifyFFmpegDecode(ctx context.Context, ffmpeg, path string, durationMS int) (bool, error) {
	if canSplitFFmpegDecode(durationMS) {
		halfSec := float64(durationMS) / 2000.0
		t1 := fmt.Sprintf("%.3f", halfSec+2.0)
		ss2 := fmt.Sprintf("%.3f", max(0.0, halfSec-2.0))
		type segRes struct {
			checked bool
			err     error
		}
		ch := make(chan segRes, 2)
		go func() {
			ok, err := runFFmpegDecodeSegment(ctx, ffmpeg, path, "", t1)
			ch <- segRes{checked: ok, err: err}
		}()
		go func() {
			ok, err := runFFmpegDecodeSegment(ctx, ffmpeg, path, ss2, "")
			ch <- segRes{checked: ok, err: err}
		}()
		r1, r2 := <-ch, <-ch
		if r1.err == nil && r2.err == nil && r1.checked && r2.checked {
			return true, nil
		}
		if ctx.Err() != nil {
			return false, nil //nolint:nilerr // treat canceled/timed-out context as unchecked
		}
		// Fall back to full single-pass decode if either slice is inconclusive or errors.
	}
	return runFFmpegDecodeSegment(ctx, ffmpeg, path, "", "")
}

func runFFmpegDecodeSegment(ctx context.Context, ffmpeg, path, ss, dur string) (bool, error) {
	activeFFmpegDecodes.Add(1)
	defer activeFFmpegDecodes.Add(-1)

	args := make([]string, 0, 16)
	args = append(args, "-v", "error", "-err_detect", "crccheck")
	if ss != "" {
		args = append(args, "-ss", ss)
	}
	args = append(args, "-i", path)
	if dur != "" {
		args = append(args, "-t", dur)
	}
	args = append(args, "-map", "0:a:0?", "-progress", "pipe:1", "-f", "null", "-")

	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	stderrStr := strings.TrimSpace(errBuf.String())
	if err == nil && stderrStr == "" {
		return true, nil
	}
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) || ctx.Err() != nil {
		return false, nil //nolint:nilerr // treat missing/timed-out ffmpeg as unchecked
	}
	decodedUS := parseFFmpegProgressUS(outBuf.String())
	if decodedUS <= 0 {
		// No audio decoded before failure -> treat I/O/mount/startup failure as unchecked.
		return false, nil
	}
	if err != nil {
		return true, fmt.Errorf("%w: ffmpeg decode failed at %dus: %w (%s)", ErrCorruptAudio, decodedUS, err, stderrStr)
	}
	return true, fmt.Errorf("%w: ffmpeg decode error at %dus (%s)", ErrCorruptAudio, decodedUS, stderrStr)
}

func parseFFmpegProgressUS(progress string) int64 {
	var maxUS int64
	for _, line := range strings.Split(progress, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "out_time_us=") {
			continue
		}
		raw := strings.TrimPrefix(line, "out_time_us=")
		if raw == "" || raw == "N/A" {
			continue
		}
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > maxUS {
			maxUS = v
		}
	}
	return maxUS
}

func populateLosslessSpectralProbe(ctx context.Context, ffmpegBin, path string, probe *StreamProbe) {
	cmd := exec.CommandContext(ctx, ffmpegBin,
		"-hide_banner", "-nostats",
		"-i", path,
		"-filter_complex", "[0:a:0]asplit=3[b1][b2][b3];[b1]atrim=0:30,lowpass=f=15000,astats=metadata=0:reset=0[o1];[b2]atrim=0:30,highpass=f=10000,lowpass=f=15000,astats=metadata=0:reset=0[o2];[b3]atrim=0:30,highpass=f=16500,astats=metadata=0:reset=0[o3]",
		"-map", "[o1]", "-f", "null", "-",
		"-map", "[o2]", "-f", "null", "-",
		"-map", "[o3]", "-f", "null", "-",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return
	}
	lowDB, midDB, highDB, ok := parseSinglePassAstatsRMS(string(out))
	if ok {
		probe.SpectralLowDB = lowDB
		probe.SpectralMidDB = midDB
		probe.SpectralHighDB = highDB
		probe.HasSpectral = true
	}
}

func parseSinglePassAstatsRMS(output string) (lowDB, midDB, highDB float64, ok bool) {
	type bandStat struct {
		inOverall bool
		rms       float64
		hasRMS    bool
	}
	bands := make(map[int]*bandStat)
	for _, line := range strings.Split(output, "\n") {
		idx := strings.Index(line, "[Parsed_astats_")
		if idx < 0 {
			continue
		}
		rest := line[idx+len("[Parsed_astats_"):]
		sp := strings.IndexByte(rest, ' ')
		if sp <= 0 {
			continue
		}
		id, err := strconv.Atoi(rest[:sp])
		if err != nil {
			continue
		}
		st, exists := bands[id]
		if !exists {
			st = &bandStat{}
			bands[id] = st
		}
		if strings.Contains(line, "] Overall") {
			st.inOverall = true
			continue
		}
		if val, pOK := parseAstatsRMSLine(line); pOK && (st.inOverall || !st.hasRMS) {
			st.rms = val
			st.hasRMS = true
		}
	}
	if len(bands) < 3 {
		return -90, -90, -90, false
	}
	ids := make([]int, 0, len(bands))
	for id, st := range bands {
		if st.hasRMS {
			ids = append(ids, id)
		}
	}
	if len(ids) < 3 {
		return -90, -90, -90, false
	}
	sort.Ints(ids)
	return bands[ids[0]].rms, bands[ids[1]].rms, bands[ids[2]].rms, true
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

	tmp, err := tagger.CreateTempFile(filepath.Dir(dst), ".quarantine-copy-")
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
	return QuarantineArtifactGuarded(path, quarantineDir, nil)
}

// QuarantineArtifactGuarded moves a rejected staged file into quarantineDir (or deletes
// it if empty) after verifying PathGuard writability on source and destination.
func QuarantineArtifactGuarded(path, quarantineDir string, guard *tagger.PathGuard) (string, error) {
	if guard != nil {
		if _, err := guard.AssertWritablePath(path); err != nil {
			return "", err
		}
		if strings.TrimSpace(quarantineDir) != "" {
			if ro, rErr := guard.IsReadOnlyPath(quarantineDir); rErr != nil {
				return "", rErr
			} else if ro {
				return "", fmt.Errorf("%w: quarantine dir %s", tagger.ErrReadOnlyPath, quarantineDir)
			}
		}
	}
	if strings.TrimSpace(quarantineDir) == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("remove quarantined artifact %s: %w", path, err)
		}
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
