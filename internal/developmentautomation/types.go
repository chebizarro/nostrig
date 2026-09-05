// Package developmentautomation implements the forge-neutral, relay-only
// development automation runtime. Adapters and command wiring live outside this
// package; this package has no privileged coordinator or projection write path.
package developmentautomation

import (
	"context"
	"errors"
	"time"

	"github.com/chebizarro/nostrig/internal/integrationsdk"
)

// ActionState is the closed automation journal state vocabulary.
type ActionState string

const (
	ActionObserved     ActionState = "observed"
	ActionSigned       ActionState = "signed"
	ActionPublished    ActionState = "published"
	ActionMaterialized ActionState = "materialized"
	ActionConflicted   ActionState = "conflicted"
	ActionRejected     ActionState = "rejected"
	ActionSuppressed   ActionState = "suppressed"
	ActionBlocked      ActionState = "blocked"
)

var validActionStates = map[ActionState]struct{}{
	ActionObserved: {}, ActionSigned: {}, ActionPublished: {}, ActionMaterialized: {},
	ActionConflicted: {}, ActionRejected: {}, ActionSuppressed: {}, ActionBlocked: {},
}

func (s ActionState) Valid() bool { _, ok := validActionStates[s]; return ok }

// SDK aliases preserve the developmentautomation API while making the adapter
// contract authoritative in integrationsdk.
type SourceReference = integrationsdk.SourceReference
type Observation = integrationsdk.Observation
type ObservationSource = integrationsdk.ObservationSource
type ObservationBatch = integrationsdk.ObservationBatch
type ObservationCursor = integrationsdk.Cursor
type ForgeWriter = integrationsdk.ForgeWriter
type ForgeWrite = integrationsdk.ForgeWrite
type ForgeWriteReceipt = integrationsdk.ForgeWriteReceipt

// PlannedAction contains only an existing taskfabric operation and its exact
// local-evidence pins. ActionKey is the durable idempotency key.
type PlannedAction struct {
	ActionKey           string                    `json:"action_key"`
	Source              SourceReference           `json:"source"`
	CLIOperation        string                    `json:"cli_operation"`
	Method              string                    `json:"method"`
	Repository          string                    `json:"repository"`
	Params              map[string]any            `json:"params"`
	ExpectedOperationID string                    `json:"expected_operation_id"`
	TaskCheckpoint      string                    `json:"task_checkpoint,omitempty"`
	Workflow            string                    `json:"workflow,omitempty"`
	WorkflowEventID     string                    `json:"workflow_event_id,omitempty"`
	PolicyEventID       string                    `json:"policy_event_id,omitempty"`
	GrantReference      string                    `json:"grant_reference"`
	ExpectedLifecycle   *ExpectedLifecycleResult  `json:"expected_lifecycle,omitempty"`
	CI                  *CIActionEvidence         `json:"ci,omitempty"`
	ParentSuggestion    *ParentSuggestionEvidence `json:"parent_suggestion,omitempty"`
	Routing             *RoutingActionEvidence    `json:"routing,omitempty"`
}

type ExpectedLifecycleResult struct {
	WorkflowStateID string `json:"workflow_state_id"`
	Status          string `json:"status"`
	StatusCategory  string `json:"status_category"`
	Reason          string `json:"reason,omitempty"`
}

type CIActionEvidence struct {
	CommitSHA    string          `json:"commit_sha"`
	Digest       string          `json:"digest"`
	Conclusion   CIConclusion    `json:"conclusion"`
	Observations []CIObservation `json:"observations"`
}

// PreparedArtifact is the exact caller-signed NIP-59 artifact set retained by
// the sidecar. Byte slices are copied at every interface boundary.
type PreparedArtifact struct {
	CLIOperation      string `json:"cli_operation"`
	InnerEventJSON    []byte `json:"inner_event_json"`
	GiftWrapEventJSON []byte `json:"gift_wrap_event_json"`
	RequestEventID    string `json:"request_event_id"`
	PublishedEventID  string `json:"published_event_id"`
	Recipient         string `json:"recipient"`
	CorrelationID     string `json:"correlation_id"`
}

