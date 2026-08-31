package main

import (
	"path/filepath"

	"github.com/chebizarro/nostrig/internal/workspace"
	"github.com/spf13/cobra"
)

// workspaceFlagValues is deliberately CLI-only. internal/workspace remains
// reusable by the future bd shim without importing Cobra.
type workspaceFlagValues struct {
	repositoryAddr string
	relays         []string
	signerRef      string
	indexPath      string
}

func resolveWorkspaceFlags(cmd *cobra.Command, values workspaceFlagValues, skipDiscovery bool) (workspace.Resolved, error) {
	return workspace.Resolve(workspace.ResolveOptions{
		SkipDiscovery: skipDiscovery,
		Overrides:     workspaceOverridesFromFlags(cmd, values),
	})
}

func workspaceOverridesFromFlags(cmd *cobra.Command, values workspaceFlagValues) workspace.Overrides {
	overrides := workspace.Overrides{}
	if commandFlagChanged(cmd, "repo-addr") {
		overrides.RepositoryAddr = &values.repositoryAddr
	}
	if commandFlagChanged(cmd, "relay") {
		overrides.Relays = &values.relays
	}
	if commandFlagChanged(cmd, "signer-ref") {
		overrides.SignerRef = &values.signerRef
	}
	if commandFlagChanged(cmd, "index-db") {
		overrides.IndexPath = &values.indexPath
	}
	return overrides
}

func indexMaintainerLockPath(resolved workspace.Resolved) string {
	if resolved.Workspace != nil {
		return filepath.Join(resolved.Workspace.Root, ".manifest", "index-maintainer.lock")
	}
	return filepath.Join(filepath.Dir(resolved.IndexPath), "index-maintainer.lock")
}

func commandFlagChanged(cmd *cobra.Command, name string) bool {
	if cmd == nil || cmd.Flags().Lookup(name) == nil {
		return false
	}
	return cmd.Flags().Changed(name)
}
