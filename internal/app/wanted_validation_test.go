package app

import (
	"context"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestAddWantedRejectsInvalidMBIDAndStoresReleaseGroupFallback(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()
	be := NewStoreBackend(ctx, st, nil, nil, nil)

	// Empty or malformed MBIDs must be rejected before inserting any wanted_items row.
	for _, bad := range []string{"", "   ", "not-a-uuid"} {
		if _, err := be.AddWanted(ctx, domain.WantedKindRelease, bad, "Artist", "Album"); err == nil {
			t.Fatalf("AddWanted(%q) succeeded, want validation error", bad)
		}
		if _, err := be.AddReleaseWanted(ctx, bad, "Artist", "Album", "upgrade"); err == nil {
			t.Fatalf("AddReleaseWanted(%q, upgrade) succeeded, want validation error", bad)
		}
	}

	rows, err := st.Wanted().ListWanted(ctx, "")
	if err != nil {
		t.Fatalf("ListWanted: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("expected 0 wanted rows after rejected invalid MBIDs, got %d", len(rows))
	}

	// When kind=release and no local releases row exists, release_group_mbid must be populated
	// so the row is never stuck with both release_mbid and release_group_mbid NULL.
	mbid := "22222222-2222-4222-8222-222222222222"
	id, err := be.AddWanted(ctx, domain.WantedKindRelease, mbid, "Artist X", "Album X")
	if err != nil {
		t.Fatalf("AddWanted valid release: %v", err)
	}
	got, ok, err := st.Wanted().GetWanted(ctx, id)
	if err != nil || !ok {
		t.Fatalf("GetWanted(%d): ok=%v err=%v", id, ok, err)
	}
	if got.ReleaseMBID == "" && got.ReleaseGroupMBID == "" {
		t.Fatalf("wanted row %d has both release_mbid and release_group_mbid empty", id)
	}
	if got.ReleaseGroupMBID != mbid {
		t.Fatalf("wanted row %d release_group_mbid = %q, want %q", id, got.ReleaseGroupMBID, mbid)
	}
}
