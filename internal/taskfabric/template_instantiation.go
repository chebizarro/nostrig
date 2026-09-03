package taskfabric

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/tasktemplate"
	"github.com/chebizarro/nostrig/internal/workflow"
)

// Workflow vocabulary is validated at INSTANTIATION, not at template
// publication, and the reason is worth stating once here because it is the
// decision that shapes this whole file.
//
// A template and a workflow configuration are independent signed entities with
// independent lifetimes. A template may be published before a workflow exists,
// survive a dozen workflow revisions, or be republished years later; a workflow
// revision may disable the very state a template names. So "does this template
// name a state that exists" has no fixed answer -- it has an answer *per
// instant*, against the revision in force then.
//
// Validating at publication would freeze the answer on the day the template was
// signed, which fails in both directions. A template naming a state that does
// not exist yet would be rejected even though it would be perfectly valid by
// the time anyone used it; and a template accepted years ago would keep
// creating tasks in a state the team has since disabled, because publication
// said it was fine once. Neither is recoverable by re-checking later, since the
// signed bytes never change.
//
// So publication authorizes the *signer* (see coordination.DecideTemplate) and
// says nothing about content, and this adapter answers the content question
// against the exact workflow revision in force at the moment a task is being
// created -- failing closed when that evidence is missing or qualified, because
// "I cannot tell whether this state is enabled" is not "it is".

// TemplateInstantiationRequest is one exact-revision instantiation question.
type TemplateInstantiationRequest struct {
	Repository string
	// TemplateRef and TemplateEventID together name one exact revision. Both
	// are required: a coordinate alone would resolve to whatever is current,
	// which is the substitution the whole family is shaped to prevent.
	TemplateRef     string
	TemplateEventID string
	// Policy pins the repository policy revision whose workflow_mode decides
	// whether enforcement is active, exactly as the ordinary mutation path
	// reads it.
	Policy     PolicyReference
	Overrides  tasktemplate.IssueOverrides
	Occurrence *tasktemplate.OccurrenceContext
}

// TemplateScopeResolver proves that the project and cycle coordinates an
// instantiation names actually resolve.
//
// It takes the exact coordinates rather than listing a repository, so the cost
// is a bounded number of key lookups even in a repository with thousands of
// projects.
type TemplateScopeResolver interface {
	ResolveProjects(ctx context.Context, repository string, coordinates []string) (tasktemplate.ScopeFacts, error)
	ResolveCycles(ctx context.Context, repository string, coordinates []string) (tasktemplate.ScopeFacts, error)
}

// TemplateInstantiator assembles the evidence one instantiation is entitled to
// read and hands it to the pure evaluator.
//
// It decides nothing itself. Every rule about what a template resolves to lives
// in internal/tasktemplate, so a relay-direct client holding the same signed
// facts computes the same answer; this type only fetches those facts.
type TemplateInstantiator struct {
	Templates TemplateStateRepository
	Workflows WorkflowMutationResolver
	Policies  WorkflowPolicyModeResolver
	Scopes    TemplateScopeResolver
}

// ResolveRevision returns the exact pinned template revision, or the reason it
// could not be proven. It never falls back to the current revision.
func (t *TemplateInstantiator) ResolveRevision(ctx context.Context, repository, coordinate, eventID string) (tasktemplate.TemplateRevisionResult, error) {
	if t == nil || t.Templates == nil {
		return tasktemplate.TemplateRevisionResult{}, fmt.Errorf("template state is unavailable")
	}
	repository = strings.TrimSpace(repository)
	coordinate = strings.TrimSpace(coordinate)
	eventID = strings.TrimSpace(eventID)
	if coordinate == "" || eventID == "" {
		return tasktemplate.TemplateRevisionResult{}, fmt.Errorf("an exact template reference requires both a coordinate and an event id")
	}
	if _, _, templateRepository, _, _, err := protocol.ParseTemplateCoordinate(coordinate); err != nil {
		return tasktemplate.TemplateRevisionResult{}, err
	} else if templateRepository != repository {
		return tasktemplate.TemplateRevisionResult{}, fmt.Errorf("template %s is not anchored in repository %s", coordinate, repository)
	}

	record, found, err := t.Templates.LoadTemplateRevision(ctx, repository, eventID)
	if err != nil {
		return tasktemplate.TemplateRevisionResult{}, err
	}
	switch {
	case !found:
		return tasktemplate.TemplateRevisionResult{
			Status: tasktemplate.RevisionUnresolved,
			Reason: string(indexstore.ReasonTemplateUnresolved),
		}, nil
	case record.Coordinate != coordinate:
		// The event ID resolved to a template, but not the one that was named.
		// That is unproven rather than wrong: the named revision may still
		// arrive, and answering from a different template would be exactly the
		// substitution an exact pin exists to forbid.
		return tasktemplate.TemplateRevisionResult{
			Status: tasktemplate.RevisionUnresolved,
			Reason: string(indexstore.ReasonCoordinateMismatch),
		}, nil
	case record.Completeness != indexstore.CompletenessComplete:
		return tasktemplate.TemplateRevisionResult{
			Status: tasktemplate.RevisionIncomplete, Reason: string(record.Reason),
		}, nil
	}
	return tasktemplate.TemplateRevisionResult{
		Status: tasktemplate.RevisionResolved,
		Revision: &tasktemplate.TemplateRevision{
			Coordinate: record.Coordinate, EventID: record.EventID,
			CreatedAt: record.CreatedAt, Template: record.Template,
		},
	}, nil
}

