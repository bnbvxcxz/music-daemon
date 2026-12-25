package domain

import "testing"

func TestAlbumRefKindsAndNormalization(t *testing.T) {
	if !(AlbumRef{}).IsEmpty() {
		t.Fatal("expected zero AlbumRef to be empty")
	}
	rel := NewReleaseAlbumRef("  11111111-1111-4111-8111-111111111111 ")
	if rel.Kind() != AlbumRefRelease || rel.IsEmpty() {
		t.Fatalf("unexpected release ref: %+v", rel)
	}
	rg := NewReleaseGroupAlbumRef("22222222-2222-4222-8222-222222222222")
	if rg.Kind() != AlbumRefReleaseGroup {
		t.Fatalf("unexpected rg ref: %+v", rg)
	}
	loc := NewLocalAlbumRef(" /music/Artist/Album ")
	if loc.Kind() != AlbumRefLocalDir || loc.LocalKey != "/music/Artist/Album" {
		t.Fatalf("unexpected local ref: %+v", loc)
	}
	tr := NewTrackAlbumRef(42)
	if tr.Kind() != AlbumRefTrack || tr.TrackID != 42 {
		t.Fatalf("unexpected track ref: %+v", tr)
	}
	if !NewTrackAlbumRef(0).IsEmpty() {
		t.Fatal("expected non-positive track ID to yield empty AlbumRef")
	}
	batch := NewTrackAlbumRefs([]int64{0, 3, -1, 9})
	if len(batch) != 2 || batch[0].TrackID != 3 || batch[1].TrackID != 9 {
		t.Fatalf("unexpected NewTrackAlbumRefs: %+v", batch)
	}
}
