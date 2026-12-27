package matcher

import (
	"math"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

// Policy controls thresholds and scoring weights for offline track matching.
type Policy struct {
	Version                        string
	MaxDurationGapMS               int
	SelectedDurationGapMS          int
	MinTitleSimilarity             float64
	MinArtistSimilarity            float64
	MinArtistNonConflictSimilarity float64
	SelectableScore                float64
	RunnerUpMargin                 float64
}

// DefaultPolicy mirrors Aurral's aurral-native-6 matching thresholds.
var DefaultPolicy = Policy{
	Version:                        "aurral-native-6",
	MaxDurationGapMS:               10000,
	SelectedDurationGapMS:          2000,
	MinTitleSimilarity:             0.70,
	MinArtistSimilarity:            0.90,
	MinArtistNonConflictSimilarity: 0.40,
	SelectableScore:                0.78,
	RunnerUpMargin:                 0.05,
}

// TrackRequest describes the expected MusicBrainz track to match against.
// Aliases holds alternate or romanized titles from transl-tracklisting pseudo-releases.
type TrackRequest struct {
	Title                string
	Aliases              []string
	AlbumName            string
	Artists              []string
	ArtistAliases        []string
	SecondaryTypes       []string
	DurationMS           int
	PressingDurationsMS  []int
	ReleaseGroupMBID     string
	ReleaseTrackMBID     string
	RecordingMBID        string
	RecordingMBIDAliases []string
	TrackNumber          int
	DiscNumber           int
	AlbumTrackTitles     []string
	ISRC                 string
}

// RequestFromManifest constructs a TrackRequest from a resolved domain Release and TrackManifest.
func RequestFromManifest(rel domain.Release, track domain.TrackManifest) TrackRequest {
	var artists []string
	if track.ArtistCredit != "" && !IsVariousArtists(track.ArtistCredit) {
		artists = append(artists, track.ArtistCredit)
	} else if rel.ArtistCredit != "" && !IsVariousArtists(rel.ArtistCredit) {
		artists = append(artists, rel.ArtistCredit)
	}
	titles := make([]string, len(rel.Tracks))
	for i, t := range rel.Tracks {
		titles[i] = t.Title
	}
	return TrackRequest{
		Title:            track.Title,
		Aliases:          track.Aliases,
		AlbumName:        rel.Title,
		Artists:          artists,
		DurationMS:       track.DurationMS,
		ReleaseGroupMBID: rel.ReleaseGroupMBID,
		ReleaseTrackMBID: track.ReleaseTrackMBID,
		RecordingMBID:    track.RecordingMBID,
		TrackNumber:      track.Position,
		DiscNumber:       track.DiscNumber,
		AlbumTrackTitles: titles,
	}
}

// Candidate describes an offered or downloaded audio file to evaluate.
type Candidate struct {
	Title             string
	VersionTitle      string
	FileNameTitle     string
	Filename          string
	Album             string
	Artists           []string
	Path              string
	DirectoryPath     string
	ReleaseGroupMBID  string
	ReleaseTrackMBID  string
	RecordingMBID     string
	ISRCRecordingMBID string
	DurationMS        int
	SizeBytes         int64
	TrackNumber       int
	DiscNumber        int
}

// MatchResult summarizes evidence, contradictions, and similarity scores for one Candidate.
type MatchResult struct {
	Score            float64
	TitleSimilarity  float64
	ArtistSimilarity float64
	HasArtist        bool
	DurationGapMS    int
	HasDuration      bool
	Evidence         []string
	Contradictions   []string
	MatchedTitle     string
}

// Decision is the automatic selection outcome for a pool of search candidates.
type Decision string

// Matcher decision and position match constants.
const (
	// DecisionSelectable defines the DecisionSelectable constant.
	DecisionSelectable Decision = "selectable"
	DecisionUncertain  Decision = "uncertain"
	DecisionSkip       Decision = "skip"
)

// DecisionResult is returned by DecideRecording.
type DecisionResult struct {
	Decision      Decision
	SelectedIndex int // -1 when no candidate is automatically selectable
	Candidates    []MatchResult
	PolicyVersion string
}

// VerifyDecision is the post-download verification outcome for one file.
type VerifyDecision string

// Matcher decision and position match constants.
const (
	// VerifyMatched defines the VerifyMatched constant.
	VerifyMatched   VerifyDecision = "matched"
	VerifyAmbiguous VerifyDecision = "ambiguous"
	VerifyNoMatch   VerifyDecision = "no_match"
)

// VerifyResult is returned by VerifyDownloadedRecording.
type VerifyResult struct {
	Decision      VerifyDecision
	Match         MatchResult
	PolicyVersion string
}

// PositionMatch describes how a file's {disc, track} compares to a manifest track.
type PositionMatch string

// Matcher decision and position match constants.
const (
	// PosSame defines the PosSame constant.
	PosSame      PositionMatch = "same"
	PosDifferent PositionMatch = "different"
	PosUnknown   PositionMatch = "unknown"
)

var vaPattern = regexp.MustCompile(`(?i)^(?:various(?:\s+artists)?|v\.?a\.?)$`)

// IsVariousArtists reports whether credit is a MusicBrainz "Various Artists" placeholder.
func IsVariousArtists(credit string) bool {
	trimmed := strings.TrimSpace(credit)
	if trimmed == "" {
		return false
	}
	if domain.NormalizeMBID(trimmed) == domain.VariousArtistsMBID {
		return true
	}
	return vaPattern.MatchString(trimmed)
}

var (
	artistSplitRe = regexp.MustCompile(`(?i)\s*[,;]\s*|\s+(?:&|/|x|×)\s+`)
	leadingTheRe  = regexp.MustCompile(`^the\s+`)
)

func creditedArtists(credit string) []string {
	whole := strings.TrimSpace(WithoutFeaturedArtists(credit))
	if whole == "" {
		return nil
	}
	seen := map[string]bool{whole: true}
	out := []string{whole}
	for _, part := range artistSplitRe.Split(whole, -1) {
		p := strings.TrimSpace(part)
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

func artistKey(name string) string {
	replaced := strings.ReplaceAll(name, "&", " and ")
	norm := NormalizeText(replaced)
	norm = leadingTheRe.ReplaceAllString(norm, "")
	if norm != "" {
		return norm
	}
	return SymbolText(name)
}

func artistKeys(name string) (spaced, joined string) {
	k := artistKey(name)
	if k == "" {
		return "", ""
	}
	return k, strings.ReplaceAll(k, " ", "")
}

// ArtistSimilarity computes the maximum similarity across requested artist names
// (ignoring Various Artists) and offered credits, returning (score, true) when
// both sides have at least one non-empty artist key.
func ArtistSimilarity(requested, credits []string) (float64, bool) {
	type keyPair struct{ spaced, joined string }
	var reqKeys []keyPair
	for _, r := range requested {
		if IsVariousArtists(r) {
			continue
		}
		s, j := artistKeys(WithoutFeaturedArtists(r))
		if s != "" {
			reqKeys = append(reqKeys, keyPair{s, j})
		}
	}
	var offKeys []keyPair
	for _, c := range credits {
		for _, part := range creditedArtists(c) {
			s, j := artistKeys(part)
			if s != "" {
				offKeys = append(offKeys, keyPair{s, j})
			}
		}
	}
	if len(reqKeys) == 0 || len(offKeys) == 0 {
		return 0, false
	}
	best := 0.0
	for _, rk := range reqKeys {
		for _, ok := range offKeys {
			if sim := KeySimilarity(rk.spaced, ok.spaced); sim > best {
				best = sim
			}
			if sim := KeySimilarity(rk.joined, ok.joined); sim > best {
				best = sim
			}
		}
	}
	return best, true
}

func foldCyrillicAndNFKC(s string) string {
	s = norm.NFKC.String(s)
	return strings.NewReplacer("ё", "е", "Ё", "Е").Replace(s)
}

func nonLatinTitleContradiction(expected, offered string) bool {
	a := NormalizeText(CoreTitle(foldCyrillicAndNFKC(expected)))
	b := NormalizeText(CoreTitle(foldCyrillicAndNFKC(offered)))
	if a == "" || b == "" || a == b {
		return false
	}
	return HasNonLatinLetter(a) || HasNonLatinLetter(b)
}

func requestTitles(req TrackRequest) []string {
	seen := make(map[string]bool, 1+len(req.Aliases))
	var out []string
	add := func(t string) {
		t = strings.TrimSpace(t)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	add(req.Title)
	for _, a := range req.Aliases {
		add(a)
	}
	return out
}

// CompareTrack scores a Candidate against req (including TrackManifest.Aliases)
// and collects supporting evidence and any disqualifying contradictions.
func CompareTrack(req TrackRequest, cand Candidate, policy Policy) MatchResult {
	var contradictions []string
	seenContra := map[string]bool{}
	addContra := func(c string) {
		if c != "" && !seenContra[c] {
			seenContra[c] = true
			contradictions = append(contradictions, c)
		}
	}

	reqIDs := collectValidMBIDs(append([]string{req.RecordingMBID}, req.RecordingMBIDAliases...))
	candID, _ := domain.ValidateMBID(cand.RecordingMBID)
	sameRec := candID != "" && containsString(reqIDs, candID)
	if len(reqIDs) > 0 && candID != "" && !sameRec {
		addContra("recording-mbid")
	}

	reqRelTrack, _ := domain.ValidateMBID(req.ReleaseTrackMBID)
	candRelTrack, _ := domain.ValidateMBID(cand.ReleaseTrackMBID)
	sameRelTrack := reqRelTrack != "" && candRelTrack != "" && reqRelTrack == candRelTrack
	if reqRelTrack != "" && candRelTrack != "" && !sameRelTrack {
		addContra("release-track-mbid")
	}

	isrcID, _ := domain.ValidateMBID(cand.ISRCRecordingMBID)
	sameISRC := isrcID != "" && containsString(reqIDs, isrcID)
	if len(reqIDs) > 0 && isrcID != "" && !sameISRC {
		addContra("isrc-recording-mbid")
	}

	bestTitleRef, bestTitleSim := matchBestTitle(requestTitles(req), cand.Title)
	if bestTitleRef == "" {
		bestTitleRef = req.Title
	}

	// Non-Latin contradiction is checked against the best-matching canonical/alias title
	// so a romanized or translated pseudo-release alias can still match cleanly.
	if cand.Title != "" && nonLatinTitleContradiction(bestTitleRef, cand.Title) {
		addContra("title")
	}

	reqVariants := buildRequestVariantProfile(req, bestTitleRef)
	candVariants := buildCandidateVariantProfile(cand)
	for _, v := range VariantContradictions(reqVariants, candVariants) {
		if !ReleaseMixVariants[v] {
			addContra(v)
		}
	}

	gapMS, hasDuration := minDurationGap(req.DurationMS, req.PressingDurationsMS, cand.DurationMS)
	if hasDuration && gapMS > policy.MaxDurationGapMS {
		addContra("duration")
	}
	if isImplausibleFile(cand) {
		addContra("implausible-file")
	}

	performers := requestPerformers(req)
	artistSim, hasArtist := ArtistSimilarity(performers, cand.Artists)
	if hasArtist && artistSim < policy.MinArtistNonConflictSimilarity {
		addContra("artist")
	}

	// An unambiguous ISRC identifies the recording even if tags differ in title or artist.
	if sameISRC {
		contradictions = filterOut(contradictions, "title", "artist")
	}

	var evidence []string
	if sameRelTrack {
		evidence = append(evidence, "release-track-mbid")
	}
	if sameRec {
		evidence = append(evidence, "recording-mbid")
	}
	if sameISRC {
		evidence = append(evidence, "isrc")
	}
	if bestTitleSim >= policy.MinTitleSimilarity {
		evidence = append(evidence, "title")
	}
	if hasArtist && artistSim >= policy.MinArtistSimilarity {
		evidence = append(evidence, "artist")
	}
	if hasDuration && gapMS <= policy.MaxDurationGapMS {
		evidence = append(evidence, "duration")
	}
	posMatch := ComparePosition(req.DiscNumber, req.TrackNumber, cand.DiscNumber, cand.TrackNumber, 0)
	if posMatch == PosSame {
		evidence = append(evidence, "track-position")
	}
	score := computeCompareScore(bestTitleSim, artistSim, hasDuration, gapMS, policy.MaxDurationGapMS, sameRelTrack, sameRec || sameISRC, posMatch)

	return MatchResult{
		Score:            score,
		TitleSimilarity:  bestTitleSim,
		ArtistSimilarity: artistSim,
		HasArtist:        hasArtist,
		DurationGapMS:    gapMS,
		HasDuration:      hasDuration,
		Evidence:         evidence,
		Contradictions:   contradictions,
		MatchedTitle:     bestTitleRef,
	}
}

func matchBestTitle(titles []string, candTitle string) (string, float64) {
	bestRef := ""
	bestSim := 0.0
	candKey := TitleKey(candTitle)
	for _, refTitle := range titles {
		if sim := KeySimilarity(TitleKey(refTitle), candKey); sim > bestSim {
			bestSim = sim
			bestRef = refTitle
		}
	}
	return bestRef, bestSim
}

func computeCompareScore(titleSim, artistSim float64, hasDuration bool, gapMS, maxGapMS int, sameRelTrack, sameRecOrISRC bool, posMatch PositionMatch) float64 {
	durScore := 0.0
	if hasDuration {
		durScore = math.Max(0, 1-float64(gapMS)/float64(maxGapMS))
	}
	idBonus := 0.0
	if sameRelTrack {
		idBonus = 0.35
	} else if sameRecOrISRC {
		idBonus = 0.20
	}
	posAdj := 0.0
	switch posMatch {
	case PosSame:
		posAdj = 0.08
	case PosDifferent:
		posAdj = -0.10
	}
	return math.Max(0, math.Min(1.0, titleSim*0.55+artistSim*0.20+durScore*0.25+idBonus+posAdj))
}

// DecideRecording evaluates a slice of search candidates and selects a single
// unambiguous winner when one clears all safety thresholds.
func DecideRecording(req TrackRequest, candidates []Candidate, policy Policy) DecisionResult {
	results := make([]MatchResult, len(candidates))
	type indexedResult struct {
		idx int
		res MatchResult
	}
	var eligible []indexedResult

	for i, cand := range candidates {
		res := CompareTrack(req, cand, policy)
		results[i] = res
		if len(res.Contradictions) == 0 && len(res.Evidence) >= 2 && containsString(res.Evidence, "title") {
			eligible = append(eligible, indexedResult{idx: i, res: res})
		}
	}

	sort.SliceStable(eligible, func(i, j int) bool {
		if eligible[i].res.Score != eligible[j].res.Score {
			return eligible[i].res.Score > eligible[j].res.Score
		}
		iRT := containsString(eligible[i].res.Evidence, "release-track-mbid")
		jRT := containsString(eligible[j].res.Evidence, "release-track-mbid")
		if iRT != jRT {
			return iRT
		}
		iPos := containsString(eligible[i].res.Evidence, "track-position")
		jPos := containsString(eligible[j].res.Evidence, "track-position")
		if iPos != jPos {
			return iPos
		}
		if eligible[i].res.HasDuration && eligible[j].res.HasDuration && eligible[i].res.DurationGapMS != eligible[j].res.DurationGapMS {
			return eligible[i].res.DurationGapMS < eligible[j].res.DurationGapMS
		}
		return eligible[i].idx < eligible[j].idx
	})

	out := DecisionResult{
		Decision:      DecisionSkip,
		SelectedIndex: -1,
		Candidates:    results,
		PolicyVersion: policy.Version,
	}
	if len(eligible) == 0 {
		return out
	}

	best := eligible[0]
	hasMBID := containsString(best.res.Evidence, "release-track-mbid") || containsString(best.res.Evidence, "recording-mbid") || containsString(best.res.Evidence, "isrc")
	strongDuration := hasMBID || (best.res.HasDuration && best.res.DurationGapMS <= policy.SelectedDurationGapMS)
	singleNeedsExactDur := len(candidates) == 1 && !hasMBID && (!best.res.HasDuration || best.res.DurationGapMS > 500)
	performerUnknown := len(requestPerformers(req)) == 0 && len(req.Artists) > 0
	strictlyBrokenTie := len(eligible) > 1 &&
		((containsString(best.res.Evidence, "release-track-mbid") && !containsString(eligible[1].res.Evidence, "release-track-mbid")) ||
			(containsString(best.res.Evidence, "track-position") && !containsString(eligible[1].res.Evidence, "track-position")))
	runnerUpClose := len(eligible) > 1 && !strictlyBrokenTie && best.res.Score-eligible[1].res.Score < policy.RunnerUpMargin

	if strongDuration && !singleNeedsExactDur && (!performerUnknown || hasMBID) && best.res.Score >= policy.SelectableScore && !runnerUpClose {
		out.Decision = DecisionSelectable
		out.SelectedIndex = best.idx
		return out
	}

	out.Decision = DecisionUncertain
	return out
}

// VerifyDownloadedRecording performs post-download verification on an observed file.
func VerifyDownloadedRecording(req TrackRequest, observed Candidate, policy Policy) VerifyResult {
	res := CompareTrack(req, observed, policy)
	sameAlbum := NormalizeText(req.AlbumName) != "" && NormalizeText(req.AlbumName) == NormalizeText(observed.Album)
	sameISRC := containsString(res.Evidence, "isrc")
	hasMBID := containsString(res.Evidence, "recording-mbid")

	if sameAlbum && !sameISRC && !containsString(res.Evidence, "release-track-mbid") && isSiblingTrackPosition(req, observed.TrackNumber, observed.DiscNumber) {
		res.Contradictions = appendUnique(res.Contradictions, "sibling-track-index")
	}
	if hasFilenameTitleContradiction(req, observed, res, policy) {
		res.Contradictions = appendUnique(res.Contradictions, "filename-title")
	}
	if !hasMBID && !sameISRC && !containsString(res.Evidence, "title") {
		res.Contradictions = appendUnique(res.Contradictions, "title")
	}

	sameReleaseGroup := domain.IsValidMBID(req.ReleaseGroupMBID) && domain.NormalizeMBID(req.ReleaseGroupMBID) == domain.NormalizeMBID(observed.ReleaseGroupMBID)
	decision := VerifyAmbiguous
	switch {
	case len(res.Contradictions) > 0:
		if sameReleaseGroup && onlyEditionMBIDContradictions(res.Contradictions) {
			decision = VerifyAmbiguous
		} else {
			decision = VerifyNoMatch
		}
	case hasMBID || sameISRC:
		decision = VerifyMatched
	case !containsString(res.Evidence, "title") || !containsString(res.Evidence, "artist"):
		decision = VerifyAmbiguous
	default:
		durationFits := false
		if res.HasDuration {
			durationFits = res.DurationGapMS <= policy.SelectedDurationGapMS
		} else if req.DurationMS == 0 && len(req.PressingDurationsMS) == 0 && sameAlbum && isRequestedTrackPosition(req, observed.TrackNumber, observed.DiscNumber) {
			durationFits = true
		}
		if durationFits {
			decision = VerifyMatched
		}
	}

	return VerifyResult{
		Decision:      decision,
		Match:         res,
		PolicyVersion: policy.Version,
	}
}

func onlyEditionMBIDContradictions(contras []string) bool {
	if len(contras) == 0 {
		return false
	}
	for _, c := range contras {
		if c != "recording-mbid" && c != "isrc-recording-mbid" {
			return false
		}
	}
	return true
}

// ComparePosition compares a manifest track's {disc, position} against a file's
// {disc, trackNumber}, supporting per-disc numbering, running numbers across
// discs, and disc-hundreds encoding (e.g. 203 -> disc 2, track 3).
func ComparePosition(trackDisc, trackNum, fileDisc, fileNum, runningNum int) PositionMatch {
	if fileNum <= 0 || (trackNum <= 0 && runningNum <= 0) {
		return PosUnknown
	}
	if fileDisc > 0 && trackDisc > 0 && fileDisc != trackDisc {
		return PosDifferent
	}
	if fileNum == trackNum || (runningNum > 0 && fileNum == runningNum) {
		return PosSame
	}
	if trackDisc > 0 && fileNum > 100 && fileNum/100 == trackDisc && fileNum%100 == trackNum {
		return PosSame
	}
	return PosDifferent
}

// PairEdge represents a candidate weighted edge from a manifest track to a file.
type PairEdge struct {
	TrackIndex int
	FileIndex  int
	Score      float64
}

// PairingResult holds the 1-to-1 track-to-file assignment from PairTracksWithFiles.
type PairingResult struct {
	Pairs               []PairEdge
	UnassignedTrackIdxs []int
	UnassignedFileIdxs  []int
}

// PairTracksWithFiles solves maximum-cardinality, then maximum-weight bipartite
// matching via the Hungarian algorithm so every track takes at most one file.
func PairTracksWithFiles(edges [][]PairEdge, fileCount int) PairingResult {
	trackCount := len(edges)
	if trackCount == 0 || fileCount == 0 {
		unassignedTracks := make([]int, trackCount)
		for i := range unassignedTracks {
			unassignedTracks[i] = i
		}
		unassignedFiles := make([]int, fileCount)
		for i := range unassignedFiles {
			unassignedFiles[i] = i
		}
		return PairingResult{
			UnassignedTrackIdxs: unassignedTracks,
			UnassignedFileIdxs:  unassignedFiles,
		}
	}

	// Cardinality bonus guarantees any maximal matching beats a smaller-cardinality
	// matching with higher individual edge weights.
	cardinalityBonus := float64(trackCount + 1)
	colCount := fileCount + trackCount
	weights := make([][]float64, trackCount)
	for t := 0; t < trackCount; t++ {
		row := make([]float64, colCount)
		for _, e := range edges[t] {
			if e.FileIndex >= 0 && e.FileIndex < fileCount {
				w := cardinalityBonus + e.Score
				if w > row[e.FileIndex] {
					row[e.FileIndex] = w
				}
			}
		}
		weights[t] = row
	}

	assignedCols := maximumWeightColumns(weights, colCount)
	trackForFile := make([]int, fileCount)
	for i := range trackForFile {
		trackForFile[i] = -1
	}

	var pairs []PairEdge
	pairedTracks := make([]bool, trackCount)
	for t, f := range assignedCols {
		if f < 0 || f >= fileCount {
			continue
		}
		for _, e := range edges[t] {
			if e.FileIndex == f {
				e.TrackIndex = t
				pairs = append(pairs, e)
				pairedTracks[t] = true
				trackForFile[f] = t
				break
			}
		}
	}

	var unassignedTracks []int
	for t, ok := range pairedTracks {
		if !ok {
			unassignedTracks = append(unassignedTracks, t)
		}
	}
	var unassignedFiles []int
	for f, t := range trackForFile {
		if t < 0 {
			unassignedFiles = append(unassignedFiles, f)
		}
	}
	return PairingResult{
		Pairs:               pairs,
		UnassignedTrackIdxs: unassignedTracks,
		UnassignedFileIdxs:  unassignedFiles,
	}
}

func maximumWeightColumns(weights [][]float64, colCount int) []int {
	rowCount := len(weights)
	u := make([]float64, rowCount+1)
	v := make([]float64, colCount+1)
	p := make([]int, colCount+1)
	way := make([]int, colCount+1)

	for i := 1; i <= rowCount; i++ {
		hungarianAugmentRow(weights, colCount, i, u, v, p, way)
	}

	cols := make([]int, rowCount)
	for i := range cols {
		cols[i] = -1
	}
	for j := 1; j <= colCount; j++ {
		if p[j] > 0 {
			cols[p[j]-1] = j - 1
		}
	}
	return cols
}

func hungarianAugmentRow(weights [][]float64, colCount, rowIdx int, u, v []float64, p, way []int) {
	p[0] = rowIdx
	j0 := 0
	minv := make([]float64, colCount+1)
	used := make([]bool, colCount+1)
	for j := range minv {
		minv[j] = math.Inf(1)
	}
	for {
		used[j0] = true
		i0 := p[j0]
		delta := math.Inf(1)
		j1 := 0
		row := weights[i0-1]
		for j := 1; j <= colCount; j++ {
			if used[j] {
				continue
			}
			cur := -row[j-1] - u[i0] - v[j]
			if cur < minv[j] {
				minv[j] = cur
				way[j] = j0
			}
			if minv[j] < delta {
				delta = minv[j]
				j1 = j
			}
		}
		for j := 0; j <= colCount; j++ {
			if used[j] {
				u[p[j]] += delta
				v[j] -= delta
			} else {
				minv[j] -= delta
			}
		}
		j0 = j1
		if p[j0] == 0 {
			break
		}
	}
	for {
		j1 := way[j0]
		p[j0] = p[j1]
		j0 = j1
		if j0 == 0 {
			break
		}
	}
}

func isSiblingTrackPosition(req TrackRequest, actualTrack, actualDisc int) bool {
	if req.TrackNumber <= 0 || actualTrack <= 0 {
		return false
	}
	reqDisc := req.DiscNumber
	if reqDisc <= 0 {
		reqDisc = 1
	}
	actDisc := actualDisc
	if actDisc <= 0 {
		actDisc = 1
	}
	if actualTrack == req.TrackNumber && actDisc == reqDisc {
		return false
	}
	if req.DiscNumber > 0 && actualDisc > 0 && actDisc != reqDisc {
		return len(req.AlbumTrackTitles) > 0
	}
	if actualTrack-1 >= len(req.AlbumTrackTitles) {
		return false
	}
	// Do not bail out when sibling titles match (e.g. [untitled] or / and \ collisions):
	// track position is the only way to tell same-titled sibling tracks apart.
	return len(req.AlbumTrackTitles) > 1 || req.AlbumTrackTitles[actualTrack-1] != ""
}

func isRequestedTrackPosition(req TrackRequest, actualTrack, actualDisc int) bool {
	if req.TrackNumber <= 0 || actualTrack != req.TrackNumber {
		return false
	}
	reqDisc := req.DiscNumber
	if reqDisc <= 0 {
		reqDisc = 1
	}
	if actualDisc <= 0 {
		actualDisc = 1
	}
	return reqDisc == actualDisc
}

func hasFilenameTitleContradiction(req TrackRequest, obs Candidate, res MatchResult, policy Policy) bool {
	if obs.FileNameTitle == "" || containsString(res.Evidence, "isrc") {
		return false
	}
	ref := res.MatchedTitle
	if ref == "" {
		ref = req.Title
	}
	if nonLatinTitleContradiction(ref, obs.FileNameTitle) {
		return true
	}
	if res.TitleSimilarity >= policy.MinTitleSimilarity && TitleMatchText(obs.FileNameTitle) != "" {
		return KeySimilarity(TitleKey(ref), TitleKey(obs.FileNameTitle)) < policy.MinTitleSimilarity
	}
	return false
}

func buildRequestVariantProfile(req TrackRequest, matchedTitle string) VariantProfile {
	p := ExtractVariants(matchedTitle)
	p = MergeVariants(p, ExtractLabelVariants(req.AlbumName))
	for _, st := range req.SecondaryTypes {
		p = MergeVariants(p, ExtractLabelVariants(st))
		if strings.EqualFold(strings.TrimSpace(st), "Live") {
			p.Live = true
		}
	}
	return p
}

func buildCandidateVariantProfile(cand Candidate) VariantProfile {
	titleSrc := cand.VersionTitle
	if titleSrc == "" {
		titleSrc = cand.Title
	}
	p := ExtractVariants(titleSrc)
	if cand.FileNameTitle != "" {
		p = MergeVariants(p, ExtractVariants(cand.FileNameTitle))
	} else if cand.Filename != "" {
		p = MergeVariants(p, ExtractVariants(cand.Filename))
	}
	if cand.Album != "" {
		p = MergeVariants(p, ExtractLabelVariants(cand.Album))
	}
	dir := cand.DirectoryPath
	if dir == "" && cand.Path != "" {
		dir = filepath.Dir(strings.ReplaceAll(cand.Path, "\\", "/"))
	}
	if dir != "" && dir != "." {
		p = MergeVariants(p, ExtractLabelVariants(dir))
	}
	return p
}

func minDurationGap(primary int, pressings []int, candMS int) (int, bool) {
	if candMS <= 0 {
		return 0, false
	}
	best := math.MaxInt
	found := false
	check := func(target int) {
		if target <= 0 {
			return
		}
		gap := target - candMS
		if gap < 0 {
			gap = -gap
		}
		if !found || gap < best {
			best = gap
			found = true
		}
	}
	check(primary)
	for _, p := range pressings {
		check(p)
	}
	return best, found
}

func isImplausibleFile(cand Candidate) bool {
	if cand.SizeBytes <= 0 || cand.DurationMS <= 0 {
		return false
	}
	kbps := float64(cand.SizeBytes*8) / float64(cand.DurationMS)
	name := strings.TrimSpace(cand.Filename)
	if name == "" {
		name = strings.TrimSpace(cand.Path)
	}
	ext := strings.ToLower(filepath.Ext(name))
	if ext == ".flac" || ext == ".wav" || ext == ".alac" {
		return kbps < 128
	}
	return kbps < 32
}

func requestPerformers(req TrackRequest) []string {
	var out []string
	for _, a := range req.Artists {
		if !IsVariousArtists(a) && strings.TrimSpace(a) != "" {
			out = append(out, a)
		}
	}
	for _, a := range req.ArtistAliases {
		if !IsVariousArtists(a) && strings.TrimSpace(a) != "" {
			out = append(out, a)
		}
	}
	return out
}

func collectValidMBIDs(raw []string) []string {
	var out []string
	for _, r := range raw {
		if id, err := domain.ValidateMBID(r); err == nil {
			out = append(out, id)
		}
	}
	return out
}

func containsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func appendUnique(list []string, item string) []string {
	if containsString(list, item) {
		return list
	}
	return append(list, item)
}

func filterOut(list []string, drop ...string) []string {
	dropSet := make(map[string]bool, len(drop))
	for _, d := range drop {
		dropSet[d] = true
	}
	out := make([]string, 0, len(list))
	for _, s := range list {
		if !dropSet[s] {
			out = append(out, s)
		}
	}
	return out
}
