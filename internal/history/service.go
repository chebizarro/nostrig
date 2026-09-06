package history

import (
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"github.com/chebizarro/nostrig/internal/abusebudget"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type Service struct {
	Store indexstore.Store
	// Budget refuses a whole-corpus relay comparison that exceeds the
	// repository's signed ceiling. A nil budget enforces nothing, which is the
	// same thing an unpublished ceiling means.
	Budget BudgetGuard
}

// BudgetGuard is the narrow seam this package uses to consult the repository's
// signed abuse budget. It is an interface so history does not depend on the
// enforcement package's construction, and so a test can refuse deterministically.
type BudgetGuard interface {
	Check(ctx context.Context, repository string, operation protocol.AbuseBudgetOperation) (abusebudget.Decision, error)
}

type loadedTask struct {
	key        indexstore.TaskKey
	generation string
	active     indexstore.TaskRecord
	nodes      []*auditNode
	exact      bool
}

func (s Service) load(ctx context.Context, key indexstore.TaskKey) (loadedTask, error) {
	if s.Store == nil {
		return loadedTask{}, fmt.Errorf("history store is nil")
	}
	if strings.TrimSpace(key.Repository) == "" || strings.TrimSpace(key.TaskID) == "" {
		return loadedTask{}, fmt.Errorf("%w: repository and task ID are required", indexstore.ErrRevisionNotFound)
	}
	var generation string
	var active indexstore.TaskRecord
	var inputs []indexstore.TaskAuditInput
	var generationFound, taskFound bool
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		generation, generationFound, err = tx.ActiveGeneration(ctx, key.Repository)
		if err != nil || !generationFound {
			return err
		}
		active, taskFound, err = tx.Task(ctx, key, generation)
		if err != nil || !taskFound {
			return err
		}
		inputs, err = tx.ListTaskAuditInputs(ctx, key, generation)
		return err
	})
	if err != nil {
		return loadedTask{}, err
	}
	if !generationFound {
		return loadedTask{}, fmt.Errorf("%w: repository %s has no active generation", indexstore.ErrRevisionUnavailable, key.Repository)
	}
	if !taskFound {
		return loadedTask{}, fmt.Errorf("%w: task %s", indexstore.ErrRevisionNotFound, key.TaskID)
	}
	nodes, err := prepareAudit(key, inputs)
	if err != nil {
		return loadedTask{}, err
	}
	exact := !active.MissingSeedProvenance && active.MaterializerCompleteness != indexstore.CompletenessBoundedIncomplete
	return loadedTask{key: key, generation: generation, active: active, nodes: nodes, exact: exact}, nil
}

func (s Service) ResolveRevision(ctx context.Context, key indexstore.TaskKey, selector RevisionSelector) (TaskRevision, error) {
	loaded, err := s.load(ctx, key)
	if err != nil {
		return TaskRevision{}, err
	}
	if !loaded.exact {
		return TaskRevision{}, incompleteError(loaded.active)
	}
	return resolveLoaded(ctx, loaded, selector)
}

func (s Service) Diff(ctx context.Context, key indexstore.TaskKey, request DiffRequest) (TaskDiff, error) {
	loaded, err := s.load(ctx, key)
	if err != nil {
		return TaskDiff{}, err
	}
	if !loaded.exact {
		return TaskDiff{}, incompleteError(loaded.active)
	}
	from, err := resolveLoaded(ctx, loaded, request.From)
	if err != nil {
		return TaskDiff{}, err
	}
	to, err := resolveLoaded(ctx, loaded, request.To)
	if err != nil {
		return TaskDiff{}, err
	}
	diffs, err := diffRevisions(from, to)
	if err != nil {
		return TaskDiff{}, err
	}
	return TaskDiff{Key: key, From: from, To: to, Diffs: diffs}, nil
}

