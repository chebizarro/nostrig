package tasktemplate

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
// convenience, one import at a time: a store type reused for a workflow fact, a
// resolver borrowed to fetch "the current template", and the semantics a browser
// has to reproduce would quietly live inside a coordinator. A template is
// authoritative signed state; the index is disposable. An evaluator that could
// not run without the index would have those the wrong way round -- and the
// first thing that would break is the one guarantee this workstream depends on:
// that an intake request is judged against the revision it pinned, and not
// against whatever a service happens to hold now.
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
	closure := transitiveImports(t, modulePath+"/internal/tasktemplate")
	for _, imported := range closure {
		for _, banned := range forbidden {
			if imported == banned || strings.Contains(imported, banned) {
				t.Fatalf("the reference evaluator reaches %q through its import graph", imported)
			}
		}
	}
	// The packages it is allowed to reach inside this module are the protocol
	// contract and the lexical tokenizer the contract itself depends on;
	// anything else is a new layering decision that should be made deliberately.
	//
	// internal/sentinel is such a decision, made here on purpose: it is a
	// dependency-free leaf that names the redaction/sealing title constants the
	// protocol contract already consults (protocol.intake_request reaches it),
	// so the evaluator inherits it transitively. Depending on it is safe for the
	// same reason the tokenizer is -- it holds no index, service, or clock, and
	// a browser port reproduces it by copying a constant table.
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

// Nothing here may read a clock. Every evaluation takes its instant as an
// argument, which is what makes a rerun, a replay, a second runner, and a
// browser port produce the same answer.
func TestReferenceEvaluatorReadsNoClock(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		source, readErr := os.ReadFile(name)
		if readErr != nil {
			t.Fatal(readErr)
		}
		for _, forbidden := range []string{"time.Now(", "rand.", "os.Getenv("} {
			if strings.Contains(string(source), forbidden) {
				t.Fatalf("%s reaches for %s; an evaluation must be a pure function of its inputs", name, forbidden)
			}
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
