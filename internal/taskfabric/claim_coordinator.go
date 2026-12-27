package taskfabric

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"google.golang.org/protobuf/proto"
)

const (
	ClaimStatusConfirmed            = "confirmed"
	ClaimStatusUnsafeUntilConfirmed = "unsafe_until_confirmed"
	ClaimStatusExisting             = "existing"
	ClaimStatusReleased             = "released"
)

// WorkerResolver maps a verified caller pubkey through the local ACL identity
// overlay. Returning an empty worker fails closed.
type WorkerResolver func(context.Context, string) (string, error)

type ClaimCoordinatorOptions struct {
	Ledger        ClaimPreparingLedger
	Policy        coordination.RepositoryPolicyResolver
	Signer        nip34.Signer
	Config        materializer.Config
	ResolveWorker WorkerResolver
	Clock         func() time.Time
}

// ClaimCommand is shared by direct claim and claim-next. Supplying Queue selects
// claim-next; otherwise TaskID is required.
type ClaimCommand struct {
	Repository         string
	Queue              string
	TaskID             string
	Worker             string
	RequestedDuration  time.Duration
	CommandEventID     string
	CallerPubKey       string
	ProjectV2Lifecycle bool
}

type AssignCommand struct {
	Repository         string
	TaskID             string
	Assignee           string
	LeaseSeconds       time.Duration
	CommandEventID     string
	CallerPubKey       string
	BaseEventID        string
	ProjectV2Lifecycle bool
	// Dispatch carries task/assign's execution-attempt contract into the same
	// bundle as the soft grant. Nil records no attempt; the handler populates it
	// so assign keeps recording agent_session_id/execution_attempt_id/branch.
	Dispatch *AssignDispatch
}

// AssignDispatch is the recordDispatch contract expressed for the coordinator:
// the soft-grant bundle also opens (and, on reassignment, supersedes prior)
// execution attempts and agent sessions as durable operations.
type AssignDispatch struct {
	AttemptID string
	SessionID string
	Branch    string
}

type ReleaseCommand struct {
	Repository         string
	Queue              string
	TaskID             string
	Worker             string
	LeaseID            string
	CommandEventID     string
	CallerPubKey       string
	ProjectV2Lifecycle bool
}

// ClaimPlan is the immutable B2 result consumed by the B3 handler wiring.
type ClaimPlan struct {
	Bundle             *MutationBundle           `json:"bundle,omitempty"`
	Policy             PolicyReference           `json:"policy"`
	Mode               protocol.CoordinationMode `json:"mode"`
	Confirmed          bool                      `json:"confirmed"`
	ClaimStatus        string                    `json:"claim_status"`
	Soft               bool                      `json:"soft,omitempty"` // advisory assign-set grant; a hard claim promotes it
	Worker             string                    `json:"worker"`
	TaskID             string                    `json:"task_id"`
	LeaseID            string                    `json:"lease_id,omitempty"`
	LeaseExpiresAt     time.Time                 `json:"lease_expires_at,omitempty"`
	RequestEventID     string                    `json:"request_event_id,omitempty"`
	GrantEventID       string                    `json:"grant_event_id,omitempty"`
	GrantFrontier      []string                  `json:"grant_frontier,omitempty"`
	CandidateRequestID string                    `json:"candidate_request_id,omitempty"`
	CandidateWorker    string                    `json:"candidate_worker,omitempty"`
}

// ExpiredClaimRequestError prevents retrying an old command identity from
// silently manufacturing a fresh lease after its original plan expires.
type ExpiredClaimRequestError struct {
	CommandEventID string
	LeaseID        string
	ExpiredAt      time.Time
}

func (e *ExpiredClaimRequestError) Error() string {
	return fmt.Sprintf("claim command %s expired at %s", e.CommandEventID, e.ExpiredAt.UTC().Format(time.RFC3339Nano))
}

type ClaimCoordinator struct {
	options      ClaimCoordinatorOptions
	clock        func() time.Time
	cacheMu      sync.RWMutex
	cache        map[string]*ClaimPlan
	pendingTasks map[string]*ClaimPlan
	repoLocks    sync.Map
}

func NewClaimCoordinator(options ClaimCoordinatorOptions) *ClaimCoordinator {
	clock := options.Clock
	if clock == nil {
		clock = time.Now
	}
	return &ClaimCoordinator{options: options, clock: clock, cache: make(map[string]*ClaimPlan), pendingTasks: make(map[string]*ClaimPlan)}
}

