package taskfabric

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"google.golang.org/protobuf/proto"
)

// BundleStage is the closed ordered-publication vocabulary. A1 constructs the
// immutable records; A2 owns durable delivery and phase advancement.
type BundleStage string

// MutationResourceKind distinguishes the domain-specific projection carried by
// a durable bundle. TaskID remains populated for task compatibility.
type MutationResourceKind string

const (
	ResourceKindTask        MutationResourceKind = "task"
	ResourceKindMemory      MutationResourceKind = "memory"
	ResourceKindFormula     MutationResourceKind = "formula"
	ResourceKindMoleculeRun MutationResourceKind = "molecule-run"
	ResourceKindGate        MutationResourceKind = "gate"

	// ResourceKindWorkflowConfiguration is a caller-signed workflow entity. Like
	// team policy it has no authoritative local fold: the projection is reduced
	// by the indexer after relay publication.
	ResourceKindWorkflowConfiguration MutationResourceKind = "workflow-configuration"

	// ResourceKindTemplate is a caller-signed template entity. Like a workflow
	// configuration it has no authoritative local fold: the projection is
	// reduced by the indexer after relay publication.
	ResourceKindTemplate MutationResourceKind = "template"

	// ResourceKindProject is a caller-signed project, initiative, or milestone
	// entity. Like every caller-signed entity it travels as EntityEvent and is
	// republished byte for byte.
	ResourceKindProject MutationResourceKind = "project"
	// ResourceKindCustomer is a caller-signed customer directory revision.
	ResourceKindCustomer            MutationResourceKind = "customer"
	ResourceKindConversation        MutationResourceKind = "conversation"
	ResourceKindConversationOrigins MutationResourceKind = "conversation-origins"
	ResourceKindSLAPolicy           MutationResourceKind = "sla-policy"
	ResourceKindAbuseBudget         MutationResourceKind = "abuse-budget"
	ResourceKindIdentityAuthority   MutationResourceKind = "identity-authority"
	ResourceKindIdentityBinding     MutationResourceKind = "identity-binding"
	ResourceKindRoutingRules        MutationResourceKind = "routing-rules"
	// ResourceKindRetentionPolicy is a caller-signed retention window table.
	ResourceKindRetentionPolicy MutationResourceKind = "retention-policy"
	// ResourceKindCompaction is a caller-signed compaction record. It travels as
	// an operation rather than an entity because a compaction is a fact that
	// accumulates: a replaceable coordinate would retain only the latest one, and
	// a restore replaying it would reproduce only the latest pruning.
	ResourceKindCompaction MutationResourceKind = "compaction"
	// ResourceKindProjectHealth is a caller-signed project-health operation. It
	// travels as an operation rather than an entity because health is an
	// append-only stream, and it folds outside task materialization.
	ResourceKindProjectHealth MutationResourceKind = "project-health"

	// ResourceKindTriage is a caller-signed triage decision. It travels as an
	// operation rather than an entity for the reason the contract gives: a
	// decision is an audit fact in a stream, not a revision of the requester's
	// own replaceable statement -- which the requester's key is the only key
	// that could write.
	ResourceKindTriage MutationResourceKind = "triage"

	// ResourceKindCycle is a caller-signed cycle entity. Like every caller-signed
	// entity it travels as EntityEvent and is republished byte for byte.
	ResourceKindCycle MutationResourceKind = "cycle"

	// ResourceKindSavedView is a caller-signed saved-view entity, and
	// ResourceKindViewUserIntent one principal's own favorite or subscription
	// about one. They are separate kinds because they answer to different
	// authority: the first says what a person or a team looks at, the second
	// says what one person wants about it.
	ResourceKindSavedView      MutationResourceKind = "saved-view"
	ResourceKindViewUserIntent MutationResourceKind = "view-user-intent"
	// ResourceKindDashboard is a caller-signed dashboard entity: signed
	// questions whose answers derive at render, following the saved-view
	// publication shape.
	ResourceKindDashboard MutationResourceKind = "dashboard"
	// ResourceKindAppRegistration is a caller-signed app registration: bounded
	// public integration metadata and the closed scope profiles an app may ask
	// for. It confers nothing by itself.
	ResourceKindAppRegistration MutationResourceKind = "app-registration"

	// ResourceKindNotificationPreferences is one principal's own statement about
	// what they want to be told, and ResourceKindInboxState what they have done
	// about one notification. They are separate kinds for the same reason the
	// view pair is: choosing which notifications to receive and marking one read
	// are different acts, and a grant scoping one must not admit the other.
	ResourceKindNotificationPreferences MutationResourceKind = "notification-preferences"
	ResourceKindInboxState              MutationResourceKind = "inbox-state"
	// ResourceKindNotificationDelivery is a worker-signed delivery. Unlike every
	// other caller-signed kind, the event it publishes is not the event it
	// carries: the bundle stages a NIP-59 wrap, and the signed rumor inside it
	// never reaches a relay.
	ResourceKindNotificationDelivery MutationResourceKind = "notification-delivery"

	ResourceKindOrganization MutationResourceKind = "organization"
	ResourceKindTeam         MutationResourceKind = "team"
	ResourceKindRoleGrant    MutationResourceKind = "role-grant"
	ResourceKindTeamSecurity MutationResourceKind = "team-security"
)

