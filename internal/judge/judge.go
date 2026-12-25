package judge

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

// ManifestTrack extends domain.TrackManifest with optional alternate pressing
// durations and alias lists used during release evaluation.
type ManifestTrack struct {
	domain.TrackManifest
	ArtistAliases        []string
	PressingDurationsMS  []int
	RecordingMBIDAliases []string
}

// ReleaseManifest describes the complete, ordered tracklist of a MusicBrainz release.
type ReleaseManifest struct {
	Title          string
	ArtistNames    []string
	Compilation    bool
	SecondaryTypes []string
	Tracks         []ManifestTrack
}

// ManifestFromRelease converts a resolved domain.Release into a ReleaseManifest.
func ManifestFromRelease(rel domain.Release, secondaryTypes ...string) ReleaseManifest {
	var artistNames []string
	if rel.ArtistCredit != "" {
		artistNames = append(artistNames, rel.ArtistCredit)
	}
	tracks := make([]ManifestTrack, len(rel.Tracks))
	for i, t := range rel.Tracks {
		tracks[i] = ManifestTrack{TrackManifest: t}
	}
	return ReleaseManifest{
		Title:          rel.Title,
		ArtistNames:    artistNames,
		Compilation:    matcher.IsVariousArtists(rel.ArtistCredit),
		SecondaryTypes: secondaryTypes,
		Tracks:         tracks,
	}
}

// ListingFile represents a single audio file offered by a peer or local directory.
type ListingFile struct {
	Title             string
	Artists           []string
	Album             string
	DurationMS        int
	ReleaseTrackMBID  string
	RecordingMBID     string
	ISRCRecordingMBID string
	Filename          string
	Path              string
	TrackNumber       int
	DiscNumber        int
	SizeBytes         int64
	BitrateKbps       int
	BitDepth          int
	SampleRate        int
}

// Listing represents a candidate folder or album release offered by a peer.
type Listing struct {
	ArtistLabel string
	AlbumLabel  string
	Files       []ListingFile
}

// VerdictKind indicates whether a Listing satisfies the full ReleaseManifest.
type VerdictKind string

// Release verdict and rejection reason constants.
const (
	// VerdictExact defines the VerdictExact constant.
	VerdictExact    VerdictKind = "exact"
	VerdictRejected VerdictKind = "rejected"
)

// RejectReason identifies why a Listing was rejected.
type RejectReason string

// Release verdict and rejection reason constants.
const (
	// RejectOtherProduct defines the RejectOtherProduct constant.
	RejectOtherProduct       RejectReason = "other-product"
	RejectArtistConflict     RejectReason = "artist-conflict"
	RejectUnrequestedVariant RejectReason = "unrequested-variant"
	RejectAlbumConflict      RejectReason = "album-conflict"
	RejectImplausibleFile    RejectReason = "implausible-file"
	RejectMissingTracks      RejectReason = "missing-tracks"
)

// ReleaseVerdict is the complete evaluation result of Release.
type ReleaseVerdict struct {
	Kind           VerdictKind
	Reason         RejectReason
	FileForTrack   []int   // index into filtered audio files, or -1 if missing
	CopiesForTrack [][]int // all file indexes that represent each manifest track
	Missing        []int   // manifest track indexes with no paired file
	Extras         []int   // audio file indexes that are distinct bonus/hidden tracks
	Fit            float64 // average match score across paired tracks
	Markers        []string
	AudioFiles     []ListingFile // clutter-filtered audio files evaluated
	PolicyVersion  string
	CueImage       bool
	CueFile        *ListingFile
	ImageFile      *ListingFile
}

var (
	placeholderTitleRe = regexp.MustCompile(`(?i)^(?:audio\s*)?track\s*\d{1,3}$`)
	otherProductRe     = regexp.MustCompile(`(?i)\b(?:discography|greatest\s+hits|best\s+of|anthology|box\s+set|complete\s+collection|tribute\s+to)\b`)
	releaseNoiseWords  = map[string]bool{
		"flac": true, "mp3": true, "opus": true, "aac": true, "m4a": true, "wav": true,
		"web": true, "cd": true, "vinyl": true, "lp": true, "sacd": true,
		"24bit": true, "16bit": true, "hires": true, "lossless": true,
		"deluxe": true, "edition": true, "expanded": true, "remastered": true, "remaster": true,
		"ep": true, "single": true,
	}
	yearTokenRe = regexp.MustCompile(`^(?:19|20)\d{2}$`)
)

