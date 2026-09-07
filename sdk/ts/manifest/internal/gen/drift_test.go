package gen

import (
	"os"
	"path/filepath"
	"testing"
)

// The generated TypeScript contract must be exactly what the published
// artifacts render.
//
// This test lives on the GO side on purpose. The TypeScript SDK's correctness
// rests on being generated from the current contract, and a check that only ran
// under pnpm would mean a contract change made by somebody without Node could
// land with the TypeScript client silently stale -- compiling happily, and
// sending requests the coordinator refuses. Running it here makes
// `go test ./...` the gate, with no Node installed at all.
func TestGeneratedTypeScriptContractMatchesThePublishedManifest(t *testing.T) {
	root := sdkRoot(t)
	manifestJSON, err := os.ReadFile(filepath.Join(root, "contract", "method-manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	contractJSON, err := os.ReadFile(filepath.Join(root, "contract", "schema-contract.json"))
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := Render(manifestJSON, contractJSON)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := os.ReadFile(filepath.Join(root, "src", "contract.gen.ts"))
	if err != nil {
		t.Fatal(err)
	}
	if string(rendered) != string(committed) {
		t.Fatalf("src/contract.gen.ts is stale.\nRegenerate with:\n  make sdk-ts-contract")
	}
}

// The TypeScript SDK's embedded contract must be the one the service publishes.
//
// Two copies exist because the SDK must be publishable as its own npm package:
// it cannot reach outside its own directory at pack time, and it must not
// depend on the service's build. The copies are therefore CHECKED rather than
// trusted, exactly as the Go SDK's are.
func TestEmbeddedTypeScriptContractMatchesThePublishedArtifacts(t *testing.T) {
	root := sdkRoot(t)
	repository := filepath.Join(root, "..", "..", "..")
	for _, pair := range []struct{ local, published string }{
		{filepath.Join(root, "contract", "method-manifest.json"),
			filepath.Join(repository, "docs", "api", "v1", "method-manifest.json")},
		{filepath.Join(root, "contract", "schema-contract.json"),
			filepath.Join(repository, "docs", "api", "v1", "schema-contract.json")},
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
			t.Errorf("%s differs from the published artifact.\n"+
				"Refresh with `make api-schema` then `make sdk-ts-contract`.", pair.local)
		}
	}
}

// The TypeScript sources may import nothing outside their own package.
//
// This is the TypeScript half of the Go SDK's TestSDKDependsOnNothingInternal.
// It is asserted from Go so it holds in the ordinary gate: a relative import
// that climbed out of sdk/ts/manifest would make the package unpublishable, and
// that coupling arrives by accident -- reaching into web/ for one helper is a
// one-line change that cannot be undone later without breaking consumers.
//
// The test directory is exempt for exactly one thing and it is checked in
// TestOnlyTheCorpusLoaderReachesOutOfThePackage: the certification corpus, which
// must be read in place from the Go tree.
func TestTypeScriptSourcesImportNothingOutsideThePackage(t *testing.T) {
	root := sdkRoot(t)
	source := filepath.Join(root, "src")
	err := filepath.Walk(source, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() || filepath.Ext(path) != ".ts" {
			return nil
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			rel = path
		}
		for _, line := range splitLines(string(body)) {
			specifier, ok := importSpecifier(line)
			if !ok {
				continue
			}
			if !escapesPackage(rel, specifier) {
				continue
			}
			// The corpus loader is the one permitted escape, and only to read
			// the Go-owned corpus in place. It is named explicitly so the
			// exemption is a decision rather than a hole.
			if filepath.ToSlash(rel) == "src/test/corpus.ts" {
				continue
			}
			t.Errorf("%s imports %q, which climbs out of the package; "+
				"the TypeScript SDK must stay publishable on its own", rel, specifier)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func sdkRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "package.json")); err != nil {
		t.Fatalf("TypeScript SDK root %s has no package.json: %v", root, err)
	}
	return root
}
