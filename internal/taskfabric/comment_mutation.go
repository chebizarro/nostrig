package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
	"google.golang.org/protobuf/proto"
)

// CommentMutationPlanRequest contains the exact checkpoint and replay basis
// against which one typed comment operation is planned.
type CommentMutationPlanRequest struct {
	Mutation                       CommentMutationRequest
	Config                         materializer.Config
	Signer                         nip34.Signer
	Authorization                  materializer.AuthorizationDecision
	CurrentCheckpointEvent         *gonostr.Event
	CurrentCheckpointAuthorization materializer.AuthorizationDecision
	ReplayBasis                    *materializer.ReplayBasis
}

// CompileCommentMutation produces exactly one comment/append operation. Direct
// target and thread-parent references are retained when the planner unions the
// operation with the current causal frontier.
func CompileCommentMutation(request CommentMutationRequest) (protocol.Operation, error) {
	if strings.TrimSpace(request.CommandID) == "" || strings.TrimSpace(request.Repository) == "" || strings.TrimSpace(request.TaskID) == "" {
		return protocol.Operation{}, fmt.Errorf("command ID, repository, and task ID are required")
	}
	if request.At.IsZero() {
		return protocol.Operation{}, fmt.Errorf("mutation timestamp is required")
	}
	if strings.TrimSpace(request.Policy.Coordinate) == "" || strings.TrimSpace(request.Policy.EventID) == "" {
		return protocol.Operation{}, fmt.Errorf("policy reference is required")
	}
	value, err := json.Marshal(request.Payload)
	if err != nil {
		return protocol.Operation{}, fmt.Errorf("encode comment payload: %w", err)
	}
	op := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainComment, Op: protocol.OpCommentAppend,
		Repository: strings.TrimSpace(request.Repository), TaskID: strings.TrimPrefix(strings.TrimSpace(request.TaskID), "task:"),
		Policy: request.Policy.Coordinate, PolicyEventID: request.Policy.EventID,
		Grant: strings.TrimSpace(request.GrantReference), Value: value, Import: cloneImportMetadata(request.Import),
	}
	if target := strings.TrimSpace(request.Payload.CommentID); target != "" {
		op.Parents = append(op.Parents, target)
	}
	if parent := strings.TrimSpace(request.Payload.ParentID); parent != "" {
		op.Parents = append(op.Parents, parent)
	}
	op.Parents = cleanStrings(op.Parents)
	sort.Strings(op.Parents)
	_, canonical, err := protocol.CanonicalCommentAppendPayload(&op)
	if err != nil {
		return protocol.Operation{}, err
	}
	op.Value = canonical
	return op, nil
}

// PlanCommentMutation restores exact materializer state and signs one ordered
// operation, one checkpoint, and one compatibility projection without any V2
// callback mutation.
func PlanCommentMutation(ctx context.Context, request CommentMutationPlanRequest) (*MutationBundle, error) {
	if ctx == nil || request.Signer == nil || request.CurrentCheckpointEvent == nil || request.ReplayBasis == nil {
		return nil, fmt.Errorf("context, signer, current checkpoint, and exact replay basis are required")
	}
	checkpoint, err := protocol.ValidateTaskCheckpointEvent(request.CurrentCheckpointEvent)
	if err != nil {
		return nil, err
	}
	mutation := request.Mutation
	mutation.TaskID = strings.TrimPrefix(strings.TrimSpace(mutation.TaskID), "task:")
	if checkpoint.Repository != strings.TrimSpace(mutation.Repository) || checkpoint.Task.ID != mutation.TaskID {
		return nil, fmt.Errorf("comment mutation coordinate differs from current checkpoint")
	}
	fold, err := materializer.RestoreTask(request.Config, request.CurrentCheckpointEvent, request.ReplayBasis, request.CurrentCheckpointAuthorization)
	if err != nil {
		return nil, fmt.Errorf("restore current materializer state: %w", err)
	}
	op, err := CompileCommentMutation(mutation)
	if err != nil {
		return nil, err
	}
	bundle := &MutationBundle{
		BundleID:   stableMutationID("bundle", mutation.CommandID, mutation.Repository, mutation.TaskID),
		Repository: mutation.Repository, TaskID: mutation.TaskID,
	}
	if err := applyMutationOperations(ctx, bundle, fold, []protocol.Operation{op}, mutation.At, request.Signer, request.Authorization); err != nil {
		return nil, err
	}
	if len(bundle.Operations) != 1 {
		return nil, fmt.Errorf("comment mutation must prepare exactly one operation")
	}
	if err := finalizeMutationBundle(ctx, bundle, fold, mutation.At, request.Signer); err != nil {
		return nil, err
	}
	return cloneMutationBundle(bundle), nil
}

