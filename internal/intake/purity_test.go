package intake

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

// The triage fold must stay runnable anywhere the signed bytes are.
//
// This is the same rule the notification evaluator holds itself to, and it
// matters here for a specific reason: an outside contributor's request and its
// triage decisions are public signed events, so a client that can read them
// must be able to work out for itself whether it was accepted, declined, or
// quarantined -- rather than being told by a service. The coupling would arrive
// by convenience: a store reason code reused for a fold reason, a query helper
// borrowed to resolve a pin. Both were tried and both were removed.
func TestTriageFoldDependsOnNoIndexOrService(t *testing.T) {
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
	closure := transitiveImports(t, modulePath+"/internal/intake")
	for _, imported := range closure {
		for _, banned := range forbidden {
			if imported == banned || strings.Contains(imported, banned) {
				t.Fatalf("the triage fold reaches %q through its import graph", imported)
			}
		}
	}
	// The only package it may depend on inside this module is the protocol
	// contract. Anything else is a new layering decision that should be made
	// deliberately rather than acquired.
	allowed := map[string]bool{
		modulePath + "/internal/protocol": true,
		// Reached only through the protocol contract's own tokenizer, not by
		// anything this package names.
		modulePath + "/internal/search":   true,
		modulePath + "/internal/sentinel": true,
	}
	for _, imported := range closure {
		if strings.HasPrefix(imported, modulePath) && !allowed[imported] {
			t.Fatalf("the triage fold depends on %q; add it to the allowed layer deliberately", imported)
		}
	}
}

// A fold is a pure function of (revisions, decisions, policy in force,
// evaluation instant). Reading a clock, a file, the network, or a random number
// would make two runs of one question two different answers -- and an SLA
// breach or a spam quarantine is not something to be non-deterministic about.
func TestTriageFoldReadsNoClockFilesystemOrEntropy(t *testing.T) {
	forbidden := map[string]string{
		"time":         "an evaluation instant is supplied, never read",
		"os":           "signed facts are handed in, never loaded",
		"io":           "signed facts are handed in, never read from a stream",
		"net":          "derivation never fetches anything",
		"math/rand":    "nothing here may be random",
		"crypto/rand":  "nothing here may be random",
		"database/sql": "the index is disposable; the rules are not",
	}
	for _, imported := range directImports(t, "internal/intake") {
		if reason, banned := forbidden[imported]; banned {
			t.Fatalf("the triage fold imports %q: %s", imported, reason)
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
