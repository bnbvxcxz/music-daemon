package app

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
)

func TestActivityQueueHistorySeparationAndMissingRuleFilter(t *testing.T) {
	// 1. splitActivityWantedItems separates active Queue from terminal History.
	all := []WantedRow{
		{ID: 1, ArtistName: "A", Title: "Pending", Status: domain.WantedStatusPending},
		{ID: 2, ArtistName: "A", Title: "Searching", Status: domain.WantedStatusSearching},
		{ID: 3, ArtistName: "A", Title: "Failed", Status: domain.WantedStatusFailed},
		{ID: 4, ArtistName: "A", Title: "Imported", Status: domain.WantedStatusImported},
	}
	qItems, hItems := splitActivityWantedItems(all, "")
	if len(qItems) != 2 || qItems[0].ID != 1 || qItems[1].ID != 2 {
		t.Fatalf("unexpected queue items: %+v", qItems)
	}
	if len(hItems) != 2 || hItems[0].ID != 3 || hItems[1].ID != 4 {
		t.Fatalf("unexpected history items: %+v", hItems)
	}

	// 2. Missing tab filters strictly by per-artist and default monitoring rules and keeps counts consistent across tabs.
	a1 := "11111111-1111-4111-8111-111111111111"
	a2 := "22222222-2222-4222-8222-222222222222"
	ruleAlbumOnly, _ := json.Marshal(MonitoringRule{Scope: "all", PrimaryTypes: []string{"Album"}})
	defRuleJSON, _ := json.Marshal(MonitoringRule{Scope: "all", PrimaryTypes: []string{"Album", "EP"}})

	st := openAppStubStore(t, &appStubState{
		onQuery: func(q string) ([]string, [][]driver.Value) {
			switch {
			case strings.Contains(q, "FROM daemon_state"):
				return []string{"key", "value_json"}, [][]driver.Value{
					{"artist_rule:" + a1, string(ruleAlbumOnly)},
					{"default_monitoring_rule", string(defRuleJSON)},
				}
			case strings.Contains(q, "COUNT(*) FILTER"):
				return []string{"q", "h"}, [][]driver.Value{{int64(42), int64(17)}}
			case strings.Contains(q, "FROM wanted_items"):
				return []string{"id", "kind", "release_mbid", "recording_mbid", "artist_name", "title", "status", "slskd_search_id", "slskd_username", "staged_path", "failed_peers", "last_error", "requested_by", "created_at", "updated_at"}, nil
			case strings.Contains(q, "NOT EXISTS"):
				return []string{"mbid", "artist_mbid", "name", "title", "primary_type", "secondary_types", "first_release_date", "monitored"}, [][]driver.Value{
					{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", a1, "Artist 1", "Allowed Album", "Album", "{}", "2024-01-01", true},
					{"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", a1, "Artist 1", "Disallowed Broadcast", "Broadcast", "{}", "2024-01-01", true},
					{"cccccccc-cccc-4ccc-8ccc-cccccccccccc", a2, "Artist 2", "Default EP", "EP", "{}", "2024-01-01", true},
					{"dddddddd-dddd-4ddd-8ddd-dddddddddddd", a2, "Artist 2", "Disallowed Single", "Single", "{}", "2024-01-01", true},
				}
			default:
				return nil, nil
			}
		},
	})

	b := NewStoreBackend(context.Background(), st, nil, nil, nil)
	missingView, err := b.GetActivity(context.Background(), "missing", "")
	if err != nil {
		t.Fatalf("GetActivity(missing): %v", err)
	}
	if len(missingView.Missing) != 2 || missingView.MissingCount != 2 {
		t.Fatalf("expected 2 rule-matched missing items, got len=%d count=%d (%+v)", len(missingView.Missing), missingView.MissingCount, missingView.Missing)
	}
	if missingView.QueueCount != 42 || missingView.HistoryCount != 17 {
		t.Fatalf("expected true DB counts (42, 17), got (%d, %d)", missingView.QueueCount, missingView.HistoryCount)
	}

	queueView, err := b.GetActivity(context.Background(), "queue", "")
	if err != nil {
		t.Fatalf("GetActivity(queue): %v", err)
	}
	if queueView.MissingCount != missingView.MissingCount {
		t.Fatalf("MissingCount flipped across tabs: queue=%d missing=%d", queueView.MissingCount, missingView.MissingCount)
	}
}
