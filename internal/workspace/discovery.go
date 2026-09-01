package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/chebizarro/nostrig/internal/statepath"
)

var ErrWorkspaceNotFound = errors.New("manifest workspace not found")

// DiscoveryMode identifies how a workspace marker was reached.
type DiscoveryMode string

const (
	DiscoveryDirect    DiscoveryMode = "direct"
	DiscoveryGitMain   DiscoveryMode = "git_main"
	DiscoveryGitCommon DiscoveryMode = "git_common"
)

// Discovery is a canonical workspace marker location.
type Discovery struct {
	Root               string        `json:"root"`
	ConfigPath         string        `json:"config_path"`
	Mode               DiscoveryMode `json:"mode"`
	LinkedWorktreeRoot string        `json:"linked_worktree_root,omitempty"`
}

type upwardWalkResult struct {
	matchRoot   string
	gitRoot     string
	boundary    gitBoundary
	hasBoundary bool
}

// walkUpward canonicalizes startDir, visits each directory from nearest to
// farthest, and never crosses the nearest Git boundary. Manifest and
// compatibility-hint discovery share this primitive so their boundary rules
// cannot drift.
func walkUpward(startDir string, visit func(string) (bool, error)) (upwardWalkResult, error) {
	start, err := canonicalDirectory(startDir)
	if err != nil {
		return upwardWalkResult{}, err
	}
	for current := start; ; current = filepath.Dir(current) {
		matched, err := visit(current)
		if err != nil {
			return upwardWalkResult{}, err
		}
		if matched {
			return upwardWalkResult{matchRoot: current}, nil
		}

		boundary, found, err := inspectGitBoundary(current)
		if err != nil {
			return upwardWalkResult{}, err
		}
		if found {
			return upwardWalkResult{gitRoot: current, boundary: boundary, hasBoundary: true}, nil
		}

		parent := filepath.Dir(current)
		if parent == current {
			return upwardWalkResult{}, nil
		}
	}
}

// Discover canonicalizes startDir, walks upward, and stops at the nearest Git
// boundary. A linked worktree may share the main worktree's marker through its
// gitdir/commondir metadata.
func Discover(startDir string) (Discovery, error) {
	start, err := canonicalDirectory(startDir)
	if err != nil {
		return Discovery{}, err
	}
	walk, err := walkUpward(start, func(current string) (bool, error) {
		_, found, err := markerAt(current)
		return found, err
	})
	if err != nil {
		return Discovery{}, err
	}
	if walk.matchRoot != "" {
		return Discovery{Root: walk.matchRoot, ConfigPath: MarkerPath(walk.matchRoot), Mode: DiscoveryDirect}, nil
	}
	if walk.hasBoundary {
		if walk.boundary.linkedRoot != "" && walk.boundary.mainRoot != "" {
			marker, shared, err := markerAt(walk.boundary.mainRoot)
			if err != nil {
				return Discovery{}, err
			}
			if shared {
				return Discovery{Root: walk.boundary.mainRoot, ConfigPath: marker, Mode: DiscoveryGitCommon, LinkedWorktreeRoot: walk.boundary.linkedRoot}, nil
			}
		}
		return Discovery{}, fmt.Errorf("%w from %s: reached Git boundary %s", ErrWorkspaceNotFound, start, walk.gitRoot)
	}
	return Discovery{}, fmt.Errorf("%w from %s", ErrWorkspaceNotFound, start)
}

// InitializationRoot returns an existing workspace root, otherwise the current
// Git main/common worktree root, otherwise the canonical starting directory.
func InitializationRoot(startDir string) (string, DiscoveryMode, error) {
	start, err := canonicalDirectory(startDir)
	if err != nil {
		return "", "", err
	}
	if discovery, err := Discover(start); err == nil {
		return discovery.Root, discovery.Mode, nil
	} else if !errors.Is(err, ErrWorkspaceNotFound) {
		return "", "", err
	}

	walk, err := walkUpward(start, func(string) (bool, error) { return false, nil })
	if err != nil {
		return "", "", err
	}
	if walk.hasBoundary {
		if walk.boundary.linkedRoot != "" && walk.boundary.mainRoot != "" {
			return walk.boundary.mainRoot, DiscoveryGitCommon, nil
		}
		return walk.gitRoot, DiscoveryGitMain, nil
	}
	return start, DiscoveryDirect, nil
}

// MarkerPath returns the canonical marker filename for root.
func MarkerPath(root string) string {
	return filepath.Join(root, statepath.CanonicalDir, "workspace.json")
}

func markerAt(root string) (string, bool, error) {
	path := MarkerPath(root)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return path, false, nil
	}
	if err != nil {
		return path, false, fmt.Errorf("inspect workspace marker %s: %w", path, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return path, false, fmt.Errorf("workspace marker %s must be a regular non-symlink file", path)
	}
	return path, true, nil
}

func canonicalDirectory(path string) (string, error) {
	if path == "" {
		var err error
		path, err = os.Getwd()
		if err != nil {
			return "", fmt.Errorf("get current directory: %w", err)
		}
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("make start directory absolute: %w", err)
	}
	canonical, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", fmt.Errorf("resolve start directory %s: %w", absolute, err)
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", fmt.Errorf("inspect start directory %s: %w", canonical, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("start path %s is not a directory", canonical)
	}
	return filepath.Clean(canonical), nil
}
