package manifest

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/sdk/go/manifest/internal/gen"
)

// The generated contract must be exactly what the published artifacts render.
//
// This is the SDK's half of the item-3 discipline: the service proves its
// published contract is stable, and this proves the client was built against
// that contract and not against a memory of it. A drifted client compiles
// happily and then sends requests the coordinator refuses -- which is the
// failure mode this whole generation step exists to make impossible.
func TestGeneratedContractMatchesThePublishedManifest(t *testing.T) {
	manifestJSON, err := os.ReadFile(filepath.Join("contract", "method-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	contractJSON, err := os.ReadFile(filepath.Join("contract", "schema-contract.json"))
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := gen.Render(manifestJSON, contractJSON)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := os.ReadFile("contract_gen.go")
	if err != nil {
		t.Fatal(err)
	}
	if string(rendered) != string(committed) {
		t.Fatalf("contract_gen.go is stale.\nRegenerate with:\n  go generate ./sdk/go/manifest/...")
	}
}

// The SDK's embedded contract must be the one the service publishes.
//
// Two copies exist because the SDK must be publishable on its own -- it cannot
// reach outside its own directory with go:embed, and it must not depend on the
// service's build. The copies are therefore CHECKED rather than trusted.
func TestEmbeddedContractMatchesThePublishedArtifacts(t *testing.T) {
	root := repositoryRoot(t)
	for _, pair := range []struct{ local, published string }{
		{filepath.Join("contract", "method-manifest.json"), filepath.Join(root, "docs", "api", "v1", "method-manifest.json")},
		{filepath.Join("contract", "schema-contract.json"), filepath.Join(root, "docs", "api", "v1", "schema-contract.json")},
	} {
		local, err := os.ReadFile(pair.local)
		if err != nil {
			t.Fatal(err)
		}
		published, err := os.ReadFile(pair.published)
		if err != nil {
			t.Fatal(err)
		}
		if string(local) != string(published) {
			t.Errorf("%s differs from the published %s.\n"+
				"Refresh with `make api-schema` then `make sdk-contract`.", pair.local, pair.published)
		}
	}
}

// The SDK must remain publishable as its own module, which means it may not
// import anything under internal/ and may not import the service packages at
// all. The only exception is its own internal generator.
//
// Without this test the coupling would arrive by accident: importing
// taskfabric for one constant is a two-line change that silently makes the SDK
// unpublishable forever.
func TestSDKDependsOnNothingInternal(t *testing.T) {
	const modulePrefix = "github.com/chebizarro/nostrig/"
	// The SDK's own subtree is fine: examples import the client, and the client
	// imports its own generator. Everything else in this module is not.
	const ownSubtree = modulePrefix + "sdk/go/manifest"
	fileSet := token.NewFileSet()
	err := filepath.Walk(".", func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		parsed, err := parser.ParseFile(fileSet, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imported := range parsed.Imports {
			value := strings.Trim(imported.Path.Value, `"`)
			if !strings.HasPrefix(value, modulePrefix) {
				continue
			}
			if value == strings.TrimSuffix(ownSubtree, "/") || strings.HasPrefix(value, ownSubtree+"/") {
				continue
			}
			t.Errorf("%s imports %s; the SDK must stay publishable on its own and may depend on nothing "+
				"outside its own subtree and the published contract", path, value)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func repositoryRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for depth := 0; depth < 8; depth++ {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		dir = filepath.Dir(dir)
	}
	t.Fatal("could not locate the repository root")
	return ""
}
