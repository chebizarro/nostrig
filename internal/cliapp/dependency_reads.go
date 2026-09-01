package cliapp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
)

// FixedPolicy is a PolicyProvider bound to one already-decoded policy. Both
// binaries use it so a single invocation can never resolve two policies.
type FixedPolicy struct{ Policy dependency.Policy }

func (p FixedPolicy) ResolveDependencyPolicy(context.Context, string) (dependency.Policy, error) {
	return p.Policy, nil
}

// FixedSnapshot is a SnapshotSource bound to one already-loaded graph, so an
// engine can never silently load a second generation mid-command.
type FixedSnapshot struct{ Snapshot dependency.GraphSnapshot }

func (s FixedSnapshot) Load(context.Context, string) (dependency.GraphSnapshot, error) {
	return s.Snapshot, nil
}

// FailedGraphSource turns a policy configuration failure into a graph load
// failure, so an unconfigured probe surfaces as an explicit finding instead of
// being mistaken for a healthy empty graph.
type FailedGraphSource struct{ Err error }

func (f FailedGraphSource) Load(context.Context, string) (dependency.GraphSnapshot, error) {
	return dependency.GraphSnapshot{}, f.Err
}

// LoadDependencyPolicy reads, decodes, and repository-binds a strict dependency
// policy. The repository check is what stops one repository's graph rules from
// being applied to another's tasks.
func LoadDependencyPolicy(path, repository string) (dependency.Policy, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return dependency.Policy{}, Incomplete("dependency_policy_required",
			"set --dependency-policy or MANIFEST_DEPENDENCY_POLICY",
			fmt.Errorf("--dependency-policy or MANIFEST_DEPENDENCY_POLICY is required for index-backed readiness"))
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return dependency.Policy{}, Incomplete("dependency_policy_unreadable", "",
			fmt.Errorf("read dependency policy: %w", err))
	}
	policy, err := dependency.DecodePolicy(body)
	if err != nil {
		return dependency.Policy{}, Incomplete("dependency_policy_invalid", "",
			fmt.Errorf("load dependency policy: %w", err))
	}
	if policy.Repository != repository {
		return dependency.Policy{}, Incomplete("dependency_policy_repository_mismatch", "",
			fmt.Errorf("dependency policy repository %q does not match %q", policy.Repository, repository))
	}
	return policy, nil
}

// GraphRequest loads exactly one generation-consistent dependency graph.
type GraphRequest struct {
	Repository string
	Policy     dependency.Policy
}

// LoadGraph loads one snapshot bound to the supplied policy.
func (r *Runtime) LoadGraph(ctx context.Context, store indexstore.Store, request GraphRequest) (dependency.GraphSnapshot, error) {
	repository := strings.TrimSpace(request.Repository)
	if repository == "" {
		return dependency.GraphSnapshot{}, Usage("repository_required", fmt.Errorf("repository is required to load a dependency graph"))
	}
	source := dependency.NewIndexStoreSource(store, FixedPolicy{Policy: request.Policy})
	snapshot, err := source.Load(ctx, repository)
	if err != nil {
		return dependency.GraphSnapshot{}, Incomplete("graph_unavailable", "",
			fmt.Errorf("load readiness graph: %w", err))
	}
	return snapshot, nil
}

// ReadinessRequest evaluates readiness against a graph the caller already holds.
type ReadinessRequest struct {
	Repository  string
	Policy      dependency.Policy
	Snapshot    dependency.GraphSnapshot
	EvaluatedAt time.Time
	TaskIDs     []string
}

// EvaluateReadiness runs the shared readiness engine over exactly the supplied
// snapshot, so the ready set and its proof always describe the same graph.
func (r *Runtime) EvaluateReadiness(ctx context.Context, request ReadinessRequest) (dependency.ReadinessResult, error) {
	engine := dependency.Engine{
		Source:   FixedSnapshot{Snapshot: request.Snapshot},
		Policies: FixedPolicy{Policy: request.Policy},
	}
	result, err := engine.Evaluate(ctx, dependency.ReadinessRequest{
		Repository: strings.TrimSpace(request.Repository), At: request.EvaluatedAt, TaskIDs: request.TaskIDs,
	})
	if err != nil {
		if ctx.Err() != nil {
			return dependency.ReadinessResult{}, err
		}
		return dependency.ReadinessResult{}, Incomplete("readiness_unavailable", "",
			fmt.Errorf("evaluate readiness: %w", err))
	}
	return result, nil
}

// InspectTree is a thin pass-through so both binaries traverse dependencies
// through exactly one deterministic inspector.
func (r *Runtime) InspectTree(snapshot dependency.GraphSnapshot, policy dependency.Policy, request dependency.TreeRequest) (dependency.TreeReport, error) {
	report, err := dependency.InspectTree(snapshot, policy, request)
	if err != nil {
		if errors.Is(err, dependency.ErrTaskNotInSnapshot) {
			return dependency.TreeReport{}, NotFound("task_not_found", err)
		}
		return dependency.TreeReport{}, Usage("tree_request_invalid", err)
	}
	return report, nil
}

// FindCycles reuses the validator's cycle semantics rather than reimplementing
// traversal, so `dep cycles` can never disagree with hygiene or with mutation
// validation about what a cycle is.
func (r *Runtime) FindCycles(snapshot dependency.GraphSnapshot, policy dependency.Policy) dependency.CycleReport {
	return dependency.FindCycles(snapshot, policy)
}

// QualifyGraph applies the shared completeness rule to a graph snapshot.
func QualifyGraph(snapshot dependency.GraphSnapshot, allowIncomplete bool) error {
	if snapshot.Completeness == indexstore.CompletenessComplete || allowIncomplete {
		return nil
	}
	return Incomplete("graph_incomplete",
		"rerun with --allow-incomplete for explicitly qualified output, or sync the index",
		fmt.Errorf("%w: dependency graph is not complete (%s)", indexstore.ErrHistoryIncomplete, snapshot.CompletenessReason))
}
