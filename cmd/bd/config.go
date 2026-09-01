package main

import (
	"fmt"
	"io"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/spf13/cobra"
)

// resolveWorkspace performs .manifest-first discovery for one invocation and
// caches the result on the options so a command resolves configuration exactly
// once.
//
// Warnings — a deprecated environment alias, an ignored BD_* variable, or a
// detected Beads projection — are written to stderr, never stdout, so they can
// never corrupt a machine-readable result.
func (o *globalOptions) resolveWorkspace(cmd *cobra.Command) (bdcompat.ResolvedConfig, error) {
	if o.config != nil {
		return *o.config, nil
	}
	flags := cmd.Flags()
	config, err := bdcompat.ResolveConfig(bdcompat.ConfigRequest{
		RepositoryAddr:    o.repoAddr,
		RepositoryAddrSet: flags.Changed("repo-addr") || flags.Changed("repo"),
		Relays:            o.relays,
		RelaysSet:         flags.Changed("relay"),
		IndexPath:         o.indexDB,
		IndexPathSet:      flags.Changed("index-db"),
	})
	if err != nil {
		return bdcompat.ResolvedConfig{}, bdcompat.WithCommand(commandPathOf(cmd), err)
	}
	emitWarnings(cmd.ErrOrStderr(), config.Warnings)
	o.config = &config
	return config, nil
}

func emitWarnings(stderr io.Writer, warnings []string) {
	if stderr == nil {
		return
	}
	for _, warning := range warnings {
		fmt.Fprintf(stderr, "bd: warning: %s\n", warning)
	}
}

// workspaceGate returns the PersistentPreRunE that enforces the configuration
// contract for every served command.
//
// Cataloged stubs are deliberately exempt: a command with no landed backend
// must fail with its documented not-implemented diagnostic regardless of where
// it runs, and it must never read the workspace, a relay, or the index.
//
// Commands the catalog marks NoWorkspace are also exempt, because they either
// create the workspace (setup), diagnose its absence (onboard), or operate on
// purely local inputs (cook). They resolve configuration themselves on the
// paths that genuinely need it.
func workspaceGate(catalog *bdcompat.CommandCatalog, options *globalOptions) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		spec, ok := catalog.Lookup(commandPathFields(cmd)...)
		if !ok || spec.IsStub() || spec.NoWorkspace {
			return nil
		}
		_, err := options.resolveWorkspace(cmd)
		return err
	}
}
