package memory

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSealedMemorySearchHasNoPersistenceOrRelayEgress fixes the architectural
// class: the package that derives search terms from opened sealed content is a
// caller-local read layer. If it gains a store write, mutation queue, signing,
// relay publication, or file-output path, that is a new encryption-boundary
// decision rather than an allowlist edit.
func TestSealedMemorySearchHasNoPersistenceOrRelayEgress(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read memory package: %v", err)
	}
	targets := map[string]bool{
		"listAt":                 false,
		"memoryMatchesSearch":    false,
		"openSealedForKeyHolder": false,
	}
	forbiddenCalls := map[string]string{
		"Write":                      "write to the index store",
		"ReplaceMemoryProjection":    "persist a memory projection",
		"PutMemoryDerivedMetadata":   "persist derived memory metadata",
		"PutMemorySnapshotCandidate": "persist a memory snapshot candidate",
		"WriteFile":                  "write decrypted material to a file",
		"Create":                     "create an output file",
		"OpenFile":                   "open an output file",
		"Enqueue":                    "enqueue a mutation",
		"Publish":                    "publish to a relay",
		"PublishSigned":              "publish a signed event to a relay",
		"PublishWithReport":          "publish to a relay",
		"SignEvent":                  "sign a relay event",
		"Prepare":                    "prepare a mutation",
	}
	forbiddenImports := []string{
		"/internal/cliapp",
		"/internal/mutationqueue",
		"/internal/taskfabric",
	}
	seenFiles := 0
	seenView := false
	seenOpen := false
	seenLocalMatch := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		seenFiles++
		parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Clean(name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, spec := range parsed.Imports {
			path := strings.Trim(spec.Path.Value, "\"")
			for _, forbidden := range forbiddenImports {
				if strings.HasSuffix(path, forbidden) {
					t.Errorf("%s imports %s; the sealed-memory read package must not reach mutation egress", name, path)
				}
			}
		}
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Body == nil {
				continue
			}
			if _, ok := targets[function.Name.Name]; ok {
				targets[function.Name.Name] = true
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				switch value := node.(type) {
				case *ast.CallExpr:
					switch called := value.Fun.(type) {
					case *ast.Ident:
						if function.Name.Name == "listAt" && called.Name == "openSealedForKeyHolder" {
							seenOpen = true
						}
						if function.Name.Name == "listAt" && called.Name == "memoryMatchesSearch" {
							seenLocalMatch = true
						}
					case *ast.SelectorExpr:
						if function.Name.Name == "listAt" && called.Sel.Name == "View" {
							seenView = true
						}
						if reason, forbidden := forbiddenCalls[called.Sel.Name]; forbidden {
							t.Errorf("%s:%s calls %s, which can %s; decrypted search terms must remain on the caller-local read path", name, function.Name.Name, called.Sel.Name, reason)
						}
					}
				case *ast.AssignStmt:
					for _, expression := range value.Lhs {
						selector, ok := expression.(*ast.SelectorExpr)
						if ok && selector.Sel.Name == "NormalizedSearchText" {
							t.Errorf("%s:%s assigns NormalizedSearchText; decrypted terms must never enter the shared projection field", name, function.Name.Name)
						}
					}
				}
				return true
			})
		}
	}
	if seenFiles == 0 {
		t.Fatal("no production files were scanned; the egress rule would pass vacuously")
	}
	for name, found := range targets {
		if !found {
			t.Errorf("sealed search boundary function %s was not found; the rule would pass vacuously", name)
		}
	}
	if !seenView || !seenOpen || !seenLocalMatch {
		t.Fatalf("sealed search path lost its read-only shape: View=%t open=%t local-match=%t", seenView, seenOpen, seenLocalMatch)
	}
}
