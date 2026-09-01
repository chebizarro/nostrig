package main

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/cliapp"
	"github.com/chebizarro/nostrig/internal/envutil"
	"github.com/spf13/cobra"
)

// globalOptions are the compatibility flags shared by every bd command. They
// intentionally exclude any private key, bunker secret, or client-secret flag:
// signing identity comes from the existing Manifest signer reference mechanism.
type globalOptions struct {
	json            bool
	repoAddr        string
	indexDB         string
	relays          []string
	recipient       string
	timeout         time.Duration
	allowIncomplete bool

	// dependencyPolicy is the strict graph policy path used by readiness,
	// tree, cycle, stats, and doctor checks.
	dependencyPolicy string

	// Mutation controls. revision asserts the revision the caller believes it
	// is editing; dryRun and noWait mirror the native mutation options.
	revision string
	dryRun   bool
	noWait   bool

	// queue holds an eligible mutation in the workspace's durable client queue
	// instead of publishing it. bd adds no queue-management commands: the
	// returned queue ID is managed through manifest queue pending|status|
	// flush|rebase, so the compatibility surface never grows a second
	// vocabulary for the same state.
	queue bool

	// config caches the resolved workspace for the invocation. It stays nil
	// for stubs, which must never read configuration.
	config *bdcompat.ResolvedConfig

	// shared is the invocation-scoped shared application runtime. Every bd
	// command reads through it, so no command can construct its own services.
	shared *cliapp.Runtime
}

// mutationClock overrides the shared runtime's clock. It is nil in production
// and set only by tests that need deterministic request fixtures, because a
// ContextVM request embeds the time it was built.
var mutationClock cliapp.Clock

// runtimeDependencies customizes the invocation-scoped runtime.
//
// It is nil in production. The hermetic corpus adapter sets it so an offline
// scenario can run against a deterministic signer and a controllable backend
// without a secret-bearing environment variable in a committed manifest.
var runtimeDependencies func(cliapp.Dependencies) cliapp.Dependencies

// runtime returns the invocation-scoped shared runtime, creating it on first
// use so tests can inject dependencies before any command runs.
func (o *globalOptions) runtime() *cliapp.Runtime {
	if o.shared == nil {
		dependencies := cliapp.Dependencies{Clock: mutationClock}
		if runtimeDependencies != nil {
			dependencies = runtimeDependencies(dependencies)
		}
		o.shared = cliapp.NewRuntime(dependencies)
	}
	return o.shared
}

const defaultTimeout = 30 * time.Second

// newRootCmd builds the bd command tree from the frozen catalog and returns the
// shared global options so the process entrypoint can render errors in the
// requested mode.
func newRootCmd() (*cobra.Command, *globalOptions) {
	options := &globalOptions{}
	catalog := bdcompat.Catalog()

	root := &cobra.Command{
		Use:   "bd",
		Short: "Beads-compatible shell over Manifest",
		Long: "bd runs inventoried Beads workflows against Manifest infrastructure.\n\n" +
			"It shares every application service with the native manifest command; it is a\n" +
			"translation and rendering shell, not a second implementation. Commands without a\n" +
			"landed Manifest backend fail deterministically and name a native alternative\n" +
			"rather than simulating Beads behavior locally.",
		SilenceUsage:      true,
		SilenceErrors:     true,
		Args:              cobra.ArbitraryArgs,
		PersistentPreRunE: workspaceGate(catalog, options),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cmd.Help()
			}
			// An uncataloged command is a usage error, never a silent no-op.
			return bdcompat.UsageError(cmd.CommandPath(), "unknown_command",
				fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath()))
		},
	}

	// The generated completion command is not part of the bd surface and would
	// make the compatibility help contract depend on Cobra's defaults.
	root.CompletionOptions.DisableDefaultCmd = true

	flags := root.PersistentFlags()
	flags.BoolVar(&options.json, "json", false, "Emit one manifest.bd.command.v1 object on stdout")
	flags.StringVar(&options.repoAddr, "repo-addr", "", "Manifest repository address (overrides MANIFEST_REPO_ADDR)")
	flags.StringVar(&options.repoAddr, "repo", "", "Alias for --repo-addr")
	flags.StringVar(&options.indexDB, "index-db", "", "Path to the local task index (overrides MANIFEST_INDEX_DB)")
	flags.StringArrayVar(&options.relays, "relay", nil, "Relay URL; repeat to supply a set")
	flags.StringVar(&options.recipient, "recipient", "", "Coordinator public key for signed mutations")
	flags.DurationVar(&options.timeout, "timeout", defaultTimeout, "Per-invocation timeout")
	flags.BoolVar(&options.allowIncomplete, "allow-incomplete", false,
		"Emit qualified output when evidence is incomplete and exit 7 instead of failing early")
	flags.StringVar(&options.dependencyPolicy, "dependency-policy",
		envutil.Get("MANIFEST_DEPENDENCY_POLICY"),
		"Strict dependency policy path; defaults to MANIFEST_DEPENDENCY_POLICY")
	flags.StringVar(&options.revision, "revision", "",
		"Assert the task revision being edited; a mismatch fails locally as a conflict")
	flags.BoolVar(&options.dryRun, "dry-run", false,
		"Build and print the signed request without publishing it")
	flags.BoolVar(&options.noWait, "no-wait", false,
		"Publish without waiting for the acknowledgement; the outcome is reported as ambiguous")
	flags.BoolVar(&options.queue, "queue", false,
		"Sign and durably queue an eligible mutation locally; inspect and flush it with manifest queue")

	registerReadCommands(root, options)
	registerMutationCommands(root, options)
	registerCompositionCommands(root, options)
	registerStubCommands(root, catalog)
	return root, options
}

