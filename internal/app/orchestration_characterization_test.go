package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
	"github.com/bnbvxcxz/music-daemon/internal/worker"
	"github.com/lib/pq"
)

type stubTagBackend struct {
	mu      sync.Mutex
	tags    map[string]tagger.AudioTags
	writes  []string
	writeFn func(path string, patch tagger.TagPatch) error
}

func (s *stubTagBackend) ReadTags(_ context.Context, path string) (tagger.AudioTags, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tags != nil {
		if t, ok := s.tags[path]; ok {
			return t, nil
		}
	}
	return tagger.AudioTags{Title: "Track", Album: "Old Album", AlbumArtist: "Old Artist"}, nil
}

func (s *stubTagBackend) WriteTags(_ context.Context, path string, patch tagger.TagPatch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeFn != nil {
		if err := s.writeFn(path, patch); err != nil {
			return err
		}
	}
	s.writes = append(s.writes, path)
	return nil
}

type stubJobQueue struct {
	mu       sync.Mutex
	enqueued []struct {
		kind    string
		payload any
	}
	enqueueErr error
}

func (q *stubJobQueue) Enqueue(_ context.Context, kind string, payload any, _ time.Time) (int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.enqueueErr != nil {
		return 0, q.enqueueErr
	}
	q.enqueued = append(q.enqueued, struct {
		kind    string
		payload any
	}{kind: kind, payload: payload})
	return int64(len(q.enqueued)), nil
}

func (q *stubJobQueue) EnqueueIdempotent(ctx context.Context, kind string, payload any, _, _ string, runAt time.Time) (int64, error) {
	return q.Enqueue(ctx, kind, payload, runAt)
}

func (q *stubJobQueue) ClaimNext(context.Context, time.Duration) (*worker.Job, error) {
	return nil, nil
}
func (q *stubJobQueue) Complete(context.Context, int64) error             { return nil }
func (q *stubJobQueue) Fail(context.Context, int64, error) error          { return nil }
func (q *stubJobQueue) SweepExpiredLeases(context.Context) (int64, error) { return 0, nil }
func (q *stubJobQueue) IsQueuePaused(context.Context) (bool, error)       { return false, nil }
func (q *stubJobQueue) SetQueuePaused(context.Context, bool) error        { return nil }

func makeTrackRowValues(id int64, path, album, artist, releaseMBID string, disc, track int, readOnly bool) []any {
	now := time.Now().UTC()
	return []any{
		id, path, releaseMBID, "",
		artist, album, "Track Title",
		disc, track, 180000,
		readOnly, false, false, "", nil,
		"", now,
		"flac", 1000, 16,
		44100, int64(1024), "",
		"", "",
		artist, 2024, now, false,
	}
}

var trackSelectColNames = []string{
	"id", "path", "release_mbid", "recording_mbid",
	"artist_credit", "album_title", "track_title",
	"disc_number", "track_number", "duration_ms",
	"read_only", "ignore_cutoff", "starred", "lyric_status", "lyric_checked_at",
	"search_norm", "created_at",
	"format", "bitrate_kbps", "bit_depth",
	"sample_rate", "size_bytes", "genres",
	"release_group_mbid", "release_track_mbid",
	"album_artist", "year", "ctime", "ignore_mb_matching",
}