type pairEdge struct {
	fileIndex   int
	trackIndex  int
	blockers    []string
	position    matcher.PositionMatch
	named       bool
	eligible    bool
	sameSong    bool
	score       float64
	implausible bool
	durGapMS    int
	hasDur      bool
}

// Release evaluates whether listing covers every required track of manifest
// at its disc and position while tolerating distinct bonus or hidden tracks.
func isLosslessImageExt(ext string) bool {
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case ".flac", ".ape", ".wv", ".wav", ".alac":
		return true
	default:
		return false
	}
}

func judgeCueImageRelease(manifest ReleaseManifest, listing Listing, audioFiles []ListingFile, performers []string, policy matcher.Policy) (ReleaseVerdict, bool) {
	if len(manifest.Tracks) <= 1 || len(audioFiles) != 1 {
		return ReleaseVerdict{}, false
	}
	var cueFile *ListingFile
	for i := range listing.Files {
		name := listing.Files[i].Filename
		if name == "" {
			name = listing.Files[i].Path
		}
		if strings.EqualFold(filepath.Ext(name), ".cue") {
			cp := listing.Files[i]
			cueFile = &cp
			break
		}
	}
	img := audioFiles[0]
	imgName := img.Filename
	if imgName == "" {
		imgName = img.Path
	}
	if cueFile == nil || !isLosslessImageExt(filepath.Ext(imgName)) {
		return ReleaseVerdict{}, false
	}
	normRelTitle := matcher.NormalizeText(matcher.CoreTitle(manifest.Title))
	normListingAlbum := matcher.NormalizeText(matcher.CoreTitle(listing.AlbumLabel))
	normImgBase := matcher.NormalizeText(matcher.CoreTitle(strings.TrimSuffix(filepath.Base(imgName), filepath.Ext(imgName))))
	albumOK := normListingAlbum == "" || matcher.KeySimilarity(normRelTitle, normListingAlbum) >= 0.45 ||
		matcher.KeySimilarity(normRelTitle, normImgBase) >= 0.45
	artistOK := len(performers) == 0 || listing.ArtistLabel == "" || namesArtist(listing.ArtistLabel, performers, policy.MinArtistSimilarity) ||
		namesArtist(imgName, performers, policy.MinArtistSimilarity)
	if !albumOK || !artistOK {
		return ReleaseVerdict{}, false
	}
	fileForTrack := make([]int, len(manifest.Tracks))
	copies := make([][]int, len(manifest.Tracks))
	for i := range fileForTrack {
		fileForTrack[i] = 0
		copies[i] = []int{0}
	}
	return ReleaseVerdict{
		Kind:           VerdictExact,
		FileForTrack:   fileForTrack,
		CopiesForTrack: copies,
		Fit:            0.9,
		Markers:        []string{"cue-image"},
		AudioFiles:     audioFiles,
		PolicyVersion:  policy.Version,
		CueImage:       true,
		CueFile:        cueFile,
		ImageFile:      &img,
	}, true
}

func buildReleaseJudgedEdges(manifest ReleaseManifest, listing Listing, audioFiles []ListingFile, labelArtists []string, artistVouched, ordered bool, policy matcher.Policy) ([][]pairEdge, [][]matcher.PairEdge) {
	judged := make([][]pairEdge, len(manifest.Tracks))
	weightedEdges := make([][]matcher.PairEdge, len(manifest.Tracks))
	for ti, track := range manifest.Tracks {
		req := buildTrackRequest(manifest, track)
		judged[ti] = make([]pairEdge, len(audioFiles))
		for fi, file := range audioFiles {
			edge := judgePair(req, track, ti, file, fi, listing, labelArtists, artistVouched, ordered, policy)
			judged[ti][fi] = edge
			if edge.eligible {
				weightedEdges[ti] = append(weightedEdges[ti], matcher.PairEdge{
					TrackIndex: ti,
					FileIndex:  fi,
					Score:      edge.score,
				})
			}
		}
		sort.SliceStable(weightedEdges[ti], func(a, b int) bool {
			if weightedEdges[ti][a].Score != weightedEdges[ti][b].Score {
				return weightedEdges[ti][a].Score > weightedEdges[ti][b].Score
			}
			return weightedEdges[ti][a].FileIndex < weightedEdges[ti][b].FileIndex
		})
	}
	return judged, weightedEdges
}