func (c *ClaimCoordinator) PrepareClaim(ctx context.Context, command ClaimCommand) (*ClaimPlan, error) {
	if c == nil || c.options.Ledger == nil || c.options.Policy == nil || c.options.Signer == nil {
		return nil, fmt.Errorf("claim coordinator ledger, policy resolver, and signer are required")
	}
	now := c.clock().UTC()
	command.Repository = strings.TrimSpace(command.Repository)
	command.Queue = strings.TrimSpace(command.Queue)
	command.TaskID = strings.TrimPrefix(strings.TrimSpace(command.TaskID), "task:")
	if command.Repository == "" || command.CommandEventID == "" || (command.Queue == "" && command.TaskID == "") {
		return nil, fmt.Errorf("claim repository, command event ID, and task or queue are required")
	}
	if err := validateCommandIdentity(command.CommandEventID, command.CallerPubKey); err != nil {
		return nil, err
	}
	lock := c.repositoryLock(command.Repository)
	lock.Lock()
	defer lock.Unlock()
	if cached, err := c.cachedPlan(command.CommandEventID, now); cached != nil || err != nil {
		return cached, err
	}
	resolved, err := c.options.Policy.ResolveCurrent(ctx, command.Repository)
	if err != nil {
		return nil, err
	}
	worker, err := c.resolveWorker(ctx, command.CallerPubKey, command.Worker)
	if err != nil {
		return nil, err
	}
	duration, err := claimDuration(command.RequestedDuration, resolved.Policy)
	if err != nil {
		return nil, err
	}
	request := ClaimMutationRequest{
		Repository: command.Repository, Queue: command.Queue, TaskID: command.TaskID,
		Worker: worker, RequestedDuration: duration, CommandEventID: command.CommandEventID,
		CallerPubKey: command.CallerPubKey, At: now,
	}
	var plan *ClaimPlan
	bundle, err := c.options.Ledger.PrepareClaimMutation(ctx, request, func(resources ClaimResources) (ClaimMutationResult, error) {
		if resources.Task == nil || resources.StoredState == nil {
			return ClaimMutationResult{}, fmt.Errorf("claim resources are incomplete")
		}
		if pending := c.pendingTaskPlan(command.Repository, resources.Task.Issue.Id, now); pending != nil {
			if pending.Worker != worker {
				return ClaimMutationResult{}, &ConflictError{
					Resource: "task", Reason: "active_claim", GrantEventID: pending.GrantEventID,
					Worker: pending.Worker, LeaseID: pending.LeaseID,
					ExpiresAt: pending.LeaseExpiresAt.UTC().Format(time.RFC3339Nano),
				}
			}
			// A soft (assign-set) pending grant held by this same worker promotes to
			// a hard grant, but only once the soft grant is durably visible as the
			// active grant: until then there is nothing to release, so re-planning
			// would emit a second grant and strand assignee_soft. A hard pending, or
			// a soft one not yet durable, short-circuits as the existing claim.
			softPromotable := pending.Soft && resources.ActiveGrant != nil &&
				resources.ActiveGrant.ActiveAt(now) && resources.ActiveGrant.Soft &&
				resources.ActiveGrant.Worker == worker
			if !softPromotable {
				unchanged := &MutationBundle{BundleID: resources.PendingBundleID, Repository: command.Repository, TaskID: resources.Task.Issue.Id, Unchanged: true}
				plan = cloneClaimPlan(pending)
				plan.ClaimStatus = ClaimStatusExisting
				return ClaimMutationResult{Bundle: unchanged}, nil
			}
		}
		if resources.ActiveGrant != nil && resources.ActiveGrant.ActiveAt(now) {
			if resources.ActiveGrant.Worker != worker {
				return ClaimMutationResult{}, &ConflictError{
					Resource: "task", Reason: "active_claim", GrantEventID: resources.ActiveGrant.EventID,
					Worker: resources.ActiveGrant.Worker, LeaseID: resources.ActiveGrant.LeaseID,
					ExpiresAt: resources.ActiveGrant.ExpiresAt.UTC().Format(time.RFC3339Nano),
				}
			}
			if !resources.ActiveGrant.Soft {
				unchanged := &MutationBundle{BundleID: resources.PendingBundleID, Repository: command.Repository, TaskID: resources.Task.Issue.Id, Unchanged: true}
				plan = &ClaimPlan{
					Bundle: unchanged, Policy: policyReference(resolved), Mode: resolved.Policy.Coordination.Mode,
					Confirmed: true, ClaimStatus: ClaimStatusExisting, Worker: worker, TaskID: resources.Task.Issue.Id,
					LeaseID: resources.ActiveGrant.LeaseID, LeaseExpiresAt: resources.ActiveGrant.ExpiresAt,
					RequestEventID: resources.ActiveGrant.RequestEventID, GrantEventID: resources.ActiveGrant.EventID,
					GrantFrontier: append([]string(nil), resources.ActiveGrant.Frontier...),
				}
				return ClaimMutationResult{Bundle: unchanged}, nil
			}
		}
		claimBundle, metadata, err := c.planClaimOperations(ctx, resources, resolved, worker, duration, now, command.ProjectV2Lifecycle, claimMode{})
		if err != nil {
			return ClaimMutationResult{}, err
		}
		plan = metadata
		var queueResult *QueueRecord
		if resources.Queue != nil && plan.Confirmed {
			queueResult = cloneQueueRecord(resources.Queue)
			queueResult.Leases = activeQueueLeases(queueResult, now)
			filtered := queueResult.Leases[:0]
			for _, lease := range queueResult.Leases {
				if lease.TaskID != plan.TaskID {
					filtered = append(filtered, lease)
				}
			}
			queueResult.Leases = append(filtered, QueueLease{
				TaskID: plan.TaskID, Worker: plan.Worker, LeaseID: plan.LeaseID, ExpiresAt: plan.LeaseExpiresAt,
			})
		}
		return ClaimMutationResult{Bundle: claimBundle, Queue: queueResult}, nil
	})
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, fmt.Errorf("claim mutation produced no plan metadata")
	}
	plan.Bundle = bundle
	c.storePlan(command.CommandEventID, plan)
	if plan.Confirmed {
		c.storePendingTask(command.Repository, plan.TaskID, plan)
	}
	return cloneClaimPlan(plan), nil
}

