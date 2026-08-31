package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectGitBoundaryParsesRelativeGitdirAndCommondir(t *testing.T) {
	container := t.TempDir()
	mainRoot := filepath.Join(container, "main")
	linkedRoot := filepath.Join(container, "linked")
	admin := filepath.Join(mainRoot, ".git", "worktrees", "linked")
	if err := os.MkdirAll(admin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(linkedRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	relative, err := filepath.Rel(linkedRoot, admin)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(linkedRoot, ".git"), []byte("gitdir: "+relative+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(admin, "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	boundary, found, err := inspectGitBoundary(linkedRoot)
	if err != nil || !found {
		t.Fatalf("boundary=%#v found=%v err=%v", boundary, found, err)
	}
	canonicalMain, _ := canonicalDirectory(mainRoot)
	if boundary.mainRoot != canonicalMain || boundary.linkedRoot != linkedRoot || boundary.commonDir != filepath.Join(canonicalMain, ".git") {
		t.Fatalf("boundary=%#v", boundary)
	}
}

func TestInspectGitBoundaryRejectsOversizedControlFile(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: "+strings.Repeat("x", maxGitControlBytes)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := inspectGitBoundary(root); err == nil {
		t.Fatal("oversized .git control file accepted")
	}
}