// Release evaluates whether listing covers every required track of manifest.
func Release(manifest ReleaseManifest, listing Listing, policy matcher.Policy) ReleaseVerdict {
	audioFiles := filterListingAudioFiles(listing.Files)
	performers := collectPerformers(manifest)

	if verdict, ok := judgeCueImageRelease(manifest, listing, audioFiles, performers, policy); ok {
		return verdict
	}

	artistVouched := listing.ArtistLabel != "" &&
		!matcher.IsVariousArtists(listing.ArtistLabel) &&
		namesArtist(listing.ArtistLabel, performers, policy.MinArtistSimilarity)

	var labelArtists []string
	if artistVouched {
		labelArtists = []string{listing.ArtistLabel}
	}

	ordered := true
	for _, t := range manifest.Tracks {
		if t.Position <= 0 {
			ordered = false
			break
		}
	}

	judged, weightedEdges := buildReleaseJudgedEdges(manifest, listing, audioFiles, labelArtists, artistVouched, ordered, policy)

	pairing := matcher.PairTracksWithFiles(weightedEdges, len(audioFiles))
	fileForTrack := make([]int, len(manifest.Tracks))
	copiesForTrack := make([][]int, len(manifest.Tracks))
	for i := range fileForTrack {
		fileForTrack[i] = -1
	}
	fitSum := 0.0
	for _, p := range pairing.Pairs {
		fileForTrack[p.TrackIndex] = p.FileIndex
		copiesForTrack[p.TrackIndex] = []int{p.FileIndex}
		fitSum += p.Score
	}
	fit := 0.0
	if len(pairing.Pairs) > 0 {
		fit = fitSum / float64(len(pairing.Pairs))
	}

	missing := pairing.UnassignedTrackIdxs
	missingSet := make(map[int]bool, len(missing))
	for _, m := range missing {
		missingSet[m] = true
	}

	extras := classifyUnassignedFiles(pairing.UnassignedFileIdxs, judged, missingSet, copiesForTrack, policy)
	labelReason, labelMarkers := checkLabelRejection(manifest, listing, performers, policy)
	implausible := hasMultipleImplausible(judged)

	var unplacedMarkers []string
	for _, ti := range missing {
		for _, e := range judged[ti] {
			if e.named && len(e.blockers) > 0 && allNonIdentityBlockers(e.blockers) {
				unplacedMarkers = append(unplacedMarkers, e.blockers...)
			}
		}
	}
	markers := uniqueStrings(append(labelMarkers, unplacedMarkers...))

	if labelReason == "" && !implausible && len(missing) == 0 {
		return ReleaseVerdict{
			Kind:           VerdictExact,
			FileForTrack:   fileForTrack,
			CopiesForTrack: copiesForTrack,
			Extras:         extras,
			Fit:            fit,
			AudioFiles:     audioFiles,
			PolicyVersion:  policy.Version,
		}
	}

	reason := labelReason
	if reason == "" && implausible {
		reason = RejectImplausibleFile
	}
	if reason == "" && len(markers) > 0 {
		reason = RejectUnrequestedVariant
	}
	if reason == "" {
		reason = RejectMissingTracks
	}

	return ReleaseVerdict{
		Kind:           VerdictRejected,
		Reason:         reason,
		FileForTrack:   fileForTrack,
		CopiesForTrack: copiesForTrack,
		Missing:        missing,
		Extras:         extras,
		Fit:            fit,
		Markers:        markers,
		AudioFiles:     audioFiles,
		PolicyVersion:  policy.Version,
	}
}

