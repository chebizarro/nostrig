package savedview

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const modulePath = "github.com/chebizarro/nostrig"

// The reference evaluator must stay runnable anywhere the signed bytes are.
//
// This is a rule rather than a review note because the coupling would arrive by
// convenience, one import at a time: a store type reused for a fact, a query
// helper borrowed for a predicate, and the semantics a browser has to reproduce
// would quietly live inside a SQLite package. A saved view is authoritative
// signed state; the index is disposable. An evaluator that could not run without
// the index would have those the wrong way round.
func TestReferenceEvaluatorDependsOnNoIndexOrService(t *testing.T) {
	forbidden := []string{
		modulePath + "/internal/indexstore",
		modulePath + "/internal/indexer",
		modulePath + "/internal/taskfabric",
		modulePath + "/internal/coordination",
		modulePath + "/internal/localindex",
		modulePath + "/internal/materializer",
		"database/sql",
		"net/http",
		"sqlite",
	}
	closure := transitiveImports(t, modulePath+"/internal/savedview")
	for _, imported := range closure {
		for _, banned := range forbidden {
			if imported == banned || strings.Contains(imported, banned) {
				t.Fatalf("the reference evaluator reaches %q through its import graph", imported)
			}
		}
	}
	// The two packages it is allowed to depend on inside this module are the
	// protocol contract and the lexical tokenizer; anything else is a new
	// layering decision that should be made deliberately.
	allowed := map[string]bool{
		modulePath + "/internal/protocol": true,
		modulePath + "/internal/search":   true,
		modulePath + "/internal/sentinel": true,
	}
	for _, imported := range closure {
		if strings.HasPrefix(imported, modulePath) && !allowed[imported] {
			t.Fatalf("the reference evaluator depends on %q; add it to the allowed layer deliberately", imported)
		}
	}
}

func transitiveImports(t *testing.T, root string) []string {
	t.Helper()
	seen := map[string]bool{}
	var walk func(string)
	walk = func(pkg string) {
		if seen[pkg] {
			return
		}
		seen[pkg] = true
		if !strings.HasPrefix(pkg, modulePath) {
			return
		}
		dir := filepath.Join("../..", strings.TrimPrefix(pkg, modulePath+"/"))
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read package %s: %v", pkg, err)
		}
		fileSet := token.NewFileSet()
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(fileSet, filepath.Join(dir, name), nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			for _, spec := range parsed.Imports {
				path, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					t.Fatal(err)
				}
				walk(path)
			}
		}
	}
	walk(root)
	out := make([]string, 0, len(seen))
	for pkg := range seen {
		if pkg != root {
			out = append(out, pkg)
		}
	}
	sort.Strings(out)
	return out
}