func assertCommentV2ShadowEquivalent(current *beadspb.Issue, bundle *MutationBundle, expectedCount int32) error {
	if current == nil || bundle == nil || bundle.ResultIssue == nil || bundle.CompatibilityEvent == nil {
		return fmt.Errorf("comment shadow equivalence requires current, projected, and compatibility task state")
	}
	if len(bundle.ResultIssue.Comments) != 0 {
		return fmt.Errorf("comment compatibility projection must not embed V3 comment bodies")
	}
	actualCount := bundle.ResultIssue.GetCommentCount()
	if actualCount != expectedCount {
		return fmt.Errorf("comment compatibility count mismatch: got %d want %d", actualCount, expectedCount)
	}
	expected := proto.Clone(current).(*beadspb.Issue)
	projected := proto.Clone(bundle.ResultIssue).(*beadspb.Issue)
	expected.CommentCount, projected.CommentCount = nil, nil
	expectedNormalized, err := normalizeTaskIssue(expected)
	if err != nil {
		return err
	}
	projectedNormalized, err := normalizeTaskIssue(projected)
	if err != nil {
		return err
	}
	if !proto.Equal(expectedNormalized, projectedNormalized) {
		// Naming the fields is the diagnosis; values are never reported.
		expectedDocument, err := taskmodel.FromProto(expectedNormalized)
		if err != nil {
			return err
		}
		projectedDocument, err := taskmodel.FromProto(projectedNormalized)
		if err != nil {
			return err
		}
		expectedJSON, _ := json.Marshal(expectedDocument)
		projectedJSON, _ := json.Marshal(projectedDocument)
		return fmt.Errorf("comment mutation changed a V2 field other than comment_count: %s",
			strings.Join(documentFieldDifferences(expectedJSON, projectedJSON), ", "))
	}
	parsed, err := nip34.ParseTaskStateEvent(bundle.CompatibilityEvent)
	if err != nil {
		return fmt.Errorf("parse comment V2 compatibility event: %w", err)
	}
	if len(parsed.Comments) != 0 {
		return fmt.Errorf("comment compatibility event must not contain comment bodies")
	}
	parsedNormalized, err := normalizeTaskIssue(parsed)
	if err != nil {
		return err
	}
	resultNormalized, err := normalizeTaskIssue(bundle.ResultIssue)
	if err != nil {
		return err
	}
	if !proto.Equal(parsedNormalized, resultNormalized) {
		return fmt.Errorf("comment compatibility event differs from materializer projection")
	}
	return nil
}

// commentPreparationLedger is only installed by PrepareIntent. It prevents the
// legacy HandleIntent path from silently publishing a V2-only comment change.
type commentPreparationLedger struct {
	Ledger
	preparer CommentPreparingLedger
	ctx      context.Context
	request  CommentMutationRequest
	bundle   *MutationBundle
}

func (l *commentPreparationLedger) prepare(request CommentMutationRequest) (*MutationBundle, error) {
	request.CommandID = l.request.CommandID
	request.Repository = l.request.Repository
	request.At = l.request.At
	request.Policy = l.request.Policy
	bundle, err := l.preparer.PrepareCommentMutation(l.ctx, request)
	if err != nil {
		return nil, err
	}
	l.bundle = cloneMutationBundle(bundle)
	return cloneMutationBundle(bundle), nil
}