// EvaluateReleaseWithPressings judges listing against primary first, and when rejected
// due to track count/missing tracks or duration mismatch, tries each alternate pressing
// in priority order before rejecting. Returns the winning verdict and alternate index (-1 for primary).
func EvaluateReleaseWithPressings(primary ReleaseManifest, alternates []ReleaseManifest, listing Listing, policy matcher.Policy) (ReleaseVerdict, int) {
	v := Release(primary, listing, policy)
	if v.Kind == VerdictExact || len(alternates) == 0 {
		return v, -1
	}
	if v.Reason == RejectOtherProduct || v.Reason == RejectArtistConflict {
		return v, -1
	}
	if v.Reason == RejectMissingTracks || v.Reason == RejectImplausibleFile {
		for i, alt := range alternates {
			if altV := Release(alt, listing, policy); altV.Kind == VerdictExact {
				return altV, i
			}
		}
	}
	return v, -1
}

// ReleaseHolds reports whether listing holds the single track at trackIndex
// (either as an exact release or a partial listing missing only other tracks).
func ReleaseHolds(manifest ReleaseManifest, listing Listing, trackIndex int, policy matcher.Policy) bool {
	if trackIndex < 0 || trackIndex >= len(manifest.Tracks) {
		return false
	}
	verdict := Release(manifest, listing, policy)
	if verdict.Kind != VerdictExact && verdict.Reason != RejectMissingTracks {
		return false
	}
	return verdict.FileForTrack[trackIndex] >= 0
}

func filterListingAudioFiles(files []ListingFile) []ListingFile {
	out := make([]ListingFile, 0, len(files))
	for _, f := range files {
		ref := f.Path
		if ref == "" {
			ref = f.Filename
		}
		// Keep synthetic test entries with no extension; drop non-audio clutter
		// (.cue, .log, .m3u, .nfo, .jpg) when an extension is present.
		if ref != "" && filepath.Ext(strings.TrimSpace(ref)) != "" && !matcher.IsAudioFile(ref) {
			continue
		}
		out = append(out, f)
	}
	return out
}

func buildTrackRequest(manifest ReleaseManifest, track ManifestTrack) matcher.TrackRequest {
	artists := []string{}
	if track.ArtistCredit != "" {
		artists = append(artists, track.ArtistCredit)
	} else if !manifest.Compilation {
		artists = append(artists, manifest.ArtistNames...)
	}
	titles := make([]string, len(manifest.Tracks))
	for i, t := range manifest.Tracks {
		titles[i] = t.Title
	}
	return matcher.TrackRequest{
		Title:                track.Title,
		Aliases:              track.Aliases,
		AlbumName:            manifest.Title,
		Artists:              artists,
		ArtistAliases:        track.ArtistAliases,
		SecondaryTypes:       manifest.SecondaryTypes,
		DurationMS:           track.DurationMS,
		PressingDurationsMS:  track.PressingDurationsMS,
		ReleaseTrackMBID:     track.ReleaseTrackMBID,
		RecordingMBID:        track.RecordingMBID,
		RecordingMBIDAliases: track.RecordingMBIDAliases,
		TrackNumber:          track.Position,
		DiscNumber:           track.DiscNumber,
		AlbumTrackTitles:     titles,
	}
}

func extractListingFileMeta(file ListingFile, albumLabel string) (parsed matcher.ListingTitleInfo, fileTitle string, trackNum, discNum int) {
	parsed = matcher.ParseListingTitle(file.Path, albumLabel)
	if file.Path == "" && file.Filename != "" {
		parsed = matcher.ParseListingTitle(file.Filename, albumLabel)
	}
	fileTitle = file.Title
	if fileTitle == "" && parsed.HasTitle {
		fileTitle = parsed.Title
	}
	trackNum = file.TrackNumber
	if trackNum <= 0 {
		trackNum = parsed.TrackNumber
	}
	discNum = file.DiscNumber
	if discNum <= 0 {
		discNum = parsed.DiscNumber
	}
	return parsed, fileTitle, trackNum, discNum
}

