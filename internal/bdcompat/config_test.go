package bdcompat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/workspace"
)

const testRepoAddr = "30617:14907326f89ebdfc9cfdabe17bd492aa48abbd59ad5d8cc25295760bdf0e5015:fleet-planning"

func envFrom(values map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	}
}

func writeManifestWorkspace(t *testing.T, root, body string) {
	t.Helper()
	marker := workspace.MarkerPath(root)
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatalf("create workspace directory: %v", err)
	}
	if err := os.WriteFile(marker, []byte(body), 0o644); err != nil {
		t.Fatalf("write workspace marker: %v", err)
	}
}

func writeBeadsProjection(t *testing.T, root string) string {
	t.Helper()
	directory := filepath.Join(root, ".beads")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatalf("create beads directory: %v", err)
	}
	issues := filepath.Join(directory, "issues.jsonl")
	if err := os.WriteFile(issues, []byte("{\"id\":\"bd-1\"}\n"), 0o644); err != nil {
		t.Fatalf("write beads projection: %v", err)
	}
	return issues
}

func TestResolveConfigPrefersStrictManifestWorkspace(t *testing.T) {
	root := t.TempDir()
	writeManifestWorkspace(t, root, `{"schema":"manifest.workspace.v1","repository_addr":"`+testRepoAddr+`","relays":["wss://relay.sharegap.net"],"index_path":".manifest/index.db"}`)
	writeBeadsProjection(t, root)

	config, err := ResolveConfig(ConfigRequest{StartDir: root, LookupEnv: envFrom(nil), Environ: []string{}})
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if config.Workspace == nil {
		t.Fatal("expected a discovered Manifest workspace")
	}
	if config.BeadsHint != nil {
		t.Errorf("a Beads hint must not be probed when a Manifest workspace exists, got %+v", config.BeadsHint)
	}
	if config.RepositoryAddr == "" || config.IndexPath == "" {
		t.Errorf("expected workspace-backed configuration, got %+v", config)
	}
}

// The acceptance criterion for this work item: a bare .beads directory yields
// actionable initialization guidance and the projection is never opened.
func TestResolveConfigWithOnlyBeadsProjectionReturnsInitializationGuidance(t *testing.T) {
	root := t.TempDir()
	issues := writeBeadsProjection(t, root)

	_, err := ResolveConfig(ConfigRequest{StartDir: root, LookupEnv: envFrom(nil), Environ: []string{}})
	if err == nil {
		t.Fatal("expected initialization guidance instead of a usable configuration")
	}
	if cliapp.Classify(err) != cliapp.ErrorUsage {
		t.Errorf("classification = %q, want usage", cliapp.Classify(err))
	}
	message := err.Error()
	for _, want := range []string{"no Manifest workspace was found", "MANIFEST_REPO_ADDR", "MANIFEST_INDEX_DB"} {
		if !strings.Contains(message, want) {
			t.Errorf("guidance %q must mention %q", message, want)
		}
	}
	if !strings.Contains(message, filepath.Join(root, ".beads")) && !strings.Contains(message, ".beads") {
		t.Errorf("guidance should name the compatibility marker, got %q", message)
	}
	if _, statErr := os.Stat(issues); statErr != nil {
		t.Fatalf("the projection must remain untouched: %v", statErr)
	}
}

// The .beads marker locates a root; it never supplies configuration. With a
// complete flag/environment configuration the invocation proceeds and the hint
// is reported as advisory only.
func TestBeadsHintIsLocationOnly(t *testing.T) {
	root := t.TempDir()
	writeBeadsProjection(t, root)

	config, err := ResolveConfig(ConfigRequest{
		StartDir:  root,
		LookupEnv: envFrom(map[string]string{"MANIFEST_REPO_ADDR": testRepoAddr, "MANIFEST_INDEX_DB": filepath.Join(root, "index.db")}),
		Environ:   []string{},
	})
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if config.BeadsHint == nil {
		t.Fatal("expected a Beads hint to be reported")
	}
	if config.BeadsHint.IssuesPath == "" {
		t.Error("expected the projection path to be located")
	}
	if config.Workspace != nil {
		t.Error("a Beads marker is not a Manifest workspace")
	}
	if len(config.Warnings) == 0 {
		t.Error("expected a warning that the projection is not authority")
	}
	if config.Sources.RepositoryAddr != workspace.SourceEnvironment {
		t.Errorf("repository source = %q, want environment", config.Sources.RepositoryAddr)
	}
}

// A corrupt Manifest marker must never be masked by the compatibility fallback.
func TestCorruptManifestConfigFailsClosed(t *testing.T) {
	root := t.TempDir()
	writeManifestWorkspace(t, root, "{ not json")
	writeBeadsProjection(t, root)

	_, err := ResolveConfig(ConfigRequest{
		StartDir:  root,
		LookupEnv: envFrom(map[string]string{"MANIFEST_REPO_ADDR": testRepoAddr, "MANIFEST_INDEX_DB": filepath.Join(root, "index.db")}),
		Environ:   []string{},
	})
	if err == nil {
		t.Fatal("a corrupt workspace config must not be masked by flags, environment, or a .beads hint")
	}
	if strings.Contains(err.Error(), "no Manifest workspace was found") {
		t.Errorf("corruption must not be reported as a missing workspace: %v", err)
	}
	if !strings.Contains(err.Error(), "workspace.json") {
		t.Errorf("expected the corrupt marker to be named, got %v", err)
	}
}

// An unsafe (symlinked) Manifest marker is a hard failure, not a fallback.
func TestSymlinkedManifestMarkerFailsClosed(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "elsewhere.json")
	if err := os.WriteFile(target, []byte("{}"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}
	marker := workspace.MarkerPath(root)
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		t.Fatalf("create workspace directory: %v", err)
	}
	if err := os.Symlink(target, marker); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := ResolveConfig(ConfigRequest{StartDir: root, LookupEnv: envFrom(nil), Environ: []string{}}); err == nil {
		t.Fatal("a symlinked workspace marker must fail closed")
	}
}