func (c *ClaimCoordinator) PrepareRelease(ctx context.Context, command ReleaseCommand) (*ClaimPlan, error) {
	if c == nil || c.options.Ledger == nil || c.options.Policy == nil || c.options.Signer == nil {
		return nil, fmt.Errorf("claim coordinator ledger, policy resolver, and signer are required")
	}
	now := c.clock().UTC()
	command.Repository = strings.TrimSpace(command.Repository)
	command.Queue = strings.TrimSpace(command.Queue)
	command.TaskID = strings.TrimPrefix(strings.TrimSpace(command.TaskID), "task:")
	command.LeaseID = strings.TrimSpace(command.LeaseID)
	if command.Repository == "" || command.TaskID == "" || command.LeaseID == "" || command.CommandEventID == "" {
		return nil, fmt.Errorf("release repository, task, lease, and command event ID are required")
	}
	if err := validateCommandIdentity(command.CommandEventID, command.CallerPubKey); err != nil {
		return nil, err
	}
	lock := c.repositoryLock(command.Repository)
	lock.Lock()
	defer lock.Unlock()
	if cached, err := c.cachedPlan(command.CommandEventID, now); cached != nil || err != nil {
		return cached, err
	}
	resolved, err := c.options.Policy.ResolveCurrent(ctx, command.Repository)
	if err != nil {
		return nil, err
	}
	callerWorker, err := c.resolveWorker(ctx, command.CallerPubKey, command.Worker)
	if err != nil {
		return nil, err
	}
	duration, err := claimDuration(0, resolved.Policy)
	if err != nil {
		return nil, err
	}
	request := ClaimMutationRequest{
		Repository: command.Repository, Queue: command.Queue, TaskID: command.TaskID,
		Worker: callerWorker, RequestedDuration: duration, CommandEventID: command.CommandEventID,
		CallerPubKey: command.CallerPubKey, At: now,
	}
	var plan *ClaimPlan
	bundle, err := c.options.Ledger.PrepareClaimMutation(ctx, request, func(resources ClaimResources) (ClaimMutationResult, error) {
		grant := resources.ActiveGrant
		if grant == nil || grant.LeaseID != command.LeaseID {
			return ClaimMutationResult{}, &ConflictError{Resource: "task", Reason: "lease_not_current", LeaseID: command.LeaseID}
		}
		if callerWorker != grant.Worker {
			// The contract allows release by the lease worker or "a coordinator
			// declared by the current policy"; that coordinator is the single epoch
			// authority, so an epoch-unsafe policy grants no release authority.
			authority, epochErr := resolved.Policy.Coordination.EpochAuthority()
			if epochErr != nil || authority != command.CallerPubKey {
				return ClaimMutationResult{}, fmt.Errorf("release caller is neither lease worker nor the policy coordination authority")
			}
		}
		releaseBundle, metadata, err := c.planClaimOperations(ctx, resources, resolved, grant.Worker, duration, now, command.ProjectV2Lifecycle, claimMode{releaseOnly: true, releaseLeaseID: command.LeaseID})
		if err != nil {
			return ClaimMutationResult{}, err
		}
		plan = metadata
		var queueResult *QueueRecord
		if resources.Queue != nil {
			queueResult = cloneQueueRecord(resources.Queue)
			leases := activeQueueLeases(queueResult, now)
			queueResult.Leases = leases[:0]
			for _, lease := range leases {
				if lease.TaskID != grant.TaskID || lease.LeaseID != grant.LeaseID {
					queueResult.Leases = append(queueResult.Leases, lease)
				}
			}
		}
		return ClaimMutationResult{Bundle: releaseBundle, Queue: queueResult}, nil
	})
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, fmt.Errorf("release mutation produced no plan metadata")
	}
	plan.Bundle = bundle
	c.storePlan(command.CommandEventID, plan)
	c.clearPendingTask(command.Repository, plan.TaskID)
	return cloneClaimPlan(plan), nil
}