// teamPolicyResourceKind reports whether a bundle carries caller-signed team
// policy. Its canonical projection is reduced by the indexer after relay
// publication, so like gate responses there is no authoritative local fold.
func teamPolicyResourceKind(kind MutationResourceKind) bool {
	switch kind {
	case ResourceKindOrganization, ResourceKindTeam, ResourceKindRoleGrant, ResourceKindTeamSecurity:
		return true
	default:
		return false
	}
}

const (
	BundleStageOperation       BundleStage = "operation"
	BundleStageCheckpoint      BundleStage = "checkpoint"
	BundleStageCompatibility   BundleStage = "compatibility"
	BundleStageLegacyDelete    BundleStage = "legacy-delete"
	BundleStageQueueProjection BundleStage = "queue-projection"
	BundleStageNIP34Writeback  BundleStage = "nip34-writeback"
	// BundleStageTeamKeyDelivery is the auxiliary slot a NIP-59 epoch-key gift
	// wrap occupies. It exists as its own stage so a delivery can never be
	// mistaken for, or promoted into, a public operation slot.
	BundleStageTeamKeyDelivery BundleStage = "team-key-delivery"
)

// PreparedOperation binds a signed operation to the immutable authorization
// decision used by the frozen materializer.
type PreparedOperation struct {
	Event          gonostr.Event                      `json:"event"`
	Authorization  materializer.AuthorizationDecision `json:"authorization"`
	LogicalOrdinal int                                `json:"logical_ordinal"`
}

// BundleEvent is a signed non-operation event and its deterministic stage slot.
type BundleEvent struct {
	Stage   BundleStage   `json:"stage"`
	Ordinal int           `json:"ordinal"`
	Event   gonostr.Event `json:"event"`
}

