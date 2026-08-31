package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestInitializeIsAtomicIdempotentAndForceable(t *testing.T) {
	root := t.TempDir()
	config := validTestConfig()
	calls := 0
	initializer := func(path string) error {
		calls++
		return os.WriteFile(path, []byte("index"), 0o600)
	}
	result, err := Initialize(root, config, InitOptions{InitializeIndex: initializer})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != InitCreated || calls != 1 {
		t.Fatalf("result=%#v calls=%d", result, calls)
	}
	if mode := fileMode(t, filepath.Join(root, ".manifest")); mode.Perm() != 0o700 {
		t.Fatalf("manifest mode=%o", mode.Perm())
	}
	if mode := fileMode(t, result.ConfigPath); mode.Perm() != 0o600 {
		t.Fatalf("config mode=%o", mode.Perm())
	}

	result, err = Initialize(root, config, InitOptions{InitializeIndex: func(string) error { calls++; return nil }})
	if err != nil || result.Status != InitUnchanged || calls != 2 {
		t.Fatalf("idempotent result=%#v calls=%d err=%v", result, calls, err)
	}

	changed := config
	changed.Relays = []string{"wss://other.example"}
	if _, err := Initialize(root, changed, InitOptions{}); err == nil {
		t.Fatal("different config replaced without force")
	}
	result, err = Initialize(root, changed, InitOptions{Force: true})
	if err != nil || result.Status != InitReplaced {
		t.Fatalf("forced result=%#v err=%v", result, err)
	}
	loaded, err := LoadConfig(result.ConfigPath)
	if err != nil || loaded.Relays[0] != "wss://other.example" {
		t.Fatalf("loaded=%#v err=%v", loaded, err)
	}
}

func TestInitializeDoesNotPublishMarkerAndCleansNewArtifactsOnIndexFailure(t *testing.T) {
	root := t.TempDir()
	boom := errors.New("boom")
	_, err := Initialize(root, validTestConfig(), InitOptions{InitializeIndex: func(path string) error {
		if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+"-wal", []byte("wal"), 0o600); err != nil {
			t.Fatal(err)
		}
		return boom
	}})
	if !errors.Is(err, boom) {
		t.Fatalf("Initialize error=%v", err)
	}
	for _, path := range []string{MarkerPath(root), filepath.Join(root, ".manifest", "index.db"), filepath.Join(root, ".manifest", "index.db-wal")} {
		if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("artifact %s remains: %v", path, statErr)
		}
	}
}

func TestInitializeNeverRemovesPreexistingIndexOnFailure(t *testing.T) {
	root := t.TempDir()
	indexPath := filepath.Join(root, ".manifest", "index.db")
	if err := os.MkdirAll(filepath.Dir(indexPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(indexPath, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Initialize(root, validTestConfig(), InitOptions{InitializeIndex: func(string) error { return errors.New("boom") }})
	if err == nil {
		t.Fatal("Initialize unexpectedly succeeded")
	}
	body, readErr := os.ReadFile(indexPath)
	if readErr != nil || string(body) != "existing" {
		t.Fatalf("preexisting index body=%q err=%v", body, readErr)
	}
}

func TestResolveIndexPathRejectsEscapingSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveIndexPath(root, "escape/index.db"); err == nil {
		t.Fatal("ResolveIndexPath accepted symlink component")
	}
}

func TestInitializeDoesNotChangeWorkspaceRootPermissions(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil {
		t.Fatal(err)
	}
	config := validTestConfig()
	config.IndexPath = "index.db"
	if _, err := Initialize(root, config, InitOptions{}); err != nil {
		t.Fatal(err)
	}
	if mode := fileMode(t, root); mode.Perm() != 0o755 {
		t.Fatalf("root mode changed to %o", mode.Perm())
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode()
}