// InstantiateIssue resolves one exact issue-template revision into the ordinary
// task-creation parameters, validated against the workflow, project, and cycle
// evidence in force right now.
//
// It creates nothing and signs nothing. The result is fed to the unchanged
// task/create path, which applies workflow enforcement, hierarchy, queueing,
// and signing exactly as it does for a hand-written create.
func (t *TemplateInstantiator) InstantiateIssue(ctx context.Context, request TemplateInstantiationRequest) (tasktemplate.IssueInstantiation, error) {
	if t == nil {
		return tasktemplate.IssueInstantiation{}, fmt.Errorf("template instantiator is unavailable")
	}
	revision, err := t.ResolveRevision(ctx, request.Repository, request.TemplateRef, request.TemplateEventID)
	if err != nil {
		return tasktemplate.IssueInstantiation{}, err
	}
	facts, err := t.instantiationFacts(ctx, request, revision)
	if err != nil {
		return tasktemplate.IssueInstantiation{}, err
	}
	return tasktemplate.InstantiateIssue(tasktemplate.IssueInstantiationInput{
		Revision: revision, Overrides: request.Overrides, Facts: facts, Occurrence: request.Occurrence,
	})
}

func (t *TemplateInstantiator) instantiationFacts(ctx context.Context, request TemplateInstantiationRequest, revision tasktemplate.TemplateRevisionResult) (tasktemplate.InstantiationFacts, error) {
	facts := tasktemplate.InstantiationFacts{Repository: request.Repository}
	team := ""
	if revision.Revision != nil {
		team = revision.Revision.Template.Team
	}
	workflowFacts, err := t.workflowFacts(ctx, request, team)
	if err != nil {
		return tasktemplate.InstantiationFacts{}, err
	}
	facts.Workflow = workflowFacts

	// An unresolved revision has no references to prove, and the evaluator will
	// refuse on the revision itself. Asking the index for coordinates nobody
	// named would only produce a misleading second reason.
	if revision.Status != tasktemplate.RevisionResolved {
		return facts, nil
	}
	projects, cycles, err := tasktemplate.IssueReferences(revision, request.Overrides)
	if err != nil {
		// A malformed override is the evaluator's refusal to give, with its own
		// stable reason; returning it here unchanged keeps one vocabulary.
		return tasktemplate.InstantiationFacts{}, err
	}
	if t.Scopes != nil {
		if facts.Projects, err = t.Scopes.ResolveProjects(ctx, request.Repository, projects); err != nil {
			return tasktemplate.InstantiationFacts{}, err
		}
		if facts.Cycles, err = t.Scopes.ResolveCycles(ctx, request.Repository, cycles); err != nil {
			return tasktemplate.InstantiationFacts{}, err
		}
	} else if len(projects) > 0 || len(cycles) > 0 {
		// Without a resolver there is no evidence either way, so the facts are
		// reported as qualified and the evaluator refuses. Reporting them as
		// complete-and-empty would turn "I cannot check" into "it does not
		// exist".
		facts.Projects = tasktemplate.ScopeFacts{Reason: string(indexstore.ReasonProjectionUnavailable)}
		facts.Cycles = tasktemplate.ScopeFacts{Reason: string(indexstore.ReasonProjectionUnavailable)}
	} else {
		facts.Projects = tasktemplate.ScopeFacts{Complete: true}
		facts.Cycles = tasktemplate.ScopeFacts{Complete: true}
	}
	return facts, nil
}

