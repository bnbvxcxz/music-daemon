package web

import (
	"bytes"
	"context"
	"database/sql/driver"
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
	if out, err := exec.Command("ffmpeg",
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
	if out, err := exec.Command("ffmpeg",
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
	sb := NewStoreBackend(openStubStore(t, state), nil, nil, guard)
	sb.SetDirectoryConfig(DirectoryConfig{MusicRoot: musicDir, StagingRoot: stagingDir})
	sb.SetTagBackend(worker.NewFFmpegTagBackend())

	srv, err := NewServer(sb, guard)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// 1. Stream full file and byte-range request.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/stream/track/1", nil))
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("GET /stream/track/1 = %d len=%d", rec.Code, rec.Body.Len())
	}

	rangeReq := httptest.NewRequest(http.MethodGet, "/stream/track/1", nil)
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
	h.ServeHTTP(specRec, httptest.NewRequest(http.MethodGet, "/tracks/1/spectrogram.png", nil))
	if specRec.Code != http.StatusOK || !bytes.HasPrefix(specRec.Body.Bytes(), []byte("\x89PNG")) {
		t.Fatalf("GET /tracks/1/spectrogram.png = %d len=%d", specRec.Code, specRec.Body.Len())
	}

	// 3. Real transcode check via ffmpeg astats.
	tcRec := httptest.NewRecorder()
	h.ServeHTTP(tcRec, httptest.NewRequest(http.MethodGet, "/tracks/1/transcode-check", nil))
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

	covReq := httptest.NewRequest(http.MethodPost, "/albums/local/1/cover", &mpBuf)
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
	h.ServeHTTP(serveCovRec, httptest.NewRequest(http.MethodGet, "/covers/track/1", nil))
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