// MutationBundle is an immutable, fully signed task mutation plan. Publication
// progress is intentionally absent; A2 adds it to the journal/outbox.
type MutationBundle struct {
	BundleID               string                     `json:"bundle_id"`
	Repository             string                     `json:"repository"`
	ResourceKind           MutationResourceKind       `json:"resource_kind,omitempty"`
	ResourceID             string                     `json:"resource_id,omitempty"`
	TaskID                 string                     `json:"task_id,omitempty"`
	Unchanged              bool                       `json:"unchanged,omitempty"`
	Operations             []PreparedOperation        `json:"operations,omitempty"`
	CheckpointEvent        *gonostr.Event             `json:"checkpoint_event,omitempty"`
	EntityEvent            *gonostr.Event             `json:"entity_event,omitempty"`
	CompatibilityEvent     *gonostr.Event             `json:"compatibility_event,omitempty"`
	AuxiliaryEvents        []BundleEvent              `json:"auxiliary_events,omitempty"`
	ResultCheckpoint       protocol.TaskCheckpointV3  `json:"result_checkpoint"`
	ResultReplayBasis      materializer.ReplayBasis   `json:"result_replay_basis"`
	ResultIssue            *beadspb.Issue             `json:"result_issue,omitempty"`
	ResultMemory           *protocol.MemorySnapshotV1 `json:"result_memory,omitempty"`
	ResultFormula          *protocol.FormulaV1        `json:"result_formula,omitempty"`
	ResultMolecule         *protocol.MoleculeRunV1    `json:"result_molecule,omitempty"`
	MemoryReplayBasis      json.RawMessage            `json:"memory_replay_basis,omitempty"`
	MemoryPreviousDigest   string                     `json:"memory_previous_digest,omitempty"`
	ExpectedFrontier       []string                   `json:"expected_frontier"`
	ExpectedSnapshotDigest string                     `json:"expected_snapshot_digest"`
	CompatibilityRevision  string                     `json:"compatibility_revision"`
	LegacyResult           json.RawMessage            `json:"legacy_result,omitempty"`
	DependencyValidation   *dependency.ValidatedDelta `json:"dependency_validation,omitempty"`
}

// TaskMutationPlanRequest supplies all deterministic inputs required to sign and
// dry-run one A1 bundle.
type TaskMutationPlanRequest struct {
	Intent                         TaskMutationIntent
	Config                         materializer.Config
	Signer                         nip34.Signer
	Authorization                  materializer.AuthorizationDecision
	CurrentCheckpointEvent         *gonostr.Event
	CurrentCheckpointAuthorization materializer.AuthorizationDecision
}

