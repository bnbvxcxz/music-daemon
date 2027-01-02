package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/domain"
	"github.com/bnbvxcxz/music-daemon/internal/slskd"
)

type stubQueueBulkBackend struct {
	*StoreBackend
	deletedID      int64
	clearedScope   string
	clearedInvalid bool
	retried        bool
}

func (b *stubQueueBulkBackend) DeleteWanted(_ context.Context, id int64) error {
	b.deletedID = id
	return nil
}

func (b *stubQueueBulkBackend) ClearWanted(_ context.Context, scope string) (int, error) {
	b.clearedScope = scope
	return 3, nil
}

func (b *stubQueueBulkBackend) ClearInvalidFailedWanted(context.Context) (int, error) {
	b.clearedInvalid = true
	return 4, nil
}

func (b *stubQueueBulkBackend) RetryFailedWanted(context.Context) (RetryFailedSummary, error) {
	b.retried = true
	return RetryFailedSummary{Retried: 2, SkippedInvalid: 1}, nil
}

func TestQueueBulkHandlers(t *testing.T) {
	be := &stubQueueBulkBackend{StoreBackend: NewStoreBackend(context.Background(), nil, nil, nil, nil)}
	if err := be.SaveDirectoryConfig(context.Background(), DirectoryConfig{MusicRoot: t.TempDir(), StagingRoot: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(be, nil)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Delete single wanted item
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/17/delete", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || be.deletedID != 17 {
		t.Fatalf("POST /queue/17/delete failed: code=%d id=%d", rec.Code, be.deletedID)
	}

	// Delete single wanted item via HTMX returns 200 with OOB #activity-tabs + HX-Trigger toast
	hxReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/18/delete", nil)
	hxReq.Header.Set("HX-Request", "true")
	hxRec := httptest.NewRecorder()
	h.ServeHTTP(hxRec, hxReq)
	if hxRec.Code != http.StatusOK || be.deletedID != 18 || !strings.Contains(hxRec.Body.String(), `id="activity-tabs"`) || !strings.Contains(hxRec.Body.String(), `hx-swap-oob="outerHTML"`) {
		t.Fatalf("HTMX POST /queue/18/delete = (%d, id=%d, body=%q)", hxRec.Code, be.deletedID, hxRec.Body.String())
	}
	if !strings.Contains(hxRec.Header().Get("HX-Trigger"), "showToast") {
		t.Fatalf("HTMX POST /queue/18/delete missing HX-Trigger showToast: %q", hxRec.Header().Get("HX-Trigger"))
	}

	// Clear completed
	form := url.Values{"scope": {"imported"}}
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/clear", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || be.clearedScope != "imported" {
		t.Fatalf("POST /queue/clear failed: code=%d scope=%q", rec.Code, be.clearedScope)
	}

	// Retry failed
	req = httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/retry-failed", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || !be.retried {
		t.Fatalf("POST /queue/retry-failed failed: code=%d retried=%v", rec.Code, be.retried)
	}
	if loc := rec.Header().Get("Location"); !strings.Contains(loc, "Retrying+2+failed+item") || !strings.Contains(loc, "skipped+1+invalid") {
		t.Fatalf("POST /queue/retry-failed flash missing summary counts: %q", loc)
	}

	// Retry failed (JSON)
	jreq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/retry-failed", nil)
	jreq.Header.Set("Accept", "application/json")
	jrec := httptest.NewRecorder()
	h.ServeHTTP(jrec, jreq)
	if jrec.Code != http.StatusOK {
		t.Fatalf("JSON POST /queue/retry-failed code=%d body=%s", jrec.Code, jrec.Body.String())
	}
	var sum RetryFailedSummary
	if err := json.Unmarshal(jrec.Body.Bytes(), &sum); err != nil {
		t.Fatalf("decode retry-failed JSON: %v (%s)", err, jrec.Body.String())
	}
	if sum.Retried != 2 || sum.SkippedInvalid != 1 || sum.Failed != 0 {
		t.Fatalf("unexpected retry-failed summary: %+v", sum)
	}

	// Clear invalid failed items (HTML flash)
	creq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/clear-invalid", nil)
	crec := httptest.NewRecorder()
	h.ServeHTTP(crec, creq)
	if crec.Code != http.StatusSeeOther || !be.clearedInvalid {
		t.Fatalf("POST /queue/clear-invalid failed: code=%d cleared=%v", crec.Code, be.clearedInvalid)
	}
	if loc := crec.Header().Get("Location"); !strings.Contains(loc, "Cleared+4+invalid+item") {
		t.Fatalf("POST /queue/clear-invalid flash missing count: %q", loc)
	}

	// Clear invalid failed items (JSON)
	cjreq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/queue/clear-invalid", nil)
	cjreq.Header.Set("Accept", "application/json")
	cjrec := httptest.NewRecorder()
	h.ServeHTTP(cjrec, cjreq)
	if cjrec.Code != http.StatusOK || !strings.Contains(cjrec.Body.String(), `"cleared":4`) {
		t.Fatalf("JSON POST /queue/clear-invalid code=%d body=%s", cjrec.Code, cjrec.Body.String())
	}
}

