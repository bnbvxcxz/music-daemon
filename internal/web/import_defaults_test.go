package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/bnbvxcxz/music-daemon/internal/app"
	"github.com/bnbvxcxz/music-daemon/internal/tagger"
)

type importDefaultsStubBackend struct {
	fakeWebBackend
	defs app.ImportDefaults
}

func (b *importDefaultsStubBackend) GetImportDefaults(context.Context) app.ImportDefaults {
	return app.NormalizeImportDefaults(b.defs)
}

func (b *importDefaultsStubBackend) SaveImportDefaults(_ context.Context, d app.ImportDefaults) error {
	b.defs = app.NormalizeImportDefaults(d)
	return nil
}

func TestImportDefaultsStripServerSidePersistence(t *testing.T) {
	be := &importDefaultsStubBackend{}
	srv, err := NewServer(be, tagger.NewPathGuard(nil, nil))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	h := srv.Handler()

	// POST JSON updates server state.
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/import/defaults",
		strings.NewReader(`{"auto_import":true,"duplicates":"replace","cover_art":"local","target_root":"staging"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /import/defaults JSON code=%d body=%s", rec.Code, rec.Body.String())
	}
	var saved app.ImportDefaults
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if !saved.AutoImport || saved.Duplicates != "replace" || saved.CoverArt != "local" || saved.TargetRoot != "staging" {
		t.Fatalf("unexpected saved defaults: %+v", saved)
	}

	// Fresh GET /import renders persisted values server-side without localStorage key.
	getReq := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/import", nil)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /import code=%d", getRec.Code)
	}
	body := getRec.Body.String()
	for _, want := range []string{
		`id="imp-def-auto" name="auto_import" data-imp-pref="auto_import" checked`,
		`<option value="replace" selected>Replace</option>`,
		`<option value="local" selected>Keep Local</option>`,
		`<option value="staging" selected>Staging</option>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("GET /import missing %q", want)
		}
	}
	if strings.Contains(body, "md_import_defaults") {
		t.Errorf("GET /import still references localStorage key md_import_defaults")
	}

	// POST form-encoded updates server state too.
	form := url.Values{
		"auto_import": {"0"},
		"duplicates":  {"edition"},
		"cover_art":   {"mb"},
		"target_root": {"promote"},
	}
	fReq := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/import/defaults", strings.NewReader(form.Encode()))
	fReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	fRec := httptest.NewRecorder()
	h.ServeHTTP(fRec, fReq)
	if fRec.Code != http.StatusOK {
		t.Fatalf("POST /import/defaults form code=%d body=%s", fRec.Code, fRec.Body.String())
	}
	if be.defs.AutoImport || be.defs.Duplicates != "edition" || be.defs.CoverArt != "mb" || be.defs.TargetRoot != "promote" {
		t.Fatalf("unexpected form-saved defaults: %+v", be.defs)
	}
}
