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

// repoRoot and corpusRoot resolve from the package directory captured before
// any test changes the working directory.
func repoRoot() string { return filepath.Join(packageDir, "..", "..") }

func corpusRoot() string {
	return filepath.Join(repoRoot(), "test", "compat", "beads")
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
			// A scenario that needs an injected backend gets one for exactly
			// its own run; every other scenario keeps running against the
			// production seams.
			if offlineScenarioActive(scenario.Name) {
				restoreBackend := injectOfflineBackend(t)
				defer restoreBackend()
			}
			result := corpus.Runner{}.Run(context.Background(), scenario, corpusExecutor{}, corpus.RunOptions{
				CorpusRoot: root,
				Factory:    corpus.NewWorkspaceBuilder(repoRoot()),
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
	// A reserved test-only action moves the injected backend before the
	// command runs, and is stripped so no bd process ever observes it.
	invocation, action := takeBackendAction(invocation)
	if action != "" {
		if err := applyBackendAction(ctx, action, invocation.Dir); err != nil {
			return corpus.Capture{}, err
		}
	}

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

// injectOfflineBackend installs the disconnectable coordinator, the
// deterministic signer, and the evidence probe the offline scenario needs, and
// returns the undo so the injection cannot leak into another scenario.
func injectOfflineBackend(t *testing.T) func() {
	t.Helper()
	backend, err := newOfflineQueueBackend()
	if err != nil {
		t.Fatalf("build offline backend: %v", err)
	}
	previousBackend, previousDependencies := activeOfflineBackend, runtimeDependencies
	activeOfflineBackend = backend
	runtimeDependencies = backend.dependencies
	return func() {
		activeOfflineBackend, runtimeDependencies = previousBackend, previousDependencies
	}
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