func TestResolveArtistRuleDetails_Characterization(t *testing.T) {
	ctx := context.Background()
	mbid1 := "11111111-1111-4111-8111-111111111111"
	mbid2 := "22222222-2222-4222-8222-222222222222"
	mbid3 := "33333333-3333-4333-8333-333333333333"
	mbid5 := "55555555-5555-4555-8555-555555555555"

	presetRule := domain.MonitoringRule{Scope: "selected", PrimaryTypes: []string{"Album"}, QualityProfile: "lossless_only"}
	dbCustomRule := domain.MonitoringRule{Scope: "selected", PrimaryTypes: []string{"EP"}, QualityProfile: "any"}
	stateLegacyRule := domain.MonitoringRule{Scope: "all", QualityProfile: "hi_res"}

	stateBytes, _ := json.Marshal(stateLegacyRule)

	db := newStubDB(
		func(q string, args []any) ([]string, [][]any) {
			switch {
			case strings.Contains(q, "FROM artist_monitoring_rules amr"):
				mb, _ := args[0].(string)
				if mb == mbid2 {
					prim, _ := pq.Array([]string{"Album"}).Value()
					sec, _ := pq.Array([]string{}).Value()
					return []string{"mode", "preset_id", "preset_name", "scope", "primary_types", "secondary_types", "quality_profile", "cutoff_tier", "max_tier", "tier_order"},
						[][]any{{"preset", int64(7), "Albums Only", presetRule.Scope, prim, sec, presetRule.QualityProfile, "", "", ""}}
				}
				if mb == mbid3 {
					prim, _ := pq.Array(dbCustomRule.PrimaryTypes).Value()
					sec, _ := pq.Array([]string{}).Value()
					return []string{"mode", "preset_id", "preset_name", "scope", "primary_types", "secondary_types", "quality_profile", "cutoff_tier", "max_tier", "tier_order"},
						[][]any{{"custom", int64(0), "", dbCustomRule.Scope, prim, sec, dbCustomRule.QualityProfile, "", "", ""}}
				}
				return []string{"mode", "preset_id", "preset_name", "scope", "primary_types", "secondary_types", "quality_profile", "cutoff_tier", "max_tier", "tier_order"}, nil
			case strings.Contains(q, "FROM daemon_state"):
				if len(args) == 1 {
					k, _ := args[0].(string)
					if k == "artist_rule:"+mbid5 {
						return []string{"value", "updated_at"}, [][]any{{string(stateBytes), time.Now().UTC()}}
					}
				}
				return []string{"value", "updated_at"}, nil
			}
			return nil, nil
		},
		nil,
	)
	defer db.Close()

	st := store.New(db)
	b := NewStoreBackend(ctx, st, nil, nil, nil)
	b.mu.Lock()
	b.artistAssignments[mbid1] = domain.ArtistRuleAssignment{
		Mode: domain.RuleModeCustom,
		Rule: domain.MonitoringRule{Scope: "selected", PrimaryTypes: []string{"Single"}, QualityProfile: "any"},
	}
	b.mu.Unlock()

	// 1. Direct assignment in memory
	r, mode, pid, pname := b.resolveArtistRuleDetails(ctx, mbid1)
	if mode != string(domain.RuleModeCustom) || pid != 0 || pname != "" || len(r.PrimaryTypes) != 1 || r.PrimaryTypes[0] != "Single" {
		t.Fatalf("mbid1 got (%+v, %q, %d, %q)", r, mode, pid, pname)
	}

	// 2. Preset assignment from DB
	r, mode, pid, pname = b.resolveArtistRuleDetails(ctx, mbid2)
	if mode != string(domain.RuleModePreset) || pid != 7 || pname != "Albums Only" || r.QualityProfile != "lossless_only" {
		t.Fatalf("mbid2 got (%+v, %q, %d, %q)", r, mode, pid, pname)
	}

	// 3. Custom assignment from DB
	r, mode, pid, _ = b.resolveArtistRuleDetails(ctx, mbid3)
	if mode != string(domain.RuleModeCustom) || pid != 0 || len(r.PrimaryTypes) != 1 || r.PrimaryTypes[0] != "EP" {
		t.Fatalf("mbid3 got (%+v, %q, %d)", r, mode, pid)
	}

	// 4. Legacy daemon_state artist_rule:<mbid> is no longer consulted; falls back to default
	r, mode, pid, pname = b.resolveArtistRuleDetails(ctx, mbid5)
	if mode != string(domain.RuleModeDefault) || pid != 0 || pname != "" || r.Scope == "" {
		t.Fatalf("mbid5 should fall back to default, got (%+v, %q, %d, %q)", r, mode, pid, pname)
	}

	// 5. Validation at save boundary rejects illegal combinations
	if err := b.UpdateArtistRuleAssignment(ctx, mbid1, domain.ArtistRuleAssignment{
		Mode:     domain.RuleModeDefault,
		PresetID: 5,
	}); err == nil {
		t.Fatal("expected validation error for default mode with PresetID")
	}
	if err := b.AddArtist(ctx, mbid1, "Test", domain.ArtistRuleAssignment{
		Mode: domain.RuleModePreset,
	}); err == nil {
		t.Fatal("expected validation error for preset mode without PresetID/PresetName")
	}
}

