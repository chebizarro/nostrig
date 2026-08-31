package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"github.com/chebizarro/nostrig/internal/statepath"
)

// InitStatus is the deterministic result of publishing a workspace marker.
type InitStatus string

const (
	InitCreated   InitStatus = "created"
	InitUnchanged InitStatus = "unchanged"
	InitReplaced  InitStatus = "replaced"
)

// InitOptions keeps index initialization injected so this package remains
// independent of the selected index backend.
type InitOptions struct {
	Force           bool
	InitializeIndex func(path string) error
}

// InitResult describes one atomic workspace initialization.
type InitResult struct {
	Root       string
	ConfigPath string
	IndexPath  string
	Config     Config
	Status     InitStatus
}

// Initialize validates the target, initializes the index, and only then
// atomically publishes workspace.json. Newly created SQLite-style artifacts are
// removed if index initialization or marker publication fails.
func Initialize(root string, config Config, options InitOptions) (result InitResult, err error) {
	root, err = canonicalDirectory(root)
	if err != nil {
		return InitResult{}, err
	}
	config, err = NormalizeConfig(config)
	if err != nil {
		return InitResult{}, err
	}
	indexPath, err := ResolveIndexPath(root, config.IndexPath)
	if err != nil {
		return InitResult{}, err
	}
	markerPath := MarkerPath(root)
	status := InitCreated
	if _, found, markerErr := markerAt(root); markerErr != nil {
		return InitResult{}, markerErr
	} else if found {
		existing, loadErr := LoadConfig(markerPath)
		if loadErr != nil {
			if !options.Force {
				return InitResult{}, loadErr
			}
			status = InitReplaced
		} else if reflect.DeepEqual(existing, config) {
			status = InitUnchanged
		} else if !options.Force {
			return InitResult{}, fmt.Errorf("workspace %s already has different configuration; use --force to replace it", root)
		} else {
			status = InitReplaced
		}
	}

	manifestDir := filepath.Join(root, statepath.CanonicalDir)
	if err := ensurePrivateDirectory(manifestDir); err != nil {
		return InitResult{}, err
	}
	if indexDirectory := filepath.Dir(indexPath); indexDirectory != root {
		if err := ensurePrivateDirectory(indexDirectory); err != nil {
			return InitResult{}, err
		}
	}

	artifacts := []string{indexPath, indexPath + "-wal", indexPath + "-shm"}
	preexisting := make(map[string]bool, len(artifacts))
	for _, path := range artifacts {
		_, statErr := os.Lstat(path)
		preexisting[path] = statErr == nil
		if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return InitResult{}, fmt.Errorf("inspect index artifact %s: %w", path, statErr)
		}
	}
	cleanup := func() {
		for _, path := range artifacts {
			if !preexisting[path] {
				_ = os.Remove(path)
			}
		}
	}
	if options.InitializeIndex != nil {
		if err := options.InitializeIndex(indexPath); err != nil {
			cleanup()
			return InitResult{}, fmt.Errorf("initialize workspace index: %w", err)
		}
	}
	if status != InitUnchanged {
		if err := writeConfigAtomic(markerPath, config); err != nil {
			cleanup()
			return InitResult{}, err
		}
	}
	return InitResult{Root: root, ConfigPath: markerPath, IndexPath: indexPath, Config: config, Status: status}, nil
}

// ResolveIndexPath anchors a validated workspace-relative path and rejects
// symlink components so an apparently local index cannot escape the workspace.
func ResolveIndexPath(root, relative string) (string, error) {
	root, err := canonicalDirectory(root)
	if err != nil {
		return "", err
	}
	relative, err = normalizeWorkspaceIndexPath(relative)
	if err != nil {
		return "", err
	}
	target := filepath.Clean(filepath.Join(root, filepath.FromSlash(relative)))
	rel, err := filepath.Rel(root, target)
	if err != nil || rel == ".." || filepath.IsAbs(rel) || len(rel) >= 3 && rel[:3] == ".."+string(filepath.Separator) {
		return "", fmt.Errorf("index_path must remain within workspace %s", root)
	}
	current := root
	for _, component := range splitPath(rel) {
		current = filepath.Join(current, component)
		info, statErr := os.Lstat(current)
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			return "", fmt.Errorf("inspect index path component %s: %w", current, statErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("index_path component %s must not be a symlink", current)
		}
	}
	return target, nil
}

func splitPath(path string) []string {
	var parts []string
	for path != "." && path != "" {
		dir, base := filepath.Split(path)
		if base != "" {
			parts = append([]string{base}, parts...)
		}
		path = filepath.Clean(dir)
		if path == string(filepath.Separator) {
			break
		}
	}
	return parts
}

func ensurePrivateDirectory(path string) error {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("workspace directory %s must be a non-symlink directory", path)
		}
		if err := os.Chmod(path, 0o700); err != nil {
			return fmt.Errorf("set workspace directory permissions on %s: %w", path, err)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect workspace directory %s: %w", path, err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create workspace directory %s: %w", path, err)
	}
	return os.Chmod(path, 0o700)
}

func writeConfigAtomic(path string, config Config) error {
	var body bytes.Buffer
	if err := EncodeConfig(&body, config); err != nil {
		return err
	}
	directory := filepath.Dir(path)
	temporary, err := os.CreateTemp(directory, ".workspace.json-*")
	if err != nil {
		return fmt.Errorf("create temporary workspace config: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return fmt.Errorf("set temporary workspace config permissions: %w", err)
	}
	if _, err := temporary.Write(body.Bytes()); err != nil {
		temporary.Close()
		return fmt.Errorf("write temporary workspace config: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return fmt.Errorf("sync temporary workspace config: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close temporary workspace config: %w", err)
	}
	if err := os.Rename(temporaryPath, path); err != nil {
		return fmt.Errorf("publish workspace config: %w", err)
	}
	dir, err := os.Open(directory)
	if err != nil {
		return fmt.Errorf("open workspace directory for sync: %w", err)
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("sync workspace directory: %w", err)
	}
	return nil
}
