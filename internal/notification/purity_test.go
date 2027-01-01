package notification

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

// The derivation rules must stay runnable anywhere the signed bytes are.
//
// This is the same rule the saved-view evaluator holds itself to, and for a
// sharper reason. A saved view that could only be answered by the index would
// be a performance problem; notifications that could only be derived by the
// index would mean your inbox is whatever the server decided to tell you. The
// coupling would arrive by convenience -- a store type reused for a fact, a
// query helper borrowed for a recipient lookup -- and the semantics a browser
// has to reproduce would quietly move into a SQLite package.
func TestDerivationDependsOnNoIndexOrService(t *testing.T) {
	forbidden := []string{
		modulePath + "/internal/indexstore",
		modulePath + "/internal/indexer",
		modulePath + "/internal/taskfabric",
		modulePath + "/internal/coordination",
		modulePath + "/internal/localindex",
		modulePath + "/internal/materializer",
		modulePath + "/internal/localdaemon",
		modulePath + "/internal/nostr",
		"database/sql",
		"net/http",
		"sqlite",
	}
	closure := transitiveImports(t, modulePath+"/internal/notification")
	for _, imported := range closure {
		for _, banned := range forbidden {
			if imported == banned || strings.Contains(imported, banned) {
				t.Fatalf("notification derivation reaches %q through its import graph", imported)
			}
		}
	}
	// The four packages it may depend on inside this module are the protocol
	// contract, the pure intake fold whose SLAStatus semantics it consumes, the
	// saved-view reference evaluator, and that evaluator's tokenizer. Anything
	// else is a new layering decision that should be made deliberately.
	allowed := map[string]bool{
		modulePath + "/internal/intake":    true,
		modulePath + "/internal/protocol":  true,
		modulePath + "/internal/savedview": true,
		modulePath + "/internal/search":    true,
		modulePath + "/internal/sentinel":  true,
	}
	for _, imported := range closure {
		if strings.HasPrefix(imported, modulePath) && !allowed[imported] {
			t.Fatalf("notification derivation depends on %q; add it to the allowed layer deliberately", imported)
		}
	}
}

// An evaluation is a pure function of (source event, facts, evaluation
// instant). Reading a clock, a file, the network, or a random number would make
// two runs of one question two different answers -- and the dedupe key that
// lets a client-derived notification coalesce with a delivered one would stop
// meaning anything.
func TestDerivationReadsNoClockFilesystemOrEntropy(t *testing.T) {
	forbidden := map[string]string{
		"time":         "an evaluation instant is supplied, never read",
		"os":           "signed facts are handed in, never loaded",
		"io":           "signed facts are handed in, never read from a stream",
		"net":          "derivation never fetches anything",
		"math/rand":    "nothing here may be random",
		"crypto/rand":  "nothing here may be random",
		"database/sql": "the index is disposable; the rules are not",
	}
	for _, imported := range directImports(t, "internal/notification") {
		if reason, banned := forbidden[imported]; banned {
			t.Fatalf("notification derivation imports %q: %s", imported, reason)
		}
	}
}

func directImports(t *testing.T, relativeDir string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join("../..", relativeDir))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	fileSet := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fileSet, filepath.Join("../..", relativeDir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, spec := range parsed.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			seen[path] = true
		}
	}
	out := make([]string, 0, len(seen))
	for path := range seen {
		out = append(out, path)
	}
	sort.Strings(out)
	return out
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
		for _, imported := range directImports(t, strings.TrimPrefix(pkg, modulePath+"/")) {
			walk(imported)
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
