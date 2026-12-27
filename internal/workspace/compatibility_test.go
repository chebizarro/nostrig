package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func makeBeadsDirectory(t *testing.T, root string, withProjection bool) string {
	t.Helper()
	directory := filepath.Join(root, ".beads")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if withProjection {
		if err := os.WriteFile(filepath.Join(directory, "issues.jsonl"), []byte("{\"id\":\"bd-1\"}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return directory
}

func TestDiscoverBeadsHintFindsNearestMarker(t *testing.T) {
	root := t.TempDir()
	start := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(start, 0o755); err != nil {
		t.Fatal(err)
	}
	makeBeadsDirectory(t, root, true)
	canonicalRoot, _ := canonicalDirectory(root)

	hint, err := DiscoverBeadsHint(start)
	if err != nil {
		t.Fatalf("DiscoverBeadsHint: %v", err)
	}
	if hint.Root != canonicalRoot {
		t.Errorf("root = %q, want %q", hint.Root, canonicalRoot)
	}
	if hint.DirectoryPath != filepath.Join(canonicalRoot, ".beads") {
		t.Errorf("directory = %q", hint.DirectoryPath)
	}
	if hint.IssuesPath != filepath.Join(canonicalRoot, ".beads", "issues.jsonl") {
		t.Errorf("issues path = %q", hint.IssuesPath)
	}
}

// The projection is optional evidence. A .beads directory without issues.jsonl
// is still a valid location hint, and the hint never carries file contents.
func TestDiscoverBeadsHintWithoutProjection(t *testing.T) {
	root := t.TempDir()
	makeBeadsDirectory(t, root, false)
	hint, err := DiscoverBeadsHint(root)
	if err != nil {
		t.Fatalf("DiscoverBeadsHint: %v", err)
	}
	if hint.IssuesPath != "" {
		t.Errorf("issues path = %q, want empty", hint.IssuesPath)
	}
}

// Compatibility probing obeys the same Git boundary as strict Manifest
// discovery, so the two rules cannot drift apart.
func TestDiscoverBeadsHintStopsAtGitBoundary(t *testing.T) {
	outer := t.TempDir()
	repository := filepath.Join(outer, "repo")
	start := filepath.Join(repository, "sub")
	if err := os.MkdirAll(filepath.Join(repository, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(start, 0o755); err != nil {
		t.Fatal(err)
	}
	makeBeadsDirectory(t, outer, true)

	if _, err := DiscoverBeadsHint(start); !errors.Is(err, ErrBeadsHintNotFound) {
		t.Fatalf("error = %v, want ErrBeadsHintNotFound", err)
	}
}

func TestDiscoverBeadsHintRejectsUnsafeMarkers(t *testing.T) {
	t.Run("symlinked directory", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(root, "real-beads")
		if err := os.MkdirAll(target, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(root, ".beads")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := DiscoverBeadsHint(root); err == nil {
			t.Fatal("a symlinked .beads marker must be rejected")
		}
	})
	t.Run("regular file", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".beads"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := DiscoverBeadsHint(root); err == nil {
			t.Fatal("a .beads regular file must be rejected")
		}
	})
	t.Run("symlinked projection", func(t *testing.T) {
		root := t.TempDir()
		directory := makeBeadsDirectory(t, root, false)
		target := filepath.Join(root, "elsewhere.jsonl")
		if err := os.WriteFile(target, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(directory, "issues.jsonl")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		if _, err := DiscoverBeadsHint(root); err == nil {
			t.Fatal("a symlinked issues.jsonl must be rejected")
		}
	})
}

func TestDiscoverBeadsHintNotFoundWithinFixture(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := DiscoverBeadsHint(root); !errors.Is(err, ErrBeadsHintNotFound) {
		t.Fatalf("error = %v, want ErrBeadsHintNotFound", err)
	}
}

// Strict Manifest discovery must be unaffected by a .beads marker: a Beads
// projection is never a Manifest workspace.
func TestBeadsMarkerIsNotAManifestWorkspace(t *testing.T) {
	root := t.TempDir()
	makeBeadsDirectory(t, root, true)
	if _, err := Discover(root); !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("Discover error = %v, want ErrWorkspaceNotFound", err)
	}
}

// A corrupt Manifest marker surfaces as a hard error rather than
// ErrWorkspaceNotFound, so compatibility fallback can never be reached.
func TestCorruptManifestMarkerDoesNotReportWorkspaceNotFound(t *testing.T) {
	root := t.TempDir()
	makeBeadsDirectory(t, root, true)
	if err := os.MkdirAll(filepath.Join(root, ".manifest"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(MarkerPath(root), []byte("{ not json"), 0o600); err != nil {
		t.Fatal(err)
	}

	discovery, err := Discover(root)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if _, err := LoadConfig(discovery.ConfigPath); err == nil {
		t.Fatal("a corrupt marker must fail to load")
	}
	if _, err := Resolve(ResolveOptions{StartDir: root, LookupEnv: mapLookup(nil)}); err == nil {
		t.Fatal("Resolve must not mask a corrupt workspace config")
	} else if errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("corruption reported as a missing workspace: %v", err)
	}
}

// A linked worktree resolves to the main worktree's Manifest workspace even
// when the linked worktree carries its own .beads projection.
func TestLinkedWorktreePrefersManifestWorkspaceOverBeadsHint(t *testing.T) {
	container := t.TempDir()
	mainRoot := filepath.Join(container, "main")
	linkedRoot := filepath.Join(container, "linked")
	admin := filepath.Join(mainRoot, ".git", "worktrees", "linked")
	for _, path := range []string{admin, linkedRoot} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(linkedRoot, ".git"), []byte("gitdir: "+admin+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(admin, "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeTestMarker(t, mainRoot, validTestConfig())
	makeBeadsDirectory(t, linkedRoot, true)
	canonicalMain, _ := canonicalDirectory(mainRoot)

	discovery, err := Discover(linkedRoot)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if discovery.Root != canonicalMain || discovery.Mode != DiscoveryGitCommon {
		t.Fatalf("discovery = %#v, want the main worktree's Manifest workspace", discovery)
	}
}
