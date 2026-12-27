package beads

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/chebizarro/nostrig/internal/testsupport/bdfixture"
)

// WorkspaceBuilder builds the backend profile a scenario declares.
//
// It lives here rather than beside either adapter because both execution tiers
// must run the same scenario against the same evidence: if the in-process tier
// and the real-process tier built their own workspaces, a difference between
// them would look like a process-boundary finding when it was really a fixture
// difference.
type WorkspaceBuilder struct {
	// RepoRoot is the repository root. Shared testdata, such as the formula
	// sources, is resolved from it.
	RepoRoot string
}

// NewWorkspaceBuilder returns a builder rooted at the repository.
func NewWorkspaceBuilder(repoRoot string) *WorkspaceBuilder {
	return &WorkspaceBuilder{RepoRoot: repoRoot}
}

type fileWorkspace struct {
	root string
	env  map[string]string
}

func (w *fileWorkspace) Root() string           { return w.root }
func (w *fileWorkspace) Env() map[string]string { return w.env }
func (w *fileWorkspace) Close() error           { return os.RemoveAll(w.root) }

// Create builds one disposable workspace for the scenario.
func (b *WorkspaceBuilder) Create(ctx context.Context, scenario Scenario) (Workspace, error) {
	created, err := os.MkdirTemp("", "bd-compat-"+scenario.Name+"-")
	if err != nil {
		return nil, err
	}
	// The canonical path matters: on macOS a temporary directory is reached
	// through a symlink, and a command that prints its own working directory
	// prints the resolved form. Normalizing the workspace path out of a golden
	// requires the two to be the same string.
	root, err := filepath.EvalSymlinks(created)
	if err != nil {
		_ = os.RemoveAll(created)
		return nil, err
	}
	workspace := &fileWorkspace{root: root, env: map[string]string{}}

	// Keep production discovery inside the fixture even when TMPDIR sits
	// below a developer's workspace or Beads marker.
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		_ = workspace.Close()
		return nil, err
	}

	// Every workspace carries a nested directory so a scenario can certify
	// upward discovery without the builder having to know which one does.
	if err := os.MkdirAll(filepath.Join(root, "nested"), 0o755); err != nil {
		_ = workspace.Close()
		return nil, err
	}
	if err := b.build(ctx, scenario, workspace); err != nil {
		_ = workspace.Close()
		return nil, err
	}
	return workspace, nil
}

func (b *WorkspaceBuilder) build(ctx context.Context, scenario Scenario, workspace *fileWorkspace) error {
	switch scenario.Backend.Profile {
	case ProfileCompleteIndex:
		return b.seedIndex(ctx, workspace, true)
	case ProfileIncompleteIndex:
		return b.seedIndex(ctx, workspace, false)
	case ProfileFormulaLocal:
		if err := b.seedIndex(ctx, workspace, true); err != nil {
			return err
		}
		return b.copyFormulaSources(filepath.Join(workspace.root, "formula"))
	case ProfileEmptyWorkspace:
		// Nothing: the absence of configuration is the fixture.
		return nil
	case ProfileCorruptManifest:
		if err := writeCorruptWorkspace(workspace.root); err != nil {
			return err
		}
		return WriteBeadsSentinel(workspace.root)
	case ProfileBeadsHintOnly:
		return WriteBeadsSentinel(workspace.root)
	default:
		return fmt.Errorf("backend profile %q has no builder", scenario.Backend.Profile)
	}
}

// seedIndex builds the shared deterministic index plus the strict dependency
// policy the graph and hygiene surface requires.
func (b *WorkspaceBuilder) seedIndex(ctx context.Context, workspace *fileWorkspace, complete bool) error {
	fixture, err := bdfixture.Seed(ctx, filepath.Join(workspace.root, "index.db"), CorpusSeedSpec(complete))
	if err != nil {
		return fmt.Errorf("seed index: %w", err)
	}
	// A refused operation would leave the scenario reading evidence it thinks
	// it seeded, so the corpus requires every operation to have landed.
	if err := fixture.RejectionError(); err != nil {
		return err
	}
	for name, value := range fixture.Env {
		workspace.env[name] = value
	}
	policy := filepath.Join(workspace.root, "dependency-policy.json")
	if err := os.WriteFile(policy, []byte(dependencyPolicy(fixture.Repository)), 0o600); err != nil {
		return err
	}
	workspace.env["MANIFEST_DEPENDENCY_POLICY"] = policy
	return nil
}

// CorpusSeedSpec extends the shared fixture with the graph and annotation
// evidence the workflow scenarios read. The additions live here rather than in
// the shared spec so the cmd/bd unit fixtures stay exactly as they are.
func CorpusSeedSpec(complete bool) bdfixture.SeedSpec {
	spec := bdfixture.SharedSeedSpec(complete)
	// Coordination authority (for display-alias certification) now comes from
	// the shared spec, so the corpus and the cmd/bd unit fixtures certify the
	// same index instead of diverging on that one operation.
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

func dependencyPolicy(repository string) string {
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
func (b *WorkspaceBuilder) copyFormulaSources(destination string) error {
	pattern := filepath.Join(b.RepoRoot, "internal", "formula", "testdata", "equivalent", "*.yaml")
	sources, err := filepath.Glob(pattern)
	if err != nil {
		return err
	}
	if len(sources) == 0 {
		return fmt.Errorf("formula testdata is unavailable at %s", pattern)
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
	return os.WriteFile(filepath.Join(directory, "workspace.json"), []byte("{not json at all"), 0o600)
}

// WriteBeadsSentinel writes the Beads projection sentinel. It is a location
// hint only: no bd command may read it as task authority or modify it.
func WriteBeadsSentinel(root string) error {
	directory := filepath.Join(root, ".beads")
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(directory, "issues.jsonl"),
		[]byte(`{"id":"bd-sentinel","title":"never imported"}`+"\n"), 0o600)
}