func judgePair(
	req matcher.TrackRequest,
	track ManifestTrack,
	trackIndex int,
	file ListingFile,
	fileIndex int,
	listing Listing,
	labelArtists []string,
	artistVouched bool,
	ordered bool,
	policy matcher.Policy,
) pairEdge {
	parsed, fileTitle, fileTrackNum, fileDiscNum := extractListingFileMeta(file, listing.AlbumLabel)

	titled := readsAsTitle(track.Title, track.Aliases, fileTitle)
	sameRelTrack := matchesIDList(file.ReleaseTrackMBID, track.ReleaseTrackMBID, nil)
	sameRec := matchesIDList(file.RecordingMBID, track.RecordingMBID, track.RecordingMBIDAliases)
	sameISRC := matchesIDList(file.ISRCRecordingMBID, track.RecordingMBID, track.RecordingMBIDAliases)

	similarTitle := titled && bestTitleSim(track.Title, track.Aliases, fileTitle) >= policy.MinTitleSimilarity
	if titled && !similarTitle && !sameRec && !sameISRC && !sameRelTrack {
		return pairEdge{fileIndex: fileIndex, trackIndex: trackIndex, blockers: []string{"title"}}
	}

	runningNum := 0
	if ordered {
		runningNum = trackIndex + 1
	}
	pos := matcher.ComparePosition(track.DiscNumber, track.Position, fileDiscNum, fileTrackNum, runningNum)
	if pos == matcher.PosDifferent && !sameISRC {
		return pairEdge{
			fileIndex:  fileIndex,
			trackIndex: trackIndex,
			blockers:   []string{"position"},
			position:   pos,
			named:      similarTitle || sameRec,
		}
	}

	artists := file.Artists
	if len(artists) == 0 {
		artists = labelArtists
	}
	album := file.Album
	if album == "" {
		album = listing.AlbumLabel
	}
	candTitle := ""
	if titled {
		candTitle = fileTitle
	}
	cand := matcher.Candidate{
		Title:             candTitle,
		VersionTitle:      fileTitle,
		Filename:          parsed.Title,
		Album:             album,
		Artists:           artists,
		Path:              file.Path,
		ReleaseTrackMBID:  file.ReleaseTrackMBID,
		RecordingMBID:     file.RecordingMBID,
		ISRCRecordingMBID: file.ISRCRecordingMBID,
		DurationMS:        file.DurationMS,
		SizeBytes:         file.SizeBytes,
		TrackNumber:       fileTrackNum,
		DiscNumber:        fileDiscNum,
	}
	cmp := matcher.CompareTrack(req, cand, policy)

	blockers := append([]string(nil), cmp.Contradictions...)
	durLimit := policy.SelectedDurationGapMS
	if sameISRC {
		durLimit = policy.MaxDurationGapMS
	}
	if cmp.HasDuration && cmp.DurationGapMS > durLimit && !containsStr(blockers, "duration") {
		blockers = append(blockers, "duration")
	}

	recEvidence := containsStr(cmp.Evidence, "recording-mbid")
	titleEvidence := containsStr(cmp.Evidence, "title")
	artistEvidence := containsStr(cmp.Evidence, "artist")
	exactTitle := cmp.TitleSimilarity == 1.0
	placed := pos == matcher.PosSame
	rawSymbolExact := !titled && strings.TrimSpace(fileTitle) != "" && strings.EqualFold(strings.TrimSpace(track.Title), strings.TrimSpace(fileTitle))

	hasIdentity := sameRelTrack ||
		recEvidence ||
		sameISRC ||
		(titleEvidence && cmp.HasDuration) ||
		(exactTitle && placed) ||
		(!titled && placed && (artistVouched || artistEvidence) && (cmp.HasDuration || rawSymbolExact))

	implausible := containsStr(blockers, "implausible-file")
	score := cmp.Score
	if placed {
		score += 0.05
	}
	if sameRelTrack {
		score += 0.25
	}
	if rawSymbolExact {
		score += 0.02
	}
	if implausible {
		score = 0
	}

	return pairEdge{
		fileIndex:   fileIndex,
		trackIndex:  trackIndex,
		blockers:    blockers,
		position:    pos,
		named:       sameRelTrack || recEvidence || sameISRC || titleEvidence || rawSymbolExact,
		eligible:    len(blockers) == 0 && hasIdentity,
		sameSong:    sameRelTrack || recEvidence || sameISRC || exactTitle || (!titled && placed),
		score:       score,
		implausible: implausible,
		durGapMS:    cmp.DurationGapMS,
		hasDur:      cmp.HasDuration,
	}
}

