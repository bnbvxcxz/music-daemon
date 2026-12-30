package app

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
)

func TestDeleteAllCorruptTracks(t *testing.T) {
	tmp := t.TempDir()
	rwDir := filepath.Join(tmp, "music")
	roDir := filepath.Join(tmp, "ro")
	if err := os.MkdirAll(rwDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rwFile := filepath.Join(rwDir, "corrupt.flac")
	roFile := filepath.Join(roDir, "ro-corrupt.flac")
	staleFile := filepath.Join(tmp, "removed-root", "gone.flac")
	if err := os.WriteFile(rwFile, []byte("bad"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(roFile, []byte("ro-bad"), 0o644); err != nil {
		t.Fatal(err)
	}

	cols := []string{
		"id", "path", "release_mbid", "recording_mbid", "artist_credit", "album_title",
		"track_title", "disc_number", "track_number", "duration_ms", "read_only",
		"ignore_cutoff", "starred", "lyric_status", "lyric_checked_at", "search_norm",
		"created_at", "format", "bitrate_kbps", "bit_depth", "sample_rate", "size_bytes",
		"genres", "release_group_mbid", "release_track_mbid", "album_artist", "year",
		"ctime", "ignore_mb_matching",
	}
	makeRow := func(id int64, p string, ro bool) []driver.Value {
		return []driver.Value{
			id, p, "", "", "Artist", "Album", "Bad", int64(1), int64(1), int64(0), ro,
			false, false, "", nil, "", time.Now().UTC(), "flac", int64(0), int64(0), int64(0), int64(3),
			"", "", "", "Artist", int64(0), time.Now().UTC(), false,
		}
	}

	var calls int
	st := &appStubState{
		onQuery: func(q string) ([]string, [][]driver.Value) {
			if strings.Contains(q, "INSERT INTO audit_log") {
				return []string{"id"}, [][]driver.Value{{int64(1)}}
			}
			if strings.Contains(q, "lt.duration_ms IS NULL OR lt.duration_ms <= 0") {
				calls++
				if calls == 1 {
					return cols, [][]driver.Value{
						makeRow(1, rwFile, false),
						makeRow(2, staleFile, false),
						makeRow(3, roFile, true),
					}
				}
				return cols, nil
			}
			return nil, nil
		},
	}
	s := openAppStubStore(t, st)
	guard := tagger.NewPathGuard([]string{rwDir}, []string{roDir})
	b := NewStoreBackend(context.Background(), s, nil, nil, guard)

	deleted, skippedRO, err := b.DeleteAllCorruptTracks(context.Background())
	if err != nil {
		t.Fatalf("DeleteAllCorruptTracks: %v", err)
	}
	if deleted != 2 || skippedRO != 1 {
		t.Fatalf("got deleted=%d skippedRO=%d, want deleted=2 skippedRO=1", deleted, skippedRO)
	}
	if _, statErr := os.Stat(rwFile); !os.IsNotExist(statErr) {
		t.Fatalf("expected writable corrupt file %s to be deleted", rwFile)
	}
	if _, statErr := os.Stat(roFile); statErr != nil {
		t.Fatalf("expected read-only corrupt file %s to remain untouched: %v", roFile, statErr)
	}
}

func TestMissingCoversDeduplicationAndEmbeddedExclusion(t *testing.T) {
	rows := []LibraryAlbumRow{
		{Title: "No Cover Album", AlbumArtist: "Artist A", ReleaseMBID: "11111111-1111-4111-8111-111111111111"},
		{Title: "No Cover Album", AlbumArtist: "Artist A", ReleaseMBID: "11111111-1111-4111-8111-111111111111"}, // duplicate
		{Title: "Embedded Album", AlbumArtist: "Artist B", HasEmbeddedCover: true},
		{Title: "Sidecar Album", AlbumArtist: "Artist C", HasLocalCover: true},
	}
	deduped := DeduplicateMissingCoverAlbums(rows)
	if len(deduped) != 3 {
		t.Fatalf("expected 3 deduplicated albums, got %d", len(deduped))
	}
	def := FilterMissingCoverAlbums(deduped, "")
	if len(def) != 1 || def[0].Title != "No Cover Album" {
		t.Fatalf("expected only No Cover Album in default filter, got %+v", def)
	}
	emb := FilterMissingCoverAlbums(deduped, "embedded_only")
	if len(emb) != 1 || emb[0].Title != "Embedded Album" {
		t.Fatalf("expected only Embedded Album in embedded_only filter, got %+v", emb)
	}
}

func TestGroupMissingMBIDTracksByAlbum(t *testing.T) {
	tracks := []LibraryTrackRow{
		{TrackRow: TrackRow{ID: 1, Title: "T1", ArtistCredit: "A", AlbumTitle: "Alb 1"}, AlbumArtist: "A"},
		{TrackRow: TrackRow{ID: 2, Title: "T2", ArtistCredit: "A", AlbumTitle: "Alb 1"}, AlbumArtist: "A"},
		{TrackRow: TrackRow{ID: 3, Title: "T3", ArtistCredit: "B", AlbumTitle: "Alb 2"}, AlbumArtist: "B"},
	}
	groups := GroupMissingMBIDTracksByAlbum(tracks)
	if len(groups) != 2 {
		t.Fatalf("expected 2 album groups, got %d", len(groups))
	}
	if groups[0].AlbumTitle != "Alb 1" || groups[0].TrackCount != 2 || len(groups[0].TrackIDs) != 2 {
		t.Fatalf("unexpected first missing-MBID group: %+v", groups[0])
	}
}

type mmStateDriver struct {
	state   map[string]string
	jobRow  *store.JobRow
	execLog []string
}

func (d *mmStateDriver) Open(string) (driver.Conn, error) { return &mmStateConn{d: d}, nil }

type mmStateConnector struct{ d *mmStateDriver }

func (c *mmStateConnector) Connect(context.Context) (driver.Conn, error) {
	return &mmStateConn{d: c.d}, nil
}
func (c *mmStateConnector) Driver() driver.Driver { return c.d }

type mmStateConn struct{ d *mmStateDriver }

func (c *mmStateConn) Prepare(string) (driver.Stmt, error) { return nil, io.EOF }
func (c *mmStateConn) Close() error                        { return nil }
func (c *mmStateConn) Begin() (driver.Tx, error)           { return nil, io.EOF }

func (c *mmStateConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.d.execLog = append(c.d.execLog, query)
	if strings.Contains(query, "daemon_state") && len(args) >= 2 {
		k, _ := args[0].Value.(string)
		v, _ := args[1].Value.(string)
		c.d.state[k] = v
	}
	return driver.RowsAffected(1), nil
}

func (c *mmStateConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM jobs") && c.d.jobRow != nil {
		j := c.d.jobRow
		return &mmRows{
			cols: []string{"id", "kind", "status", "attempts", "max_attempts", "run_at", "lease_expires_at", "last_error", "updated_at"},
			rows: [][]driver.Value{{j.ID, j.Kind, j.Status, int64(j.Attempts), int64(j.MaxAttempts), j.RunAt, nil, j.LastError, j.UpdatedAt}},
		}, nil
	}
	if strings.Contains(query, "FROM daemon_state") && len(args) >= 1 {
		k, _ := args[0].Value.(string)
		v, ok := c.d.state[k]
		if !ok {
			return &mmRows{cols: []string{"value", "updated_at"}}, nil
		}
		return &mmRows{
			cols: []string{"value", "updated_at"},
			rows: [][]driver.Value{{v, time.Now().UTC()}},
		}, nil
	}
	return &mmRows{cols: []string{"ok"}}, nil
}

type mmRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *mmRows) Columns() []string { return r.cols }
func (r *mmRows) Close() error      { return nil }
func (r *mmRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func TestPopulateMetadataMatchStatusAndResetCooldowns(t *testing.T) {
	now := time.Now().UTC()
	until := now.Add(5 * 24 * time.Hour)
	key := worker.MetadataMatchAlbumKey("/music/Artist/CoolAlbum/01.flac", "CoolAlbum")
	cdJSON, _ := json.Marshal(map[string]worker.MetadataMatchCooldownEntry{
		key: {Attempts: 2, CooldownUntil: until, UpdatedAt: now},
	})
	sumJSON, _ := json.Marshal(worker.MetadataMatchLastSummary{
		FinishedAt:           now.Add(-time.Hour),
		Matched:              3,
		SkippedLowConfidence: 2,
		SkippedIgnored:       1,
		DeferredMBOutage:     0,
		TagWriteFailures:     1,
	})
	drv := &mmStateDriver{
		state: map[string]string{
			worker.MetadataMatchCooldownsStateKey:   string(cdJSON),
			worker.MetadataMatchLastSummaryStateKey: string(sumJSON),
		},
		jobRow: &store.JobRow{
			ID:        42,
			Kind:      worker.JobKindMetadataMatch,
			Status:    "pending",
			RunAt:     now.Add(10 * time.Minute),
			LastError: "musicbrainz breaker",
			UpdatedAt: now,
		},
	}
	db := sql.OpenDB(&mmStateConnector{d: drv})
	t.Cleanup(func() { _ = db.Close() })
	be := &StoreBackend{st: store.New(db)}

	mapped := []LibraryTrackRow{
		{TrackRow: TrackRow{ID: 1, Path: "/music/Artist/CoolAlbum/01.flac", ArtistCredit: "Artist", AlbumTitle: "CoolAlbum"}, AlbumArtist: "Artist"},
		{TrackRow: TrackRow{ID: 2, Path: "/music/Artist/ReadyAlbum/01.flac", ArtistCredit: "Artist", AlbumTitle: "ReadyAlbum"}, AlbumArtist: "Artist"},
	}
	hv := LibraryHealthView{MissingMBIDAlbums: GroupMissingMBIDTracksByAlbum(mapped)}
	be.populateMetadataMatchStatus(context.Background(), &hv, mapped)

	if hv.MetadataMatchStatus.QueueState != "deferred" || hv.MetadataMatchStatus.QueueError != "musicbrainz breaker" {
		t.Fatalf("unexpected queue status: %+v", hv.MetadataMatchStatus)
	}
	if !hv.MetadataMatchStatus.HasLastSummary || hv.MetadataMatchStatus.LastMatched != 3 || hv.MetadataMatchStatus.LastLowConfidence != 2 || hv.MetadataMatchStatus.LastTagFailures != 1 {
		t.Fatalf("unexpected last summary: %+v", hv.MetadataMatchStatus)
	}
	if hv.MetadataMatchStatus.ActiveCooldowns != 1 {
		t.Fatalf("ActiveCooldowns = %d, want 1", hv.MetadataMatchStatus.ActiveCooldowns)
	}

	var sawCool, sawReady bool
	for _, g := range hv.MissingMBIDAlbums {
		if g.AlbumTitle == "CoolAlbum" && g.CooldownActive && g.CooldownAttempts == 2 && g.CooldownUntil == until.UTC().Format("2006-01-02") {
			sawCool = true
		}
		if g.AlbumTitle == "ReadyAlbum" && !g.CooldownActive {
			sawReady = true
		}
	}
	if !sawCool || !sawReady {
		t.Fatalf("expected CoolAlbum on cooldown and ReadyAlbum ready, got %+v", hv.MissingMBIDAlbums)
	}

	cleared, err := be.ResetMetadataMatchCooldowns(context.Background())
	if err != nil || cleared != 1 {
		t.Fatalf("ResetMetadataMatchCooldowns = (%d, %v), want (1, nil)", cleared, err)
	}
	if drv.state[worker.MetadataMatchCooldownsStateKey] != "{}" {
		t.Fatalf("expected cleared cooldown map '{}', got %q", drv.state[worker.MetadataMatchCooldownsStateKey])
	}
	for _, q := range drv.execLog {
		if strings.Contains(q, "ignore_mb_matching") {
			t.Fatalf("ResetMetadataMatchCooldowns must not touch ignore_mb_matching, got query: %s", q)
		}
	}
}
