package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/dependency"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
	"google.golang.org/protobuf/proto"
)

const conflictErrorCode = -32009

// ConflictErrorCode is the stable JSON-RPC code returned for CAS and lease conflicts.
const ConflictErrorCode = conflictErrorCode

// v3AuthorityFallbackCode is the stable JSON-RPC code returned in
// v3-authoritative mode when a mutation would fall back to a V2 base because no
// V3 checkpoint exists. It is distinct from a conflict, a not-found, and the
// generic internal error so a caller can route on it.
const v3AuthorityFallbackCode = -32012

// TaskRecord is the current canonical task plus the event that established it.
type TaskRecord struct {
	Issue     *beadspb.Issue
	EventID   string
	CreatedAt time.Time
	event     *gonostr.Event
}

// QueueLease is a durable reservation of one queue item.
type QueueLease struct {
	TaskID    string    `json:"task_id"`
	Worker    string    `json:"worker"`
	LeaseID   string    `json:"lease_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// QueueRecord is the current canonical queue collection and its reservations.
type QueueRecord struct {
	TaskIDs   []string
	Leases    []QueueLease
	EventID   string
	CreatedAt time.Time
}

type TaskMutationResult struct {
	Issue         *beadspb.Issue
	ProtocolDelta *TaskProtocolDelta
	Delete        bool
	Unchanged     bool
}

type QueueMutationResult struct {
	Queue     *QueueRecord
	Unchanged bool
}

type TaskMutation func(current *TaskRecord) (TaskMutationResult, error)
type QueueMutation func(current *QueueRecord) (QueueMutationResult, error)

// TaskMutationRequest supplies immutable command and policy inputs to task
// preparation. No publication or local-state mutation occurs during preparation.
type TaskMutationRequest struct {
	CommandID           string
	Repository          string
	TaskID              string
	ExpectedBaseEventID string
	// ExpectedFrontierDigest is the optional strict-V3 base a caller may cite
	// alongside base_event_id.
	//
	// base_event_id is normally the V2 compatibility revision, which by
	// contract does not move when a mutation writes only V3-only state. Two
	// callers holding the same compatibility revision can therefore both write
	// a V3-only field such as design, and the second write causally descends
	// from the first and discards it as a last-writer-wins register without
	// producing a conflict record. This token closes that hole: it is the
	// causal frontier digest the winning checkpoint published, so it moves on
	// every operation, including the ones the compatibility revision ignores.
	//
	// It is checked when present and ignored when absent, so a V2 client that
	// has never heard of it behaves exactly as it did before.
	// See docs/designs/compatibility-revision-cas-contract.md.
	ExpectedFrontierDigest  string
	At                      time.Time
	Policy                  PolicyReference
	DeleteReason            string
	ExplicitDependencyDelta *dependency.EdgeDelta
	Import                  *protocol.ImportMetadata
	// Actor is the resolved authority behind a caller-driven mutation. It is
	// nil for internal callers (imports, molecule lifecycle), which carry the
	// service's own authority rather than a request's.
	Actor          *TaskWorkflowActor
	GrantReference string
}

// CommentMutationRequest supplies immutable command, policy, and typed payload
// inputs for one protocol-native comment operation. Import is reserved for
// internal migration callers; the public RPC/CLI surface never populates it.
type CommentMutationRequest struct {
	CommandID         string
	Repository        string
	TaskID            string
	BaseEventID       string
	At                time.Time
	Policy            PolicyReference
	Payload           protocol.CommentAppendPayload
	ModeratorOverride bool
	GrantReference    string
	Import            *protocol.ImportMetadata
}

// CommentPreparingLedger is the additive V3-only preparation seam. Keeping it
// separate from PreparingLedger preserves every existing ledger contract.
type CommentPreparingLedger interface {
	PrepareCommentMutation(context.Context, CommentMutationRequest) (*MutationBundle, error)
}

// QueueMutationRequest supplies immutable inputs for a recoverable queue plan.
type QueueMutationRequest struct {
	CommandID  string
	Repository string
	Queue      string
	At         time.Time
}

// ClaimMutationRequest identifies both resources participating in an atomic
// claim plan. Queue is empty for direct task claims; TaskID is empty for
// claim-next selection.
type ClaimMutationRequest struct {
	Repository        string
	Queue             string
	TaskID            string
	Worker            string
	RequestedDuration time.Duration
	CommandEventID    string
	CallerPubKey      string
	At                time.Time
}

// ClaimResources is one exact planning snapshot acquired under repository,
// optional queue, then task locks in that order.
type ClaimResources struct {
	Queue            *QueueRecord
	Task             *TaskRecord
	StoredState      *StoredMaterializerState
	Frontier         []string
	ActiveGrant      *coordination.ClaimGrant
	EventualRequests []coordination.EventualClaimRequest
	PendingBundleID  string
}

// ClaimMutationResult couples the canonical task bundle and its optional queue
// compatibility projection. Both are derived from the same locked snapshot.
type ClaimMutationResult struct {
	Bundle *MutationBundle
	Queue  *QueueRecord
}

type ClaimMutation func(ClaimResources) (ClaimMutationResult, error)

// ClaimPreparingLedger is the B2-only two-resource preparation seam. B3 wires
// handlers to it; legacy Ledger implementations are intentionally unaffected.
type ClaimPreparingLedger interface {
	PrepareClaimMutation(context.Context, ClaimMutationRequest, ClaimMutation) (*MutationBundle, error)
}

// PreparingLedger extends the legacy read/mutation surface with dry-run signed
// plans. Production dual-write execution requires this interface; HandleIntent
// retains the legacy methods only as a journal-disabled compatibility wrapper.
type PreparingLedger interface {
	Ledger
	PrepareTaskMutation(ctx context.Context, request TaskMutationRequest, mutate TaskMutation) (*MutationBundle, error)
	PrepareQueueMutation(ctx context.Context, request QueueMutationRequest, mutate QueueMutation) (*MutationBundle, error)
}

// Ledger exposes atomic resource mutations. Implementations must invoke the
// callback and publish/store its result while holding the resource lock.
type Ledger interface {
	GetTask(ctx context.Context, id string) (*beadspb.Issue, error)
	MutateTask(ctx context.Context, id string, mutate TaskMutation) (*TaskRecord, error)
	GetQueue(ctx context.Context, repoAddr, queue string) (*QueueRecord, error)
	MutateQueue(ctx context.Context, repoAddr, queue string, mutate QueueMutation) (*QueueRecord, error)
}

// ConflictError is serialized as a structured JSON-RPC conflict response.
type ConflictError struct {
	Resource        string   `json:"resource"`
	Reason          string   `json:"reason"`
	ExpectedEventID string   `json:"expected_event_id,omitempty"`
	ActualEventID   string   `json:"actual_event_id,omitempty"`
	Assignee        string   `json:"assignee,omitempty"`
	Status          string   `json:"status,omitempty"`
	GrantEventID    string   `json:"grant_event_id,omitempty"`
	Worker          string   `json:"worker,omitempty"`
	LeaseID         string   `json:"lease_id,omitempty"`
	ExpiresAt       string   `json:"expires_at,omitempty"`
	EdgeID          string   `json:"edge_id,omitempty"`
	Relation        string   `json:"relation,omitempty"`
	Path            []string `json:"path,omitempty"`
}

func (e *ConflictError) Error() string {
	if e == nil {
		return "conflict"
	}
	return fmt.Sprintf("%s conflict: %s", e.Resource, e.Reason)
}

func (e *ConflictError) responseData() json.RawMessage {
	data, _ := json.Marshal(e)
	return data
}

func requireBaseParam(params map[string]any) (string, error) {
	raw, ok := params["base_event_id"]
	if !ok {
		return "", fmt.Errorf("base_event_id is required")
	}
	return strings.TrimSpace(fmt.Sprint(raw)), nil
}

// checkTaskBase enforces the caller's compare-and-set against the task state
// this coordinator holds.
//
// A base names one revision in either of the two vocabularies that identify the
// same state: the canonical V2 event ID a legacy client observed, or the
// material revision of that projection, which is what a V3 checkpoint publishes
// as its compatibility revision and what an index-backed client can cite. Both
// are recomputed here from authoritative state, so neither weakens the check --
// and refusing the second would refuse every mutation from a client whose only
// view of a task is the V3 projection.
func checkTaskBase(current *TaskRecord, expected string) error {
	actual := ""
	if current != nil {
		actual = current.EventID
	}
	if expected != actual && expected != "" && current != nil && expected == taskCompatibilityRevision(current.Issue) {
		return nil
	}
	if expected != actual {
		err := &ConflictError{Resource: "task", Reason: "stale_revision", ExpectedEventID: expected, ActualEventID: actual}
		if current != nil && current.Issue != nil {
			err.Assignee = current.Issue.Assignee
			err.Status = nip34.StatusString(current.Issue.Status)
		}
		return err
	}
	return nil
}

// taskCompatibilityRevision is the material revision of one task's V2
// projection: the same value V2CompatibilityRevision derives from V3 state and
// a checkpoint publishes, computed here from the canonical V2 document.
func taskCompatibilityRevision(issue *beadspb.Issue) string {
	if issue == nil {
		return ""
	}
	normalized, err := normalizeTaskIssue(issue)
	if err != nil {
		return ""
	}
	document, err := taskmodel.FromProto(normalized)
	if err != nil {
		return ""
	}
	return taskmodel.MaterialRevision(document)
}

func checkQueueBase(current *QueueRecord, expected string) error {
	actual := ""
	if current != nil {
		actual = current.EventID
	}
	if expected != actual {
		return &ConflictError{Resource: "queue", Reason: "stale_revision", ExpectedEventID: expected, ActualEventID: actual}
	}
	return nil
}

func cloneIssue(issue *beadspb.Issue) *beadspb.Issue {
	if issue == nil {
		return nil
	}
	return proto.Clone(issue).(*beadspb.Issue)
}

func cloneTaskRecord(record *TaskRecord) *TaskRecord {
	if record == nil {
		return nil
	}
	out := *record
	out.Issue = cloneIssue(record.Issue)
	if record.event != nil {
		copied := *record.event
		out.event = &copied
	}
	return &out
}

func cloneClaimResources(resources ClaimResources) ClaimResources {
	resources.Queue = cloneQueueRecord(resources.Queue)
	resources.Task = cloneTaskRecord(resources.Task)
	if resources.StoredState != nil {
		stored := *resources.StoredState
		stored.CheckpointEvent = cloneBundleEvent(stored.CheckpointEvent)
		stored.CheckpointJSON = append([]byte(nil), stored.CheckpointJSON...)
		stored.ReplayBasisJSON = append([]byte(nil), stored.ReplayBasisJSON...)
		resources.StoredState = &stored
	}
	resources.Frontier = append([]string(nil), resources.Frontier...)
	if resources.ActiveGrant != nil {
		grant := *resources.ActiveGrant
		grant.Frontier = append([]string(nil), grant.Frontier...)
		resources.ActiveGrant = &grant
	}
	resources.EventualRequests = append([]coordination.EventualClaimRequest(nil), resources.EventualRequests...)
	return resources
}

func cloneQueueRecord(record *QueueRecord) *QueueRecord {
	if record == nil {
		return nil
	}
	out := *record
	out.TaskIDs = append([]string(nil), record.TaskIDs...)
	out.Leases = append([]QueueLease(nil), record.Leases...)
	return &out
}

func activeQueueLeases(record *QueueRecord, now time.Time) []QueueLease {
	if record == nil {
		return nil
	}
	out := make([]QueueLease, 0, len(record.Leases))
	for _, lease := range record.Leases {
		if lease.TaskID != "" && lease.Worker != "" && lease.LeaseID != "" && lease.ExpiresAt.After(now) {
			out = append(out, lease)
		}
	}
	return out
}

func availableQueueIDs(record *QueueRecord, now time.Time) []string {
	if record == nil {
		return nil
	}
	leased := make(map[string]struct{}, len(record.Leases))
	for _, lease := range activeQueueLeases(record, now) {
		leased[lease.TaskID] = struct{}{}
	}
	out := make([]string, 0, len(record.TaskIDs))
	for _, id := range record.TaskIDs {
		if _, ok := leased[id]; !ok {
			out = append(out, id)
		}
	}
	return out
}

func eventID(ev *gonostr.Event) string {
	if ev == nil {
		return ""
	}
	return ev.ID.Hex()
}