func (c *ClaimCoordinator) PrepareAssign(ctx context.Context, command AssignCommand) (*ClaimPlan, error) {
	if c == nil || c.options.Ledger == nil || c.options.Policy == nil || c.options.Signer == nil {
		return nil, fmt.Errorf("claim coordinator ledger, policy resolver, and signer are required")
	}
	now := c.clock().UTC()
	command.Repository = strings.TrimSpace(command.Repository)
	command.TaskID = strings.TrimPrefix(strings.TrimSpace(command.TaskID), "task:")
	command.Assignee = strings.TrimSpace(command.Assignee)
	if command.Repository == "" || command.TaskID == "" || command.Assignee == "" || command.CommandEventID == "" {
		return nil, fmt.Errorf("assign repository, task, assignee, and command event ID are required")
	}
	if err := validateCommandIdentity(command.CommandEventID, command.CallerPubKey); err != nil {
		return nil, err
	}
	lock := c.repositoryLock(command.Repository)
	lock.Lock()
	defer lock.Unlock()
	if cached, err := c.cachedPlan(command.CommandEventID, now); cached != nil || err != nil {
		return cached, err
	}
	resolved, err := c.options.Policy.ResolveCurrent(ctx, command.Repository)
	if err != nil {
		return nil, err
	}
	// An assign that names no lease window falls to the policy's assign default
	// when one is set, otherwise to the shared claim default via claimDuration.
	requestedLease := command.LeaseSeconds
	if requestedLease == 0 && resolved.Policy.Coordination.DefaultAssignLeaseSeconds > 0 {
		requestedLease = time.Duration(resolved.Policy.Coordination.DefaultAssignLeaseSeconds) * time.Second
	}
	duration, err := claimDuration(requestedLease, resolved.Policy)
	if err != nil {
		return nil, err
	}
	request := ClaimMutationRequest{
		Repository: command.Repository, TaskID: command.TaskID,
		Worker: command.Assignee, RequestedDuration: duration, CommandEventID: command.CommandEventID,
		CallerPubKey: command.CallerPubKey, At: now,
	}
	var plan *ClaimPlan
	bundle, err := c.options.Ledger.PrepareClaimMutation(ctx, request, func(resources ClaimResources) (ClaimMutationResult, error) {
		if resources.Task == nil || resources.StoredState == nil {
			return ClaimMutationResult{}, fmt.Errorf("assign resources are incomplete")
		}
		if resources.ActiveGrant != nil && resources.ActiveGrant.ActiveAt(now) {
			return ClaimMutationResult{}, &ConflictError{
				Resource: "task", Reason: "active_claim", GrantEventID: resources.ActiveGrant.EventID,
				Worker: resources.ActiveGrant.Worker, LeaseID: resources.ActiveGrant.LeaseID,
				ExpiresAt: resources.ActiveGrant.ExpiresAt.UTC().Format(time.RFC3339Nano),
			}
		}
		assignBundle, metadata, err := c.planClaimOperations(ctx, resources, resolved, command.Assignee, duration, now, command.ProjectV2Lifecycle, claimMode{soft: true, dispatch: command.Dispatch})
		if err != nil {
			return ClaimMutationResult{}, err
		}
		plan = metadata
		return ClaimMutationResult{Bundle: assignBundle}, nil
	})
	if err != nil {
		return nil, err
	}
	if plan == nil {
		return nil, fmt.Errorf("assign mutation produced no plan metadata")
	}
	plan.Bundle = bundle
	c.storePlan(command.CommandEventID, plan)
	if plan.Confirmed {
		c.storePendingTask(command.Repository, plan.TaskID, plan)
	}
	return cloneClaimPlan(plan), nil
}

// claimMode selects which plan planClaimOperations builds. releaseLeaseID is
// meaningful only when releaseOnly is set -- it overrides the lease being
// released -- and soft marks an assign-style soft claim.
type claimMode struct {
	releaseOnly    bool
	releaseLeaseID string
	soft           bool
	// dispatch, when set on a soft assign, records the execution attempt (and
	// supersedes prior ones) as operations inside the same claim bundle.
	dispatch *AssignDispatch
}

var errEpicClaim = errors.New("epic tasks are structural containers and cannot be claimed")

