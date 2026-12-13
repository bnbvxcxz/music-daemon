// Package worker tests for Chunk 6 stat-keyed loudness_cache lookup.
package worker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/store"
)

type stubLoudnessDriver struct {
	gain string
	peak string
	size int64
	mt   int64
}

type stubLoudnessConn struct {
	drv *stubLoudnessDriver
}

func (c *stubLoudnessConn) Prepare(_ string) (driver.Stmt, error) { return nil, nil }
func (c *stubLoudnessConn) Close() error                          { return nil }
func (c *stubLoudnessConn) Begin() (driver.Tx, error)             { return nil, nil }
func (c *stubLoudnessConn) QueryContext(_ context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(q, "FROM loudness_cache") && len(args) == 3 {
		if s, ok := args[1].Value.(int64); ok && s == c.drv.size {
			if m, ok2 := args[2].Value.(int64); ok2 && m == c.drv.mt {
				return &stubLoudnessRows{vals: [][]driver.Value{{c.drv.gain, c.drv.peak}}}, nil
			}
		}
	}
	return &stubLoudnessRows{}, nil
}

type stubLoudnessRows struct {
	vals [][]driver.Value
	idx  int
}

func (r *stubLoudnessRows) Columns() []string { return []string{"gain_db", "peak"} }
func (r *stubLoudnessRows) Close() error      { return nil }
func (r *stubLoudnessRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.vals) {
		return io.EOF
	}
	copy(dest, r.vals[r.idx])
	r.idx++
	return nil
}

type stubLoudnessConnector struct{ drv *stubLoudnessDriver }

func (c stubLoudnessConnector) Connect(context.Context) (driver.Conn, error) {
	return &stubLoudnessConn{drv: c.drv}, nil
}
func (c stubLoudnessConnector) Driver() driver.Driver { return nil }

func TestComputeReplayGainCachedHitSkipsFFmpeg(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	f := filepath.Join(dir, "track.flac")
	if err := os.WriteFile(f, []byte("audio-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}

	drv := &stubLoudnessDriver{
		gain: "-7.25 dB",
		peak: "0.950000",
		size: info.Size(),
		mt:   info.ModTime().UnixNano(),
	}
	db := sql.OpenDB(stubLoudnessConnector{drv: drv})
	defer db.Close()

	// Pass nonexistent ffmpeg binary to prove cache hit never spawns ffmpeg.
	gain, peak, err := ComputeReplayGainCachedWithTracks(context.Background(), store.New(db).Tracks(), "/nonexistent/ffmpeg-bin", f)
	if err != nil {
		t.Fatalf("expected cache hit, got err: %v", err)
	}
	if gain != "-7.25 dB" || peak != "0.950000" {
		t.Fatalf("unexpected cached values: gain=%q peak=%q", gain, peak)
	}
}
