package judge

import (
	"math"
	"sort"
	"strings"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/matcher"
)

// PeerCandidate bundles a peer's directory listing with slskd transfer health metrics.
type PeerCandidate struct {
	Peer              string
	Listing           Listing
	HasFreeUploadSlot bool
	UploadSpeed       int64 // bytes per second
	QueueLength       int
}

// ScoredCandidate records the release verdict, effective quality tier, and
// composite ranking score for one PeerCandidate.
type ScoredCandidate struct {
	Candidate      PeerCandidate
	Verdict        ReleaseVerdict
	Tier           QualityTier
	QualityRank    int
	Accepted       bool
	RejectedReason string
	Score          float64
}

// ScoreCandidate evaluates a single PeerCandidate against manifest, profile, and failedPeers.
func ScoreCandidate(
	manifest ReleaseManifest,
	cand PeerCandidate,
	profile QualityProfile,
	failedPeers []string,
	policy matcher.Policy,
) ScoredCandidate {
	for _, fp := range failedPeers {
		if strings.EqualFold(strings.TrimSpace(fp), strings.TrimSpace(cand.Peer)) && fp != "" {
			return ScoredCandidate{
				Candidate:      cand,
				QualityRank:    math.MaxInt,
				RejectedReason: "blacklisted-peer",
			}
		}
	}

	verdict := Release(manifest, cand.Listing, policy)
	if verdict.Kind != VerdictExact {
		domain.Debugf("judge: release=%q peer=%s rejected reason=%s fit=%.2f", manifest.Title, cand.Peer, verdict.Reason, verdict.Fit)
		return ScoredCandidate{
			Candidate:      cand,
			Verdict:        verdict,
			QualityRank:    math.MaxInt,
			RejectedReason: string(verdict.Reason),
		}
	}

	tier := effectiveListingTier(verdict, profile)
	if profile.LosslessOnly && !tier.IsLossless() {
		return ScoredCandidate{
			Candidate:      cand,
			Verdict:        verdict,
			Tier:           tier,
			QualityRank:    math.MaxInt,
			RejectedReason: "lossless-only",
		}
	}
	rank := RankTier(tier, profile)
	if rank == math.MaxInt {
		return ScoredCandidate{
			Candidate:      cand,
			Verdict:        verdict,
			Tier:           tier,
			QualityRank:    math.MaxInt,
			RejectedReason: "quality-ineligible",
		}
	}

	// Group by quality tier/format first: lossless cutoff outranks other lossless,
	// which always outranks lossy (even when a lossy tier is configured as Cutoff).
	tierGroupRank := 100 + rank
	switch {
	case profile.Cutoff != TierUnknown && tier == profile.Cutoff && tier.IsLossless():
		tierGroupRank = 0
	case tier.IsLossless():
		tierGroupRank = 1 + rank
	case profile.Cutoff != TierUnknown && tier == profile.Cutoff:
		tierGroupRank = 50
	}

	// Higher score is better within the winning tier: free upload slot,
	// fastest upload speed, shortest queue, and match fit.
	tierScore := math.Max(0, 100.0-float64(tierGroupRank)*10.0)
	slotBonus := 0.0
	if cand.HasFreeUploadSlot {
		slotBonus = 5.0
	}
	speedBonus := math.Min(4.0, float64(cand.UploadSpeed)/(1024*1024))
	queuePenalty := math.Min(3.0, float64(cand.QueueLength)*0.25)
	totalScore := tierScore + verdict.Fit*10.0 + slotBonus + speedBonus - queuePenalty
	domain.Debugf("judge: release=%q peer=%s accepted tier=%s tierRank=%d speed=%d q=%d fit=%.2f score=%.2f",
		manifest.Title, cand.Peer, tier, tierGroupRank, cand.UploadSpeed, cand.QueueLength, verdict.Fit, totalScore)

	return ScoredCandidate{
		Candidate:   cand,
		Verdict:     verdict,
		Tier:        tier,
		QualityRank: tierGroupRank,
		Accepted:    true,
		Score:       totalScore,
	}
}

// RankCandidates scores all candidates and sorts accepted candidates best-first,
// grouping by quality tier/format first and ranking by fastest peer speed and
// shortest queue within the winning tier.
func RankCandidates(
	manifest ReleaseManifest,
	candidates []PeerCandidate,
	profile QualityProfile,
	failedPeers []string,
	policy matcher.Policy,
) []ScoredCandidate {
	scored := make([]ScoredCandidate, len(candidates))
	for i, c := range candidates {
		scored[i] = ScoreCandidate(manifest, c, profile, failedPeers, policy)
	}

	sort.SliceStable(scored, func(i, j int) bool {
		a, b := scored[i], scored[j]
		if a.Accepted != b.Accepted {
			return a.Accepted
		}
		if !a.Accepted {
			return false
		}
		if a.QualityRank != b.QualityRank {
			return a.QualityRank < b.QualityRank
		}
		if math.Abs(a.Verdict.Fit-b.Verdict.Fit) > 1e-6 {
			return a.Verdict.Fit > b.Verdict.Fit
		}
		if a.Candidate.HasFreeUploadSlot != b.Candidate.HasFreeUploadSlot {
			return a.Candidate.HasFreeUploadSlot
		}
		if a.Candidate.UploadSpeed != b.Candidate.UploadSpeed {
			return a.Candidate.UploadSpeed > b.Candidate.UploadSpeed
		}
		if a.Candidate.QueueLength != b.Candidate.QueueLength {
			return a.Candidate.QueueLength < b.Candidate.QueueLength
		}
		return a.Score > b.Score
	})
	return scored
}

// effectiveListingTier determines the governing QualityTier across all paired
// release files, taking the lowest-ranked (worst) tier so a mixed folder cannot
// masquerade as pure FLAC.
func effectiveListingTier(verdict ReleaseVerdict, profile QualityProfile) QualityTier {
	var worstTier QualityTier
	worstRank := -1

	for _, fi := range verdict.FileForTrack {
		if fi < 0 || fi >= len(verdict.AudioFiles) {
			continue
		}
		f := verdict.AudioFiles[fi]
		name := f.Path
		if name == "" {
			name = f.Filename
		}
		if name == "" {
			name = verdict.PolicyVersion
		}
		t := ClassifyAdvertisedQuality(name, f.BitrateKbps, f.BitDepth, f.SampleRate)
		if t == TierUnknown {
			return TierUnknown
		}
		if profile.LosslessOnly && !t.IsLossless() {
			return t
		}
		r := RankTier(t, profile)
		if r == math.MaxInt {
			return t
		}
		if r > worstRank {
			worstRank = r
			worstTier = t
		}
	}
	return worstTier
}
