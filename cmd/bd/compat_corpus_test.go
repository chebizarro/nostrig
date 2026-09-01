package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/bdcompat"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/testsupport/bdfixture"
	corpus "github.com/chebizarro/nostrig/test/compat/beads"
)

// This file is the in-process adapter between the workflow corpus and the real
// bd command tree.
//
// It lives in package main because that is the only place newRootCmd is
// reachable. It supplies execution and workspace construction only: scenario
// semantics, normalization, and comparison all belong to the corpus package, so
// the fast in-process seam and the real-process seam certify the same
// manifests.
//
// The adapter never reads or interprets .beads/issues.jsonl. A scenario that
// cares about that file asserts it is byte-identical afterwards.

var updateCorpus = flag.Bool("update", false, "author corpus goldens from the current behavior")

// corpusRoot resolves the corpus directory from the package directory captured
// before any test changes the working directory.
func corpusRoot() string {
	return filepath.Join(packageDir, "..", "..", "test", "compat", "beads")
}

// managedEnvPrefixes are the variable families that can change what bd does. A
// scenario declares everything it needs, so anything else in these families is
// removed for the whole corpus run: otherwise a developer's shell would decide
// whether the corpus passes.
var managedEnvPrefixes = []string{"MANIFEST_", "NOSTRIG_", "NOSTR_", "BD_"}

// TestBDCompatibilityCorpus runs every hermetic scenario through the real
// command tree.
func TestBDCompatibilityCorpus(t *testing.T) {
	root := corpusRoot()
	scenarios, err := corpus.LoadCorpus(root)
	if err != nil {
		t.Fatalf("load corpus: %v", err)
	}
	if len(scenarios) == 0 {
		t.Fatal("the corpus is empty")
	}
	if *updateCorpus {
		if err := corpus.EnsureUpdateAllowed(os.Getenv); err != nil {
			t.Fatal(err)
		}
	}

	restoreEnvironment := isolateEnvironment(t)
	defer restoreEnvironment()
	restoreClock := freezeMutationClock(t)
	defer restoreClock()

	for _, scenario := range scenarios {
		if scenario.Tier != corpus.TierHermetic {
			// The process and live tiers are executed by their own adapters.
			t.Logf("skipping %s: tier %s is not run in process", scenario.Name, scenario.Tier)
			continue
		}
		t.Run(scenario.Name, func(t *testing.T) {
			result := corpus.Runner{}.Run(context.Background(), scenario, corpusExecutor{}, corpus.RunOptions{
				CorpusRoot: root,
				Factory:    &corpusWorkspaceFactory{t: t},
				Update:     *updateCorpus,
			})
			if !result.Failed() {
				return
			}
			dir := failureArtifactDir()
			if err := corpus.WriteFailureArtifacts(dir, result); err != nil {
				t.Errorf("write failure artifacts: %v", err)
			}
			t.Fatalf("%s\nartifacts: %s", result.FailureSummary(), filepath.Join(dir, scenario.Name))
		})
	}

	if *updateCorpus {
		// A golden nothing references is residue from a deleted step, and it
		// would make the corpus look broader than it is.
		orphans, err := corpus.OrphanedGoldens(root, scenarios)
		if err != nil {
			t.Fatalf("scan goldens: %v", err)
		}
		if len(orphans) != 0 {
			t.Fatalf("these goldens are referenced by no scenario; delete them: %v", orphans)
		}
	}
}

// corpusExecutor runs one step through a freshly built command tree.
type corpusExecutor struct{}

func (corpusExecutor) Execute(ctx context.Context, invocation corpus.Invocation) (corpus.Capture, error) {
	restoreEnv, err := applyEnvironment(invocation.Env, invocation.Unset)
	if err != nil {
		return corpus.Capture{}, err
	}
	defer restoreEnv()

	restoreDir, err := enterDirectory(invocation.Dir)
	if err != nil {
		return corpus.Capture{}, err
	}
	defer restoreDir()

	// A new root per step: Cobra flag values and the invocation-scoped runtime
	// are per-process state in production, so reusing one tree across steps
	// would let a later step inherit an earlier step's flags.
	root, options := newRootCmd()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetIn(bytes.NewReader(invocation.Stdin))
	root.SetArgs(invocation.Argv)

	runErr := root.ExecuteContext(ctx)
	if runErr != nil {
		// Exactly what main.go does: diagnostics to stderr, stdout untouched.
		if renderErr := bdcompat.RenderError(&stderr, options.json, root.CommandPath(), runErr); renderErr != nil {
			return corpus.Capture{}, fmt.Errorf("render error: %w", renderErr)
		}
	}
	return corpus.Capture{
		Argv:     invocation.Argv,
		Cwd:      invocation.Dir,
		Stdin:    invocation.Stdin,
		Stdout:   stdout.Bytes(),
		Stderr:   stderr.Bytes(),
		ExitCode: bdcompat.ExitCode(runErr),
	}, nil
}