// workflowFacts reads the workflow evidence in force now: whether the pinned
// policy demands enforcement, and which exact configuration revision governs
// the template's own scope.
func (t *TemplateInstantiator) workflowFacts(ctx context.Context, request TemplateInstantiationRequest, team string) (tasktemplate.WorkflowFacts, error) {
	if t.Policies == nil || t.Workflows == nil {
		// A deployment with no workflow wiring behaves exactly as it did before
		// configurable workflows: the template's values pass through
		// uninterpreted, which is the same thing a hand-written create does in
		// the same repository.
		return tasktemplate.WorkflowFacts{Complete: true}, nil
	}
	resolved, err := t.Policies.ResolveRevision(ctx, request.Repository, request.Policy.EventID)
	if err != nil {
		// The activation statement itself is unreadable, so whether enforcement
		// applies is unknown. That fails closed rather than defaulting to "off".
		return tasktemplate.WorkflowFacts{Reason: fmt.Sprintf("pinned repository policy revision is unresolved: %v", err)}, nil
	}
	required := resolved.Policy.ResolvedWorkflowMode() == protocol.WorkflowModeRequired

	decision, err := t.Workflows.ResolveCurrent(ctx, workflow.ResolutionRequest{
		Repository: request.Repository, Team: strings.TrimSpace(team), RequireComplete: required,
	})
	if err != nil {
		return tasktemplate.WorkflowFacts{Required: required, Reason: err.Error()}, nil
	}
	switch decision.Resolution {
	case indexstore.AuthorizationAllowed:
		configuration := decision.Record.Clone().Configuration
		return tasktemplate.WorkflowFacts{
			Required: required, Complete: true, Coordinate: decision.Record.Coordinate,
			EventID: decision.Record.EventID, Configuration: &configuration,
		}, nil
	case indexstore.AuthorizationDenied:
		// A settled "this scope has published no configuration". Under required
		// mode the evaluator refuses; otherwise the template's values are
		// uninterpreted strings, exactly as they are for a hand-written create.
		return tasktemplate.WorkflowFacts{Required: required, Complete: true, Reason: decision.Detail}, nil
	default:
		return tasktemplate.WorkflowFacts{Required: required, Reason: decision.Detail}, nil
	}
}

// IndexstoreTemplateScopeResolver proves project and cycle coordinates against
// the same index the indexer writes, one key lookup per named coordinate.
type IndexstoreTemplateScopeResolver struct{ Store indexstore.Store }

var _ TemplateScopeResolver = IndexstoreTemplateScopeResolver{}

func (r IndexstoreTemplateScopeResolver) ResolveProjects(ctx context.Context, repository string, coordinates []string) (tasktemplate.ScopeFacts, error) {
	return r.resolve(ctx, repository, coordinates, func(tx indexstore.ReadTx, generation, coordinate string) (bool, indexstore.Completeness, error) {
		key, err := indexstore.ProjectKeyForCoordinate(coordinate)
		if err != nil {
			return false, "", nil
		}
		if key.Repository != repository {
			return false, "", nil
		}
		record, found, err := tx.Project(ctx, key, generation)
		if err != nil || !found {
			return false, "", err
		}
		return true, record.Completeness, nil
	})
}

func (r IndexstoreTemplateScopeResolver) ResolveCycles(ctx context.Context, repository string, coordinates []string) (tasktemplate.ScopeFacts, error) {
	return r.resolve(ctx, repository, coordinates, func(tx indexstore.ReadTx, generation, coordinate string) (bool, indexstore.Completeness, error) {
		key, err := indexstore.CycleKeyForCoordinate(coordinate)
		if err != nil {
			return false, "", nil
		}
		if key.Repository != repository {
			return false, "", nil
		}
		record, found, err := tx.Cycle(ctx, key, generation)
		if err != nil || !found {
			return false, "", err
		}
		return true, record.Completeness, nil
	})
}

func (r IndexstoreTemplateScopeResolver) resolve(
	ctx context.Context, repository string, coordinates []string,
	lookup func(indexstore.ReadTx, string, string) (bool, indexstore.Completeness, error),
) (tasktemplate.ScopeFacts, error) {
	if len(coordinates) == 0 {
		return tasktemplate.ScopeFacts{Complete: true}, nil
	}
	if r.Store == nil {
		return tasktemplate.ScopeFacts{Reason: string(indexstore.ReasonProjectionUnavailable)}, nil
	}
	facts := tasktemplate.ScopeFacts{Complete: true}
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil {
			return e
		}
		if !ok {
			facts = tasktemplate.ScopeFacts{Reason: string(indexstore.ReasonProjectionUnavailable)}
			return nil
		}
		for _, coordinate := range coordinates {
			found, completeness, lookupErr := lookup(tx, generation, coordinate)
			if lookupErr != nil {
				return lookupErr
			}
			if !found {
				// Absent under a healthy generation is a settled answer: the
				// coordinate does not exist, and the evaluator says so.
				continue
			}
			if completeness != indexstore.CompletenessComplete {
				// The row exists but is qualified, so it cannot be evidence.
				// The run is qualified rather than the coordinate accepted.
				facts.Complete = false
				facts.Reason = string(indexstore.ReasonMissingParent)
				continue
			}
			facts.Coordinates = append(facts.Coordinates, coordinate)
		}
		return nil
	})
	if err != nil {
		return tasktemplate.ScopeFacts{}, err
	}
	facts.Coordinates = indexstore.SortedUniqueStrings(facts.Coordinates)
	if len(facts.Coordinates) == 0 {
		facts.Coordinates = nil
	}
	return facts, nil
}