// PlanTaskMutation compiles, signs, applies, snapshots, and projects one task
// mutation without publishing it or changing durable state.
func PlanTaskMutation(ctx context.Context, request TaskMutationPlanRequest) (*MutationBundle, error) {
	if ctx == nil {
		return nil, fmt.Errorf("context is required")
	}
	if request.Signer == nil {
		return nil, fmt.Errorf("signer is required")
	}
	intent := request.Intent
	var fold *materializer.TaskMaterializer
	var current protocol.TaskStateV3
	var basis *materializer.ReplayBasis
	var err error
	if request.CurrentCheckpointEvent != nil {
		if intent.ReplayBasis == nil {
			return nil, fmt.Errorf("exact replay basis is required with a current checkpoint")
		}
		fold, err = materializer.RestoreTask(request.Config, request.CurrentCheckpointEvent, intent.ReplayBasis, request.CurrentCheckpointAuthorization)
		if err != nil {
			return nil, fmt.Errorf("restore current materializer state: %w", err)
		}
		checkpoint, validateErr := protocol.ValidateTaskCheckpointEvent(request.CurrentCheckpointEvent)
		if validateErr != nil {
			return nil, validateErr
		}
		current = checkpoint.Task
		basisCopy := *intent.ReplayBasis
		basis = &basisCopy
	} else {
		if intent.Desired == nil {
			return nil, fmt.Errorf("desired issue is required")
		}
		fold, err = materializer.NewTask(materializer.TaskCoordinate{Repository: intent.Repository, TaskID: intent.Desired.Id}, request.Config)
		if err != nil {
			return nil, err
		}
		// Without a paired signed checkpoint and exact basis there is no local V3
		// state to continue. Compile a deterministic seed from the desired V2
		// issue rather than pretending legacy state has reducer provenance.
		current = protocol.TaskStateV3{}
		basis = nil
	}
	intent.Current, intent.ReplayBasis = current, basis
	operations, err := CompileTaskMutation(intent)
	if err != nil {
		return nil, err
	}
	bundle := &MutationBundle{
		BundleID:   stableMutationID("bundle", intent.CommandID, intent.Repository, intent.Desired.Id),
		Repository: intent.Repository, ResourceKind: ResourceKindTask, ResourceID: intent.Desired.Id, TaskID: intent.Desired.Id,
	}
	if intent.DependencyDelta != nil {
		if !intent.DependencyDelta.Empty() && (strings.TrimSpace(intent.DependencySnapshotToken) == "" || strings.TrimSpace(intent.DependencyPolicyRevision) == "") {
			return nil, fmt.Errorf("dependency delta requires validated snapshot and policy evidence")
		}
		expectedFrontier := ""
		if request.CurrentCheckpointEvent != nil {
			checkpoint, validateErr := protocol.ValidateTaskCheckpointEvent(request.CurrentCheckpointEvent)
			if validateErr != nil {
				return nil, validateErr
			}
			expectedFrontier = checkpoint.FrontierDigest
		}
		bundle.DependencyValidation = &dependency.ValidatedDelta{
			Repository: intent.Repository, SourceTaskID: intent.Desired.Id,
			ExpectedFrontierDigest: expectedFrontier, Delta: *intent.DependencyDelta,
			SnapshotToken: intent.DependencySnapshotToken, PolicyRevision: intent.DependencyPolicyRevision,
		}
	}
	if len(operations) == 0 && request.CurrentCheckpointEvent != nil {
		checkpoint, validateErr := protocol.ValidateTaskCheckpointEvent(request.CurrentCheckpointEvent)
		if validateErr != nil {
			return nil, validateErr
		}
		issue, projectErr := materializer.ProjectV3ToV2(checkpoint.Task)
		if projectErr != nil {
			return nil, fmt.Errorf("project unchanged V3 checkpoint to V2: %w", projectErr)
		}
		checkpointJSON, _ := json.Marshal(checkpoint)
		digest := sha256.Sum256(checkpointJSON)
		bundle.Unchanged = true
		bundle.CheckpointEvent = cloneBundleEventPointer(request.CurrentCheckpointEvent)
		bundle.ResultCheckpoint = *checkpoint
		bundle.ResultReplayBasis = *intent.ReplayBasis
		bundle.ResultIssue = proto.Clone(issue).(*beadspb.Issue)
		bundle.ExpectedFrontier = append([]string(nil), checkpoint.Frontier...)
		bundle.ExpectedSnapshotDigest = hex.EncodeToString(digest[:])
		bundle.CompatibilityRevision = checkpoint.CompatibilityRevision
		return cloneMutationBundle(bundle), nil
	}
	if err := applyMutationOperations(ctx, bundle, fold, operations, intent.At, request.Signer, request.Authorization); err != nil {
		return nil, err
	}
	if err := finalizeMutationBundle(ctx, bundle, fold, intent.At, request.Signer); err != nil {
		return nil, err
	}
	bundle.Unchanged = len(operations) == 0
	return cloneMutationBundle(bundle), nil
}

func applyMutationOperations(ctx context.Context, bundle *MutationBundle, fold *materializer.TaskMaterializer, operations []protocol.Operation, at time.Time, signer nip34.Signer, authorization materializer.AuthorizationDecision) error {
	parents := fold.Frontier()
	for ordinal, operation := range operations {
		operation.Parents = append(operation.Parents, parents...)
		operation.Parents = cleanStrings(operation.Parents)
		sort.Strings(operation.Parents)
		event, err := nip34.BuildManifestOperationEvent(operation, at)
		if err != nil {
			return fmt.Errorf("build operation %d: %w", ordinal, err)
		}
		if err := signer.SignEvent(ctx, event); err != nil {
			return fmt.Errorf("sign operation %d: %w", ordinal, err)
		}
		if event.ID == gonostr.ZeroID || event.PubKey.Hex() == strings.Repeat("0", 64) || !casnostr.VerifyEvent((*casnostr.Event)(event)) {
			return fmt.Errorf("signer did not produce a valid operation identity/signature")
		}
		result := fold.Apply(event, authorization)
		if result.Status != materializer.StatusApplied || result.Duplicate || len(result.Cascade) != 0 {
			if result.Rejection != nil {
				return fmt.Errorf("apply operation %d: %s: %s", ordinal, result.Rejection.Code, result.Rejection.Message)
			}
			return fmt.Errorf("apply operation %d returned %s", ordinal, result.Status)
		}
		bundle.Operations = append(bundle.Operations, PreparedOperation{
			Event: cloneBundleEvent(*event), Authorization: cloneBundleAuthorization(authorization), LogicalOrdinal: ordinal,
		})
		parents = []string{event.ID.Hex()}
	}
	return nil
}