// corpusWorkspaceFactory builds the backend profile a scenario declares.
type corpusWorkspaceFactory struct{ t *testing.T }

type corpusWorkspace struct {
	root string
	env  map[string]string
}

func (w corpusWorkspace) Root() string           { return w.root }
func (w corpusWorkspace) Env() map[string]string { return w.env }
func (w corpusWorkspace) Close() error           { return nil }

func (f *corpusWorkspaceFactory) Create(ctx context.Context, scenario corpus.Scenario) (corpus.Workspace, error) {
	// The canonical path matters: on macOS a temporary directory is reached
	// through a symlink, and a command that prints its own working directory
	// prints the resolved form. Normalizing the workspace path out of a golden
	// requires the two to be the same string.
	root, err := filepath.EvalSymlinks(f.t.TempDir())
	if err != nil {
		return nil, err
	}
	// Every workspace carries a nested directory so a scenario can certify
	// upward discovery without the factory having to know which one does.
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o755); err != nil {
		return nil, err
	}
	env := map[string]string{}

	switch scenario.Backend.Profile {
	case corpus.ProfileCompleteIndex:
		if err := seedCorpusIndex(ctx, root, env, true); err != nil {
			return nil, err
		}
	case corpus.ProfileIncompleteIndex:
		if err := seedCorpusIndex(ctx, root, env, false); err != nil {
			return nil, err
		}
	case corpus.ProfileFormulaLocal:
		if err := seedCorpusIndex(ctx, root, env, true); err != nil {
			return nil, err
		}
		if err := copyFormulaSources(filepath.Join(root, "formula")); err != nil {
			return nil, err
		}
	case corpus.ProfileEmptyWorkspace:
		// Nothing: the absence of configuration is the fixture.
	case corpus.ProfileCorruptManifest:
		if err := writeCorruptWorkspace(root); err != nil {
			return nil, err
		}
	case corpus.ProfileBeadsHintOnly:
		if err := writeBeadsSentinel(root); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("backend profile %q has no in-process adapter", scenario.Backend.Profile)
	}
	return corpusWorkspace{root: root, env: env}, nil
}

// seedCorpusIndex builds the shared deterministic index plus the strict
// dependency policy the graph and hygiene surface requires.
func seedCorpusIndex(ctx context.Context, root string, env map[string]string, complete bool) error {
	fixture, err := bdfixture.Seed(ctx, filepath.Join(root, "index.db"), corpusSeedSpec(complete))
	if err != nil {
		return fmt.Errorf("seed index: %w", err)
	}
	// A refused operation would leave the scenario reading evidence it thinks
	// it seeded, so the corpus requires every operation to have landed.
	if err := fixture.RejectionError(); err != nil {
		return err
	}
	for name, value := range fixture.Env {
		env[name] = value
	}
	policy := filepath.Join(root, "dependency-policy.json")
	if err := os.WriteFile(policy, []byte(corpusDependencyPolicy(fixture.Repository)), 0o600); err != nil {
		return err
	}
	env["MANIFEST_DEPENDENCY_POLICY"] = policy
	return nil
}

// corpusSeedSpec extends the shared fixture with the graph and annotation
// evidence the workflow scenarios read. The additions are declared here rather
// than in the shared spec so the cmd/bd unit fixtures stay exactly as they are.
func corpusSeedSpec(complete bool) bdfixture.SeedSpec {
	spec := bdfixture.SharedSeedSpec(complete)
	// Display-alias certification needs coordination authority. Without it that
	// operation is refused and everything chained after it is parked on a
	// missing parent, so the workflow corpus would silently read an empty graph.
	spec.Capabilities = []materializer.AuthorityCapability{
		materializer.CapabilityMutation, materializer.CapabilityCoordination,
	}
	spec.Dependencies = []bdfixture.DependencySeed{
		{EdgeID: "edge-alpha-beta", Source: "task-alpha", Target: "task-beta", Type: "blocks", CreatedAt: 500},
		{EdgeID: "edge-delta-alpha", Source: "task-delta", Target: "task-alpha", Type: "blocks", CreatedAt: 510},
	}
	spec.Comments = []bdfixture.CommentSeed{
		{TaskID: "task-alpha", Body: "review requested", CreatedAt: 600},
		{TaskID: "task-alpha", Body: "checkpoint reached", CreatedAt: 610},
	}
	return spec
}