func readsAsTitle(trackTitle string, aliases []string, fileTitle string) bool {
	ft := matcher.TitleMatchText(fileTitle)
	if ft == "" {
		return false
	}
	if placeholderTitleRe.MatchString(ft) && !placeholderTitleRe.MatchString(matcher.TitleMatchText(trackTitle)) {
		return false
	}
	fileNonLatin := matcher.HasNonLatinLetter(fileTitle)
	if fileNonLatin == matcher.HasNonLatinLetter(trackTitle) {
		return true
	}
	for _, a := range aliases {
		if fileNonLatin == matcher.HasNonLatinLetter(a) {
			return true
		}
	}
	return false
}

func bestTitleSim(trackTitle string, aliases []string, fileTitle string) float64 {
	fk := matcher.TitleKey(fileTitle)
	best := matcher.KeySimilarity(matcher.TitleKey(trackTitle), fk)
	for _, a := range aliases {
		if sim := matcher.KeySimilarity(matcher.TitleKey(a), fk); sim > best {
			best = sim
		}
	}
	return best
}

func classifyUnassignedFiles(
	unassignedFiles []int,
	judged [][]pairEdge,
	missingSet map[int]bool,
	copiesForTrack [][]int,
	policy matcher.Policy,
) []int {
	var extras []int
	for _, fi := range unassignedFiles {
		var copyOf []int
		for ti, row := range judged {
			if row[fi].eligible && row[fi].sameSong {
				copyOf = append(copyOf, ti)
			}
		}
		if len(copyOf) == 1 {
			ti := copyOf[0]
			copiesForTrack[ti] = append(copiesForTrack[ti], fi)
		}

		unverified := false
		for ti, row := range judged {
			e := row[fi]
			if e.named && e.position != matcher.PosDifferent && onlyDurationBlocker(e.blockers) && (!e.hasDur || e.durGapMS <= policy.MaxDurationGapMS) {
				if missingSet[ti] || e.sameSong {
					unverified = true
					break
				}
			}
		}
		if len(copyOf) == 0 && !unverified {
			extras = append(extras, fi)
		}
	}
	return extras
}

func checkLabelRejection(
	manifest ReleaseManifest,
	listing Listing,
	performers []string,
	policy matcher.Policy,
) (RejectReason, []string) {
	if listing.AlbumLabel != "" {
		if m := otherProductRe.FindString(listing.AlbumLabel); m != "" {
			if !strings.Contains(strings.ToLower(manifest.Title), strings.ToLower(m)) {
				return RejectOtherProduct, []string{strings.ToLower(m)}
			}
		}
	}
	if artistConflictForManifest(manifest, listing, performers, policy) {
		return RejectArtistConflict, nil
	}

	allowed := allowedReleaseVariants(manifest)
	var variantMarkers []string
	for _, lbl := range []string{listing.AlbumLabel, listing.ArtistLabel} {
		if lbl == "" {
			continue
		}
		vp := matcher.ExtractLabelVariants(lbl)
		for _, m := range matcher.VariantContradictions(allowed, vp) {
			if !matcher.ReleaseMixVariants[m] {
				variantMarkers = append(variantMarkers, m)
			}
		}
	}
	if len(variantMarkers) > 0 {
		return RejectUnrequestedVariant, uniqueStrings(variantMarkers)
	}

	albums := []string{listing.AlbumLabel}
	for _, f := range listing.Files {
		if f.Album != "" {
			albums = append(albums, f.Album)
		}
	}
	for _, alb := range uniqueStrings(albums) {
		if albumConflict(alb, manifest, performers, policy) {
			return RejectAlbumConflict, nil
		}
	}
	return "", nil
}

