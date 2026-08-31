package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func writeTestMarker(t *testing.T, root string, config Config) string {
	t.Helper()
	path := MarkerPath(root)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := EncodeConfig(file, config); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDiscoverNearestNestedWorkspaceAndSymlinkedStart(t *testing.T) {
	outer := t.TempDir()
	inner := filepath.Join(outer, "nested")
	start := filepath.Join(inner, "a", "b")
	if err := os.MkdirAll(start, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestMarker(t, outer, validTestConfig())
	writeTestMarker(t, inner, validTestConfig())

	link := filepath.Join(t.TempDir(), "start-link")
	if err := os.Symlink(start, link); err != nil {
		t.Fatal(err)
	}
	discovery, err := Discover(link)
	if err != nil {
		t.Fatal(err)
	}
	canonicalInner, _ := canonicalDirectory(inner)
	if discovery.Root != canonicalInner || discovery.Mode != DiscoveryDirect {
		t.Fatalf("discovery=%#v", discovery)
	}
}

func TestDiscoverStopsAtGitBoundary(t *testing.T) {
	outer := t.TempDir()
	repository := filepath.Join(outer, "repo")
	start := filepath.Join(repository, "sub")
	if err := os.MkdirAll(filepath.Join(repository, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(start, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestMarker(t, outer, validTestConfig())
	_, err := Discover(start)
	if !errors.Is(err, ErrWorkspaceNotFound) {
		t.Fatalf("Discover error=%v, want ErrWorkspaceNotFound", err)
	}
}

func TestDiscoverLinkedWorktreeSharesMainMarkerUnlessOverridden(t *testing.T) {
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
	canonicalMain, _ := canonicalDirectory(mainRoot)
	canonicalLinked, _ := canonicalDirectory(linkedRoot)
	mainMarker := MarkerPath(canonicalMain)

	discovery, err := Discover(linkedRoot)
	if err != nil {
		t.Fatal(err)
	}
	if discovery.Root != canonicalMain || discovery.ConfigPath != mainMarker || discovery.Mode != DiscoveryGitCommon || discovery.LinkedWorktreeRoot != canonicalLinked {
		t.Fatalf("shared discovery=%#v", discovery)
	}
	resolved, err := Resolve(ResolveOptions{StartDir: linkedRoot, LookupEnv: mapLookup(nil)})
	if err != nil {
		t.Fatal(err)
	}
	if resolved.IndexPath != filepath.Join(canonicalMain, ".manifest", "index.db") || resolved.Sources.IndexPath != SourceWorkspace {
		t.Fatalf("linked worktree index=%q source=%q", resolved.IndexPath, resolved.Sources.IndexPath)
	}

	writeTestMarker(t, linkedRoot, validTestConfig())
	linkedMarker := MarkerPath(canonicalLinked)
	discovery, err = Discover(linkedRoot)
	if err != nil {
		t.Fatal(err)
	}
	if discovery.Root != canonicalLinked || discovery.ConfigPath != linkedMarker || discovery.Mode != DiscoveryDirect {
		t.Fatalf("override discovery=%#v", discovery)
	}
}

func TestDiscoverRejectsSymlinkMarkerAndMalformedGitControl(t *testing.T) {
	t.Run("marker symlink", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".manifest"), 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, "config.json")
		if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, MarkerPath(root)); err != nil {
			t.Fatal(err)
		}
		if _, err := Discover(root); err == nil {
			t.Fatal("Discover accepted symlink marker")
		}
	})
	t.Run("malformed git file", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".git"), []byte("not-gitdir\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Discover(root); err == nil {
			t.Fatal("Discover accepted malformed .git file")
		}
	})
}

func TestInitializationRootUsesGitRootsOrCurrentDirectory(t *testing.T) {
	nonGit := t.TempDir()
	root, mode, err := InitializationRoot(nonGit)
	canonicalNonGit, _ := canonicalDirectory(nonGit)
	if err != nil || root != canonicalNonGit || mode != DiscoveryDirect {
		t.Fatalf("non-git root=%q mode=%q err=%v", root, mode, err)
	}

	gitRoot := t.TempDir()
	start := filepath.Join(gitRoot, "deep")
	if err := os.MkdirAll(filepath.Join(gitRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(start, 0o755); err != nil {
		t.Fatal(err)
	}
	root, mode, err = InitializationRoot(start)
	canonicalGitRoot, _ := canonicalDirectory(gitRoot)
	if err != nil || root != canonicalGitRoot || mode != DiscoveryGitMain {
		t.Fatalf("git root=%q mode=%q err=%v", root, mode, err)
	}
}