func TestMergeAlbums_Characterization(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	alb1Dir := filepath.Join(musicDir, "Artist", "Album 1")
	alb2Dir := filepath.Join(musicDir, "Artist", "Album 2")
	for _, d := range []string{alb1Dir, alb2Dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p1 := filepath.Join(alb1Dir, "01.flac")
	p2 := filepath.Join(alb2Dir, "01.flac")
	for _, p := range []string{p1, p2} {
		if err := os.WriteFile(p, []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	var execQueries []string
	var failUpdate bool

	db := newStubDB(
		func(q string, args []any) ([]string, [][]any) {
			switch {
			case strings.Contains(q, "WHERE lt.id = $1"):
				id, _ := args[0].(int64)
				if id == 1 {
					return trackSelectColNames, [][]any{makeTrackRowValues(1, p1, "Album 1", "Artist", "", 1, 1, false)}
				}
				if id == 2 {
					return trackSelectColNames, [][]any{makeTrackRowValues(2, p2, "Album 2", "Artist", "", 1, 1, false)}
				}
				return trackSelectColNames, nil
			case strings.Contains(q, "FROM library_tracks lt") && strings.Contains(q, "LIKE"):
				prefix, _ := args[0].(string)
				if strings.Contains(prefix, "Album 1") {
					return trackSelectColNames, [][]any{makeTrackRowValues(1, p1, "Album 1", "Artist", "", 1, 1, false)}
				}
				if strings.Contains(prefix, "Album 2") {
					return trackSelectColNames, [][]any{makeTrackRowValues(2, p2, "Album 2", "Artist", "", 1, 1, false)}
				}
				return trackSelectColNames, nil
			}
			return nil, nil
		},
		func(q string, _ []any) (int64, error) {
			mu.Lock()
			defer mu.Unlock()
			execQueries = append(execQueries, q)
			if failUpdate && strings.Contains(q, "UPDATE library_tracks") {
				return 0, errors.New("db tx failure")
			}
			return 1, nil
		},
	)
	defer db.Close()

	st := store.New(db)
	guard := tagger.NewPathGuard([]string{musicDir}, nil)
	b := NewStoreBackend(ctx, st, nil, nil, guard)
	tb := &stubTagBackend{}
	b.SetTagBackend(tb)

	// Validation error paths
	if _, err := b.MergeAlbums(ctx, domain.NewTrackAlbumRefs([]int64{1}), "Target", "Artist", "not-a-mbid", false); err == nil {
		t.Fatal("expected error for invalid target Release MBID")
	}
	if _, err := b.MergeAlbums(ctx, domain.NewTrackAlbumRefs([]int64{1}), "", "Artist", "", false); err == nil {
		t.Fatal("expected error when both title and MBID are empty")
	}
	if _, err := b.MergeAlbums(ctx, domain.NewTrackAlbumRefs([]int64{999}), "Target", "Artist", "", false); err == nil {
		t.Fatal("expected error when no tracks found")
	}

	// Happy path
	n, err := b.MergeAlbums(ctx, domain.NewTrackAlbumRefs([]int64{1, 2}), "Merged Album", "Merged Artist", "", false)
	if err != nil {
		t.Fatalf("MergeAlbums happy path: %v", err)
	}
	if n != 2 {
		t.Fatalf("merged count = %d, want 2", n)
	}
	tb.mu.Lock()
	writeCount := len(tb.writes)
	tb.mu.Unlock()
	if writeCount != 2 {
		t.Fatalf("tag writes = %d, want 2", writeCount)
	}

	// DB rollback/error path
	mu.Lock()
	failUpdate = true
	mu.Unlock()
	n, err = b.MergeAlbums(ctx, domain.NewTrackAlbumRefs([]int64{1, 2}), "Merged Album", "Merged Artist", "", false)
	if err == nil {
		t.Fatal("expected error on DB failure")
	}
	if n != 0 {
		t.Fatalf("expected 0 merged count on DB failure, got %d", n)
	}
}

func TestReplaceAlbum_Characterization(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	roDir := filepath.Join(tmp, "ro")
	albDir := filepath.Join(musicDir, "Artist", "Album")
	roAlbDir := filepath.Join(roDir, "Artist", "ROAlbum")
	for _, d := range []string{albDir, roAlbDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	rwPath := filepath.Join(albDir, "01.flac")
	roPath := filepath.Join(roAlbDir, "01.flac")

	db := newStubDB(
		func(q string, args []any) ([]string, [][]any) {
			switch {
			case strings.Contains(q, "WHERE lt.id = $1"):
				id, _ := args[0].(int64)
				if id == 1 {
					return trackSelectColNames, [][]any{makeTrackRowValues(1, rwPath, "Album", "Artist", "", 1, 1, false)}
				}
				if id == 2 {
					return trackSelectColNames, [][]any{makeTrackRowValues(2, roPath, "ROAlbum", "Artist", "", 1, 1, true)}
				}
				return trackSelectColNames, nil
			case strings.Contains(q, "FROM library_tracks lt") && strings.Contains(q, "LIKE"):
				prefix, _ := args[0].(string)
				if strings.Contains(prefix, "ROAlbum") {
					return trackSelectColNames, [][]any{makeTrackRowValues(2, roPath, "ROAlbum", "Artist", "", 1, 1, true)}
				}
				return trackSelectColNames, [][]any{makeTrackRowValues(1, rwPath, "Album", "Artist", "", 1, 1, false)}
			case strings.Contains(q, "INSERT INTO wanted_items"):
				return []string{"id"}, [][]any{{int64(42)}}
			}
			return nil, nil
		},
		nil,
	)
	defer db.Close()

	st := store.New(db)
	q := &stubJobQueue{}
	guard := tagger.NewPathGuard([]string{musicDir}, []string{roDir})
	b := NewStoreBackend(ctx, st, q, nil, guard)

	// Happy path
	msg, err := b.ReplaceAlbum(ctx, domain.NewTrackAlbumRef(1), AlbumReplaceInput{Peer: "peer1", Dir: "/music/alb"})
	if err != nil {
		t.Fatalf("ReplaceAlbum happy path: %v", err)
	}
	if !strings.Contains(msg, "peer1") {
		t.Fatalf("unexpected message: %q", msg)
	}
	q.mu.Lock()
	if len(q.enqueued) != 1 || q.enqueued[0].kind != worker.JobKindReleaseAcquire {
		t.Fatalf("unexpected enqueued jobs: %+v", q.enqueued)
	}
	payload := q.enqueued[0].payload.(worker.ReleaseAcquirePayload)
	if !payload.ForceReplace || payload.WantedID != 42 {
		t.Fatalf("unexpected payload: %+v", payload)
	}
	q.mu.Unlock()

	// Read-only path guard error
	if _, err := b.ReplaceAlbum(ctx, domain.NewTrackAlbumRef(2), AlbumReplaceInput{}); err == nil {
		t.Fatal("expected PathGuard error for read-only album")
	}

	// Enqueue error path
	q.mu.Lock()
	q.enqueueErr = errors.New("queue down")
	q.mu.Unlock()
	if _, err := b.ReplaceAlbum(ctx, domain.NewTrackAlbumRef(1), AlbumReplaceInput{}); err == nil {
		t.Fatal("expected enqueue error")
	}
}

func TestWantedRetryCancelOverride_Characterization(t *testing.T) {
	ctx := context.Background()
	relMBID := "11111111-1111-4111-8111-111111111111"
	recMBID := "22222222-2222-4222-8222-222222222222"

	var mu sync.Mutex
	var resetIDs []int64
	var deletedIDs []int64
	var clearedCount int

	wantedCols := []string{
		"id", "kind", "release_mbid", "release_group_mbid", "recording_mbid",
		"artist_name", "title", "status", "slskd_search_id", "slskd_username",
		"staged_path", "failed_peers", "last_error", "requested_by", "created_at", "updated_at",
	}
	now := time.Now().UTC()

	db := newStubDB(
		func(q string, args []any) ([]string, [][]any) {
			switch {
			case strings.Contains(q, "FROM wanted_items") && strings.Contains(q, "WHERE ($1 = '' OR status = $1)"):
				st, _ := args[0].(string)
				if st == "failed" {
					return wantedCols, [][]any{
						{int64(10), "release", relMBID, "", "", "Artist", "Alb", "failed", "", "", "", "{}", "err", "", now, now},
						{int64(11), "release", relMBID, "", "", "Artist", "Alb2", "failed", "", "", "", "{}", "err", "", now, now},
					}
				}
				if st == "pending" {
					return wantedCols, [][]any{
						{int64(12), "release", relMBID, "", "", "Artist", "PendingAlb", "pending", "", "", "", "{}", "", "", now, now},
					}
				}
				return wantedCols, nil
			case strings.Contains(q, "FROM wanted_items") && strings.Contains(q, "WHERE id = $1"):
				return wantedCols, [][]any{
					{int64(10), "release", relMBID, "", "", "Artist", "Alb", "downloading", "", "", "", "{}", "", "", now, now},
				}
			case strings.Contains(q, "UPDATE wanted_items") && strings.Contains(q, "SET release_mbid = $1"):
				id, _ := args[1].(int64)
				if id == 999 {
					return []string{"artist_name", "title"}, nil
				}
				return []string{"artist_name", "title"}, [][]any{{"Artist", "Overridden Album"}}
			case strings.Contains(q, "UPDATE wanted_items") && strings.Contains(q, "failed_peers"):
				id, _ := args[0].(int64)
				if id == 20 {
					return []string{"kind", "release_mbid", "release_group_mbid", "recording_mbid", "artist_name", "title"},
						[][]any{{"recording", "", "", recMBID, "Artist", "Track"}}
				}
				return []string{"kind", "release_mbid", "release_group_mbid", "recording_mbid", "artist_name", "title"},
					[][]any{{"release", relMBID, "", "", "Artist", "Alb"}}
			}
			return nil, nil
		},
		func(q string, args []any) (int64, error) {
			mu.Lock()
			defer mu.Unlock()
			switch {
			case strings.Contains(q, "UPDATE wanted_items") && strings.Contains(q, "SET status = 'pending'"):
				id, _ := args[0].(int64)
				resetIDs = append(resetIDs, id)
				return 1, nil
			case strings.Contains(q, "DELETE FROM wanted_items WHERE id = $1"):
				id, _ := args[0].(int64)
				deletedIDs = append(deletedIDs, id)
				return 1, nil
			case strings.Contains(q, "DELETE FROM wanted_items"):
				clearedCount++
				return 2, nil
			}
			return 1, nil
		},
	)
	defer db.Close()

	st := store.New(db)
	q := &stubJobQueue{}
	b := NewStoreBackend(ctx, st, q, nil, nil)

	var canceled []int64
	b.SetOnCancelWanted(func(id int64) {
		mu.Lock()
		canceled = append(canceled, id)
		mu.Unlock()
	})

	// RetryFailedWanted
	sum, err := b.RetryFailedWanted(ctx)
	if err != nil || sum.Retried != 2 || sum.SkippedInvalid != 0 || sum.Failed != 0 {
		t.Fatalf("RetryFailedWanted = (%+v, %v), want ({Retried:2}, nil)", sum, err)
	}
	if len(resetIDs) != 2 {
		t.Fatalf("resetIDs = %v, want 2 items", resetIDs)
	}

	// DeleteWanted (cancel)
	if err := b.DeleteWanted(ctx, 10); err != nil {
		t.Fatalf("DeleteWanted: %v", err)
	}
	mu.Lock()
	if len(canceled) != 1 || canceled[0] != 10 || len(deletedIDs) != 1 || deletedIDs[0] != 10 {
		t.Fatalf("DeleteWanted side effects: canceled=%v deleted=%v", canceled, deletedIDs)
	}
	mu.Unlock()

	// ClearWanted("active")
	cleared, err := b.ClearWanted(ctx, "active")
	if err != nil || cleared != 2 {
		t.Fatalf("ClearWanted(active) = (%d, %v), want (2, nil)", cleared, err)
	}

	// OverrideReleaseMBID
	if err := b.OverrideReleaseMBID(ctx, 10, relMBID); err != nil {
		t.Fatalf("OverrideReleaseMBID: %v", err)
	}
	if err := b.OverrideReleaseMBID(ctx, 999, relMBID); err == nil {
		t.Fatal("expected error for missing wanted ID in OverrideReleaseMBID")
	}

	// BlacklistPeerAndRetry (release + recording)
	if err := b.BlacklistPeerAndRetry(ctx, 10); err != nil {
		t.Fatalf("BlacklistPeerAndRetry release: %v", err)
	}
	if err := b.BlacklistPeerAndRetry(ctx, 20); err != nil {
		t.Fatalf("BlacklistPeerAndRetry recording: %v", err)
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.enqueued) != 5 {
		t.Fatalf("expected 5 enqueued jobs (2 retry-failed + override + 2 blacklist retries), got %d", len(q.enqueued))
	}
	if q.enqueued[0].kind != worker.JobKindReleaseAcquire ||
		q.enqueued[1].kind != worker.JobKindReleaseAcquire ||
		q.enqueued[2].kind != worker.JobKindReleaseAcquire ||
		q.enqueued[3].kind != worker.JobKindReleaseAcquire ||
		q.enqueued[4].kind != worker.JobKindRecordingAcquire {
		t.Fatalf("unexpected enqueued job kinds: %+v", q.enqueued)
	}
}

func TestAlbumRefSurvivesFirstTrackMutation(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	musicDir := filepath.Join(tmp, "music")
	albDir := filepath.Join(musicDir, "Artist", "Album")
	if err := os.MkdirAll(albDir, 0o755); err != nil {
		t.Fatal(err)
	}
	p1 := filepath.Join(albDir, "01.flac")
	p2 := filepath.Join(albDir, "02.flac")
	for _, p := range []string{p1, p2} {
		if err := os.WriteFile(p, []byte("audio"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var mu sync.Mutex
	track1Deleted := false

	db := newStubDB(
		func(q string, args []any) ([]string, [][]any) {
			mu.Lock()
			deleted := track1Deleted
			mu.Unlock()
			switch {
			case strings.Contains(q, "WHERE lt.id = $1"):
				id, _ := args[0].(int64)
				if id == 1 && !deleted {
					return trackSelectColNames, [][]any{makeTrackRowValues(1, p1, "Album", "Artist", "", 1, 1, false)}
				}
				if id == 2 {
					return trackSelectColNames, [][]any{makeTrackRowValues(2, p2, "Album", "Artist", "", 1, 2, false)}
				}
				return trackSelectColNames, nil
			case strings.Contains(q, "FROM library_tracks lt") && strings.Contains(q, "LIKE"):
				var rows [][]any
				if !deleted {
					rows = append(rows, makeTrackRowValues(1, p1, "Album", "Artist", "", 1, 1, false))
				}
				rows = append(rows, makeTrackRowValues(2, p2, "Album", "Artist", "", 1, 2, false))
				return trackSelectColNames, rows
			}
			return nil, nil
		},
		nil,
	)
	defer db.Close()

	st := store.New(db)
	guard := tagger.NewPathGuard([]string{musicDir}, nil)
	b := NewStoreBackend(ctx, st, nil, nil, guard)
	tb := &stubTagBackend{}
	b.SetTagBackend(tb)

	// 1. Resolve AlbumRef from original first track (ID=1)
	ref, err := b.ResolveAlbumRef(ctx, 1)
	if err != nil {
		t.Fatalf("ResolveAlbumRef: %v", err)
	}
	if ref.LocalKey == "" {
		t.Fatalf("expected non-empty LocalKey on resolved AlbumRef, got %+v", ref)
	}

	// 2. Simulate original first track being deleted/split/re-tagged away
	mu.Lock()
	track1Deleted = true
	mu.Unlock()

	// 3. GetLocalAlbumDetail, UpdateAlbumTags, and ToggleLocalAlbumIgnoreMBMatching survive via LocalKey
	detail, err := b.GetLocalAlbumDetail(ctx, ref)
	if err != nil {
		t.Fatalf("GetLocalAlbumDetail after first track deleted: %v", err)
	}
	if detail.FirstTrackID != 2 || len(detail.Tracks) != 1 || detail.Tracks[0].ID != 2 {
		t.Fatalf("expected fallback to remaining track 2, got FirstTrackID=%d tracks=%+v", detail.FirstTrackID, detail.Tracks)
	}

	if err := b.UpdateAlbumTags(ctx, ref, AlbumTagUpdate{Title: "Retagged Album"}); err != nil {
		t.Fatalf("UpdateAlbumTags after first track deleted: %v", err)
	}
	tb.mu.Lock()
	if len(tb.writes) != 1 || tb.writes[0] != p2 {
		t.Fatalf("expected tag write to p2 (%s), got %v", p2, tb.writes)
	}
	tb.mu.Unlock()

	ignored, err := b.ToggleLocalAlbumIgnoreMBMatching(ctx, ref)
	if err != nil || !ignored {
		t.Fatalf("ToggleLocalAlbumIgnoreMBMatching = (%v, %v), want (true, nil)", ignored, err)
	}
}

func TestBuildAlbumMatchPatchConsistency(t *testing.T) {
	relMBID := "11111111-1111-4111-8111-111111111111"
	rgMBID := "22222222-2222-4222-8222-222222222222"
	recMBID := "33333333-3333-4333-8333-333333333333"
	rtMBID := "44444444-4444-4444-8444-444444444444"
	artMBID := "55555555-5555-4555-8555-555555555555"
	albArtMBID := "66666666-6666-4666-8666-666666666666"

	rel := domain.Release{
		MBID:             relMBID,
		ReleaseGroupMBID: rgMBID,
		Title:            "Matched Album",
		ArtistCredit:     "Album Artist",
		ArtistMBIDs:      []string{albArtMBID},
		Tracks: []domain.TrackManifest{
			{
				DiscNumber:       1,
				Position:         2,
				Title:            "Matched Track",
				ArtistCredit:     "Track Artist",
				ArtistMBIDs:      []string{artMBID},
				RecordingMBID:    recMBID,
				ReleaseTrackMBID: rtMBID,
			},
		},
	}

	patch := buildAlbumMatchPatch(relMBID, rel, rel.Tracks[0], true)
	if patch.ReleaseMBID == nil || *patch.ReleaseMBID != relMBID {
		t.Fatalf("ReleaseMBID = %v, want %s", patch.ReleaseMBID, relMBID)
	}
	if patch.ReleaseGroupMBID == nil || *patch.ReleaseGroupMBID != rgMBID {
		t.Fatalf("ReleaseGroupMBID = %v, want %s", patch.ReleaseGroupMBID, rgMBID)
	}
	if patch.RecordingMBID == nil || *patch.RecordingMBID != recMBID {
		t.Fatalf("RecordingMBID = %v, want %s", patch.RecordingMBID, recMBID)
	}
	if patch.ReleaseTrackMBID == nil || *patch.ReleaseTrackMBID != rtMBID {
		t.Fatalf("ReleaseTrackMBID = %v, want %s", patch.ReleaseTrackMBID, rtMBID)
	}
	if patch.TrackNumber == nil || *patch.TrackNumber != 2 || patch.TrackTotal == nil || *patch.TrackTotal != 1 {
		t.Fatalf("TrackNumber/Total = %v/%v, want 2/1", patch.TrackNumber, patch.TrackTotal)
	}
	if patch.ArtistMBIDs == nil || len(*patch.ArtistMBIDs) != 1 || (*patch.ArtistMBIDs)[0] != artMBID {
		t.Fatalf("ArtistMBIDs = %v, want [%s]", patch.ArtistMBIDs, artMBID)
	}
	if patch.AlbumArtistMBIDs == nil || len(*patch.AlbumArtistMBIDs) != 1 || (*patch.AlbumArtistMBIDs)[0] != albArtMBID {
		t.Fatalf("AlbumArtistMBIDs = %v, want [%s]", patch.AlbumArtistMBIDs, albArtMBID)
	}
	if patch.Date != nil || patch.Genres != nil || patch.ISRC != nil || patch.Label != nil {
		t.Fatalf("sparse MB response must leave missing fields nil: %+v", patch)
	}
}

func TestWantedRetryFailedAndBlacklistReleaseGroup(t *testing.T) {
	ctx := context.Background()
	rgMBID := "22222222-2222-4222-8222-222222222222"
	recMBID := "33333333-3333-4333-8333-333333333333"
	wantedCols := []string{"id", "kind", "release_mbid", "release_group_mbid", "recording_mbid", "artist_name", "title", "status", "slskd_username", "search_query", "staged_path", "failed_peers", "last_error", "added_by", "created_at", "updated_at"}
	now := time.Now().UTC()
	var queries []string
	var clearedStatuses []string

	db := newStubDB(
		func(q string, _ []any) ([]string, [][]any) {
			queries = append(queries, q)
			switch {
			case strings.Contains(q, "FROM wanted_items") && strings.Contains(q, "WHERE ($1 = '' OR status = $1)"):
				return wantedCols, [][]any{
					{int64(10), "release_group", "", rgMBID, "", "Artist", "Album", "failed", "peer", "", "", "{}", "err", "", now, now},
					{int64(11), "recording", "", "", recMBID, "Artist", "Track", "failed", "peer", "", "", "{}", "err", "", now, now},
				}
			case strings.Contains(q, "UPDATE wanted_items") && strings.Contains(q, "SET release_mbid = $1"):
				return []string{"artist_name", "title"}, [][]any{{"Artist", "Album"}}
			case strings.Contains(q, "UPDATE wanted_items") && strings.Contains(q, "RETURNING kind"):
				return []string{"kind", "release_mbid", "release_group_mbid", "recording_mbid", "artist_name", "title"},
					[][]any{{"release_group", "", rgMBID, "", "Artist", "Album"}}
			}
			return nil, nil
		},
		func(q string, args []any) (int64, error) {
			queries = append(queries, q)
			if strings.Contains(q, "DELETE FROM wanted_items") && len(args) > 0 {
				clearedStatuses = append(clearedStatuses, fmt.Sprint(args[0]))
			}
			return 1, nil
		},
	)
	defer db.Close()

	st := store.New(db)
	jq := &stubJobQueue{}
	b := NewStoreBackend(ctx, st, jq, nil, nil)

	sum, err := b.RetryFailedWanted(ctx)
	if err != nil || sum.Retried != 2 || sum.SkippedInvalid != 0 || sum.Failed != 0 {
		t.Fatalf("RetryFailedWanted = (%+v, %v), want ({Retried:2}, nil)", sum, err)
	}
	if len(jq.enqueued) != 2 {
		t.Fatalf("RetryFailedWanted enqueued %d jobs, want 2: %+v", len(jq.enqueued), jq.enqueued)
	}

	if err := b.BlacklistPeerAndRetry(ctx, 10); err != nil {
		t.Fatalf("BlacklistPeerAndRetry: %v", err)
	}
	if len(jq.enqueued) != 3 {
		t.Fatalf("BlacklistPeerAndRetry did not enqueue job: %+v", jq.enqueued)
	}

	if err := b.OverrideReleaseMBID(ctx, 10, rgMBID); err != nil {
		t.Fatalf("OverrideReleaseMBID: %v", err)
	}
	var sawResetPeer bool
	for _, q := range queries {
		if strings.Contains(q, "slskd_username = NULL,") && strings.Contains(q, "failed_peers = '{}'") {
			sawResetPeer = true
		}
	}
	if !sawResetPeer {
		t.Fatal("OverrideReleaseMBID must clear slskd_username, staged_path, and failed_peers")
	}

	if _, err := b.ClearWanted(ctx, "queue"); err != nil {
		t.Fatalf("ClearWanted(queue): %v", err)
	}
	if len(clearedStatuses) == 0 || strings.Contains(clearedStatuses[0], "failed") {
		t.Fatalf("ClearWanted(queue) must only clear non-failed prunable statuses, got %v", clearedStatuses)
	}
	if norm := NormalizeSortQuery(LibraryQuery{Tab: "merge_candidates"}); norm.Tab != "merge_candidates" {
		t.Fatalf("NormalizeSortQuery(merge_candidates).Tab = %q, want merge_candidates", norm.Tab)
	}
}

func TestReplaceCandidatesUnconfiguredSlskdSurfacesErrorAndYtdlp(t *testing.T) {
	ctx := context.Background()
	db := newStubDB(func(q string, _ []any) ([]string, [][]any) {
		if strings.Contains(q, "WHERE lt.id = $1") {
			return trackSelectColNames, [][]any{makeTrackRowValues(1, "/music/Artist/Album/01.flac", "Album", "Artist", "", 1, 1, false)}
		}
		return nil, nil
	}, nil)
	defer db.Close()
	b := NewStoreBackend(ctx, store.New(db), nil, nil, nil)
	cands, err := b.SearchReplaceCandidates(ctx, 1)
	if err == nil {
		t.Fatal("expected error when slskd is not configured")
	}
	if len(cands) != 1 || cands[0].Source != "ytdlp" {
		t.Fatalf("expected ytdlp fallback candidate even when slskd unconfigured, got %+v", cands)
	}
	if _, aErr := b.SearchAlbumReplaceCandidates(ctx, domain.NewTrackAlbumRef(1), "Artist Album"); aErr == nil {
		t.Fatal("expected SearchAlbumReplaceCandidates error when slskd is not configured")
	}
}

func TestRetryFailedWantedSkipsEmptyMBID(t *testing.T) {
	ctx := context.Background()
	wantedCols := []string{"id", "kind", "release_mbid", "release_group_mbid", "recording_mbid", "artist_name", "title", "status", "slskd_username", "search_query", "staged_path", "failed_peers", "last_error", "added_by", "created_at", "updated_at"}
	now := time.Now().UTC()
	var resetIDs []int64

	db := newStubDB(
		func(q string, _ []any) ([]string, [][]any) {
			if strings.Contains(q, "FROM wanted_items") && strings.Contains(q, "WHERE ($1 = '' OR status = $1)") {
				return wantedCols, [][]any{
					{int64(4925), "release", "", "", "", "Baiyon", "Broken Row", "failed", "", "", "", "{}", "err", "", now, now},
					{int64(4926), "release", "not-a-mbid", "", "", "Bad", "Invalid MBID", "failed", "", "", "", "{}", "err", "", now, now},
					{int64(4927), "release", "11111111-1111-4111-8111-111111111111", "", "", "Valid Artist", "Valid Album", "failed", "", "", "", "{}", "err", "", now, now},
					{int64(4928), "release_group", "22222222-2222-4222-8222-222222222222", "", "", "Fallback RG", "Valid Release Fallback", "failed", "", "", "", "{}", "err", "", now, now},
					{int64(4929), "recording", "", "", "", "Rec", "Empty Rec MBID", "failed", "", "", "", "{}", "err", "", now, now},
				}
			}
			return nil, nil
		},
		func(q string, args []any) (int64, error) {
			if strings.Contains(q, "UPDATE wanted_items") && strings.Contains(q, "status = 'pending'") && len(args) > 0 {
				if id, ok := args[0].(int64); ok {
					resetIDs = append(resetIDs, id)
				}
			}
			return 1, nil
		},
	)
	defer db.Close()

	st := store.New(db)
	jq := &stubJobQueue{}
	b := NewStoreBackend(ctx, st, jq, nil, nil)
	sum, err := b.RetryFailedWanted(ctx)
	if err != nil {
		t.Fatalf("RetryFailedWanted unexpected err: %v", err)
	}
	if sum.Retried != 2 || sum.SkippedInvalid != 3 || sum.Failed != 0 {
		t.Fatalf("RetryFailedWanted = %+v, want {Retried:2 SkippedInvalid:3 Failed:0}", sum)
	}
	if len(jq.enqueued) != 2 {
		t.Fatalf("enqueued %d jobs, want 2: %+v", len(jq.enqueued), jq.enqueued)
	}
	if len(resetIDs) != 2 || resetIDs[0] != 4927 || resetIDs[1] != 4928 {
		t.Fatalf("resetIDs = %v, want [4927 4928]", resetIDs)
	}
}
