package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/spf13/cobra"
)

type workspaceInitReport struct {
	Schema           string   `json:"schema"`
	Root             string   `json:"root"`
	ConfigPath       string   `json:"config_path"`
	RepositoryAddr   string   `json:"repository_addr"`
	Relays           []string `json:"relays"`
	IndexPath        string   `json:"index_path"`
	ConfigSchema     string   `json:"config_schema"`
	IndexSchema      int      `json:"index_schema_version"`
	SearchMode       string   `json:"search_mode"`
	SignerConfigured bool     `json:"signer_configured"`
	Status           string   `json:"status"`
}

func newInitCmd() *cobra.Command {
	values := workspaceFlagValues{}
	force := false
	jsonOutput := false
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Initialize a strict local Manifest workspace and SQLite/FTS index",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cwd, err := os.Getwd()
			if err != nil {
				return exitError(exitUsage, fmt.Errorf("get current directory: %w", err))
			}
			root, _, err := workspace.InitializationRoot(cwd)
			if err != nil {
				return exitError(exitUsage, err)
			}

			skipDiscovery := false
			if discovery, discoverErr := workspace.Discover(cwd); discoverErr == nil {
				if _, loadErr := workspace.LoadConfig(discovery.ConfigPath); loadErr != nil && force {
					skipDiscovery = true
				}
			} else if !errors.Is(discoverErr, workspace.ErrWorkspaceNotFound) {
				return exitError(exitUsage, discoverErr)
			}
			resolved, err := resolveWorkspaceFlags(cmd, values, skipDiscovery)
			if err != nil {
				return exitError(exitUsage, err)
			}
			if resolved.RepositoryAddr == "" {
				return exitError(exitUsage, fmt.Errorf("--repo-addr, MANIFEST_REPO_ADDR, or workspace repository_addr is required"))
			}
			if len(resolved.Relays) == 0 {
				return exitError(exitUsage, fmt.Errorf("at least one --relay, MANIFEST_RELAYS, or workspace relay is required"))
			}

			indexPath, err := relativeIndexPath(root, resolved.IndexPath)
			if err != nil {
				return exitError(exitUsage, err)
			}
			config := workspace.Config{
				Schema: workspace.SchemaV1, RepositoryAddr: resolved.RepositoryAddr, Relays: resolved.Relays,
				SignerRef: resolved.SignerRef, IndexPath: indexPath,
			}
			var indexSchema int
			var features indexsqlite.Features
			result, err := workspace.Initialize(root, config, workspace.InitOptions{Force: force, InitializeIndex: func(path string) error {
				store, openErr := indexsqlite.Open(cmd.Context(), path, indexsqlite.Options{})
				if openErr != nil {
					return openErr
				}
				features = store.Features()
				indexSchema, openErr = store.SchemaVersion(cmd.Context())
				closeErr := store.Close()
				if openErr != nil {
					return openErr
				}
				return closeErr
			}})
			if err != nil {
				return err
			}
			searchMode := "fallback"
			if features.FTS5Enabled {
				searchMode = "fts5"
			}
			report := workspaceInitReport{
				Schema: "manifest.workspace-init.v1", Root: result.Root, ConfigPath: result.ConfigPath,
				RepositoryAddr: result.Config.RepositoryAddr, Relays: result.Config.Relays, IndexPath: result.IndexPath,
				ConfigSchema: result.Config.Schema, IndexSchema: indexSchema, SearchMode: searchMode,
				SignerConfigured: result.Config.SignerRef != "", Status: string(result.Status),
			}
			if jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s manifest workspace %s (index %s, schema %d, search %s)\n", report.Status, report.Root, report.IndexPath, report.IndexSchema, report.SearchMode)
			return err
		},
	}
	cmd.Flags().StringVar(&values.repositoryAddr, "repo-addr", "", "Canonical repository address (30617:<owner>:<repo-id>)")
	cmd.Flags().StringSliceVar(&values.relays, "relay", nil, "Relay websocket URL (repeatable)")
	cmd.Flags().StringVar(&values.signerRef, "signer-ref", "", "Non-secret signer reference env:MANIFEST_*")
	cmd.Flags().StringVar(&values.indexPath, "index-db", "", "Workspace-local SQLite index path")
	cmd.Flags().BoolVar(&force, "force", false, "Replace a different existing workspace configuration")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Emit manifest.workspace-init.v1 JSON")
	return cmd
}

func relativeIndexPath(root, resolved string) (string, error) {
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