// SafeError contains no decrypted request, signer secret, or source token.
type SafeError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ActionRecord is the restart-safe durable view of one planned action.
type ActionRecord struct {
	Action               PlannedAction     `json:"action"`
	State                ActionState       `json:"state"`
	Artifact             *PreparedArtifact `json:"artifact,omitempty"`
	AckEventID           string            `json:"ack_event_id,omitempty"`
	ACKOperationIDs      []string          `json:"ack_operation_ids,omitempty"`
	ResultingOperationID string            `json:"resulting_operation_id,omitempty"`
	MaterializedEventID  string            `json:"materialized_event_id,omitempty"`
	SafeError            *SafeError        `json:"safe_error,omitempty"`
	CreatedAt            time.Time         `json:"created_at"`
	UpdatedAt            time.Time         `json:"updated_at"`
}

type ForgeWriteState string

const (
	ForgeWritePending   ForgeWriteState = "pending"
	ForgeWriteRetryable ForgeWriteState = "retryable"
	ForgeWriteApplied   ForgeWriteState = "applied"
)

type ForgeWriteRecord struct {
	WriteKey            string             `json:"write_key"`
	ManifestActionKey   string             `json:"manifest_action_key"`
	MaterializedEventID string             `json:"materialized_event_id"`
	RepositoryBinding   string             `json:"repository_binding"`
	Provider            string             `json:"provider"`
	Kind                string             `json:"kind"`
	Write               ForgeWrite         `json:"write"`
	State               ForgeWriteState    `json:"state"`
	Receipt             *ForgeWriteReceipt `json:"receipt,omitempty"`
	SafeError           *SafeError         `json:"safe_error,omitempty"`
	Attempts            int                `json:"attempts"`
	CreatedAt           time.Time          `json:"created_at"`
	UpdatedAt           time.Time          `json:"updated_at"`
}

// RepositoryEvidence is a complete, single-snapshot proof used before signing.
type RepositoryEvidence struct {
	Complete          bool
	Repository        string
	Coordinator       string
	PolicyEventID     string
	GrantReference    string
	GrantState        string
	GrantPrincipal    string
	GrantMethods      []string
	GrantRepositories []string
	GrantRoles        []string
	WorkerIdentity    string
	ReviewerIdentity  string
	WorkflowRequired  bool
	TaskCheckpoint    string
	Workflow          string
	WorkflowEventID   string
	Generation        string
}

// PrincipalIdentity is resolved online through the existing cliapp signer
// rules. Production implementations therefore use NIP-46; config never holds a
// signer secret.
type PrincipalIdentity struct {
	Signer string
	Root   string
}

// Submission records transport metadata. Acknowledged is metadata only.
type Submission struct {
	Accepted             int
	Ambiguous            bool
	Acknowledged         bool
	AckEventID           string
	ResultingOperationID string
	OperationIDs         []string
	Conflict             bool
	Rejected             bool
	SafeError            *SafeError
}

var (
	ErrNotFound     = errors.New("automation action not found")
	ErrIntegrity    = errors.New("automation journal integrity failure")
	ErrTooNew       = errors.New("automation journal schema is newer than this binary")
	ErrDuplicateKey = errors.New("automation action key already stores different input")
)

// Planner converts complete local observations into existing operations.
type Planner interface {
	Plan(context.Context, Observation, RepositoryEvidence) ([]PlannedAction, error)
}

// ActionStore owns only operational recovery state, never projection authority.
type ActionStore interface {
	PutObserved(context.Context, PlannedAction, time.Time) (ActionRecord, bool, error)
	RecordSigned(context.Context, string, PreparedArtifact, time.Time) (ActionRecord, error)
	RecordSubmission(context.Context, string, Submission, time.Time) (ActionRecord, error)
	MarkMaterialized(context.Context, string, string, time.Time) (ActionRecord, error)
	GetAction(context.Context, string) (ActionRecord, error)
	ListActions(context.Context) ([]ActionRecord, error)
}

// SnapshotRepository supplies complete read-only local projection evidence and
// exact operation observation.
type SnapshotRepository interface {
	Evidence(context.Context, PlannedAction) (RepositoryEvidence, error)
	OperationObserved(context.Context, string, string) (bool, error)
}

// ExactResultSnapshotRepository additionally proves that the locally-applied
// result is the precise operation planned, including its CAS and authority pins.
type ExactResultSnapshotRepository interface {
	OperationMatches(context.Context, PlannedAction, string) (bool, error)
}

// CommandSubmitter is the only signing/publication seam. cmd/manifest wires it
// to cliapp ResolveSigner and prepared mutation transport.
type CommandSubmitter interface {
	ResolvePrincipal(context.Context) (PrincipalIdentity, error)
	Prepare(context.Context, PlannedAction) (PreparedArtifact, error)
	Submit(context.Context, PreparedArtifact) (Submission, error)
}