func finalizeMutationBundle(ctx context.Context, bundle *MutationBundle, fold *materializer.TaskMaterializer, at time.Time, signer nip34.Signer) error {
	checkpoint, err := fold.Snapshot()
	if err != nil {
		return fmt.Errorf("snapshot planned materializer: %w", err)
	}
	replayBasis, err := fold.ExportReplayBasis()
	if err != nil {
		return fmt.Errorf("export planned replay basis: %w", err)
	}
	checkpointEvent, err := nip34.BuildManifestCheckpointEvent(checkpoint, at)
	if err != nil {
		return err
	}
	if err := signer.SignEvent(ctx, checkpointEvent); err != nil {
		return fmt.Errorf("sign checkpoint: %w", err)
	}
	if !casnostr.VerifyEvent((*casnostr.Event)(checkpointEvent)) {
		return fmt.Errorf("signer did not produce a valid checkpoint identity/signature")
	}
	issue, err := materializer.ProjectV3ToV2(checkpoint.Task)
	if err != nil {
		return fmt.Errorf("project V3 checkpoint to V2: %w", err)
	}
	compatibilityEvent, err := nip34.BuildTaskStateEvent(issue, checkpointEvent.PubKey.Hex(), at)
	if err != nil {
		return fmt.Errorf("build V2 compatibility event: %w", err)
	}
	if err := signer.SignEvent(ctx, compatibilityEvent); err != nil {
		return fmt.Errorf("sign V2 compatibility event: %w", err)
	}
	if !casnostr.VerifyEvent((*casnostr.Event)(compatibilityEvent)) {
		return fmt.Errorf("signer did not produce a valid V2 compatibility identity/signature")
	}
	checkpointJSON, _ := json.Marshal(checkpoint)
	bundle.CheckpointEvent = cloneBundleEventPointer(checkpointEvent)
	bundle.CompatibilityEvent = cloneBundleEventPointer(compatibilityEvent)
	bundle.ResultCheckpoint = checkpoint
	bundle.ResultReplayBasis = replayBasis
	bundle.ResultIssue = proto.Clone(issue).(*beadspb.Issue)
	bundle.ExpectedFrontier = append([]string(nil), checkpoint.Frontier...)
	digest := sha256.Sum256(checkpointJSON)
	bundle.ExpectedSnapshotDigest = hex.EncodeToString(digest[:])
	bundle.CompatibilityRevision = checkpoint.CompatibilityRevision
	return nil
}

func cloneMutationBundle(input *MutationBundle) *MutationBundle {
	if input == nil {
		return nil
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return nil
	}
	var output MutationBundle
	if json.Unmarshal(raw, &output) != nil {
		return nil
	}
	return &output
}

func cloneBundleEventPointer(input *gonostr.Event) *gonostr.Event {
	if input == nil {
		return nil
	}
	copy := cloneBundleEvent(*input)
	return &copy
}

func cloneBundleEvent(input gonostr.Event) gonostr.Event {
	input.Tags = append(gonostr.Tags(nil), input.Tags...)
	for i := range input.Tags {
		input.Tags[i] = append(gonostr.Tag(nil), input.Tags[i]...)
	}
	return input
}

func cloneBundleAuthorization(input materializer.AuthorizationDecision) materializer.AuthorizationDecision {
	input.Capabilities = append([]materializer.AuthorityCapability(nil), input.Capabilities...)
	return input
}
