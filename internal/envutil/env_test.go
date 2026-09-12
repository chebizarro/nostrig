package envutil

import (
	"bytes"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestLookupPrefersCanonicalValue(t *testing.T) {
	t.Setenv("MANIFEST_TEST_CANONICAL", "canonical")
	t.Setenv("NOSTRIG_TEST_CANONICAL", "legacy")

	if got := Get("MANIFEST_TEST_CANONICAL"); got != "canonical" {
		t.Fatalf("Get() = %q, want canonical", got)
	}
}

func TestLookupFallsBackToLegacyValue(t *testing.T) {
	t.Setenv("NOSTRIG_TEST_FALLBACK", "legacy")

	if got := Get("MANIFEST_TEST_FALLBACK"); got != "legacy" {
		t.Fatalf("Get() = %q, want legacy", got)
	}
}

func TestLookupWarnsOnceForLegacyKey(t *testing.T) {
	var warnings bytes.Buffer
	previousWriter := warningWriter
	warningWriter = &warnings
	t.Cleanup(func() { warningWriter = previousWriter })
	t.Setenv("NOSTRIG_TEST_WARN_ONCE", "legacy")

	Get("MANIFEST_TEST_WARN_ONCE")
	Get("MANIFEST_TEST_WARN_ONCE")
	if got := strings.Count(warnings.String(), "NOSTRIG_TEST_WARN_ONCE is deprecated"); got != 1 {
		t.Fatalf("warning count = %d, want 1; output=%q", got, warnings.String())
	}
}

func TestLookupDoesNotAliasUnrelatedKeys(t *testing.T) {
	t.Setenv("NOSTRIG_TEST_UNRELATED", "legacy")

	if got := Get("OTHER_TEST_UNRELATED"); got != "" {
		t.Fatalf("Get() = %q, want empty", got)
	}
}

// TestProductionEnvReadsUseCanonicalName is a rule test for nostrig-hqgr: every
// production-mode check must read the environment through the canonical
// ManifestEnvName constant. A hardcoded "MANIFEST_ENV" read is how the signer
// and daemon paths drift apart, so it fails here.
func TestProductionEnvReadsUseCanonicalName(t *testing.T) {
	if ManifestEnvName != "MANIFEST_ENV" {
		t.Fatalf("ManifestEnvName = %q, want %q", ManifestEnvName, "MANIFEST_ENV")
	}
	root := filepath.Join("..", "..")
	for _, dir := range []string{"internal", "cmd"} {
		err := checkProdEnvDir(root, dir)
		if err != nil {
			t.Fatalf("scan %s: %v", dir, err)
		}
	}
}

func checkProdEnvDir(root, dir string) error {
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if err := checkProdEnvFileDir(filepath.Join(root, dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkProdEnvFileDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			continue
		}
		for _, spec := range parsed.Imports {
			value, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			if value != "github.com/chebizarro/nostrig/internal/envutil" {
				continue
			}
			name := "envutil"
			if spec.Name != nil {
				name = spec.Name.Name
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(body)
			if strings.Contains(text, name+".Get(\"MANIFEST_ENV\")") || strings.Contains(text, name+".Lookup(\"MANIFEST_ENV\")") {
				return fmt.Errorf("%s reads the production env var with a hardcoded string; use %s.ManifestEnvName", filepath.ToSlash(path), name)
			}
		}
	}
	return nil
}
