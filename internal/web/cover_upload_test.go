package web

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func makeTestJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 120, G: 80, B: 200, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeMultipartCoverReq(t *testing.T, includeEmptyFile bool, fileName string, fileBytes []byte, coverURL string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if includeEmptyFile || len(fileBytes) > 0 || fileName != "" {
		fw, err := mw.CreateFormFile("cover_file", fileName)
		if err != nil {
			t.Fatalf("create form file: %v", err)
		}
		if len(fileBytes) > 0 {
			if _, err := fw.Write(fileBytes); err != nil {
				t.Fatalf("write form file: %v", err)
			}
		}
	}
	if coverURL != "" {
		if err := mw.WriteField("cover_url", coverURL); err != nil {
			t.Fatalf("write cover_url: %v", err)
		}
	}
	if err := mw.WriteField("embed", "1"); err != nil {
		t.Fatalf("write embed: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close multipart writer: %v", err)
	}
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/releases/mbz/11111111-1111-4111-8111-111111111111/cover", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestReadCoverSubmission_UploadAndEmptyFileFallback(t *testing.T) {
	jpg := makeTestJPEG(t)

	// (a) Valid uploaded cover_file.
	req := makeMultipartCoverReq(t, false, "cover.jpg", jpg, "")
	data, ext, embed, err := readCoverSubmission(req)
	if err != nil {
		t.Fatalf("valid cover_file upload failed: %v", err)
	}
	if ext != ".jpg" || !embed || len(data) != len(jpg) {
		t.Fatalf("unexpected upload result: ext=%q embed=%v len=%d", ext, embed, len(data))
	}

	// (b) Empty 0-byte cover_file part (filename="") + valid extensionless cover_url
	// must fall through to cover_url instead of returning "empty cover image".
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") == "" {
			t.Errorf("expected Accept header on cover fetch")
		}
		if r.Header.Get("User-Agent") == "" {
			t.Errorf("expected User-Agent header on cover fetch")
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(jpg)
	}))
	defer srv.Close()

	origFactory := coverHTTPClientFactory
	origBlocked := coverHostIsBlocked
	coverHTTPClientFactory = srv.Client
	coverHostIsBlocked = func(context.Context, string) bool { return false }
	defer func() {
		coverHTTPClientFactory = origFactory
		coverHostIsBlocked = origBlocked
	}()

	req = makeMultipartCoverReq(t, true, "", nil, srv.URL+"/i/fullres/s/extensionless")
	data, ext, embed, err = readCoverSubmission(req)
	if err != nil {
		t.Fatalf("empty cover_file with valid cover_url failed: %v", err)
	}
	if ext != ".jpg" || !embed || len(data) != len(jpg) {
		t.Fatalf("unexpected fallback result: ext=%q embed=%v len=%d", ext, embed, len(data))
	}

	// Explicitly chosen empty file (non-empty filename) still reports empty cover image.
	req = makeMultipartCoverReq(t, false, "blank.jpg", nil, "")
	if _, _, _, err := readCoverSubmission(req); err == nil || !strings.Contains(err.Error(), "empty cover image") {
		t.Fatalf("expected empty cover image error for explicit blank file, got %v", err)
	}
}

func TestFetchCoverURL_ExtensionlessAndErrorCases(t *testing.T) {
	jpg := makeTestJPEG(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/i/fullres/s/abc":
			// Extensionless URL returning JPEG bytes without an explicit extension.
			_, _ = w.Write(jpg)
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("denied"))
		case "/antibot":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<!doctype html><html><body>Just a moment...</body></html>"))
		case "/redirect-private":
			http.Redirect(w, r, "http://127.0.0.1:9999/secret.jpg", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	allow := func(context.Context, string) bool { return false }

	// (c) Extensionless JPEG bytes.
	data, ext, err := fetchCoverURLWithClient(context.Background(), srv.URL+"/i/fullres/s/abc", srv.Client(), allow)
	if err != nil {
		t.Fatalf("extensionless JPEG failed: %v", err)
	}
	if ext != ".jpg" || len(data) != len(jpg) {
		t.Fatalf("unexpected extensionless result: ext=%q len=%d", ext, len(data))
	}

	// (d1) Upstream 403 returns a clear error message.
	if _, _, err := fetchCoverURLWithClient(context.Background(), srv.URL+"/forbidden", srv.Client(), allow); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected clear 403 error, got %v", err)
	}

	// (d2) text/html anti-bot response returns a clear error message.
	if _, _, err := fetchCoverURLWithClient(context.Background(), srv.URL+"/antibot", srv.Client(), allow); err == nil || !strings.Contains(strings.ToLower(err.Error()), "html") {
		t.Fatalf("expected clear HTML anti-bot error, got %v", err)
	}

	// (e) Redirect to a blocked host is rejected.
	blockRedirectTarget := func(_ context.Context, host string) bool {
		return host == "127.0.0.1:9999"
	}
	if _, _, err := fetchCoverURLWithClient(context.Background(), srv.URL+"/redirect-private", srv.Client(), blockRedirectTarget); err == nil || !strings.Contains(err.Error(), "redirect host is not allowed") {
		t.Fatalf("expected redirect host block error, got %v", err)
	}
}
