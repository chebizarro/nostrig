package main

import (
	"fmt"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/spf13/cobra"
)

// bdArgs adapts a Cobra argument validator into the bd error contract.
//
// Cobra reports an argument-count mismatch as an untyped error, which the
// shared classifier can only treat as internal. Wrapping it here keeps a wrong
// invocation an exit-2 usage error without widening the shared heuristics,
// which native Manifest's frozen exit behavior also depends on.
func bdArgs(validator cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if err := validator(cmd, args); err != nil {
			return bdcompat.UsageError(commandPathOf(cmd), "invalid_arguments", err)
		}
		return nil
	}
}

// exactArgs requires exactly n positional arguments.
func exactArgs(n int) cobra.PositionalArgs { return bdArgs(cobra.ExactArgs(n)) }

// noArgs rejects any positional argument.
func noArgs() cobra.PositionalArgs { return bdArgs(cobra.NoArgs) }

// unknownSubcommand is the shared handler for a command group invoked with an
// uncataloged subcommand.
func unknownSubcommand(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return cmd.Help()
	}
	return bdcompat.UsageError(cmd.CommandPath(), "unknown_command",
		fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath()))
}
