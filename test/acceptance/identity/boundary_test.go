package identity

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The declared boundary of this journey, pinned so it cannot grow quietly.
//
// The shipped adapters live in cmd/manifest, which is package main and cannot be
// imported, so this harness supplies its own. The package doc says exactly what
// that costs. The risk is not that the boundary exists -- it is that it WIDENS:
// if the shipped adapter starts publishing an event family this harness does not
// build, the journey keeps passing while covering less, and nobody finds out.
//
// So the two sides are compared where they can be: the set of signed-event
// builders each one calls. A shipped adapter that grew a new family, or a
// harness that quietly stopped building one, fails here.
//
// This is a source-level assertion, which is weaker than an executable one and
// is chosen deliberately: the alternative is no check at all, because the two
// sides cannot be linked into one binary. It is the same technique the
// replacement inventory uses to resolve citations it cannot execute.
func TestTheAdapterBoundaryIsNoWiderThanDeclared(t *testing.T) {
	root := repositoryRoot(t)

	shipped := builderCalls(t, filepath.Join(root, "cmd", "manifest", "identity_scim_adapter.go"))
	harness := builderCalls(t, filepath.Join(root, "test", "acceptance", "identity", "adapters_test.go"))

	// Both must actually build something, or the comparison is vacuous.
	if len(shipped) == 0 {
		t.Fatal("the shipped SCIM adapter builds no signed events; this comparison would prove nothing")
	}
	if len(harness) == 0 {
		t.Fatal("this harness builds no signed events; the journey would prove nothing")
	}

	// The boundary, enumerated. These are the shipped calls this journey
	// deliberately does not make, and each one is here because it belongs to the
	// ContextVM TRANSPORT rather than to the signed state:
	//
	//   BuildMutationCommand -- wraps a signed operation in the gift-wrapped
	//   command envelope the coordinator receives over relays. This harness
	//   ingests the operation directly, so the envelope is not exercised here.
	//   It is exercised in internal/taskfabric's restart and gift-wrap suites
	//   and in the live acceptance tier.
	//
	// Anything NOT on this list must be built by both sides. A shipped adapter
	// that grew a new signed family would fail below rather than silently
	// shrinking what this journey covers.
	declaredExceptions := map[string]string{
		"BuildMutationCommand": "ContextVM transport envelope; covered by taskfabric's gift-wrap suites",
	}

	missing := []string{}
	for _, builder := range shipped {
		if contains(harness, builder) {
			continue
		}
		if _, declared := declaredExceptions[builder]; declared {
			continue
		}
		missing = append(missing, builder)
	}
	if len(missing) != 0 {
		t.Fatalf("the shipped SCIM adapter builds %v, which this journey does not.\n"+
			"The declared boundary has widened: the journey now covers less than its package doc claims.\n"+
			"Either build the same families here, or extract the adapter into an importable package\n"+
			"so the journey can drive the shipped one directly.", missing)
	}
	// An exception that stopped being needed must be removed, or the list would
	// slowly become a place where coverage goes to be forgotten.
	for builder := range declaredExceptions {
		if !contains(shipped, builder) {
			t.Errorf("the boundary declares an exception for %s, which the shipped adapter no longer calls; "+
				"remove it rather than leaving a permanent hole", builder)
		}
	}

	// And the binding publisher's builder, which is the other half of the seam.
	bindingShipped := builderCalls(t, filepath.Join(root, "cmd", "manifest", "identity_daemon_cli.go"))
	if contains(bindingShipped, "BuildIdentityBindingEntityEvent") &&
		!contains(builderCalls(t, filepath.Join(root, "test", "acceptance", "identity", "adapters_test.go")),
			"BuildIdentityBindingEntityEvent") {
		t.Fatal("the shipped binding publisher builds an identity binding entity and this harness does not")
	}
}

// builderCalls returns every nip34/nostrig Build* function one file calls.
func builderCalls(t *testing.T, path string) []string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), path, body, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	seen := map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !strings.HasPrefix(selector.Sel.Name, "Build") {
			return true
		}
		seen[selector.Sel.Name] = true
		return true
	})
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repository root %s has no go.mod: %v", root, err)
	}
	return root
}
