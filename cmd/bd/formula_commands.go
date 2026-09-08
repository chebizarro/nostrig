package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/formula"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/spf13/cobra"
)

// newCookCmd cooks a formula into a deterministic proto.
//
// It delegates to the same shared cook service as `manifest molecule cook`, so
// both commands produce identical proto digests for identical inputs while each
// keeps its own rendering.
func newCookCmd(options *globalOptions) *cobra.Command {
	var format, root, out, revision string
	var variables []string

	cmd := &cobra.Command{
		Use:   "cook <file|formula-coordinate>",
		Short: "Cook a local formula into a deterministic proto",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		source := strings.TrimSpace(positional[0])
		var loaded cliapp.LoadedFormula
		var err error

		if strings.HasPrefix(source, cliapp.PublishedFormulaPrefix) {
			// A published coordinate is resolved from the local index at an
			// exact revision, so the cooked digest stays reproducible.
			err = withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
				loaded, err = cliapp.LoadPublishedFormula(ctx, store, config.RepositoryAddr, source, revision, variables)
				return err
			})
			if err != nil {
				return err
			}
		} else {
			loaded, err = cliapp.LoadFormulaSource(cmd.Context(), cmd.InOrStdin(), cliapp.FormulaSourceRequest{
				Path: source, Format: format, Variables: variables, Root: root,
			})
			if err != nil {
				return bdcompat.WithCommand("cook", cliapp.Usage(cliapp.ReasonFormulaInvalid, err))
			}
		}

		proto, err := cliapp.Cook(cmd.Context(), loaded)
		if err != nil {
			return bdcompat.WithCommand("cook", err)
		}
		artifactPath, err := cliapp.WriteCookedProto(out, proto)
		if err != nil {
			return bdcompat.WithCommand("cook", err)
		}
		payload := map[string]any{
			"proto_digest": proto.ProtoDigest, "formula_id": proto.FormulaID,
			"formula_revision": proto.FormulaRevision, "artifact_path": artifactPath,
			"variables": len(proto.Variables), "steps": len(proto.Steps),
			"dependencies": len(proto.Dependencies),
		}
		return emit(cmd, options, "cook", payload, func(w io.Writer) error {
			_, err := fmt.Fprintf(w, "proto_digest\t%s\nformula_id\t%s\nformula_revision\t%s\nartifact_path\t%s\nsteps\t%d\n",
				proto.ProtoDigest, proto.FormulaID, proto.FormulaRevision, artifactPath, len(proto.Steps))
			return err
		})
	}
	flags := cmd.Flags()
	flags.StringVar(&format, "format", "", "Source format: yaml or json; required for stdin")
	flags.StringArrayVar(&variables, "var", nil, "Typed variable binding name=json-value (repeatable)")
	flags.StringVar(&root, "formula-root", "", "Root directory allowed for local component paths")
	flags.StringVar(&out, "out", "", "Write the proto atomically to this path; defaults to the workspace proto store")
	flags.StringVar(&revision, "revision", "", "Exact published formula revision")
	return cmd
}

func newMolCmd(options *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:           "mol",
		Short:         "Molecule operations",
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,
		RunE:          unknownSubcommand,
	}
	cmd.AddCommand(newMolPourCmd(options), newMolShowCmd(options))
	return cmd
}

