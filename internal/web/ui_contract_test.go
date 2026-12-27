package web

import (
	"context"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestUIContractTemplatesJSAndRoutes(t *testing.T) {
	srv, err := NewServer(&fakeWebBackend{}, nil)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	mux := srv.routesMux()

	// Collect exported / declared JS functions across internal/web/static/*.js.
	jsExports := make(map[string]bool)
	staticFiles, err := fs.Glob(staticFS, "static/*.js")
	if err != nil || len(staticFiles) == 0 {
		t.Fatalf("glob static/*.js: %v (len=%d)", err, len(staticFiles))
	}
	fnWinRe := regexp.MustCompile(`window\.([A-Za-z_][A-Za-z0-9_]*)\s*=`)
	fnDeclRe := regexp.MustCompile(`(?m)^function\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	allJS := strings.Builder{}
	for _, path := range staticFiles {
		data, rErr := staticFS.ReadFile(path)
		if rErr != nil {
			t.Fatalf("read %s: %v", path, rErr)
		}
		src := string(data)
		allJS.WriteString(src)
		for _, m := range fnWinRe.FindAllStringSubmatch(src, -1) {
			jsExports[m[1]] = true
		}
		for _, m := range fnDeclRe.FindAllStringSubmatch(src, -1) {
			jsExports[m[1]] = true
		}
	}

	// Verify OverlayManager z-index ladder and fixed .menu-pop CSS rules.
	cssBytes, err := staticFS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read app.css: %v", err)
	}
	cssText := string(cssBytes)
	for _, want := range []string{
		".menu-pop { position: fixed;",
		"z-index: var(--z-dock);",
		"z-index: var(--z-menu);",
		"z-index: var(--z-modal);",
		"z-index: var(--z-toast);",
		"--z-dock: 40;",
		"--z-menu: 60;",
		"--z-modal: 80;",
		"--z-toast: 90;",
	} {
		if !strings.Contains(cssText, want) {
			t.Fatalf("app.css missing overlay/z-index contract snippet %q", want)
		}
	}
	for _, wantJS := range []string{"window.OverlayManager", "openModal", "positionMenuPop", "closeTop", "data-ctx-type"} {
		if !strings.Contains(allJS.String(), wantJS) {
			t.Fatalf("static JS missing OverlayManager/delegation symbol %q", wantJS)
		}
	}

	tmplFiles, err := filepath.Glob(filepath.Join("templates", "*.html"))
	if err != nil || len(tmplFiles) == 0 {
		t.Fatalf("glob templates/*.html: %v", err)
	}

	onclickRe := regexp.MustCompile(`onclick="([^"]+)"`)
	callRe := regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
	formTagRe := regexp.MustCompile(`(?is)<form\b[^>]*>`)
	btnFormActionRe := regexp.MustCompile(`(?is)<button\b[^>]*formaction="(/[^"]*)"[^>]*>`)
	actionAttrRe := regexp.MustCompile(`\baction="(/[^"]*)"`)
	methodAttrRe := regexp.MustCompile(`\bmethod="([^"]*)"`)
	formMethodAttrRe := regexp.MustCompile(`\bformmethod="([^"]*)"`)
	hrefRe := regexp.MustCompile(`href="(/[^"]*)"`)
	fieldTmplRe := regexp.MustCompile(`\{\{\s*\$?\.[A-Za-z0-9_.]+\s*(?:\|\s*[a-zA-Z0-9_]+\s*)?\}\}`)
	tagWithClassRe := regexp.MustCompile(`<[^>]+class="[^"]*\b(album-card|artist-card|artist-row|track-row)\b[^"]*"[^>]*>`)

	allowedInline := map[string]bool{
		"if": true, "return": true, "confirm": true, "alert": true,
	}

	settingsLocalFns := make(map[string]bool)
	if sb, sErr := os.ReadFile(filepath.Join("templates", "settings.html")); sErr == nil {
		for _, m := range fnWinRe.FindAllStringSubmatch(string(sb), -1) {
			settingsLocalFns[m[1]] = true
		}
		localDeclRe := regexp.MustCompile(`\bfunction\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
		for _, m := range localDeclRe.FindAllStringSubmatch(string(sb), -1) {
			settingsLocalFns[m[1]] = true
		}
	}

	for _, tf := range tmplFiles {
		rawBytes, rErr := os.ReadFile(tf)
		if rErr != nil {
			t.Fatalf("read %s: %v", tf, rErr)
		}
		html := string(rawBytes)
		base := filepath.Base(tf)

		// 1. Zero /library?tab=albums&q= artist filter links in any template.
		if strings.Contains(html, "/library?tab=albums&q=") {
			t.Fatalf("%s still contains forbidden /library?tab=albums&q= artist filter link", base)
		}

		// Collect template-local inline JS functions from <script> blocks in this file.
		localFns := make(map[string]bool)
		for _, m := range fnWinRe.FindAllStringSubmatch(html, -1) {
			localFns[m[1]] = true
		}
		localDeclRe := regexp.MustCompile(`\bfunction\s+([A-Za-z_][A-Za-z0-9_]*)\s*\(`)
		for _, m := range localDeclRe.FindAllStringSubmatch(html, -1) {
			localFns[m[1]] = true
		}

		// 2. Every onclick="fn(...)" maps to an exported function in static/*.js (or template-local script).
		for _, m := range onclickRe.FindAllStringSubmatch(html, -1) {
			expr := strings.TrimSpace(m[1])
			cm := callRe.FindStringSubmatch(expr)
			if cm == nil {
				continue
			}
			fnName := cm[1]
			if allowedInline[fnName] {
				continue
			}
			if !jsExports[fnName] && !localFns[fnName] && (!strings.HasPrefix(base, "settings_") || !settingsLocalFns[fnName]) {
				t.Fatalf("%s onclick calls %q which is not exported in static/*.js", base, fnName)
			}
		}

		// 3. Static form action / formaction and static href="/..." match registered routes in server.go.
		checkRoute := func(attrKind, rawTarget, method string) {
			if strings.Contains(rawTarget, "{{if") || strings.Contains(rawTarget, "{{else") || strings.Contains(rawTarget, "{{range") {
				return
			}
			clean := fieldTmplRe.ReplaceAllString(rawTarget, "11111111-1111-4111-8111-111111111111")
			if strings.Contains(clean, "{{") {
				return
			}
			cleanPath := clean
			if idx := strings.IndexAny(cleanPath, "?#"); idx >= 0 {
				cleanPath = cleanPath[:idx]
			}
			if cleanPath == "" {
				cleanPath = "/"
			}
			req := httptest.NewRequestWithContext(context.Background(), method, cleanPath, nil)
			_, pattern := mux.Handler(req)
			if pattern == "" {
				t.Fatalf("%s %s=%q (%s %s) does not match any registered route in server.go", base, attrKind, rawTarget, method, cleanPath)
			}
		}
		for _, tag := range formTagRe.FindAllString(html, -1) {
			am := actionAttrRe.FindStringSubmatch(tag)
			if am == nil {
				continue
			}
			method := http.MethodGet
			if mm := methodAttrRe.FindStringSubmatch(tag); mm != nil && strings.EqualFold(strings.TrimSpace(mm[1]), http.MethodPost) {
				method = http.MethodPost
			}
			checkRoute("action", am[1], method)
		}
		for _, m := range btnFormActionRe.FindAllStringSubmatchIndex(html, -1) {
			tag := html[m[0]:m[1]]
			fm := btnFormActionRe.FindStringSubmatch(tag)
			if fm == nil {
				continue
			}
			method := http.MethodPost
			if mm := formMethodAttrRe.FindStringSubmatch(tag); mm != nil {
				method = strings.ToUpper(strings.TrimSpace(mm[1]))
			} else {
				// Inherit from nearest preceding <form ...> tag if present.
				prefix := html[:m[0]]
				if lastIdx := strings.LastIndex(strings.ToLower(prefix), "<form"); lastIdx >= 0 {
					if endRel := strings.IndexByte(prefix[lastIdx:], '>'); endRel > 0 {
						formTag := prefix[lastIdx : lastIdx+endRel+1]
						if fmm := methodAttrRe.FindStringSubmatch(formTag); fmm != nil && strings.EqualFold(strings.TrimSpace(fmm[1]), http.MethodGet) {
							method = http.MethodGet
						}
					}
				}
			}
			checkRoute("formaction", fm[1], method)
		}
		for _, m := range hrefRe.FindAllStringSubmatch(html, -1) {
			checkRoute("href", m[1], http.MethodGet)
		}

		// 4. All artist/album/track cards and rows carry data-ctx-type and contextual data-* attributes.
		for _, tag := range tagWithClassRe.FindAllString(html, -1) {
			if !strings.Contains(tag, `data-ctx-type="`) {
				t.Fatalf("%s card/row missing data-ctx-type attribute: %s", base, tag)
			}
			hasMeta := strings.Contains(tag, `data-ctx-artist="`) ||
				strings.Contains(tag, `data-ctx-mbid="`) ||
				strings.Contains(tag, `data-ctx-track-id="`) ||
				strings.Contains(tag, `data-artist="`) ||
				strings.Contains(tag, `data-track-id="`) ||
				strings.Contains(tag, `data-mbid="`)
			if !hasMeta {
				t.Fatalf("%s card/row missing contextual data-* attributes: %s", base, tag)
			}
		}

		// 5. Polling containers with hx-select="unset" inside #main-content must set hx-disinherit.
		switch base {
		case "queue.html", "artist_detail.html", "search.html", "label_detail.html", "logs.html":
			if strings.Contains(html, `hx-select="unset"`) && !strings.Contains(html, `hx-disinherit="hx-select hx-target hx-swap"`) {
				t.Fatalf("%s polling container with hx-select=\"unset\" missing hx-disinherit", base)
			}
		case "queue_rows.html":
			if !strings.Contains(html, `hx-post="/queue/{{.ID}}/delete" hx-target="closest tr" hx-swap="outerHTML"`) {
				t.Fatalf("queue_rows.html missing HTMX row delete attributes")
			}
		}
	}
}
