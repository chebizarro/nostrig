package graphql

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

var updateCatalog = flag.Bool("update-catalog", false, "rewrite the checked-in public catalog golden")

const catalogGolden = "testdata/mutation-catalog.v1.json"

// The public contract is generated from the coordinator's method registry and
// asserted against a checked-in golden, exactly as the bd command catalog is.
//
// The golden is not a second source of truth: it is a review gate. A registry
// change that alters what third parties may publish has to be acknowledged by
// updating this file, so the contract cannot move without anybody noticing.
func TestMutationCatalogMatchesTheCheckedInContract(t *testing.T) {
	body, err := json.MarshalIndent(MutationCatalog(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	if *updateCatalog {
		if err := os.MkdirAll(filepath.Dir(catalogGolden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(catalogGolden, body, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Log("rewrote", catalogGolden)
		return
	}
	expected, err := os.ReadFile(catalogGolden)
	if err != nil {
		t.Fatalf("read golden: %v (regenerate with -update-catalog)", err)
	}
	if string(expected) != string(body) {
		t.Fatalf("the generated public mutation catalog no longer matches %s.\n"+
			"If the registry change is intended, regenerate with:\n"+
			"  go test ./internal/api/graphql -run TestMutationCatalogMatchesTheCheckedInContract -update-catalog",
			catalogGolden)
	}
}

// Every publishable method appears exactly once, and nothing that publishes
// nothing appears at all. A read method in the mutation catalog would invite a
// client to sign a request that changes nothing and reports success.
func TestMutationCatalogCoversEveryMutatingMethodExactlyOnce(t *testing.T) {
	catalog := MutationCatalog()
	seen := map[string]int{}
	for _, spec := range catalog.Methods {
		seen[spec.Method]++
		if spec.Mutation == "" {
			t.Errorf("catalog entry %q declares no mutation", spec.Method)
		}
	}
	expected := 0
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if descriptor.Mutation == taskfabric.MutationNone {
			if seen[descriptor.Name] != 0 {
				t.Errorf("non-mutating method %q appears in the mutation catalog", descriptor.Name)
			}
			continue
		}
		expected++
		if seen[descriptor.Name] != 1 {
			t.Errorf("method %q appears %d times in the catalog, want exactly once", descriptor.Name, seen[descriptor.Name])
		}
	}
	if len(catalog.Methods) != expected {
		t.Fatalf("catalog declares %d methods, the registry declares %d mutating ones", len(catalog.Methods), expected)
	}
	if catalog.Version != MutationCatalogVersion {
		t.Fatalf("catalog version = %q", catalog.Version)
	}
}

// The read catalog publishes exactly the scopes this facade authorizes against.
// A published read scope the gateway does not answer would send an integration
// to request a grant that buys it nothing.
func TestReadCatalogPublishesOnlyAnsweredMethods(t *testing.T) {
	answered := map[string]bool{}
	for _, method := range taskfabric.ProjectedReadMethods() {
		answered[method] = true
	}
	catalog := ReadCatalog()
	if len(catalog.Methods) != len(answered) {
		t.Fatalf("read catalog declares %d methods, the gateway answers %d", len(catalog.Methods), len(answered))
	}
	for _, spec := range catalog.Methods {
		if !answered[spec.Method] {
			t.Errorf("read catalog publishes %q, which the gateway does not answer", spec.Method)
		}
	}
	// The five canonical task reads are the reason this catalog exists: before
	// them a task read had to borrow an unrelated mutation's scope.
	for _, method := range []string{"task/get", "task/list", "task/search", "task/history", "task/graph"} {
		if !answered[method] {
			t.Errorf("%s is not answerable through the projected read gateway", method)
		}
	}
}
