package musicdaemon_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArchitectureImportBoundaries(t *testing.T) {
	fset := token.NewFileSet()
	err := filepath.WalkDir("internal", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		pkgDir := filepath.ToSlash(filepath.Dir(path))
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if pkgDir == "internal/domain" {
				if p == "database/sql" || p == "net/http" || p == "os" || strings.HasPrefix(p, "github.com/bnbvxcxz/music-daemon/internal/") {
					t.Errorf("internal/domain purity violation in %s: forbidden import %q", path, p)
				}
			}
			if pkgDir != "internal/store" && p == "database/sql" {
				t.Errorf("SQL isolation violation in %s: database/sql imported outside internal/store", path)
			}
			switch pkgDir {
			case "internal/app":
				if p == "github.com/bnbvxcxz/music-daemon/internal/web" {
					t.Errorf("layering violation in %s: internal/app must not import internal/web", path)
				}
			case "internal/store", "internal/matcher", "internal/judge", "internal/tagger":
				if p == "github.com/bnbvxcxz/music-daemon/internal/web" || p == "github.com/bnbvxcxz/music-daemon/internal/app" {
					t.Errorf("layering violation in %s: must not import internal/app or internal/web (%q)", path, p)
				}
			}
		}

		if pkgDir != "internal/httpclient" {
			srcBytes, rErr := os.ReadFile(path)
			if rErr != nil {
				return rErr
			}
			src := string(srcBytes)
			for _, bad := range []string{"&http.Client{", "http.Client{", "http.Get(", "http.Post(", "http.DefaultClient"} {
				if strings.Contains(src, bad) {
					t.Errorf("HTTP client isolation violation in %s: contains %q outside internal/httpclient", path, bad)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/: %v", err)
	}
}
