package app

import (
	"context"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/store"
)

func TestClearInvalidFailedWantedUpdatesFooterAndPreservesValid(t *testing.T) {
	st := openTestPostgres(t)
	ctx := context.Background()
	be := NewStoreBackend(ctx, st, nil, nil, nil)

	// Insert two permanently invalid failed rows and one real failed grab ("No Match").
	invalidID1, err := st.Wanted().InsertWanted(ctx, store.WantedInsert{
		Kind:       string(domain.WantedKindRelease),
		ArtistName: "Artist A",
		Title:      "Invalid 1",
		Status:     string(domain.WantedStatusFailed),
	})
	if err != nil {
		t.Fatalf("insert invalid 1: %v", err)
	}
	if err := st.Wanted().UpdateWantedStatus(ctx, invalidID1, domain.WantedStatusFailed, "release_mbid or release_group_mbid required"); err != nil {
		t.Fatalf("set error 1: %v", err)
	}
	invalidID2, err := st.Wanted().InsertWanted(ctx, store.WantedInsert{
		Kind:       string(domain.WantedKindReleaseGroup),
		ArtistName: "Artist B",
		Title:      "Invalid 2",
		Status:     string(domain.WantedStatusFailed),
	})
	if err != nil {
		t.Fatalf("insert invalid 2: %v", err)
	}
	if err := st.Wanted().UpdateWantedStatus(ctx, invalidID2, domain.WantedStatusFailed, "release_acquire: release_mbid or release_group_mbid required"); err != nil {
		t.Fatalf("set error 2: %v", err)
	}
	validID, err := st.Wanted().InsertWanted(ctx, store.WantedInsert{
		Kind:             string(domain.WantedKindReleaseGroup),
		ReleaseGroupMBID: "11111111-1111-4111-8111-111111111111",
		ArtistName:       "Artist C",
		Title:            "Real Album",
		Status:           string(domain.WantedStatusFailed),
	})
	if err != nil {
		t.Fatalf("insert valid: %v", err)
	}
	if err := st.Wanted().UpdateWantedStatus(ctx, validID, domain.WantedStatusFailed, "no matching release found on slskd"); err != nil {
		t.Fatalf("set valid error: %v", err)
	}

	// Prime the footer cache.
	before := be.FooterStatus(ctx)
	if before.ReviewCnt != 3 {
		t.Fatalf("before ReviewCnt = %d, want 3", before.ReviewCnt)
	}

	// Clear invalid rows.
	cleared, err := be.ClearInvalidFailedWanted(ctx)
	if err != nil {
		t.Fatalf("ClearInvalidFailedWanted: %v", err)
	}
	if cleared != 2 {
		t.Fatalf("cleared = %d, want 2", cleared)
	}

	// Footer cache must be invalidated immediately so sidebar count reflects 1, not stale 3.
	after := be.FooterStatus(ctx)
	if after.ReviewCnt != 1 {
		t.Fatalf("after ReviewCnt = %d, want 1", after.ReviewCnt)
	}

	// Remaining failed row must be the valid "No Match" item.
	remaining, err := st.Wanted().ListWanted(ctx, string(domain.WantedStatusFailed))
	if err != nil {
		t.Fatalf("ListWanted: %v", err)
	}
	if len(remaining) != 1 || remaining[0].ID != validID {
		t.Fatalf("remaining failed rows = %+v, want only id=%d", remaining, validID)
	}

	// Deleting the remaining row must also immediately refresh the footer count.
	if err := be.DeleteWanted(ctx, validID); err != nil {
		t.Fatalf("DeleteWanted: %v", err)
	}
	afterDel := be.FooterStatus(ctx)
	if afterDel.ReviewCnt != 0 {
		t.Fatalf("after delete ReviewCnt = %d, want 0", afterDel.ReviewCnt)
	}
}