func (c *ClaimCoordinator) planClaimOperations(ctx context.Context, resources ClaimResources, resolved coordination.ResolvedPolicy, worker string, duration time.Duration, now time.Time, projectV2Lifecycle bool, mode claimMode) (*MutationBundle, *ClaimPlan, error) {
	stored := resources.StoredState
	fold, err := stored.Restore()
	if err != nil {
		return nil, nil, err
	}
	if !slices.Equal(fold.Frontier(), resources.Frontier) {
		return nil, nil, fmt.Errorf("claim frontier changed during planning")
	}
	// Only new hard claims are refused. Releases, soft assignments, and
	// replay of historical operations retain their existing semantics.
	if !mode.soft && !mode.releaseOnly {
		state, err := fold.State()
		if err != nil {
			return nil, nil, err
		}
		if protocol.IsEpicIssueType(state.IssueType) || protocol.IsEpicIssueType(resources.Task.Issue.IssueType) {
			return nil, nil, errEpicClaim
		}
	}
	at := time.Unix(now.Unix(), 0).UTC()
	checkpointTime := time.Unix(int64(stored.CheckpointEvent.CreatedAt), 0).UTC()
	if at.Unix() <= checkpointTime.Unix() {
		at = time.Unix(checkpointTime.Unix()+1, 0).UTC()
	}
	bundle := &MutationBundle{
		BundleID: resources.PendingBundleID, Repository: resolved.Repository, TaskID: resources.Task.Issue.Id,
	}
	policy := policyReference(resolved)
	authorizer := coordination.NewPolicyAuthorizer(c.options.Policy)
	appendOperation := func(operation protocol.Operation) (*gonostr.Event, error) {
		operation.Parents = append([]string(nil), fold.Frontier()...)
		event, err := nip34.BuildManifestOperationEvent(operation, at)
		if err != nil {
			return nil, err
		}
		if err := c.options.Signer.SignEvent(ctx, event); err != nil {
			return nil, err
		}
		if !casnostr.VerifyEvent((*casnostr.Event)(event)) {
			return nil, fmt.Errorf("claim signer produced an invalid operation")
		}
		decision, err := authorizer.DecideOperation(ctx, indexer.AuthorizedEvent{EventID: event.ID.Hex(), PubKey: event.PubKey.Hex(), CreatedAt: int64(event.CreatedAt), Kind: int(event.Kind), Repository: resolved.Repository, TaskID: resources.Task.Issue.Id}, operation)
		if err != nil {
			return nil, err
		}
		if decision.Outcome != materializer.AuthorizationAllow {
			return nil, fmt.Errorf("claim operation %s authorization: %s", operation.Op, decision.Reason)
		}
		result := fold.Apply(event, decision)
		if result.Status != materializer.StatusApplied || result.Duplicate || len(result.Cascade) != 0 {
			if result.Rejection != nil {
				return nil, fmt.Errorf("apply claim operation %s: %s: %s", operation.Op, result.Rejection.Code, result.Rejection.Message)
			}
			return nil, fmt.Errorf("apply claim operation %s returned %s", operation.Op, result.Status)
		}
		bundle.Operations = append(bundle.Operations, PreparedOperation{Event: cloneBundleEvent(*event), Authorization: cloneBundleAuthorization(decision), LogicalOrdinal: len(bundle.Operations)})
		return event, nil
	}
	baseOperation := func(name protocol.OperationName, payload any) protocol.Operation {
		value, _ := json.Marshal(payload)
		return protocol.Operation{
			Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: name,
			Repository: resolved.Repository, TaskID: resources.Task.Issue.Id,
			Policy: policy.Coordinate, PolicyEventID: policy.EventID, Value: value,
		}
	}

	if resources.ActiveGrant != nil && (!resources.ActiveGrant.ActiveAt(now) || mode.releaseOnly || (resources.ActiveGrant.Soft && !mode.soft)) {
		leaseID := resources.ActiveGrant.LeaseID
		if mode.releaseLeaseID != "" {
			leaseID = mode.releaseLeaseID
		}
		if _, err := appendOperation(baseOperation(protocol.OpClaimRelease, materializer.ClaimReleasePayload{
			Worker: resources.ActiveGrant.Worker, LeaseID: leaseID, Reason: releaseReason(mode.releaseOnly),
		})); err != nil {
			return nil, nil, err
		}
	}
	plan := &ClaimPlan{Policy: policy, Mode: resolved.Policy.Coordination.Mode, Worker: worker, TaskID: resources.Task.Issue.Id, Soft: mode.soft}
	if mode.releaseOnly {
		plan.ClaimStatus = ClaimStatusReleased
		plan.LeaseID = mode.releaseLeaseID
		if projectV2Lifecycle {
			if _, err := appendOperation(baseOperation(protocol.OpLifecycleTransition, materializer.LifecycleTransitionPayload{
				Status: "open", StatusCategory: protocol.StatusUnstarted,
			})); err != nil {
				return nil, nil, err
			}
		}
		if err := finalizeClaimBundle(ctx, c.options.Signer, authorizer, resolved, fold, bundle, at); err != nil {
			return nil, nil, err
		}
		return bundle, plan, nil
	}
	preRequestFrontier := append([]string(nil), fold.Frontier()...)
	requestEvent, err := appendOperation(baseOperation(protocol.OpClaimRequest, materializer.ClaimRequestPayload{Worker: worker}))
	if err != nil {
		return nil, nil, err
	}
	plan.RequestEventID = requestEvent.ID.Hex()
	if resolved.Policy.Coordination.Mode == protocol.CoordinationEventual {
		requests := append([]coordination.EventualClaimRequest(nil), resources.EventualRequests...)
		requests = append(requests, coordination.EventualClaimRequest{
			EventID: requestEvent.ID.Hex(), TaskID: resources.Task.Issue.Id, Worker: worker,
			CreatedAt: at, ExpiresAt: at.Add(duration),
		})
		candidate, found := coordination.SelectEventualWinner(requests, at)
		if !found {
			return nil, nil, fmt.Errorf("eventual claim produced no candidate")
		}
		plan.Confirmed = false
		plan.ClaimStatus = ClaimStatusUnsafeUntilConfirmed
		plan.CandidateRequestID, plan.CandidateWorker = candidate.EventID, candidate.Worker
	} else {
		leaseID, err := coordination.DeterministicLeaseID(resolved.EventID, resolved.Repository, resources.Task.Issue.Id, worker, requestEvent.ID.Hex())
		if err != nil {
			return nil, nil, err
		}
		expiresAt := at.Add(duration)
		grantOperation := baseOperation(protocol.OpClaimGrant, materializer.ClaimGrantPayload{
			Worker: worker, LeaseID: leaseID, ExpiresAt: expiresAt.Unix(),
			RequestEventID: requestEvent.ID.Hex(), Frontier: preRequestFrontier, Soft: mode.soft,
		})
		grantOperation.Parents = []string{requestEvent.ID.Hex()}
		// appendOperation always uses the fold frontier, which is exactly the
		// request event after a successful request application.
		grantEvent, err := appendOperation(grantOperation)
		if err != nil {
			return nil, nil, err
		}
		plan.Confirmed = true
		plan.ClaimStatus = ClaimStatusConfirmed
		plan.LeaseID, plan.LeaseExpiresAt = leaseID, expiresAt
		plan.GrantEventID = grantEvent.ID.Hex()
		plan.GrantFrontier = preRequestFrontier
		if projectV2Lifecycle {
			if _, err := appendOperation(baseOperation(protocol.OpLifecycleTransition, materializer.LifecycleTransitionPayload{
				Status: "in_progress", StatusCategory: protocol.StatusStarted,
			})); err != nil {
				return nil, nil, err
			}
		}
	}
	if mode.soft && mode.dispatch != nil {
		// The fold already carries request+grant; snapshotting here reads the
		// pre-dispatch attempt/session state (which those operations do not touch)
		// from the authoritative checkpoint rather than the stale ledger issue.
		pre, err := fold.Snapshot()
		if err != nil {
			return nil, nil, err
		}
		if err := appendAssignDispatch(pre.Task.ExecutionAttempts, pre.Task.AgentSessions, worker, *mode.dispatch, appendOperation, baseOperation); err != nil {
			return nil, nil, err
		}
	}
	if err := finalizeClaimBundle(ctx, c.options.Signer, authorizer, resolved, fold, bundle, at); err != nil {
		return nil, nil, err
	}
	return bundle, plan, nil
}

