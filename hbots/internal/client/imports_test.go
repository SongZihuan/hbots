package client_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

const (
	botgateModule = "github.com/SongZihuan/hbots/botgate"
	serverPrefix  = "github.com/SongZihuan/hbots/hbots/internal/server"
)

// TestClientPackagesStayIsolatedFromServer ensures hbots/internal/client never
// reverse-imports the botgate module or hbots/internal/server packages.
func TestClientPackagesStayIsolatedFromServer(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		file, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Errorf("parse %s: %v", path, parseErr)
			return nil
		}
		for _, spec := range file.Imports {
			imp := strings.Trim(spec.Path.Value, `"`)
			if isForbiddenClientImport(imp) {
				t.Errorf("%s imports forbidden package %q", path, imp)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk client packages: %v", err)
	}
}

func isForbiddenClientImport(imp string) bool {
	if imp == botgateModule || strings.HasPrefix(imp, botgateModule+"/") {
		return true
	}
	if imp == serverPrefix || strings.HasPrefix(imp, serverPrefix+"/") {
		return true
	}
	return false
}
