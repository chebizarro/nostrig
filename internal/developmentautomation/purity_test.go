package developmentautomation

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestDevelopmentAutomationHasNoPrivilegedImports(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	forbidden := []string{"/api/", "/graphql", "/daemon", "/localdaemon", "/gitea", "/manifestapi", "/coordination"}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(".", entry.Name())
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			value, _ := strconv.Unquote(spec.Path.Value)
			for _, denied := range forbidden {
				if strings.Contains(value, denied) {
					t.Errorf("%s imports forbidden privileged package %q", path, value)
				}
			}
		}
	}
}