// allowedReleaseVariants collects variants explicitly named by the release title,
// secondary types, or held by >= half of a disc or >= a quarter of all tracks.
func allowedReleaseVariants(manifest ReleaseManifest) matcher.VariantProfile {
	allowed := matcher.ExtractLabelVariants(manifest.Title)
	for _, st := range manifest.SecondaryTypes {
		allowed = matcher.MergeVariants(allowed, matcher.ExtractLabelVariants(st))
		if strings.EqualFold(strings.TrimSpace(st), "Live") {
			allowed.Live = true
		}
	}
	if len(manifest.Tracks) == 0 {
		return allowed
	}

	type counts struct {
		total  int
		byDisc map[int]int
	}
	discSizes := map[int]int{}
	markerCounts := map[string]*counts{}
	for _, t := range manifest.Tracks {
		disc := t.DiscNumber
		if disc <= 0 {
			disc = 1
		}
		discSizes[disc]++
		vp := matcher.ExtractVariants(t.Title)
		for _, m := range vp.ActiveMarkers() {
			c, ok := markerCounts[m]
			if !ok {
				c = &counts{byDisc: map[int]int{}}
				markerCounts[m] = c
			}
			c.total++
			c.byDisc[disc]++
		}
	}

	totalTracks := len(manifest.Tracks)
	for marker, c := range markerCounts {
		excused := c.total*4 >= totalTracks
		if !excused {
			for disc, count := range c.byDisc {
				if count*2 >= discSizes[disc] {
					excused = true
					break
				}
			}
		}
		if excused {
			setVariantMarker(&allowed, marker)
		}
	}
	return allowed
}

func setVariantMarker(p *matcher.VariantProfile, marker string) {
	switch marker {
	case "live":
		p.Live = true
	case "acoustic":
		p.Acoustic = true
	case "instrumental":
		p.Instrumental = true
	case "karaoke":
		p.Karaoke = true
	case "demo":
		p.Demo = true
	case "cover":
		p.Cover = true
	case "remix":
		p.Remix = true
	case "edit":
		p.Edit = true
	case "nightcore":
		p.Nightcore = true
	case "sped-up":
		p.SpedUp = true
	case "slowed":
		p.Slowed = true
	case "8d":
		p.EightD = true
	}
}