// appendAssignDispatch transcribes recordDispatch's execution-attempt/session
// contract into signed operations on the assign bundle. It reads the pre-mutation
// issue (the current durable state, before this bundle's operations) to decide
// which prior attempts to supersede, exactly as recordDispatch does over the same
// beadspb.Issue, so the projected V2 attempt/session shape matches the legacy path.
func appendAssignDispatch(attempts []protocol.TaskExecution, sessions []protocol.TaskAgentSession, worker string, dispatch AssignDispatch, appendOperation func(protocol.Operation) (*gonostr.Event, error), baseOperation func(protocol.OperationName, any) protocol.Operation) error {
	attemptID := strings.TrimSpace(dispatch.AttemptID)
	if attemptID == "" {
		return fmt.Errorf("assign dispatch requires an execution attempt id")
	}
	for _, attempt := range attempts {
		if attempt.ID != attemptID {
			continue
		}
		if attempt.Agent != worker || attempt.AgentSession != dispatch.SessionID || attempt.Branch != dispatch.Branch {
			return fmt.Errorf("execution attempt %s already exists with different dispatch data", attemptID)
		}
		if isTerminalAttemptStatus(attempt.Status) {
			return fmt.Errorf("execution attempt %s is already terminal", attemptID)
		}
		// This exact dispatch is already recorded and live: an idempotent replay
		// that records nothing further and supersedes nothing, matching
		// recordDispatch's early return. Any other non-terminal status is an assign
		// onto an already-acknowledged attempt and is refused.
		if attempt.Status == "dispatched" {
			return nil
		}
		return fmt.Errorf("execution attempt %s cannot transition from %s to dispatched", attemptID, attempt.Status)
	}
	cancelledSessions := map[string]bool{}
	for _, attempt := range attempts {
		if attempt.ID == attemptID || isTerminalAttemptStatus(attempt.Status) {
			continue
		}
		if _, err := appendOperation(baseOperation(protocol.OpExecutionEnd, materializer.ExecutionPayload{
			ID: attempt.ID, Status: executionAttemptStatusSuperseded, StatusReason: executionAttemptSupersededByPrefix + attemptID,
		})); err != nil {
			return err
		}
		if attempt.AgentSession == "" || attempt.AgentSession == dispatch.SessionID {
			continue
		}
		for _, session := range sessions {
			if session.ID != attempt.AgentSession || isTerminalSessionStatus(session.Status) || cancelledSessions[session.ID] {
				continue
			}
			if _, err := appendOperation(baseOperation(protocol.OpSessionEnd, materializer.AgentSessionPayload{
				ID: session.ID, Status: "cancelled",
			})); err != nil {
				return err
			}
			cancelledSessions[session.ID] = true
		}
	}
	// A session left active by nobody this dispatch superseded blocks the assign,
	// the same fail-closed guard recordDispatch applies after supersession.
	for _, session := range sessions {
		if isTerminalSessionStatus(session.Status) || cancelledSessions[session.ID] {
			continue
		}
		if session.ID != dispatch.SessionID {
			return fmt.Errorf("agent session %s is still active", session.ID)
		}
	}
	if dispatch.SessionID != "" {
		emitSession := true
		for _, session := range sessions {
			if session.ID != dispatch.SessionID {
				continue
			}
			if isTerminalSessionStatus(session.Status) {
				return fmt.Errorf("agent session %s is already terminal", dispatch.SessionID)
			}
			if session.Agent != worker {
				return fmt.Errorf("agent session %s belongs to another agent", dispatch.SessionID)
			}
			emitSession = false
		}
		if emitSession {
			if _, err := appendOperation(baseOperation(protocol.OpSessionStart, materializer.AgentSessionPayload{
				ID: dispatch.SessionID, Agent: worker,
			})); err != nil {
				return err
			}
		}
	}
	if _, err := appendOperation(baseOperation(protocol.OpExecutionStart, materializer.ExecutionPayload{
		ID: attemptID, Agent: worker, AgentSession: dispatch.SessionID, Status: "dispatched", Branch: dispatch.Branch,
	})); err != nil {
		return err
	}
	return nil
}