// newMolPourCmd instantiates a molecule run from a proto.
func newMolPourCmd(options *globalOptions) *cobra.Command {
	var instanceKey, policy, policyEventID string
	var variables []string
	cmd := &cobra.Command{
		Use:   "pour <proto-file|proto-digest>",
		Short: "Instantiate a molecule run from a proto",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		config, err := options.resolveWorkspace(cmd)
		if err != nil {
			return err
		}
		if strings.TrimSpace(instanceKey) == "" {
			return bdcompat.UsageError("mol pour", "instance_key_required",
				fmt.Errorf("--instance-key is required and makes the pour idempotent"))
		}
		if strings.TrimSpace(policy) == "" || strings.TrimSpace(policyEventID) == "" {
			return bdcompat.UsageError("mol pour", "policy_required",
				fmt.Errorf("--policy and --policy-event-id are required"))
		}
		bindings, err := cliapp.ParseFormulaVariables(variables)
		if err != nil {
			return bdcompat.UsageError("mol pour", "variable_invalid", err)
		}
		// The proto is resolved and decoded here, not named: molecule/pour pours
		// the artifact itself, and the category it validates against is the
		// decoded proto's own. Sending the path or digest as `proto`, the
		// bindings as `variables`, and no category, mode, or evaluation time at
		// all meant every pour was refused (nostrig-03q).
		proto, err := cliapp.LoadCookedProto(positional[0])
		if err != nil {
			return bdcompat.WithCommand("mol pour", cliapp.Outcome(cliapp.ErrorConflict, "proto_invalid",
				"cook the formula first and pour the artifact bd cook wrote", err))
		}
		params := map[string]any{
			"repo_addr": config.RepositoryAddr, "proto": proto,
			// bindings is required even when empty: a pour with no final
			// bindings is a pour whose proto already carries all of them.
			"bindings":     bindings,
			"instance_key": strings.TrimSpace(instanceKey),
			"category":     string(proto.Category),
			// bd pours persistent work molecules. A wisp is a bounded temporary
			// instance whose TTL sweeps it away, which bd has no vocabulary for;
			// it stays on the native surface rather than being guessed at here.
			"mode": string(protocol.MoleculeModePersistent),
			// The instant the run is planned against, from the invocation clock.
			// Unix seconds, which is what the molecule parameter family is
			// stated in -- unlike the task rich-date family, which is RFC3339
			// (nostrig-cbm).
			"evaluation_time": options.runtime().Now().UTC().Unix(),
			"policy":          strings.TrimSpace(policy), "policy_event_id": strings.TrimSpace(policyEventID),
		}
		return submitMutation(cmd, options, "mol pour", "molecule-pour", params, cliapp.ResolvedRevision{})
	}
	flags := cmd.Flags()
	flags.StringVar(&instanceKey, "instance-key", "", "Idempotency key for the run")
	flags.StringVar(&policy, "policy", "", "Current repository policy coordinate")
	flags.StringVar(&policyEventID, "policy-event-id", "", "Current signed policy event ID")
	flags.StringArrayVar(&variables, "var", nil, "Typed variable binding name=json-value (repeatable)")
	return cmd
}

// newMolShowCmd reads one indexed molecule run offline.
func newMolShowCmd(options *globalOptions) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <run-id|instance-key>",
		Short: "Read an indexed molecule run",
		Args:  exactArgs(1),
	}
	cmd.RunE = func(cmd *cobra.Command, positional []string) error {
		return withStore(cmd, options, func(ctx context.Context, store indexstore.Store, config bdcompat.ResolvedConfig) error {
			result, err := options.runtime().MoleculeShow(ctx, store,
				config.RepositoryAddr, positional[0], options.allowIncomplete)
			if err != nil {
				return err
			}
			return emit(cmd, options, "mol show", result, func(w io.Writer) error {
				return writeMoleculeRunText(w, result)
			})
		})
	}
	return cmd
}

func writeMoleculeRunText(w io.Writer, result formula.PublishedRun) error {
	rows := [][2]string{
		{"run_id", result.Run.Run.RunID},
		{"instance_key", result.Run.Run.InstanceKey},
		{"lifecycle", string(result.Run.Run.Lifecycle)},
		{"plan_digest", result.Run.Run.PlanDigest},
		{"event_id", result.Run.EventID},
		{"generation_id", result.GenerationID},
		{"completeness", string(result.Completeness)},
	}
	for _, row := range rows {
		if row[1] == "" {
			continue
		}
		if _, err := fmt.Fprintf(w, "%s\t%s\n", row[0], cell(row[1])); err != nil {
			return err
		}
	}
	return nil
}
