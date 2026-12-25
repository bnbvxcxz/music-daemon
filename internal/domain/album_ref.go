package domain

import "strings"

// AlbumRefKind identifies how an AlbumRef addresses an album.
type AlbumRefKind string

// AlbumRefKind constants.
const (
	AlbumRefEmpty        AlbumRefKind = ""
	AlbumRefRelease      AlbumRefKind = "release"
	AlbumRefReleaseGroup AlbumRefKind = "release_group"
	AlbumRefLocalDir     AlbumRefKind = "local_dir"
	AlbumRefTrack        AlbumRefKind = "track"
)

// AlbumRef is a stable value type identifying an album by MusicBrainz
// release/release-group MBID, canonical local album folder key, or a
// legacy seed track ID fallback.
type AlbumRef struct {
	ReleaseMBID      string `json:"release_mbid,omitempty"`
	ReleaseGroupMBID string `json:"release_group_mbid,omitempty"`
	LocalKey         string `json:"local_key,omitempty"`
	TrackID          int64  `json:"track_id,omitempty"`
}

// NewReleaseAlbumRef constructs an AlbumRef for a MusicBrainz release MBID.
func NewReleaseAlbumRef(releaseMBID string) AlbumRef {
	return AlbumRef{ReleaseMBID: NormalizeMBID(releaseMBID)}
}

// NewReleaseGroupAlbumRef constructs an AlbumRef for a MusicBrainz release-group MBID.
func NewReleaseGroupAlbumRef(rgMBID string) AlbumRef {
	return AlbumRef{ReleaseGroupMBID: NormalizeMBID(rgMBID)}
}

// NewLocalAlbumRef constructs an AlbumRef for a canonical local album directory key.
func NewLocalAlbumRef(localKey string) AlbumRef {
	return AlbumRef{LocalKey: strings.TrimSpace(localKey)}
}

// NewTrackAlbumRef constructs a fallback AlbumRef from a seed track ID.
func NewTrackAlbumRef(trackID int64) AlbumRef {
	if trackID <= 0 {
		return AlbumRef{}
	}
	return AlbumRef{TrackID: trackID}
}

// NewTrackAlbumRefs converts a slice of track IDs into AlbumRefs.
func NewTrackAlbumRefs(trackIDs []int64) []AlbumRef {
	if len(trackIDs) == 0 {
		return nil
	}
	out := make([]AlbumRef, 0, len(trackIDs))
	for _, id := range trackIDs {
		if id > 0 {
			out = append(out, AlbumRef{TrackID: id})
		}
	}
	return out
}

// Normalized returns a copy of r with trimmed/normalized MBIDs and LocalKey.
func (r AlbumRef) Normalized() AlbumRef {
	r.ReleaseMBID = NormalizeMBID(r.ReleaseMBID)
	r.ReleaseGroupMBID = NormalizeMBID(r.ReleaseGroupMBID)
	r.LocalKey = strings.TrimSpace(r.LocalKey)
	if r.TrackID < 0 {
		r.TrackID = 0
	}
	return r
}

// IsEmpty reports whether r carries no usable album identifier.
func (r AlbumRef) IsEmpty() bool {
	return r.Kind() == AlbumRefEmpty
}

// Kind returns the primary addressing kind for r.
func (r AlbumRef) Kind() AlbumRefKind {
	n := r.Normalized()
	switch {
	case IsValidMBID(n.ReleaseMBID):
		return AlbumRefRelease
	case IsValidMBID(n.ReleaseGroupMBID):
		return AlbumRefReleaseGroup
	case n.LocalKey != "":
		return AlbumRefLocalDir
	case n.TrackID > 0:
		return AlbumRefTrack
	default:
		return AlbumRefEmpty
	}
}
