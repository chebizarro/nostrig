package cliapp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/workspace"
)

// SetupRequest initializes a strict Manifest workspace and its SQLite index.
type SetupRequest struct {
	StartDir       string
	RepositoryAddr string
	Relays         []string
	SignerRef      string
	IndexPath      string
	// Force replaces a different existing configuration. Without it, an
	// existing workspace with different settings is refused rather than
	// silently rewritten.
	Force bool
}

// SetupResult reports what initialization did. Status distinguishes a created
// workspace from one that already matched, so a repeat run is visibly a no-op.
type SetupResult struct {
	Root             string
	ConfigPath       string
	RepositoryAddr   string
	Relays           []string
	IndexPath        string
	ConfigSchema     string
	IndexSchema      int
	SearchMode       string
	SignerConfigured bool
	Status           string
}

// Setup performs workspace initialization for both binaries.
//
// The SQLite index is created through the same initializer the native command
// uses, so a workspace created by bd is indistinguishable from one created by
// manifest init.
func (r *Runtime) Setup(ctx context.Context, request SetupRequest) (SetupResult, error) {
	start := strings.TrimSpace(request.StartDir)
	if start == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return SetupResult{}, Usage("cwd_unavailable", fmt.Errorf("get current directory: %w", err))
		}
		start = cwd
	}
	root, _, err := workspace.InitializationRoot(start)
	if err != nil {
		return SetupResult{}, Usage("initialization_root_invalid", err)
	}

	// A corrupt existing marker is only bypassed with --force; otherwise it
	// stays a hard failure rather than being silently overwritten.
	skipDiscovery := false
	if discovery, discoverErr := workspace.Discover(start); discoverErr == nil {
		if _, loadErr := workspace.LoadConfig(discovery.ConfigPath); loadErr != nil {
			if !request.Force {
				return SetupResult{}, Usage("workspace_config_invalid",
					fmt.Errorf("existing workspace config is unreadable: %w", loadErr))
			}
			skipDiscovery = true
		}
	} else if !errors.Is(discoverErr, workspace.ErrWorkspaceNotFound) {
		return SetupResult{}, Usage("workspace_discovery_failed", discoverErr)
	}

	resolved, err := workspace.Resolve(workspace.ResolveOptions{
		StartDir: start, SkipDiscovery: skipDiscovery,
		Overrides: WorkspaceOverrides(WorkspaceOverrideRequest{
			RepositoryAddr: request.RepositoryAddr, RepositoryAddrSet: strings.TrimSpace(request.RepositoryAddr) != "",
			Relays: request.Relays, RelaysSet: len(request.Relays) > 0,
			SignerRef: request.SignerRef, SignerRefSet: strings.TrimSpace(request.SignerRef) != "",
			IndexPath: request.IndexPath, IndexPathSet: strings.TrimSpace(request.IndexPath) != "",
		}),
	})
	if err != nil {
		return SetupResult{}, Usage("workspace_resolve_failed", err)
	}
	if resolved.RepositoryAddr == "" {
		return SetupResult{}, Usage("repository_required",
			fmt.Errorf("--repo-addr, MANIFEST_REPO_ADDR, or workspace repository_addr is required"))
	}
	if len(resolved.Relays) == 0 {
		return SetupResult{}, Usage("relay_required",
			fmt.Errorf("at least one --relay, MANIFEST_RELAYS, or workspace relay is required"))
	}

	indexPath, err := WorkspaceRelativeIndexPath(root, resolved.IndexPath)
	if err != nil {
		return SetupResult{}, Usage("index_path_invalid", err)
	}
	config := workspace.Config{
		Schema: workspace.SchemaV1, RepositoryAddr: resolved.RepositoryAddr, Relays: resolved.Relays,
		SignerRef: resolved.SignerRef, IndexPath: indexPath,
	}

	var indexSchema int
	var features indexsqlite.Features
	result, err := workspace.Initialize(root, config, workspace.InitOptions{
		Force: request.Force,
		InitializeIndex: func(path string) error {
			store, openErr := indexsqlite.Open(ctx, path, indexsqlite.Options{})
			if openErr != nil {
				return openErr
			}
			features = store.Features()
			indexSchema, openErr = store.SchemaVersion(ctx)
			closeErr := store.Close()
			if openErr != nil {
				return openErr
			}
			return closeErr
		},
	})
	if err != nil {
		return SetupResult{}, err
	}

	searchMode := "fallback"
	if features.FTS5Enabled {
		searchMode = "fts5"
	}
	return SetupResult{
		Root: result.Root, ConfigPath: result.ConfigPath,
		RepositoryAddr: result.Config.RepositoryAddr, Relays: result.Config.Relays,
		IndexPath: result.IndexPath, ConfigSchema: result.Config.Schema,
		IndexSchema: indexSchema, SearchMode: searchMode,
		SignerConfigured: result.Config.SignerRef != "", Status: string(result.Status),
	}, nil
}

// WorkspaceRelativeIndexPath confines the index inside the workspace root so a
// workspace can never point its index at unrelated state elsewhere on disk.
func WorkspaceRelativeIndexPath(root, resolved string) (string, error) {
	if strings.TrimSpace(resolved) == "" {
		return workspace.DefaultIndexPath, nil
	}
	absolute, err := filepath.Abs(resolved)
	if err != nil {
		return "", fmt.Errorf("resolve index path: %w", err)
	}
	relative, err := filepath.Rel(root, absolute)
	if err != nil {
		return "", fmt.Errorf("make index path workspace-relative: %w", err)
	}
	if relative == ".." || filepath.IsAbs(relative) || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("--index-db or MANIFEST_INDEX_DB must resolve inside workspace %s", root)
	}
	return filepath.ToSlash(filepath.Clean(relative)), nil
}
