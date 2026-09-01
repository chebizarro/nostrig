package main

import (
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/spf13/cobra"
)

// newStubCommand builds the deterministic handler for a cataloged command with
// no landed Manifest backend.
//
// A stub never writes stdout, never contacts a relay, and never inspects the
// workspace. It fails with the catalog's documented diagnostic, points at a
// native alternative, and exits with the distinct not-implemented code so
// callers can tell "Manifest cannot do this yet" apart from "this failed".
func newStubCommand(spec bdcompat.CommandSpec) *cobra.Command {
	leaf := spec.Path[len(spec.Path)-1]
	return &cobra.Command{
		Use:           leaf,
		Short:         spec.Summary,
		Long:          stubLongHelp(spec),
		SilenceUsage:  true,
		SilenceErrors: true,
		// Arbitrary arguments are accepted so the failure is always the
		// documented not-implemented diagnostic rather than an argument-count
		// error that hides why the command is unavailable.
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return bdcompat.NotImplementedError(spec)
		},
	}
}

func stubLongHelp(spec bdcompat.CommandSpec) string {
	var builder strings.Builder
	builder.WriteString(spec.Summary)
	builder.WriteString("\n\n")
	builder.WriteString(spec.StubDiagnostic)
	builder.WriteString(".\n\n")
	fmt.Fprintf(&builder, "Remediation: %s.\n", spec.StubRemediation)
	if spec.NativeAlternative != "" {
		fmt.Fprintf(&builder, "Native alternative: %s.\n", spec.NativeAlternative)
	}
	return builder.String()
}