func finalizeClaimBundle(ctx context.Context, signer nip34.Signer, authorizer *coordination.PolicyAuthorizer, resolved coordination.ResolvedPolicy, fold *materializer.TaskMaterializer, bundle *MutationBundle, at time.Time) error {
	checkpoint, err := fold.Snapshot()
	if err != nil {
		return err
	}
	basis, err := fold.ExportReplayBasis()
	if err != nil {
		return err
	}
	checkpointEvent, err := nip34.BuildManifestCheckpointEvent(checkpoint, at)
	if err != nil {
		return err
	}
	if err := signer.SignEvent(ctx, checkpointEvent); err != nil {
		return err
	}
	if !casnostr.VerifyEvent((*casnostr.Event)(checkpointEvent)) {
		return fmt.Errorf("claim signer produced an invalid checkpoint")
	}
	checkpointDecision, err := authorizer.DecideCheckpoint(ctx, indexer.AuthorizedEvent{
		EventID: checkpointEvent.ID.Hex(), PubKey: checkpointEvent.PubKey.Hex(), CreatedAt: int64(checkpointEvent.CreatedAt),
		Kind: int(checkpointEvent.Kind), Repository: resolved.Repository, TaskID: bundle.TaskID,
	}, checkpoint)
	if err != nil {
		return err
	}
	if checkpointDecision.Outcome != materializer.AuthorizationAllow {
		return fmt.Errorf("claim checkpoint authorization: %s", checkpointDecision.Reason)
	}
	issue, err := materializer.ProjectV3ToV2(checkpoint.Task)
	if err != nil {
		return err
	}
	compatibilityEvent, err := nip34.BuildTaskStateEvent(issue, checkpointEvent.PubKey.Hex(), at)
	if err != nil {
		return err
	}
	if err := signer.SignEvent(ctx, compatibilityEvent); err != nil {
		return err
	}
	if !casnostr.VerifyEvent((*casnostr.Event)(compatibilityEvent)) {
		return fmt.Errorf("claim signer produced an invalid compatibility event")
	}
	checkpointJSON, _ := json.Marshal(checkpoint)
	digest := sha256.Sum256(checkpointJSON)
	bundle.CheckpointEvent = cloneBundleEventPointer(checkpointEvent)
	bundle.CompatibilityEvent = cloneBundleEventPointer(compatibilityEvent)
	bundle.ResultCheckpoint = checkpoint
	bundle.ResultReplayBasis = basis
	bundle.ResultIssue = proto.Clone(issue).(*beadspb.Issue)
	bundle.ExpectedFrontier = append([]string(nil), checkpoint.Frontier...)
	bundle.ExpectedSnapshotDigest = hex.EncodeToString(digest[:])
	bundle.CompatibilityRevision = checkpoint.CompatibilityRevision
	return nil
}

