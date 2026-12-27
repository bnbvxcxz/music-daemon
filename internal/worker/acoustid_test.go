package worker

import (
	"strings"
	"testing"
)

func TestDecodeAcoustIDPayloadDedupeBestScoreAndCode4Hint(t *testing.T) {
	recID := "11111111-1111-4111-8111-111111111111"
	payload := acoustidPayload{
		Status: "ok",
	}
	// First result has lower score, second has higher score for same recording.
	var r1, r2 struct {
		ID         string  `json:"id"`
		Score      float64 `json:"score"`
		Recordings []struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Artists []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"artists"`
			ReleaseGroups []acoustidReleaseGroupJSON `json:"releasegroups"`
		} `json:"recordings"`
	}
	r1.Score = 0.55
	r1.Recordings = append(r1.Recordings, struct {
		ID      string `json:"id"`
		Title   string `json:"title"`
		Artists []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"artists"`
		ReleaseGroups []acoustidReleaseGroupJSON `json:"releasegroups"`
	}{ID: recID, Title: "Song Low"})
	r2.Score = 0.92
	r2.Recordings = append(r2.Recordings, struct {
		ID      string `json:"id"`
		Title   string `json:"title"`
		Artists []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"artists"`
		ReleaseGroups []acoustidReleaseGroupJSON `json:"releasegroups"`
	}{ID: recID, Title: "Song High"})
	payload.Results = append(payload.Results, r1, r2)

	matches, err := decodeAcoustIDPayload(payload)
	if err != nil {
		t.Fatalf("decodeAcoustIDPayload error: %v", err)
	}
	if len(matches) != 1 || matches[0].Score != 0.92 || matches[0].Title != "Song High" {
		t.Fatalf("expected highest-score match 0.92, got %+v", matches)
	}

	// Code 4 on HTTP 200 error payload must include Application API key hint.
	errPayload := acoustidPayload{
		Status: "error",
		Error: &struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}{Code: 4, Message: "invalid API key"},
	}
	_, decErr := decodeAcoustIDPayload(errPayload)
	if decErr == nil || !strings.Contains(decErr.Error(), "Application API key") {
		t.Fatalf("expected Application API key hint, got %v", decErr)
	}

	// extractAcoustIDRelHits must not truncate at 8 releases.
	var rg acoustidReleaseGroupJSON
	for i := 0; i < 10; i++ {
		rg.Releases = append(rg.Releases, struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Country string `json:"country"`
			Mediums []struct {
				TrackCount int `json:"trackcount"`
			} `json:"mediums"`
		}{
			ID: "aaaaaaaa-aaaa-4aaa-8aaa-00000000000" + string(rune('0'+i)),
		})
	}
	if hits := extractAcoustIDRelHits([]acoustidReleaseGroupJSON{rg}); len(hits) != 10 {
		t.Fatalf("expected all 10 release hits without early cap, got %d", len(hits))
	}
}