func resolveLoaded(ctx context.Context, loaded loadedTask, selector RevisionSelector) (TaskRevision, error) {
	if selector.Kind == "" {
		selector.Kind = RevisionActive
	}
	full, err := replayAudit(ctx, loaded.key, loaded.generation, loaded.active, loaded.nodes, nil, false)
	if err != nil {
		return TaskRevision{}, err
	}
	if err := verifyFinalProjection(loaded.key, loaded.active, full.engine); err != nil {
		return TaskRevision{}, err
	}
	switch selector.Kind {
	case RevisionActive:
		full.final.Selector = RevisionSelector{Kind: RevisionActive}
		return full.final, nil
	case RevisionProjection:
		if selector.ProjectionRevision == "" || selector.ProjectionRevision != loaded.active.ProjectionRevision {
			return TaskRevision{}, fmt.Errorf("%w: projection %s is not the active task projection", indexstore.ErrRevisionNotFound, selector.ProjectionRevision)
		}
		full.final.Selector = selector
		return full.final, nil
	case RevisionEvent:
		if !validEventID(selector.EventID) {
			return TaskRevision{}, fmt.Errorf("%w: invalid event revision %q", indexstore.ErrRevisionNotFound, selector.EventID)
		}
		revision, found := full.revisions[selector.EventID]
		if !found {
			return TaskRevision{}, fmt.Errorf("%w: event %s", indexstore.ErrRevisionNotFound, selector.EventID)
		}
		revision.Selector = selector
		return revision, nil
	case RevisionFrontier:
		frontier, err := canonicalFrontierSelector(selector.Frontier)
		if err != nil {
			return TaskRevision{}, err
		}
		include, err := causalClosure(loaded.nodes, frontier)
		if err != nil {
			return TaskRevision{}, err
		}
		partial, err := replayAudit(ctx, loaded.key, loaded.generation, loaded.active, loaded.nodes, include, false)
		if err != nil {
			return TaskRevision{}, err
		}
		if !equalStrings(partial.final.Evidence.Frontier, frontier) {
			return TaskRevision{}, fmt.Errorf("%w: requested members are not an applied materializer frontier", indexstore.ErrRevisionUnavailable)
		}
		partial.final.Selector = RevisionSelector{Kind: RevisionFrontier, Frontier: frontier}
		partial.final.Evidence.EventID = ""
		return partial.final, nil
	default:
		return TaskRevision{}, fmt.Errorf("%w: unsupported revision selector %q", indexstore.ErrRevisionNotFound, selector.Kind)
	}
}

func canonicalFrontierSelector(frontier []string) ([]string, error) {
	if len(frontier) == 0 {
		return nil, fmt.Errorf("%w: frontier revision requires at least one event", indexstore.ErrRevisionNotFound)
	}
	output := append([]string(nil), frontier...)
	for _, id := range output {
		if !validEventID(id) {
			return nil, fmt.Errorf("%w: invalid frontier event %q", indexstore.ErrRevisionNotFound, id)
		}
	}
	sort.Strings(output)
	for i := 1; i < len(output); i++ {
		if output[i] == output[i-1] {
			return nil, fmt.Errorf("%w: duplicate frontier member %s", indexstore.ErrRevisionUnavailable, output[i])
		}
	}
	return output, nil
}

func causalClosure(nodes []*auditNode, frontier []string) (map[string]bool, error) {
	byID := make(map[string]*auditNode, len(nodes))
	for _, node := range nodes {
		byID[node.input.Event.EventID] = node
	}
	for _, id := range frontier {
		node := byID[id]
		if node == nil {
			return nil, fmt.Errorf("%w: frontier event %s", indexstore.ErrRevisionNotFound, id)
		}
		resolution, _, err := auditAuthorization(node.input.Authorization)
		if err != nil {
			return nil, fmt.Errorf("%w: frontier event %s authorization: %v", indexstore.ErrIntegrityViolation, id, err)
		}
		if resolution != indexstore.AuthorizationAllowed {
			return nil, fmt.Errorf("%w: frontier event %s is not an allowed operation", indexstore.ErrRevisionUnavailable, id)
		}
	}
	include := make(map[string]bool)
	var visit func(string)
	visit = func(id string) {
		if include[id] {
			return
		}
		include[id] = true
		for _, parent := range byID[id].references {
			if byID[parent] != nil {
				visit(parent)
			}
		}
	}
	for _, id := range frontier {
		visit(id)
	}
	for _, candidate := range frontier {
		for _, other := range frontier {
			if candidate == other {
				continue
			}
			ancestors := make(map[string]bool)
			var walk func(string)
			walk = func(id string) {
				for _, parent := range byID[id].references {
					if byID[parent] != nil && !ancestors[parent] {
						ancestors[parent] = true
						walk(parent)
					}
				}
			}
			walk(other)
			if ancestors[candidate] {
				return nil, fmt.Errorf("%w: frontier member %s is an ancestor of %s", indexstore.ErrRevisionUnavailable, candidate, other)
			}
		}
	}
	return include, nil
}

func incompleteError(active indexstore.TaskRecord) error {
	return fmt.Errorf("%w: task projection completeness=%s missing_seed_provenance=%t", indexstore.ErrHistoryIncomplete,
		active.MaterializerCompleteness, active.MissingSeedProvenance)
}

func validEventID(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