func (c *ClaimCoordinator) resolveWorker(ctx context.Context, caller, requested string) (string, error) {
	worker := strings.TrimSpace(caller)
	if c.options.ResolveWorker != nil {
		resolved, err := c.options.ResolveWorker(ctx, caller)
		if err != nil {
			return "", err
		}
		worker = strings.TrimSpace(resolved)
	}
	if worker == "" {
		return "", fmt.Errorf("local ACL worker identity is required")
	}
	if requested = strings.TrimSpace(requested); requested != "" && requested != worker {
		return "", fmt.Errorf("worker impersonation is not permitted")
	}
	return worker, nil
}

func claimDuration(requested time.Duration, policy protocol.RepositoryPolicy) (time.Duration, error) {
	if requested < 0 || requested%time.Second != 0 {
		return 0, fmt.Errorf("claim duration must be a non-negative whole number of seconds")
	}
	seconds := int64(requested / time.Second)
	if seconds == 0 {
		seconds = policy.Coordination.DefaultLeaseSeconds
	}
	if seconds <= 0 || seconds > policy.Coordination.MaxLeaseSeconds {
		return 0, fmt.Errorf("claim duration exceeds policy lease bounds")
	}
	return time.Duration(seconds) * time.Second, nil
}

func validateCommandIdentity(commandEventID, caller string) error {
	id, err := gonostr.IDFromHex(strings.TrimSpace(commandEventID))
	if err != nil || id.Hex() != strings.TrimSpace(commandEventID) {
		return fmt.Errorf("command event ID must be canonical lowercase hex")
	}
	key, err := gonostr.PubKeyFromHex(strings.TrimSpace(caller))
	if err != nil || key.Hex() != strings.TrimSpace(caller) {
		return fmt.Errorf("caller pubkey must be canonical lowercase hex")
	}
	return nil
}

func policyReference(resolved coordination.ResolvedPolicy) PolicyReference {
	return PolicyReference{Coordinate: resolved.PolicyCoordinate, EventID: resolved.EventID}
}

func releaseReason(explicit bool) string {
	if explicit {
		return "released"
	}
	return "expired"
}

func (c *ClaimCoordinator) repositoryLock(repository string) *sync.Mutex {
	lock, _ := c.repoLocks.LoadOrStore(repository, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

func (c *ClaimCoordinator) cachedPlan(commandEventID string, now time.Time) (*ClaimPlan, error) {
	c.cacheMu.RLock()
	plan := c.cache[commandEventID]
	c.cacheMu.RUnlock()
	if plan == nil {
		return nil, nil
	}
	if !plan.LeaseExpiresAt.IsZero() && !now.Before(plan.LeaseExpiresAt) && plan.ClaimStatus != ClaimStatusReleased {
		return nil, &ExpiredClaimRequestError{CommandEventID: commandEventID, LeaseID: plan.LeaseID, ExpiredAt: plan.LeaseExpiresAt}
	}
	return cloneClaimPlan(plan), nil
}

func (c *ClaimCoordinator) storePlan(commandEventID string, plan *ClaimPlan) {
	c.cacheMu.Lock()
	c.cache[commandEventID] = cloneClaimPlan(plan)
	c.cacheMu.Unlock()
}

func (c *ClaimCoordinator) pendingTaskPlan(repository, taskID string, now time.Time) *ClaimPlan {
	key := repository + "\x00" + taskID
	c.cacheMu.Lock()
	defer c.cacheMu.Unlock()
	plan := c.pendingTasks[key]
	if plan != nil && !plan.LeaseExpiresAt.IsZero() && !now.Before(plan.LeaseExpiresAt) {
		delete(c.pendingTasks, key)
		return nil
	}
	return cloneClaimPlan(plan)
}

func (c *ClaimCoordinator) storePendingTask(repository, taskID string, plan *ClaimPlan) {
	c.cacheMu.Lock()
	c.pendingTasks[repository+"\x00"+taskID] = cloneClaimPlan(plan)
	c.cacheMu.Unlock()
}

func (c *ClaimCoordinator) clearPendingTask(repository, taskID string) {
	c.cacheMu.Lock()
	delete(c.pendingTasks, repository+"\x00"+taskID)
	c.cacheMu.Unlock()
}

func cloneClaimPlan(plan *ClaimPlan) *ClaimPlan {
	if plan == nil {
		return nil
	}
	copy := *plan
	copy.Bundle = cloneMutationBundle(plan.Bundle)
	copy.GrantFrontier = append([]string(nil), plan.GrantFrontier...)
	return &copy
}