func corpusDependencyPolicy(repository string) string {
	return `{
	"schema":"manifest.dependency-policy.v1",
	"repository":"` + repository + `",
	"relations":[{"relation":"blocks","acyclic":true,"affects_readiness":true,"missing_target_behavior":"blocking","allowed_gate_modes":["none"]}],
	"ready_status_categories":["backlog","started","triage","unstarted"],
	"canceled_target_satisfies":false,
	"require_review_gate":false,
	"require_quality_gate":false,
	"require_claim_resolver":false
}`
}

// copyFormulaSources copies the shared formula testdata so `cook` has local
// inputs. The corpus does not author its own formula language fixtures.
func copyFormulaSources(destination string) error {
	sources, err := filepath.Glob(filepath.Join(packageDir, "..", "..",
		"internal", "formula", "testdata", "equivalent", "*.yaml"))
	if err != nil {
		return err
	}
	if len(sources) == 0 {
		return fmt.Errorf("formula testdata is unavailable")
	}
	if err := os.MkdirAll(destination, 0o755); err != nil {
		return err
	}
	for _, source := range sources {
		body, err := os.ReadFile(source)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(destination, filepath.Base(source)), body, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// writeCorruptWorkspace poisons the workspace marker. A command that must not
// read configuration has to fail with its own diagnostic here, not with a
// configuration error.
func writeCorruptWorkspace(root string) error {
	directory := filepath.Join(root, ".manifest")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(directory, "workspace.json"),
		[]byte("{not json at all"), 0o600); err != nil {
		return err
	}
	return writeBeadsSentinel(root)
}

// writeBeadsSentinel writes the Beads projection sentinel. It is a location
// hint only: no bd command may read it as task authority or modify it.
func writeBeadsSentinel(root string) error {
	directory := filepath.Join(root, ".beads")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "issues.jsonl"),
		[]byte(`{"id":"bd-sentinel","title":"never imported"}`+"\n"), 0o600)
}

// isolateEnvironment removes every ambient variable that could change what bd
// does and restores the process environment afterwards.
func isolateEnvironment(t *testing.T) func() {
	t.Helper()
	saved := map[string]string{}
	for _, entry := range os.Environ() {
		name, value, found := strings.Cut(entry, "=")
		if !found || !isManagedEnv(name) {
			continue
		}
		saved[name] = value
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
	return func() {
		for name, value := range saved {
			_ = os.Setenv(name, value)
		}
	}
}

func isManagedEnv(name string) bool {
	for _, prefix := range managedEnvPrefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// applyEnvironment applies one step's declared delta and returns the undo, so
// a step can never leak configuration into the next one.
func applyEnvironment(set map[string]string, unset []string) (func(), error) {
	previous := map[string]*string{}
	remember := func(name string) {
		if _, seen := previous[name]; seen {
			return
		}
		if value, ok := os.LookupEnv(name); ok {
			previous[name] = &value
			return
		}
		previous[name] = nil
	}
	for name, value := range set {
		remember(name)
		if err := os.Setenv(name, value); err != nil {
			return nil, err
		}
	}
	for _, name := range unset {
		remember(name)
		if err := os.Unsetenv(name); err != nil {
			return nil, err
		}
	}
	return func() {
		for name, value := range previous {
			if value == nil {
				_ = os.Unsetenv(name)
				continue
			}
			_ = os.Setenv(name, *value)
		}
	}, nil
}

func enterDirectory(dir string) (func(), error) {
	previous, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if err := os.Chdir(dir); err != nil {
		return nil, err
	}
	return func() { _ = os.Chdir(previous) }, nil
}

// freezeMutationClock pins the instant a ContextVM request embeds, so a dry-run
// request is a pure function of its arguments.
func freezeMutationClock(t *testing.T) func() {
	t.Helper()
	previous := mutationClock
	mutationClock = fixedClock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	return func() { mutationClock = previous }
}

// failureArtifactDir resolves where failure artifacts go. A relative default is
// anchored at the repository root rather than the package directory, so a
// failing run does not leave a build directory inside cmd/bd.
func failureArtifactDir() string {
	dir := corpus.ArtifactDir(os.Getenv)
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(packageDir, "..", "..", dir)
}