func TestFlagsOutrankEnvironmentAndWorkspace(t *testing.T) {
	root := t.TempDir()
	writeManifestWorkspace(t, root, `{"schema":"manifest.workspace.v1","repository_addr":"30617:14907326f89ebdfc9cfdabe17bd492aa48abbd59ad5d8cc25295760bdf0e5015:workspace-repo","relays":["wss://relay.sharegap.net"],"index_path":".manifest/index.db"}`)

	flagRepo := "30617:14907326f89ebdfc9cfdabe17bd492aa48abbd59ad5d8cc25295760bdf0e5015:flag-repo"
	envRepo := "30617:14907326f89ebdfc9cfdabe17bd492aa48abbd59ad5d8cc25295760bdf0e5015:env-repo"

	config, err := ResolveConfig(ConfigRequest{
		StartDir:          root,
		LookupEnv:         envFrom(map[string]string{"MANIFEST_REPO_ADDR": envRepo}),
		Environ:           []string{},
		RepositoryAddr:    flagRepo,
		RepositoryAddrSet: true,
	})
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if !strings.HasSuffix(config.RepositoryAddr, "flag-repo") {
		t.Errorf("repository = %q, want the flag value", config.RepositoryAddr)
	}
	if config.Sources.RepositoryAddr != workspace.SourceFlag {
		t.Errorf("repository source = %q, want flag", config.Sources.RepositoryAddr)
	}
	if config.Sources.Relays != workspace.SourceWorkspace {
		t.Errorf("relay source = %q, want workspace", config.Sources.Relays)
	}
}

// NOSTRIG_REPO_ADDR is the only deprecated alias this shell honors, and it warns.
func TestDeprecatedRepositoryAliasIsAcceptedWithOneWarning(t *testing.T) {
	root := t.TempDir()
	config, err := ResolveConfig(ConfigRequest{
		StartDir:  root,
		LookupEnv: envFrom(map[string]string{"NOSTRIG_REPO_ADDR": testRepoAddr, "MANIFEST_INDEX_DB": filepath.Join(root, "index.db")}),
		Environ:   []string{},
	})
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	if config.RepositoryAddr == "" {
		t.Fatal("expected the deprecated alias to be honored")
	}
	warnings := 0
	for _, warning := range config.Warnings {
		if strings.Contains(warning, "NOSTRIG_REPO_ADDR is deprecated") {
			warnings++
		}
	}
	if warnings != 1 {
		t.Errorf("expected exactly one deprecation warning, got %v", config.Warnings)
	}
}

// No other NOSTRIG_* alias is invented, even though envutil would resolve one
// for the native command.
func TestOtherLegacyAliasesAreNotInvented(t *testing.T) {
	root := t.TempDir()
	_, err := ResolveConfig(ConfigRequest{
		StartDir: root,
		LookupEnv: envFrom(map[string]string{
			"MANIFEST_REPO_ADDR": testRepoAddr,
			"NOSTRIG_INDEX_DB":   filepath.Join(root, "index.db"),
		}),
		Environ: []string{},
	})
	if err == nil {
		t.Fatal("NOSTRIG_INDEX_DB must not satisfy MANIFEST_INDEX_DB")
	}
	if !strings.Contains(err.Error(), "MANIFEST_INDEX_DB") {
		t.Errorf("expected missing index guidance, got %v", err)
	}
}

// The BD_* allowlist is empty by contract: no environment variable may redirect
// signing identity or make .beads authoritative.
func TestBeadsEnvironmentAllowlistIsEmptyAndIgnoredVariablesWarn(t *testing.T) {
	if keys := AcceptedBeadsEnvironmentKeys(); len(keys) != 0 {
		t.Fatalf("BD_* allowlist must stay empty, got %v", keys)
	}
	root := t.TempDir()
	config, err := ResolveConfig(ConfigRequest{
		StartDir:  root,
		LookupEnv: envFrom(map[string]string{"MANIFEST_REPO_ADDR": testRepoAddr, "MANIFEST_INDEX_DB": filepath.Join(root, "index.db")}),
		Environ:   []string{"BD_ACTOR=someone", "BD_DB=/tmp/beads.db", "PATH=/usr/bin"},
	})
	if err != nil {
		t.Fatalf("ResolveConfig: %v", err)
	}
	found := false
	for _, warning := range config.Warnings {
		if strings.Contains(warning, "BD_ACTOR") && strings.Contains(warning, "BD_DB") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected a warning naming ignored BD_* variables, got %v", config.Warnings)
	}
}

func TestAcceptedEnvironmentKeysAreTheFullSurface(t *testing.T) {
	want := map[string]struct{}{
		"MANIFEST_REPO_ADDR": {}, "MANIFEST_RELAYS": {}, "MANIFEST_SIGNER_REF": {},
		"MANIFEST_INDEX_DB": {}, "NOSTR_RELAYS": {}, "NOSTR_RELAY": {},
	}
	got := AcceptedEnvironmentKeys()
	if len(got) != len(want) {
		t.Fatalf("accepted keys = %v, want exactly %d entries", got, len(want))
	}
	for _, key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("unexpected accepted environment key %q", key)
		}
	}
	legacy := AcceptedLegacyEnvironmentKeys()
	if len(legacy) != 1 || legacy["NOSTRIG_REPO_ADDR"] != "MANIFEST_REPO_ADDR" {
		t.Errorf("legacy aliases = %v, want only NOSTRIG_REPO_ADDR", legacy)
	}
}