func collectPerformers(manifest ReleaseManifest) []string {
	var raw []string
	raw = append(raw, manifest.ArtistNames...)
	for _, t := range manifest.Tracks {
		if t.ArtistCredit != "" {
			raw = append(raw, t.ArtistCredit)
		}
		raw = append(raw, t.ArtistAliases...)
	}
	var out []string
	seen := map[string]bool{}
	for _, r := range raw {
		r = strings.TrimSpace(r)
		if r != "" && !matcher.IsVariousArtists(r) && !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}

func namesArtist(label string, performers []string, threshold float64) bool {
	normLabel := " " + matcher.NormalizeText(label) + " "
	for _, p := range performers {
		np := matcher.NormalizeText(p)
		if np != "" && strings.Contains(normLabel, " "+np+" ") {
			return true
		}
	}
	sim, ok := matcher.ArtistSimilarity(performers, []string{label})
	return ok && sim >= threshold
}

func artistConflictForManifest(manifest ReleaseManifest, listing Listing, performers []string, policy matcher.Policy) bool {
	isVA := manifest.Compilation || (len(manifest.ArtistNames) == 1 && matcher.IsVariousArtists(manifest.ArtistNames[0]))
	if isVA && len(listing.Files) > 0 && len(performers) > 0 {
		withArtist, matched := 0, 0
		for _, f := range listing.Files {
			if len(f.Artists) == 0 {
				continue
			}
			withArtist++
			if sim, ok := matcher.ArtistSimilarity(performers, f.Artists); ok && sim >= policy.MinArtistNonConflictSimilarity {
				matched++
			}
		}
		if withArtist > 0 {
			return matched*2 < withArtist
		}
	}
	return artistConflict(listing.ArtistLabel, performers, policy)
}

func artistConflict(label string, performers []string, policy matcher.Policy) bool {
	if label == "" || matcher.IsVariousArtists(label) || len(performers) == 0 {
		return false
	}
	if namesArtist(label, performers, policy.MinArtistNonConflictSimilarity) {
		return false
	}
	labelNonLatin := matcher.HasNonLatinLetter(label)
	for _, p := range performers {
		if labelNonLatin != matcher.HasNonLatinLetter(p) {
			return false
		}
	}
	return true
}

func albumConflict(label string, manifest ReleaseManifest, performers []string, policy matcher.Policy) bool {
	relTitle := matcher.NormalizeText(matcher.CoreTitle(manifest.Title))
	if relTitle == "" {
		return false
	}
	fullLabel := matcher.NormalizeText(matcher.CoreTitle(label))
	if fullLabel != "" && (strings.Contains(" "+fullLabel+" ", " "+relTitle+" ") ||
		strings.Contains(" "+relTitle+" ", " "+fullLabel+" ") ||
		matcher.KeySimilarity(fullLabel, relTitle) >= policy.MinTitleSimilarity) {
		return false
	}
	claims := extractAlbumClaims(label, performers, policy)
	if len(claims) == 0 {
		return false
	}
	relNonLatin := matcher.HasNonLatinLetter(relTitle)
	for _, c := range claims {
		if relNonLatin != matcher.HasNonLatinLetter(c) {
			return false
		}
		if strings.Contains(" "+c+" ", " "+relTitle+" ") ||
			strings.Contains(" "+relTitle+" ", " "+c+" ") ||
			matcher.KeySimilarity(c, relTitle) >= policy.MinTitleSimilarity {
			return false
		}
	}
	return true
}

var (
	bracketSplitRe = regexp.MustCompile(`[\[(][^\])]*[\])]`)
	dashSplitRe    = regexp.MustCompile(`\s+[-–—]\s+|\s*[\\/|]\s*`)
)

func extractAlbumClaims(label string, performers []string, policy matcher.Policy) []string {
	cleaned := bracketSplitRe.ReplaceAllString(label, " - ")
	segments := dashSplitRe.Split(cleaned, -1)
	var claims []string
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" || matcher.IsVariousArtists(seg) {
			continue
		}
		if sim, ok := matcher.ArtistSimilarity(performers, []string{seg}); ok && sim >= policy.MinArtistSimilarity {
			continue
		}
		words := strings.Fields(matcher.NormalizeText(matcher.CoreTitle(seg)))
		start, end := 0, len(words)
		for start < end && isNoiseWord(words[start]) {
			start++
		}
		for end > start && isNoiseWord(words[end-1]) {
			end--
		}
		if start < end {
			claims = append(claims, strings.Join(words[start:end], " "))
		}
	}
	return claims
}

func isNoiseWord(w string) bool {
	return releaseNoiseWords[w] || yearTokenRe.MatchString(w)
}

func matchesIDList(candID, primary string, aliases []string) bool {
	normCand, err := domain.ValidateMBID(candID)
	if err != nil {
		return false
	}
	if p, err := domain.ValidateMBID(primary); err == nil && p == normCand {
		return true
	}
	for _, a := range aliases {
		if na, err := domain.ValidateMBID(a); err == nil && na == normCand {
			return true
		}
	}
	return false
}

func hasMultipleImplausible(judged [][]pairEdge) bool {
	badFiles := map[int]bool{}
	for _, row := range judged {
		for _, e := range row {
			if e.implausible {
				badFiles[e.fileIndex] = true
			}
		}
	}
	return len(badFiles) > 1
}

func allNonIdentityBlockers(blockers []string) bool {
	for _, b := range blockers {
		switch b {
		case "title", "recording-mbid", "isrc-recording-mbid", "artist", "duration", "position":
			return false
		}
	}
	return true
}

func onlyDurationBlocker(blockers []string) bool {
	if len(blockers) == 0 {
		return false
	}
	for _, b := range blockers {
		if b != "duration" {
			return false
		}
	}
	return true
}

func containsStr(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func uniqueStrings(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range list {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