func TestAttachSlskdProgress(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v0/transfers/downloads" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"directories": []map[string]any{
					{
						"files": []slskd.Transfer{
							{ID: "t1", Username: "PeerOne", BytesTransferred: 5 * 1024 * 1024, Size: 10 * 1024 * 1024, State: "InProgress"},
						},
					},
				},
			},
		})
	}))
	defer ts.Close()

	sb := NewStoreBackend(context.Background(), nil, nil, nil, nil)
	sb.SetDownloaderConfig(DownloaderConfig{SlskdURL: ts.URL})

	items := []WantedRow{
		{ID: 1, Status: domain.WantedStatusDownloading, SlskdUsername: "peerone"},
		{ID: 2, Status: domain.WantedStatusPending, SlskdUsername: ""},
	}
	sb.AttachSlskdProgress(context.Background(), items)
	if items[0].ProgressPct != 50 || !strings.Contains(items[0].ProgressLabel, "50%") {
		t.Fatalf("expected 50%% progress, got pct=%d label=%q", items[0].ProgressPct, items[0].ProgressLabel)
	}
	if items[1].ProgressPct != 0 || items[1].ProgressLabel != "" {
		t.Fatalf("unexpected progress on pending item: %+v", items[1])
	}
}

func TestQueueRowsBlacklistButtonVisibility(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	cases := []struct {
		name string
		row  WantedRow
		want bool
	}{
		{
			name: "pending without peer hides blacklist",
			row:  WantedRow{ID: 1, Kind: domain.WantedKindRelease, Status: domain.WantedStatusPending},
			want: false,
		},
		{
			name: "imported with peer hides blacklist",
			row:  WantedRow{ID: 2, Kind: domain.WantedKindRelease, Status: domain.WantedStatusImported, SlskdUsername: "peer1"},
			want: false,
		},
		{
			name: "failed without peer hides blacklist and shows retry",
			row:  WantedRow{ID: 3, Kind: domain.WantedKindRelease, Status: domain.WantedStatusFailed},
			want: false,
		},
		{
			name: "failed with peer shows blacklist",
			row:  WantedRow{ID: 5, Kind: domain.WantedKindRelease, Status: domain.WantedStatusFailed, SlskdUsername: "peer1"},
			want: true,
		},
		{
			name: "downloading with peer shows blacklist",
			row:  WantedRow{ID: 4, Kind: domain.WantedKindRelease, Status: domain.WantedStatusDownloading, SlskdUsername: "peer2"},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			renderPartialTemplate(rec, srv.rowsTmpl, "queue_rows", []WantedRow{tc.row})
			has := strings.Contains(rec.Body.String(), "Blacklist Peer &amp; Retry")
			if has != tc.want {
				t.Fatalf("Blacklist button present=%v, want %v; body=%s", has, tc.want, rec.Body.String())
			}
		})
	}
}
