package developmentautomation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// Runtime executes one already-planned action at a time. It owns no poller,
// planner, background loop, or privileged service client.
var errPlanningConflict = errors.New("automation planning evidence conflict")

type Runtime struct {
	Config    AutomationConfig
	Store     ActionStore
	Snapshots SnapshotRepository
	Submitter CommandSubmitter
	Now       func() time.Time
}

func (r *Runtime) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

// Execute verifies current local evidence before signing, durably records the
// exact signed artifacts, then publishes them. An ACK never marks the action
// materialized.
func (r *Runtime) Execute(ctx context.Context, action PlannedAction) (ActionRecord, error) {
	if err := r.ready(); err != nil {
		return ActionRecord{}, err
	}
	if err := r.validateAction(action); err != nil {
		return ActionRecord{}, err
	}
	record, duplicate, err := r.Store.PutObserved(ctx, action, r.now())
	if err != nil {
		return ActionRecord{}, err
	}
	if duplicate && record.Artifact != nil {
		return r.Retry(ctx, action.ActionKey)
	}
	if err := r.verifyBeforeSign(ctx, action); err != nil {
		blocked := Submission{Conflict: errors.Is(err, errPlanningConflict), SafeError: &SafeError{Code: "pre_sign_verification_failed", Message: "current local evidence did not authorize signing"}}
		updated, storeErr := r.Store.RecordSubmission(ctx, action.ActionKey, blocked, r.now())
		if storeErr != nil {
			return record, storeErr
		}
		return updated, err
	}
	artifact, err := r.Submitter.Prepare(ctx, action)
	if err != nil {
		updated, storeErr := r.Store.RecordSubmission(ctx, action.ActionKey, Submission{SafeError: &SafeError{Code: "signing_failed", Message: "online signer refused mutation preparation"}}, r.now())
		if storeErr != nil {
			return record, storeErr
		}
		return updated, err
	}
	record, err = r.Store.RecordSigned(ctx, action.ActionKey, cloneArtifact(artifact), r.now())
	if err != nil {
		return record, err
	}
	return r.submitAndReconcile(ctx, record)
}

// Retry reuses only the stored artifact bytes. It never signs or wraps again.
func (r *Runtime) Retry(ctx context.Context, actionKey string) (ActionRecord, error) {
	if err := r.ready(); err != nil {
		return ActionRecord{}, err
	}
	record, err := r.Store.GetAction(ctx, actionKey)
	if err != nil {
		return ActionRecord{}, err
	}
	if record.State == ActionMaterialized || record.State == ActionRejected || record.State == ActionSuppressed {
		return record, nil
	}
	if record.Artifact == nil {
		return record, errors.New("automation action has no signed artifact to retry")
	}
	matched, observed, err := r.matchingResult(ctx, record)
	if err != nil {
		return record, err
	}
	if observed {
		return r.Store.MarkMaterialized(ctx, record.Action.ActionKey, matched, r.now())
	}
	if err := r.verifyBeforeSign(ctx, record.Action); err != nil {
		updated, storeErr := r.Store.RecordSubmission(ctx, actionKey, Submission{Conflict: errors.Is(err, errPlanningConflict), SafeError: &SafeError{Code: "retry_verification_failed", Message: "current local evidence no longer authorizes publication"}}, r.now())
		if storeErr != nil {
			return record, storeErr
		}
		return updated, err
	}
	return r.submitAndReconcile(ctx, record)
}

func (r *Runtime) submitAndReconcile(ctx context.Context, record ActionRecord) (ActionRecord, error) {
	matched, observed, err := r.matchingResult(ctx, record)
	if err != nil {
		return record, err
	}
	if observed {
		return r.Store.MarkMaterialized(ctx, record.Action.ActionKey, matched, r.now())
	}
	submission, submitErr := r.Submitter.Submit(ctx, cloneArtifact(*record.Artifact))
	updated, storeErr := r.Store.RecordSubmission(ctx, record.Action.ActionKey, submission, r.now())
	if storeErr != nil {
		return record, storeErr
	}
	if submitErr != nil {
		return updated, submitErr
	}
	matched, observed, err = r.matchingResult(ctx, updated)
	if err != nil {
		return updated, err
	}
	if !observed {
		return updated, nil
	}
	return r.Store.MarkMaterialized(ctx, record.Action.ActionKey, matched, r.now())
}

func resultOperationIDs(record ActionRecord) []string {
	values := make([]string, 0, 2+len(record.ACKOperationIDs))
	values = append(values, record.Action.ExpectedOperationID, record.ResultingOperationID)
	values = append(values, record.ACKOperationIDs...)
	return canonicalOperationIDs(values)
}

func (r *Runtime) matchingResult(ctx context.Context, record ActionRecord) (string, bool, error) {
	for _, eventID := range resultOperationIDs(record) {
		matched, err := r.operationMatches(ctx, record.Action, eventID)
		if err != nil {
			return "", false, err
		}
		if matched {
			return eventID, true, nil
		}
	}
	return "", false, nil
}

func (r *Runtime) operationMatches(ctx context.Context, action PlannedAction, eventID string) (bool, error) {
	if eventID == "" {
		return false, nil
	}
	exact, ok := r.Snapshots.(ExactResultSnapshotRepository)
	if !ok {
		return false, errors.New("snapshot repository cannot verify exact resulting operations")
	}
	return exact.OperationMatches(ctx, action, eventID)
}

func (r *Runtime) ready() error {
	if r.Store == nil || r.Snapshots == nil || r.Submitter == nil {
		return errors.New("automation runtime dependencies are incomplete")
	}
	if _, ok := r.Snapshots.(ExactResultSnapshotRepository); !ok {
		return errors.New("automation runtime requires exact result verification")
	}
	return r.Config.Validate()
}

