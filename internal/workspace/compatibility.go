package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// ErrBeadsHintNotFound means no safe .beads compatibility marker was found
// before the nearest Git boundary. It is intentionally distinct from
// ErrWorkspaceNotFound: a Beads hint is not a Manifest workspace.
var ErrBeadsHintNotFound = errors.New("beads compatibility hint not found")

// BeadsHint is location-only compatibility metadata. IssuesPath is populated
// only when .beads/issues.jsonl exists and passed Lstat validation. Discovery
// never opens or parses that file.
type BeadsHint struct {
	Root          string `json:"root"`
	DirectoryPath string `json:"directory_path"`
	IssuesPath    string `json:"issues_path,omitempty"`
}

// DiscoverBeadsHint finds the nearest safe .beads directory without crossing
// a Git boundary. The marker is never authoritative configuration or task
// state; callers may use Root only to anchor setup guidance or explicit paths.
func DiscoverBeadsHint(startDir string) (BeadsHint, error) {
	start, err := canonicalDirectory(startDir)
	if err != nil {
		return BeadsHint{}, err
	}
	var hint BeadsHint
	walk, err := walkUpward(start, func(current string) (bool, error) {
		candidate, found, err := beadsHintAt(current)
		if err != nil {
			return false, err
		}
		if found {
			hint = candidate
		}
		return found, nil
	})
	if err != nil {
		return BeadsHint{}, err
	}
	if walk.matchRoot != "" {
		return hint, nil
	}
	if walk.hasBoundary {
		return BeadsHint{}, fmt.Errorf("%w from %s: reached Git boundary %s", ErrBeadsHintNotFound, start, walk.gitRoot)
	}
	return BeadsHint{}, fmt.Errorf("%w from %s", ErrBeadsHintNotFound, start)
}

func beadsHintAt(root string) (BeadsHint, bool, error) {
	directory := filepath.Join(root, ".beads")
	info, err := os.Lstat(directory)
	if errors.Is(err, os.ErrNotExist) {
		return BeadsHint{}, false, nil
	}
	if err != nil {
		return BeadsHint{}, false, fmt.Errorf("inspect Beads compatibility marker %s: %w", directory, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return BeadsHint{}, false, fmt.Errorf("Beads compatibility marker %s must be a real non-symlink directory", directory)
	}

	hint := BeadsHint{Root: root, DirectoryPath: directory}
	issues := filepath.Join(directory, "issues.jsonl")
	issuesInfo, err := os.Lstat(issues)
	if errors.Is(err, os.ErrNotExist) {
		return hint, true, nil
	}
	if err != nil {
		return BeadsHint{}, false, fmt.Errorf("inspect Beads compatibility projection %s: %w", issues, err)
	}
	if issuesInfo.Mode()&os.ModeSymlink != 0 || !issuesInfo.Mode().IsRegular() {
		return BeadsHint{}, false, fmt.Errorf("Beads compatibility projection %s must be a regular non-symlink file", issues)
	}
	hint.IssuesPath = issues
	return hint, true, nil
}
