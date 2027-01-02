package store

import (
	"context"
	"encoding/json"
	"testing"
)

func TestUploadRepoRoundTripAndPartialRetry(t *testing.T) {
	ctx := context.Background()
	st := openTestPostgres(t)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	sess := UploadSessionRow{
		ID:            "sess-pg-001",
		Status:        "extracting",
		Phase:         "extracting",
		Message:       "Extracting archive",
		Mode:          "library",
		Source:        "inbox",
		SourcePath:    "/inbox/Test OST",
		TotalBytes:    123456,
		ReceivedBytes: 123456,
		FilesJSON:     json.RawMessage(`[{"relpath":"album.zip","size":123456,"done":true}]`),
	}
	if err := st.Uploads().UpsertSession(ctx, sess); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}

	got, ok, err := st.Uploads().GetSession(ctx, sess.ID)
	if err != nil || !ok {
		t.Fatalf("GetSession ok=%v err=%v", ok, err)
	}
	if got.Phase != "extracting" || got.TotalBytes != 123456 || got.Source != "inbox" || got.SourcePath != "/inbox/Test OST" {
		t.Fatalf("unexpected session row: %+v", got)
	}

	if err := st.Uploads().ReplaceAlbumGroups(ctx, sess.ID, []UploadAlbumGroupRow{
		{
			GroupKey:    "artist||album",
			AlbumTitle:  "Test OST",
			AlbumArtist: "Composer",
			MultiDisc:   true,
			MatchPhase:  "pending",
		},
	}); err != nil {
		t.Fatalf("ReplaceAlbumGroups: %v", err)
	}

	tracks := []UploadSessionTrackRow{
		{
			GroupKey:    "artist||album",
			RelPath:     "Disc 1/01.flac",
			SrcPath:     "/tmp/01.flac",
			Title:       "Intro",
			Artist:      "Composer",
			Album:       "Test OST",
			AlbumArtist: "Composer",
			DiscNumber:  1,
			TrackNumber: 1,
			DurationMS:  120000,
			ISRC:        "JPXX02400001",
			SizeBytes:   4096,
			MtimeNs:     12345,
			ImportState: "pending",
		},
		{
			GroupKey:    "artist||album",
			RelPath:     "Disc 2/01.flac",
			SrcPath:     "/tmp/02.flac",
			Title:       "Outro",
			Artist:      "Composer",
			Album:       "Test OST",
			AlbumArtist: "Composer",
			DiscNumber:  2,
			TrackNumber: 1,
			DurationMS:  180000,
			ImportState: "pending",
		},
	}
	if err := st.Uploads().UpsertSessionTracks(ctx, sess.ID, tracks); err != nil {
		t.Fatalf("UpsertSessionTracks: %v", err)
	}
	if err := st.Uploads().UpdateTrackImportState(ctx, sess.ID, "Disc 1/01.flac", "moved", "/music/Composer/Test OST/1-01 Intro.flac", ""); err != nil {
		t.Fatalf("UpdateTrackImportState(moved): %v", err)
	}
	if err := st.Uploads().UpdateTrackImportState(ctx, sess.ID, "Disc 2/01.flac", "failed", "", "disk full"); err != nil {
		t.Fatalf("UpdateTrackImportState(failed): %v", err)
	}
	resetCount, err := st.Uploads().ResetFailedTracksForRetry(ctx, sess.ID)
	if err != nil || resetCount != 1 {
		t.Fatalf("ResetFailedTracksForRetry = (%d, %v), want (1, nil)", resetCount, err)
	}
	loadedTracks, err := st.Uploads().ListSessionTracks(ctx, sess.ID)
	if err != nil || len(loadedTracks) != 2 {
		t.Fatalf("ListSessionTracks = len %d err=%v", len(loadedTracks), err)
	}
	if loadedTracks[0].ImportState != "moved" || loadedTracks[1].ImportState != "pending" {
		t.Fatalf("unexpected import states: %s, %s", loadedTracks[0].ImportState, loadedTracks[1].ImportState)
	}
	page, total, err := st.Uploads().ListSessionsPage(ctx, 10, 0)
	if err != nil || total != 1 || len(page) != 1 {
		t.Fatalf("ListSessionsPage = len %d total=%d err=%v", len(page), total, err)
	}

	// Verify badge state counting across error/paused, ready/partial_failed, and active states.
	for _, extra := range []UploadSessionRow{
		{ID: "sess-err-1", Status: "error", Source: "browser"},
		{ID: "sess-paused-1", Status: "paused", Source: "inbox"},
		{ID: "sess-ready-1", Status: "ready", Source: "browser"},
	} {
		if err := st.Uploads().UpsertSession(ctx, extra); err != nil {
			t.Fatalf("UpsertSession %s: %v", extra.ID, err)
		}
	}
	errCnt, warnCnt, activeCnt, err := st.Uploads().CountSessionBadgeStates(ctx)
	if err != nil {
		t.Fatalf("CountSessionBadgeStates: %v", err)
	}
	if errCnt != 2 || warnCnt != 1 || activeCnt != 1 {
		t.Fatalf("CountSessionBadgeStates = (%d, %d, %d), want (2, 1, 1)", errCnt, warnCnt, activeCnt)
	}
}
