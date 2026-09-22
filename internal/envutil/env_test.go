package envutil

import (
	"bytes"
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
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

// TestProductionModePredicatesFailClosed is the second half of nostrig-hqgr.
// TestProductionEnvReadsUseCanonicalName pins the env var NAME; this one pins
// the accepted VALUE. Every check that derives production mode from
// ManifestEnvName must recognise both the canonical "production" and its
// abbreviation "prod" -- exactly what cliapp.IsProductionEnv accepts. A
// predicate that matches only "production" silently treats MANIFEST_ENV=prod as
// development: that was the live divergence, where cmd/manifest's Gitea-token
// guard stopped enforcing production for MANIFEST_ENV=prod while the signer and
// relay paths still refused raw secrets. Re-deriving the predicate is how the
// spellings drift apart, so route production checks through
// cliapp.IsProductionEnv instead of comparing the raw value here.
func TestProductionModePredicatesFailClosed(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(body)
			if !strings.Contains(text, "ManifestEnvName") {
				return nil
			}
			if strings.Contains(text, `"production"`) && !strings.Contains(text, `"prod"`) {
				t.Errorf("%s derives production mode from ManifestEnvName but matches only \"production\", not \"prod\"; use cliapp.IsProductionEnv so MANIFEST_ENV=prod still fails closed", filepath.ToSlash(path))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scan %s: %v", dir, err)
		}
	}
}

// TestManifestEnvReadsGoThroughEnvutil widens the rule above (nostrig-uywm):
// no MANIFEST_*/NOSTRIG_* variable may be read with a raw os.Getenv or
// os.LookupEnv anywhere under internal/ or cmd/. Every such read must go through
// envutil, so the deprecated NOSTRIG_* alias and its one-time warning apply on
// every command and cannot silently regress -- the indexer, dispatch, and swarm
// each drifted this way, honouring the alias for bd and `manifest task` and
// ignoring it for themselves. envutil is the one package that reads the
// environment directly, because that is its job.
func TestManifestEnvReadsGoThroughEnvutil(t *testing.T) {
	root := filepath.Join("..", "..")
	patterns := []string{
		`os.Getenv("MANIFEST_`, `os.LookupEnv("MANIFEST_`,
		`os.Getenv("NOSTRIG_`, `os.LookupEnv("NOSTRIG_`,
	}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if filepath.Base(path) == "envutil" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text := string(body)
			for _, pattern := range patterns {
				if strings.Contains(text, pattern) {
					t.Errorf("%s reads a MANIFEST_*/NOSTRIG_* variable with %s...\"); use envutil.Lookup/Get so the deprecated alias and its warning apply",
						filepath.ToSlash(path), pattern)
				}
			}
			return nil
		})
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