func (r *Runtime) validateAction(action PlannedAction) error {
	action.ActionKey = strings.TrimSpace(action.ActionKey)
	if action.ActionKey == "" || strings.TrimSpace(action.Repository) == "" {
		return errors.New("action key and repository are required")
	}
	if strings.TrimSpace(action.ExpectedOperationID) == "" && action.Method != "task/close" {
		switch {
		case action.Method == "task/update" && action.ExpectedLifecycle != nil && strings.TrimSpace(action.ExpectedLifecycle.WorkflowStateID) != "":
		case action.Method == "task/note-add" && action.ParentSuggestion != nil:
			if err := validateParentSuggestionAction(action); err != nil {
				return err
			}
		case action.Method == "triage/route" && action.Routing != nil:
			if err := validateRoutingAction(action); err != nil {
				return err
			}
		default:
			return errors.New("expected operation ID or exact result evidence is required before signing this action")
		}
	}
	if action.Repository != r.Config.ManifestRepository {
		return errors.New("action repository does not match configured manifest repository")
	}
	if action.GrantReference != r.Config.GrantReference {
		return errors.New("action does not retain the configured grant reference")
	}
	registered := false
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if descriptor.Name == action.Method && descriptor.CLIOperation == action.CLIOperation && descriptor.Mutation != taskfabric.MutationNone {
			registered = true
			break
		}
	}
	if !registered {
		return errors.New("action method is not a registered taskfabric mutation")
	}
	return verifyOperationGrant(action)
}

func verifyOperationGrant(action PlannedAction) error {
	raw, ok := action.Params["operation_event"]
	if !ok {
		return nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("encode operation_event: %w", err)
	}
	var event gonostr.Event
	if err := json.Unmarshal(encoded, &event); err != nil {
		return fmt.Errorf("decode operation_event: %w", err)
	}
	operation, err := protocol.ValidateOperationEvent(&event)
	if err != nil {
		return fmt.Errorf("validate operation_event: %w", err)
	}
	if event.ID.Hex() != strings.ToLower(strings.TrimSpace(action.ExpectedOperationID)) {
		return errors.New("expected operation ID does not match operation_event")
	}
	if operation.Repository != action.Repository {
		return errors.New("operation_event repository does not match action")
	}
	if operation.Grant != action.GrantReference {
		return errors.New("operation_event dropped or changed the exact grant reference")
	}
	if action.TaskCheckpoint != "" && operation.BaseCheckpoint != action.TaskCheckpoint {
		return errors.New("operation_event task checkpoint pin is stale")
	}
	if action.Workflow != operation.Workflow || action.WorkflowEventID != operation.WorkflowEventID {
		return errors.New("operation_event workflow pins do not match action")
	}
	if action.PolicyEventID != operation.PolicyEventID {
		return errors.New("operation_event policy revision does not match action")
	}
	return nil
}

func (r *Runtime) verifyBeforeSign(ctx context.Context, action PlannedAction) error {
	evidence, err := r.Snapshots.Evidence(ctx, action)
	if err != nil {
		return err
	}
	if !evidence.Complete {
		return errors.New("repository evidence is incomplete")
	}
	if evidence.Repository != r.Config.ManifestRepository || evidence.Repository != action.Repository {
		return errors.New("repository evidence mismatch")
	}
	if strings.ToLower(strings.TrimSpace(evidence.Coordinator)) != r.Config.Coordinator {
		return errors.New("configured coordinator does not match signed policy")
	}
	identity, err := r.Submitter.ResolvePrincipal(ctx)
	if err != nil {
		return err
	}
	principal := r.Config.AutomationPrincipal
	if strings.ToLower(strings.TrimSpace(identity.Signer)) != principal || strings.ToLower(strings.TrimSpace(identity.Root)) != principal {
		return errors.New("online signer and grant root must equal configured automation principal")
	}
	if evidence.GrantReference != r.Config.GrantReference || action.GrantReference != r.Config.GrantReference {
		return errors.New("wrong grant reference")
	}
	if !strings.EqualFold(strings.TrimSpace(evidence.GrantState), "ACTIVE") {
		return errors.New("configured grant is not ACTIVE")
	}
	if strings.ToLower(strings.TrimSpace(evidence.GrantPrincipal)) != principal {
		return errors.New("configured grant resolves to another principal")
	}
	if !contains(evidence.GrantMethods, action.Method) {
		return errors.New("configured grant does not admit the exact method")
	}
	if !contains(evidence.GrantRepositories, action.Repository) {
		return errors.New("configured grant does not admit the exact repository")
	}
	if action.TaskCheckpoint != evidence.TaskCheckpoint {
		return fmt.Errorf("%w: task checkpoint pin is not current", errPlanningConflict)
	}
	if action.Workflow != evidence.Workflow || action.WorkflowEventID != evidence.WorkflowEventID {
		return fmt.Errorf("%w: workflow pin is not current", errPlanningConflict)
	}
	if action.PolicyEventID != evidence.PolicyEventID {
		return fmt.Errorf("%w: policy pin is not current", errPlanningConflict)
	}
	if action.Workflow != "" && !evidence.WorkflowRequired {
		return errors.New("repository policy has not activated required workflow enforcement")
	}
	return nil
}

func contains(values []string, wanted string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) == wanted {
			return true
		}
	}
	return false
}

func cloneArtifact(in PreparedArtifact) PreparedArtifact {
	in.InnerEventJSON = append([]byte(nil), in.InnerEventJSON...)
	in.GiftWrapEventJSON = append([]byte(nil), in.GiftWrapEventJSON...)
	return in
}