// registerReadCommands registers the landed read surface.
//
// Registration is asserted against the catalog by a contract test, so a command
// can never be served by a path the disposition matrix does not describe.
func registerReadCommands(root *cobra.Command, options *globalOptions) {
	root.AddCommand(
		newShowCmd(options), newListCmd(options), newCountCmd(options), newSearchCmd(options),
		newReadyCmd(options), newDepCmd(options),
		newHistoryCmd(options), newDiffCmd(options), newDuplicatesCmd(options), newFindDuplicatesCmd(options),
		newStaleCmd(options), newOrphansCmd(options), newLintCmd(options),
		newDoctorCmd(options), newStatsCmd(options), newPreflightCmd(options),
	)
}

// registerMutationCommands registers the landed mutation surface. Every one of
// these resolves through the unified taskfabric method registry.
func registerMutationCommands(root *cobra.Command, options *globalOptions) {
	root.AddCommand(
		newCreateCmd(options), newUpdateCmd(options), newClaimCmd(options), newCloseCmd(options),
		newSupersedeCmd(options),
		newCommentCmd(options), newNoteCmd(options),
		newRememberCmd(options), newMemoriesCmd(options), newRecallCmd(options),
		newForgetCmd(options), newPrimeCmd(options),
	)
	root.AddCommand(newLifecycleCommands(options)...)
}

// registerCompositionCommands registers the formula, molecule, interchange, and
// workspace-guidance surface.
func registerCompositionCommands(root *cobra.Command, options *globalOptions) {
	root.AddCommand(
		newCookCmd(options), newMolCmd(options),
		newExportCmd(options), newImportCmd(options),
		newSetupCmd(options), newOnboardCmd(options),
	)
}

// registerStubCommands adds every cataloged stub so a recognized bd command
// fails with a documented diagnostic instead of an unknown-command usage error.
// Commands with landed backends are registered by later work items; the catalog
// is the single source of truth for both.
func registerStubCommands(root *cobra.Command, catalog *bdcompat.CommandCatalog) {
	groups := make(map[string]*cobra.Command)
	specs := catalog.Stubs()
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name() < specs[j].Name() })

	for _, spec := range specs {
		parent := root
		if len(spec.Path) > 1 {
			parent = stubGroup(root, groups, spec.Path[0])
		}
		parent.AddCommand(newStubCommand(spec))
	}
}

func stubGroup(root *cobra.Command, groups map[string]*cobra.Command, name string) *cobra.Command {
	if existing, ok := groups[name]; ok {
		return existing
	}
	// A served group such as `mol` is already registered by the composition
	// surface; its stub subcommands must join it rather than creating a second
	// command with the same name.
	for _, command := range root.Commands() {
		if command.Name() == name {
			groups[name] = command
			return command
		}
	}
	group := &cobra.Command{
		Use:           name,
		Short:         fmt.Sprintf("%s subcommands", name),
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cmd.Help()
			}
			return bdcompat.UsageError(cmd.CommandPath(), "unknown_command",
				fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath()))
		},
	}
	groups[name] = group
	root.AddCommand(group)
	return group
}

// commandPathOf renders a cobra path such as "bd dep add" as the catalog key
// "dep add".
func commandPathOf(cmd *cobra.Command) string {
	return strings.TrimSpace(strings.TrimPrefix(cmd.CommandPath(), cmd.Root().Name()))
}

// commandPathFields splits the catalog key into lookup tokens.
func commandPathFields(cmd *cobra.Command) []string {
	return strings.Fields(commandPathOf(cmd))
}
