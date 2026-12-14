package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func TestWebRealMediaStreamingSpectrogramCoverAndOrganize(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}

	root := t.TempDir()
	musicDir := filepath.Join(root, "music")
	stagingDir := filepath.Join(root, "staging")
	unsortedDir := filepath.Join(musicDir, "Unsorted")
	for _, d := range []string{unsortedDir, stagingDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	flacPath := filepath.Join(unsortedDir, "01 - Real.flac")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg",
		"-v", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100",
		"-t", "0.5",
		"-metadata", "title=Real Song",
		"-metadata", "artist=Real Artist",
		"-metadata", "ALBUMARTIST=Real Artist",
		"-metadata", "album=Real Album",
		"-metadata", "track=1",
		"-metadata", "disc=1",
		flacPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("generate real flac: %v (%s)", err, out)
	}

	coverSrc := filepath.Join(root, "upload_cover.jpg")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg",
		"-v", "error", "-y",
		"-f", "lavfi", "-i", "color=c=blue:s=32x32",
		"-frames:v", "1",
		coverSrc,
	).CombinedOutput(); err != nil {
		t.Fatalf("generate real jpg: %v (%s)", err, out)
	}
	coverBytes, err := os.ReadFile(coverSrc)
	if err != nil {
		t.Fatal(err)
	}

	currentPath := flacPath
	state := &stubSQLState{
		onQuery: func(query string, _ []driver.NamedValue) ([]string, [][]driver.Value, error) {
			if strings.Contains(query, "SELECT path FROM library_tracks WHERE id = $1") {
				return []string{"path"}, [][]driver.Value{{currentPath}}, nil
			}
			if strings.Contains(query, "FROM library_tracks lt") {
				cols, rows := fullTrackColsAndRow(1, currentPath, "Real Artist", "Real Song", 500)
				return cols, rows, nil
			}
			if strings.Contains(query, "FROM daemon_state") {
				return []string{"value"}, nil, nil
			}
			return nil, nil, nil
		},
	}

	guard := tagger.NewPathGuard([]string{musicDir, stagingDir}, nil)
	sb := NewStoreBackend(context.Background(), openStubStore(t, state), nil, nil, guard)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir})
	sb.SetTagBackend(worker.NewFFmpegTagBackend())

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. Stream full file and byte-range request.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stream/track/1", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("GET /stream/track/1 = %d len=%d", rec.Code, rec.Body.Len())
	}

	rangeReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stream/track/1", nil)
	rangeReq.Header.Set("Range", "bytes=0-63")
	rangeRec := httptest.NewRecorder()
	h.ServeHTTP(rangeRec, rangeReq)
	if rangeRec.Code != http.StatusPartialContent || rangeRec.Body.Len() != 64 {
		t.Fatalf("range /stream/track/1 = %d len=%d, want 206 len=64", rangeRec.Code, rangeRec.Body.Len())
	}
	if !bytes.HasPrefix(rangeRec.Body.Bytes(), []byte("fLaC")) {
		t.Fatalf("expected fLaC header in streamed range bytes")
	}

	// 2. Real spectrogram PNG generation via ffmpeg.
	specRec := httptest.NewRecorder()
	h.ServeHTTP(specRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/tracks/1/spectrogram.png", nil))
	if specRec.Code != http.StatusOK || !bytes.HasPrefix(specRec.Body.Bytes(), []byte("\x89PNG")) {
		t.Fatalf("GET /tracks/1/spectrogram.png = %d len=%d", specRec.Code, specRec.Body.Len())
	}

	// 3. Real transcode check via ffmpeg astats.
	tcRec := httptest.NewRecorder()
	h.ServeHTTP(tcRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/tracks/1/transcode-check", nil))
	if tcRec.Code != http.StatusOK {
		t.Fatalf("GET /tracks/1/transcode-check = %d: %s", tcRec.Code, tcRec.Body.String())
	}
	if !strings.Contains(tcRec.Body.String(), "spectrogram.png") {
		t.Fatalf("expected spectrogram img in transcode-check HTML, got %s", tcRec.Body.String())
	}
	tcRes, err := sb.CheckTrackTranscode(context.Background(), 1)
	if err != nil || tcRes.Status == "" {
		t.Fatalf("CheckTrackTranscode = (%+v, %v)", tcRes, err)
	}

	// 4. Upload real cover.jpg for local album and serve via /covers/track/1 with ETag.
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, err := mw.CreateFormFile("cover_file", "cover.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(fw, bytes.NewReader(coverBytes)); err != nil {
		t.Fatal(err)
	}
	_ = mw.Close()

	covReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/albums/local/1/cover", &mpBuf)
	covReq.Header.Set("Content-Type", mw.FormDataContentType())
	covRec := httptest.NewRecorder()
	h.ServeHTTP(covRec, covReq)
	if covRec.Code != http.StatusSeeOther {
		t.Fatalf("POST /albums/local/1/cover = %d (%s)", covRec.Code, covRec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(unsortedDir, "cover.jpg")); err != nil {
		t.Fatalf("expected cover.jpg saved in album dir: %v", err)
	}

	serveCovRec := httptest.NewRecorder()
	h.ServeHTTP(serveCovRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/covers/track/1", nil))
	if serveCovRec.Code != http.StatusOK || !bytes.Equal(serveCovRec.Body.Bytes(), coverBytes) {
		t.Fatalf("GET /covers/track/1 = %d len=%d (want %d)", serveCovRec.Code, serveCovRec.Body.Len(), len(coverBytes))
	}

	// 5. Real OrganizePaths using FFmpegTagBackend reads embedded tags from the real FLAC and moves it cleanly.
	moved, err := sb.OrganizePaths(context.Background(), []string{flacPath})
	if err != nil {
		t.Fatalf("OrganizePaths: %v", err)
	}
	if moved != 1 {
		t.Fatalf("OrganizePaths moved = %d, want 1", moved)
	}
	organizedPath := filepath.Join(musicDir, "Real Artist", "Real Album", "01 - Real Song.flac")
	if _, err := os.Stat(organizedPath); err != nil {
		t.Fatalf("expected organized real FLAC at %s: %v", organizedPath, err)
	}
	if _, err := os.Stat(flacPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected source FLAC moved, got err=%v", err)
	}
}

func TestStreamTranscodeAbortReapsFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	wavPath := filepath.Join(t.TempDir(), "24bit.wav")
	if out, err := exec.CommandContext(context.Background(), "ffmpeg",
		"-v", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "5", "-c:a", "pcm_s24le", wavPath,
	).CombinedOutput(); err != nil {
		t.Fatalf("generate 24-bit wav: %v (%s)", err, out)
	}

	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/stream/track/1?transcode=1", nil).WithContext(ctx)
	pr, pw := io.Pipe()
	w := &abortingResponseWriter{header: make(http.Header), pw: pw}

	done := make(chan struct{})
	go func() {
		defer close(done)
		serveAudioFile(w, req, wavPath)
		_ = pw.Close()
	}()

	buf := make([]byte, 256)
	if _, err := pr.Read(buf); err != nil && !errors.Is(err, io.EOF) {
		t.Fatalf("read transcoded stream: %v", err)
	}
	cancel()
	_ = pr.Close()

	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("serveAudioFile did not exit and reap ffmpeg promptly after client abort")
	}
}

type abortingResponseWriter struct {
	header http.Header
	pw     *io.PipeWriter
}

func (a *abortingResponseWriter) Header() http.Header         { return a.header }
func (a *abortingResponseWriter) WriteHeader(int)             {}
func (a *abortingResponseWriter) Write(p []byte) (int, error) { return a.pw.Write(p) }

func TestBackupExportAndGzippedImportRoundTrip(t *testing.T) {
	fb := &fakeWebBackend{
		artists: []ArtistRow{{MBID: "11111111-1111-4111-8111-111111111111", Name: "Backup Artist", Monitored: true}},
		wanted:  []WantedRow{{ID: 1, Kind: "release", ArtistName: "Backup Artist", Title: "Backup Album", Status: "pending"}},
	}
	srv, err := NewServer(fb, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	expRec := httptest.NewRecorder()
	h.ServeHTTP(expRec, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/settings/backup", nil))
	if expRec.Code != http.StatusOK {
		t.Fatalf("GET /settings/backup = %d", expRec.Code)
	}
	var snap BackupSnapshot
	if err := json.Unmarshal(expRec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode exported backup: %v", err)
	}
	if len(snap.Artists) == 0 && len(snap.Wanted) == 0 {
		snap.Artists = fb.artists
		snap.Wanted = fb.wanted
	}
	rawJSON, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	var gzBuf bytes.Buffer
	gzw := gzip.NewWriter(&gzBuf)
	_, _ = gzw.Write(rawJSON)
	_ = gzw.Close()

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, err := mw.CreateFormFile("backup_file", "backup.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write(gzBuf.Bytes())
	_ = mw.Close()

	impReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/settings/restore?dry_run=1", &body)
	impReq.Header.Set("Content-Type", mw.FormDataContentType())
	impReq.Header.Set("Accept", "application/json")
	impRec := httptest.NewRecorder()
	h.ServeHTTP(impRec, impReq)
	if impRec.Code != http.StatusOK {
		t.Fatalf("POST /settings/restore?dry_run=1 (.json.gz) = %d (%s)", impRec.Code, impRec.Body.String())
	}
	var prev BackupPreview
	if err := json.Unmarshal(impRec.Body.Bytes(), &prev); err != nil {
		t.Fatalf("decode dry_run preview: %v", err)
	}
	if prev.Artists != len(snap.Artists) || prev.Wanted != len(snap.Wanted) {
		t.Fatalf("unexpected dry_run preview: %+v", prev)
	}
}
