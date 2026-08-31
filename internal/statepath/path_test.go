package statepath

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPreferredFileDefaultsToManifest(t *testing.T) {
	root := t.TempDir()
	want := filepath.Join(root, ".manifest", "state.json")
	if got := PreferredFile(root, "state.json"); got != want {
		t.Fatalf("PreferredFile() = %q, want %q", got, want)
	}
}

func TestPreferredFileFallsBackToExistingNostrigState(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, ".nostrig", "state.json")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := PreferredFile(root, "state.json"); got != legacy {
		t.Fatalf("PreferredFile() = %q, want %q", got, legacy)
	}
}

func TestPreferredFileKeepsLegacyCacheBesideWorkspaceMarker(t *testing.T) {
	root := t.TempDir()
	marker := filepath.Join(root, ".manifest", "workspace.json")
	legacy := filepath.Join(root, ".nostrig", "task-cache.jsonl")
	for path, body := range map[string]string{marker: `{ "schema": "manifest.workspace.v1" }`, legacy: "legacy"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := PreferredFile(root, "task-cache.jsonl"); got != legacy {
		t.Fatalf("PreferredFile() = %q, want %q", got, legacy)
	}
}

func TestPreferredFilePrefersExistingManifestState(t *testing.T) {
	root := t.TempDir()
	canonical := filepath.Join(root, ".manifest", "state.json")
	legacy := filepath.Join(root, ".nostrig", "state.json")
	for _, path := range []string{canonical, legacy} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := PreferredFile(root, "state.json"); got != canonical {
		t.Fatalf("PreferredFile() = %q, want %q", got, canonical)
	}
}
