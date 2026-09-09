package cliapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascontextvm "git.sharegap.net/cascadia/cascadia-go/contextvm"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/mutationqueue"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// QueuePolicy states how an invocation should behave when the authoritative
// coordinator cannot be reached.
type QueuePolicy string

const (
	// QueueNever is the default: the online path is unchanged and a failed
	// mutation stays failed.
	QueueNever QueuePolicy = ""
	// QueueAlways is an explicit --queue: never contact a relay at all.
	QueueAlways QueuePolicy = "always"
	// QueueWhenOffline queues only when publication is provably impossible —
	// no relay was configured, or no relay accepted the gift wrap. A partial
	// or acknowledged publication is never queued, because a relay may already
	// have made it authoritative and republishing later would be a second
	// submission of the same intent under a new envelope.
	QueueWhenOffline QueuePolicy = "when-offline"
)

// defaultLeaseTTL bounds one flush attempt's exclusive claim. It is derived
// from the response timeout so a crashed flusher's claim always expires after
// the attempt it was protecting could still have been live.
const defaultLeaseTTL = 5 * time.Minute

// QueueMutationRequest queues one already-built ContextVM request.
type QueueMutationRequest struct {
	Mutation      MutationRequest
	WorkspaceRoot string
	// Repository scopes reconciliation when the request itself carries no
	// repo_addr, which several task mutations legitimately omit because the
	// coordinator resolves the repository from the task.
	Repository string
	Event      *gonostr.Event
}

// QueueContext is the workspace state an offline decision needs.
type QueueContext struct {
	WorkspaceRoot string
	Repository    string
}

// QueueMutationResult is the committed queue record plus a mutation result the
// existing renderers can print without learning a new shape.
type QueueMutationResult struct {
	MutationResult MutationResult
	Entry          mutationqueue.Entry
}

// FlushMutationQueueRequest selects and republishes queued entries.
type FlushMutationQueueRequest struct {
	WorkspaceRoot string
	IndexPath     string
	QueueIDs      []string
	Relays        []string
	Timeout       time.Duration
	Signer        SignerOptions
	NoWait        bool
}

// QueuedFlushOutcome is one entry's result. It carries no request content, no
// raw acknowledgement payload, and no signer material.
type QueuedFlushOutcome struct {
	QueueID         string
	CLIOperation    string
	State           mutationqueue.State
	Published       bool
	Acknowledged    bool
	Ambiguous       bool
	Materialized    bool
	ResponseEventID string
	Code            string
	Reason          string
}

// QueueFlushResult aggregates one flush invocation.
type QueueFlushResult struct {
	Attempted    int
	Materialized int
	Published    int
	Conflicted   int
	Rejected     int
	Failed       int
	Outcomes     []QueuedFlushOutcome
}

// RebaseQueuedMutationRequest re-signs a frozen entry against a new revision.
type RebaseQueuedMutationRequest struct {
	WorkspaceRoot string
	QueueID       string
	BaseEventID   string
	// ExpectedFrontierDigest is the strict-V3 base to rebase onto.
	//
	// A queued entry that cited one cited the frontier as it stood when the
	// entry was created, and that value is stale by definition once the entry
	// has conflicted. Carrying it forward unchanged would make the rebased
	// entry refuse for the same reason forever, so a rebase either replaces it
	// with the current digest or drops it -- it never inherits it.
	ExpectedFrontierDigest string
	Signer                 SignerOptions
	Now                    time.Time
}

// StoredExchangeRequest republishes exactly the bytes an entry stored.
type StoredExchangeRequest struct {
	Entry   mutationqueue.Entry
	Relays  []string
	Timeout time.Duration
	Signer  nip34.Signer
	NoWait  bool
}

// StoredExchangeResult is what one republication attempt observed.
type StoredExchangeResult struct {
	AcceptedRelays  int
	Ambiguous       bool
	Acknowledged    bool
	ResponseEventID string
	Result          json.RawMessage
	Error           string
	ErrorCode       int
	ErrorData       json.RawMessage
}

// MaterializationEvidence is the local index proof of an acknowledged mutation.
type MaterializationEvidence struct {
	Observed    bool
	Revision    string
	EvidenceIDs []string
	IndexKeys   []string
	Reason      string
}

// QueuedMutationView is the redacted inspection projection of a queue entry.
//
// It deliberately omits the request event, the gift wrap, every acknowledgement
// payload, relay endpoints, and signer material: an operator inspecting the
// queue is diagnosing delivery, not reading back the contents of signed
// commands.
type QueuedMutationView struct {
	QueueID          string     `json:"queue_id"`
	CLIOperation     string     `json:"cli_operation"`
	Method           string     `json:"method"`
	Repository       string     `json:"repository"`
	ResourceKind     string     `json:"resource_kind,omitempty"`
	ResourceID       string     `json:"resource_id,omitempty"`
	BaseEventID      string     `json:"base_event_id,omitempty"`
	State            string     `json:"state"`
	Version          uint64     `json:"version"`
	CreatedAt        time.Time  `json:"created_at"`
	RequestEventID   string     `json:"request_event_id"`
	PublishedEventID string     `json:"published_event_id"`
	Attempts         int        `json:"attempts"`
	Ambiguous        bool       `json:"ambiguous,omitempty"`
	Acknowledged     bool       `json:"acknowledged,omitempty"`
	AcknowledgedAt   *time.Time `json:"acknowledged_at,omitempty"`
	AckRevision      string     `json:"ack_revision,omitempty"`
	MaterializedAt   *time.Time `json:"materialized_at,omitempty"`
	ErrorCode        string     `json:"error_code,omitempty"`
	ErrorCategory    string     `json:"error_category,omitempty"`
	ErrorMessage     string     `json:"error_message,omitempty"`
	Rebases          []string   `json:"rebases,omitempty"`
	SupersededBy     string     `json:"superseded_by,omitempty"`
	LeaseOwner       string     `json:"lease_owner,omitempty"`
	LeaseExpiresAt   *time.Time `json:"lease_expires_at,omitempty"`
}

// ViewQueuedMutation renders the redacted projection of one entry.
func ViewQueuedMutation(entry mutationqueue.Entry) QueuedMutationView {
	view := QueuedMutationView{
		QueueID: entry.QueueID, CLIOperation: entry.CLIOperation, Method: entry.Method,
		Repository: entry.Repository, ResourceKind: entry.Resource.Kind, ResourceID: entry.Resource.ResourceID,
		BaseEventID: entry.OriginalBaseEventID, State: string(entry.State), Version: entry.Version,
		CreatedAt: entry.CreatedAt.UTC(), RequestEventID: entry.RequestEventID,
		PublishedEventID: entry.PublishedEventID, Attempts: len(entry.Attempts),
		Rebases: append([]string(nil), entry.Rebases...), SupersededBy: entry.SupersededBy,
	}
	for _, attempt := range entry.Attempts {
		if attempt.Ambiguous {
			view.Ambiguous = true
		}
	}
	if entry.ACK != nil {
		received := entry.ACK.ReceivedAt.UTC()
		view.Acknowledged, view.AcknowledgedAt, view.AckRevision = true, &received, entry.ACK.Revision
	}
	if entry.Materialization != nil {
		at := entry.Materialization.At.UTC()
		view.MaterializedAt = &at
	}
	if entry.LastError != nil {
		view.ErrorCode, view.ErrorCategory = entry.LastError.Code, entry.LastError.Category
		view.ErrorMessage = entry.LastError.Message
	}
	if entry.Lease != nil {
		expires := entry.Lease.ExpiresAt.UTC()
		view.LeaseOwner, view.LeaseExpiresAt = entry.Lease.Owner, &expires
	}
	return view
}

// ViewQueuedMutations renders a redacted list.
func ViewQueuedMutations(entries []mutationqueue.Entry) []QueuedMutationView {
	views := make([]QueuedMutationView, 0, len(entries))
	for _, entry := range entries {
		views = append(views, ViewQueuedMutation(entry))
	}
	return views
}

// ExecuteOrQueueMutation runs the shared online transport, the offline queue, or
// the online path with an offline fallback.
//
// QueueNever is exactly the existing call, so every command that does not ask
// for queueing behaves byte-for-byte as before.
func (r *Runtime) ExecuteOrQueueMutation(ctx context.Context, request MutationRequest, event *gonostr.Event,
	policy QueuePolicy, workspace QueueContext) (QueueMutationResult, error) {

	workspaceRoot := workspace.WorkspaceRoot
	switch policy {
	case QueueAlways:
		return r.QueueMutation(ctx, QueueMutationRequest{
			Mutation: request, WorkspaceRoot: workspaceRoot, Repository: workspace.Repository, Event: event,
		})
	case QueueWhenOffline:
		// Eligibility is checked first so an online-only operation refuses
		// deterministically instead of publishing and then discovering it can
		// never fall back.
		if err := queueEligibility(request.CLIOperation, event, request.Params); err != nil {
			return QueueMutationResult{}, err
		}
		if len(RelaysWithEnv(request.Relays)) == 0 {
			return r.QueueMutation(ctx, QueueMutationRequest{
				Mutation: request, WorkspaceRoot: workspaceRoot, Repository: workspace.Repository, Event: event,
			})
		}
		result, err := r.ExecuteSignedMutation(ctx, request, event)
		if err == nil || !publicationProvablyImpossible(result, err) {
			return QueueMutationResult{MutationResult: result}, err
		}
		return r.QueueMutation(ctx, QueueMutationRequest{
			Mutation: request, WorkspaceRoot: workspaceRoot, Repository: workspace.Repository, Event: event,
		})
	default:
		result, err := r.ExecuteSignedMutation(ctx, request, event)
		return QueueMutationResult{MutationResult: result}, err
	}
}

// publicationProvablyImpossible reports whether an attempt is known to have left
// no trace at any relay.
//
// Anything acknowledged or ambiguous is excluded: a partial publish means some
// relay may already hold the command, and queueing it would risk submitting the
// same intent twice under two different envelopes.
func publicationProvablyImpossible(result MutationResult, err error) bool {
	if err == nil || result.Acknowledged || result.Ambiguous {
		return false
	}
	if result.PublishedEventID == "" {
		// The failure happened before wrapping: a missing signer, an invalid
		// recipient, or a rejected parameter set. Those fail identically
		// offline, so queueing would only hide the real problem.
		return false
	}
	switch Classify(err) {
	case ErrorUsage, ErrorRejected, ErrorConflict, ErrorNotFound:
		return false
	default:
		return true
	}
}

// QueueMutation durably accepts one mutation without contacting any relay.
func (r *Runtime) QueueMutation(ctx context.Context, request QueueMutationRequest) (QueueMutationResult, error) {
	mutation := request.Mutation
	result := QueueMutationResult{MutationResult: MutationResult{
		Operation:            mutation.CLIOperation,
		SubmittedEvidenceIDs: CleanStrings(mutation.EvidenceIDs),
		EvidenceIDs:          []string{},
	}}
	if request.Event == nil {
		return result, Usage("request_event_required", fmt.Errorf("a built request event is required"))
	}
	// Flag exclusions and eligibility are validated before a signer is resolved
	// or any queue file is touched, so a refused command leaves no state at all.
	if mutation.DryRun {
		return result, Usage("queue_dry_run_conflict", fmt.Errorf("--queue and --dry-run are mutually exclusive"))
	}
	if mutation.NoWait {
		return result, Usage("queue_no_wait_conflict", fmt.Errorf("--queue and --no-wait are mutually exclusive"))
	}
	params, method, err := storedRequestParams(request.Event)
	if err != nil {
		return result, err
	}
	operation, ok := CLIOperationForMethod(method)
	if !ok {
		return result, Usage("unknown_operation", fmt.Errorf("method %q is not registered", method))
	}
	if err := taskfabric.QueueEligibilityForCLIOperation(operation, params); err != nil {
		return result, Usage("queue_ineligible", err)
	}
	root := strings.TrimSpace(request.WorkspaceRoot)
	if root == "" {
		return result, Usage("workspace_required",
			fmt.Errorf("offline queueing requires a Manifest workspace; run manifest init"))
	}
	repository := stringParam(params, "repo_addr")
	if repository == "" {
		repository = stringParam(mutation.Params, "repo_addr")
	}
	if repository == "" {
		repository = strings.TrimSpace(request.Repository)
	}
	if repository == "" {
		return result, Usage("repository_required", fmt.Errorf("--repo-addr or MANIFEST_REPO_ADDR is required"))
	}
	resource, err := mutationqueue.ResourceFor(operation, params)
	if err != nil {
		return result, Usage("queue_resource_unresolved", err)
	}

	signer, _, err := r.resolveSigner(ctx, mutation.Signer, true)
	if err != nil {
		return result, err
	}
	contextSigner, err := ContextVMSigner(signer)
	if err != nil {
		return result, err
	}
	signerPubKey, err := PublicKeyFromSigner(ctx, signer)
	if err != nil {
		return result, err
	}
	recipient, _ := nip34.TagFirst(request.Event, "p")
	outer, inner, err := cascontextvm.WrapEventNIP59(ctx, contextSigner, recipient, request.Event, cascontextvm.StoredGiftWrap)
	if err != nil {
		return result, err
	}
	innerJSON, err := json.Marshal(inner)
	if err != nil {
		return result, err
	}
	outerJSON, err := json.Marshal(outer)
	if err != nil {
		return result, err
	}

	store, err := r.openQueue(root)
	if err != nil {
		return result, err
	}
	entry := mutationqueue.Entry{
		QueueID: inner.ID.Hex(), CLIOperation: operation, Method: method, Repository: repository,
		Resource: resource, OriginalBaseEventID: stringParam(params, "base_event_id"),
		CreatedAt: r.Now().UTC(), SignerPubKey: strings.ToLower(strings.TrimSpace(signerPubKey)),
		InnerEventJSON: innerJSON, GiftWrapEventJSON: outerJSON,
		RequestEventID: inner.ID.Hex(), PublishedEventID: outer.ID.Hex(),
		CorrelationID: correlationIDFromRequest(request.Event),
		State:         mutationqueue.StatePending,
	}
	stored, _, err := store.Enqueue(ctx, entry)
	if err != nil {
		return result, classifyQueueError("queue_enqueue_failed", err)
	}

	// Only after the atomic commit does the caller learn the queue id.
	//
	// No published event ID is reported: the gift wrap exists, but nothing has
	// published it, and reporting one would invite an operator to look for a
	// relay record that does not exist. The entry retains it for the flush.
	result.Entry = stored
	result.MutationResult.RequestEventID = stored.RequestEventID
	result.MutationResult.CorrelationID = stored.CorrelationID
	result.MutationResult.Queued = true
	result.MutationResult.QueueID = stored.QueueID
	result.MutationResult.QueueState = string(stored.State)
	return result, nil
}

// PendingMutationQueue lists entries that still owe an authoritative outcome.
func (r *Runtime) PendingMutationQueue(ctx context.Context, workspaceRoot string) ([]mutationqueue.Entry, error) {
	return r.listQueue(ctx, workspaceRoot, mutationqueue.Filter{
		States: []mutationqueue.State{mutationqueue.StatePending, mutationqueue.StatePublished},
	})
}

// MutationQueueStatus lists one entry or every entry in every state.
func (r *Runtime) MutationQueueStatus(ctx context.Context, workspaceRoot, queueID string) ([]mutationqueue.Entry, error) {
	if id := strings.TrimSpace(queueID); id != "" {
		store, err := r.openQueue(workspaceRoot)
		if err != nil {
			return nil, err
		}
		entry, err := store.Get(ctx, id)
		if err != nil {
			return nil, classifyQueueError("queue_entry_not_found", err)
		}
		return []mutationqueue.Entry{entry}, nil
	}
	return r.listQueue(ctx, workspaceRoot, mutationqueue.Filter{})
}

func (r *Runtime) listQueue(ctx context.Context, workspaceRoot string, filter mutationqueue.Filter) ([]mutationqueue.Entry, error) {
	store, err := r.openQueue(workspaceRoot)
	if err != nil {
		return nil, err
	}
	entries, err := store.List(ctx, filter)
	if err != nil {
		return nil, classifyQueueError("queue_unreadable", err)
	}
	return entries, nil
}

// FlushMutationQueue republishes queued requests and records what the authority
// answered.
//
// Each entry is a separate durable transaction: one conflicted entry never
// prevents the rest from flushing, and no failure path silently retries, because
// a retry after an unknown outcome could submit the same intent twice.
func (r *Runtime) FlushMutationQueue(ctx context.Context, request FlushMutationQueueRequest) (QueueFlushResult, error) {
	var flush QueueFlushResult
	store, err := r.openQueue(request.WorkspaceRoot)
	if err != nil {
		return flush, err
	}
	if request.Timeout <= 0 {
		return flush, Usage("timeout_invalid", fmt.Errorf("--response-timeout must be positive"))
	}
	entries, err := r.selectFlushEntries(ctx, store, request.QueueIDs)
	if err != nil {
		return flush, err
	}
	if len(entries) == 0 {
		return flush, nil
	}
	signer, _, err := r.resolveSigner(ctx, request.Signer, true)
	if err != nil {
		return flush, err
	}
	owner := flushOwner()

	for _, entry := range entries {
		outcome := r.flushEntry(ctx, store, entry, request, signer, owner)
		flush.Outcomes = append(flush.Outcomes, outcome)
		flush.Attempted++
		// Counting is by what the authority actually said, not by the stored
		// state alone: an ambiguous publication also leaves the entry published,
		// but it is an undelivered attempt rather than an unproven answer.
		switch {
		case outcome.Materialized:
			flush.Materialized++
		case outcome.State == mutationqueue.StateConflicted:
			flush.Conflicted++
		case outcome.State == mutationqueue.StateRejected:
			flush.Rejected++
		case outcome.Acknowledged:
			flush.Published++
		default:
			flush.Failed++
		}
	}
	return flush, flushOutcomeError(flush)
}

func (r *Runtime) selectFlushEntries(ctx context.Context, store QueueStore, queueIDs []string) ([]mutationqueue.Entry, error) {
	ids := CleanStrings(queueIDs)
	if len(ids) == 0 {
		entries, err := store.List(ctx, mutationqueue.Filter{
			States:            []mutationqueue.State{mutationqueue.StatePending, mutationqueue.StatePublished},
			ExcludeSuperseded: true,
		})
		if err != nil {
			return nil, classifyQueueError("queue_unreadable", err)
		}
		return entries, nil
	}
	entries := make([]mutationqueue.Entry, 0, len(ids))
	for _, id := range ids {
		entry, err := store.Get(ctx, strings.ToLower(id))
		if err != nil {
			return nil, classifyQueueError("queue_entry_not_found", err)
		}
		if entry.State.Terminal() {
			return nil, Usage("queue_entry_terminal",
				fmt.Errorf("queued mutation %s is %s and cannot be flushed; rebase it instead", entry.QueueID, entry.State))
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (r *Runtime) flushEntry(ctx context.Context, store QueueStore, entry mutationqueue.Entry,
	request FlushMutationQueueRequest, signer nip34.Signer, owner string) QueuedFlushOutcome {

	outcome := QueuedFlushOutcome{QueueID: entry.QueueID, CLIOperation: entry.CLIOperation, State: entry.State}

	// The stored signer identity is verified before publication: republishing a
	// request built by another identity would submit a command the current
	// operator never authorized.
	if err := RequireSignerPublicKey(ctx, signer, entry.SignerPubKey); err != nil {
		outcome.Code, outcome.Reason = "queue_signer_mismatch", err.Error()
		r.recordLocalFailure(ctx, store, entry, "", outcome.Code, outcome.Reason)
		return outcome
	}

	attemptID := newAttemptID(entry, r.Now())
	now := r.Now().UTC()
	leased, err := store.BeginAttempt(ctx, entry.QueueID, entry.Version, mutationqueue.AttemptLease{
		AttemptID: attemptID, Owner: owner, AcquiredAt: now, ExpiresAt: now.Add(leaseTTL(request.Timeout)),
	})
	if err != nil {
		outcome.Code, outcome.Reason = "queue_attempt_unavailable", safeReason(err)
		return outcome
	}

	// Network work happens with no file lock held.
	exchange, exchangeErr := r.queueTransport.ExchangeStored(ctx, StoredExchangeRequest{
		Entry: leased, Relays: request.Relays, Timeout: request.Timeout, Signer: signer, NoWait: request.NoWait,
	})
	current := leased
	if exchange.AcceptedRelays > 0 || exchange.Ambiguous {
		published, err := store.RecordPublication(ctx, entry.QueueID, current.Version, attemptID, mutationqueue.Publication{
			At: r.Now().UTC(), AcceptedRelays: exchange.AcceptedRelays, Ambiguous: exchange.Ambiguous,
		})
		if err != nil {
			outcome.Code, outcome.Reason = "queue_publication_unrecorded", safeReason(err)
			return outcome
		}
		current = published
		outcome.Published, outcome.Ambiguous, outcome.State = true, exchange.Ambiguous, published.State
	}
	if exchangeErr != nil && !exchange.Acknowledged {
		outcome.Code, outcome.Reason = "queue_publish_failed", safeReason(exchangeErr)
		if outcome.Published {
			outcome.Code = "queue_publish_ambiguous"
		}
		r.recordLocalFailure(ctx, store, current, attemptID, outcome.Code, outcome.Reason)
		return outcome
	}
	if !exchange.Acknowledged {
		outcome.Code, outcome.Reason = "queue_awaiting_response", "no correlated authoritative response was observed"
		r.recordLocalFailure(ctx, store, current, attemptID, outcome.Code, outcome.Reason)
		return outcome
	}

	if exchange.Error != "" {
		return r.recordAuthoritativeRefusal(ctx, store, current, attemptID, exchange, outcome)
	}
	if err := ValidateMutationACK(entry.CLIOperation, exchange.Result); err != nil {
		// A malformed acknowledgement proves nothing. The entry stays retryable
		// rather than being frozen on evidence that cannot be trusted.
		outcome.Code, outcome.Reason = "queue_ack_malformed", safeReason(err)
		r.recordLocalFailure(ctx, store, current, attemptID, outcome.Code, outcome.Reason)
		outcome.State = mutationqueue.StatePublished
		return outcome
	}

	ack := acknowledgementFromResult(entry, exchange, r.Now().UTC())
	acknowledged, err := store.RecordAcknowledgement(ctx, entry.QueueID, current.Version, attemptID, ack)
	if err != nil {
		outcome.Code, outcome.Reason = "queue_ack_unrecorded", safeReason(err)
		return outcome
	}
	outcome.Acknowledged, outcome.State = true, acknowledged.State
	outcome.ResponseEventID = exchange.ResponseEventID

	entryAfterProbe, code, reason := r.proveMaterialization(ctx, store, acknowledged, request.IndexPath)
	outcome.State = entryAfterProbe.State
	outcome.Materialized = entryAfterProbe.State == mutationqueue.StateMaterialized
	if !outcome.Materialized {
		outcome.Code, outcome.Reason = code, reason
	}
	return outcome
}

// proveMaterialization advances an acknowledged entry only on qualified local
// evidence. An acknowledgement alone leaves the entry published, because the
// operator's workspace still cannot see the result.
func (r *Runtime) proveMaterialization(ctx context.Context, store QueueStore, entry mutationqueue.Entry,
	indexPath string) (mutationqueue.Entry, string, string) {

	evidence, err := r.probe.Observe(ctx, entry, indexPath)
	if err != nil {
		return entry, "queue_materialization_unproven", safeReason(err)
	}
	if !evidence.Observed {
		reason := strings.TrimSpace(evidence.Reason)
		if reason == "" {
			reason = "the local index does not yet prove the acknowledged revision"
		}
		return entry, "queue_materialization_pending", reason
	}
	materialized, err := store.MarkMaterialized(ctx, entry.QueueID, entry.Version, mutationqueue.MaterializationEvidence{
		At: r.Now().UTC(), Revision: evidence.Revision,
		EvidenceIDs: evidence.EvidenceIDs, IndexKeys: evidence.IndexKeys,
	})
	if err != nil {
		return entry, "queue_materialization_unproven", safeReason(err)
	}
	return materialized, "", ""
}

func (r *Runtime) recordAuthoritativeRefusal(ctx context.Context, store QueueStore, entry mutationqueue.Entry,
	attemptID string, exchange StoredExchangeResult, outcome QueuedFlushOutcome) QueuedFlushOutcome {

	refusal := RemoteRejection(exchange.Error, exchange.ErrorCode, exchange.ErrorData)
	kind := Classify(refusal)
	failure := mutationqueue.NewSafeError(
		queueFailureCode(kind), string(kind), exchange.Error, r.Now().UTC())

	// A stale base revision is a conflict, never a silent retry: the request was
	// built against a revision the authority has moved past, so republishing the
	// same bytes could only fail the same way.
	if kind == ErrorConflict {
		updated, err := store.RecordConflict(ctx, entry.QueueID, entry.Version, attemptID, failure)
		if err != nil {
			outcome.Code, outcome.Reason = "queue_conflict_unrecorded", safeReason(err)
			return outcome
		}
		outcome.State, outcome.Code, outcome.Reason = updated.State, failure.Code, failure.Message
		outcome.ResponseEventID = exchange.ResponseEventID
		return outcome
	}
	updated, err := store.RecordRejection(ctx, entry.QueueID, entry.Version, attemptID, failure)
	if err != nil {
		outcome.Code, outcome.Reason = "queue_rejection_unrecorded", safeReason(err)
		return outcome
	}
	outcome.State, outcome.Code, outcome.Reason = updated.State, failure.Code, failure.Message
	outcome.ResponseEventID = exchange.ResponseEventID
	return outcome
}

func (r *Runtime) recordLocalFailure(ctx context.Context, store QueueStore, entry mutationqueue.Entry,
	attemptID, code, reason string) {

	if attemptID == "" {
		return
	}
	_, _ = store.RecordAttemptFailure(ctx, entry.QueueID, 0, attemptID,
		mutationqueue.NewSafeError(code, "local", reason, r.Now().UTC()))
}

// ReconcileQueuedMutation re-probes one acknowledged entry.
//
// A dropped or delayed projection is the normal reason an entry is still
// published; reconciling is how an operator advances it without republishing
// anything.
func (r *Runtime) ReconcileQueuedMutation(ctx context.Context, workspaceRoot, indexPath, queueID string) (mutationqueue.Entry, error) {
	store, err := r.openQueue(workspaceRoot)
	if err != nil {
		return mutationqueue.Entry{}, err
	}
	entry, err := store.Get(ctx, strings.ToLower(strings.TrimSpace(queueID)))
	if err != nil {
		return mutationqueue.Entry{}, classifyQueueError("queue_entry_not_found", err)
	}
	if entry.State == mutationqueue.StateMaterialized {
		return entry, nil
	}
	if entry.ACK == nil {
		return entry, Incomplete("queue_not_acknowledged",
			"flush the entry so the authority can answer it",
			fmt.Errorf("queued mutation %s has no acknowledgement to reconcile", entry.QueueID))
	}
	updated, code, reason := r.proveMaterialization(ctx, store, entry, indexPath)
	if updated.State != mutationqueue.StateMaterialized {
		return updated, Incomplete(RefusalCode(code), "sync the index and reconcile again", errors.New(reason))
	}
	return updated, nil
}

// RebaseQueuedMutation re-signs a frozen entry against a newer revision.
//
// Only base_event_id changes. Rebuilding anything else would make the
// replacement a different mutation than the one the operator queued, and the
// original entry is kept intact so the losing intent stays auditable.
func (r *Runtime) RebaseQueuedMutation(ctx context.Context, request RebaseQueuedMutationRequest) (QueueMutationResult, error) {
	var result QueueMutationResult
	store, err := r.openQueue(request.WorkspaceRoot)
	if err != nil {
		return result, err
	}
	previous, err := store.Get(ctx, strings.ToLower(strings.TrimSpace(request.QueueID)))
	if err != nil {
		return result, classifyQueueError("queue_entry_not_found", err)
	}
	if previous.State != mutationqueue.StateConflicted && previous.State != mutationqueue.StateRejected {
		return result, Usage("queue_rebase_unsupported",
			fmt.Errorf("only a conflicted or rejected entry can be rebased; %s is %s", previous.QueueID, previous.State))
	}
	if !operationExpectsTaskRevision(previous.CLIOperation) {
		// Creates and memory writes have no base revision, so there is nothing
		// a rebase could legitimately change.
		return result, Usage("queue_rebase_unsupported",
			fmt.Errorf("operation %s carries no task revision to rebase", previous.CLIOperation))
	}
	base := strings.TrimSpace(request.BaseEventID)
	if _, err := gonostr.IDFromHex(base); err != nil {
		return result, Usage("queue_rebase_revision_invalid", fmt.Errorf("invalid --base-event-id: %w", err))
	}
	if base == previous.OriginalBaseEventID {
		return result, Usage("queue_rebase_revision_unchanged",
			fmt.Errorf("queued mutation %s is already based on %s", previous.QueueID, base))
	}

	inner, err := decodeStoredEvent(previous.InnerEventJSON)
	if err != nil {
		return result, err
	}
	params, method, err := storedRequestParams(&inner)
	if err != nil {
		return result, err
	}
	params["base_event_id"] = base
	// The strict-V3 base is never inherited across a rebase. The digest the
	// entry carries described the frontier the operator originally built on,
	// and the whole premise of a rebase is that the frontier has moved since;
	// re-signing the old digest would produce an entry that can only ever be
	// refused `stale_frontier`, with no way to drain it.
	//
	// Supplying the current digest keeps the write fail-closed against anything
	// that lands between the rebase and the flush. Omitting it returns this
	// entry to base_event_id alone -- the pre-nostrig-gsg6 behaviour, which is
	// last-writer-wins for V3-only fields. That is a real loss of protection,
	// so it is the operator's explicit choice and not a silent default.
	if digest := strings.TrimSpace(request.ExpectedFrontierDigest); digest != "" {
		params["expected_frontier_digest"] = digest
	} else {
		delete(params, "expected_frontier_digest")
	}
	if err := taskfabric.QueueEligibilityForCLIOperation(previous.CLIOperation, params); err != nil {
		return result, Usage("queue_ineligible", err)
	}
	recipient, _ := nip34.TagFirst(&inner, "p")
	at := request.Now
	if at.IsZero() {
		at = r.Now()
	}
	rebuilt, err := nip34.BuildContextVMCommand(method, recipient, params, at.UTC())
	if err != nil {
		return result, Usage("queue_rebase_build_failed", err)
	}

	signer, _, err := r.resolveSigner(ctx, request.Signer, true)
	if err != nil {
		return result, err
	}
	if err := RequireSignerPublicKey(ctx, signer, previous.SignerPubKey); err != nil {
		return result, err
	}
	contextSigner, err := ContextVMSigner(signer)
	if err != nil {
		return result, err
	}
	outer, rebuiltInner, err := cascontextvm.WrapEventNIP59(ctx, contextSigner, recipient, rebuilt, cascontextvm.StoredGiftWrap)
	if err != nil {
		return result, err
	}
	innerJSON, err := json.Marshal(rebuiltInner)
	if err != nil {
		return result, err
	}
	outerJSON, err := json.Marshal(outer)
	if err != nil {
		return result, err
	}
	replacement := mutationqueue.Entry{
		QueueID: rebuiltInner.ID.Hex(), CLIOperation: previous.CLIOperation, Method: previous.Method,
		Repository: previous.Repository, Resource: previous.Resource, OriginalBaseEventID: base,
		CreatedAt: at.UTC(), SignerPubKey: previous.SignerPubKey,
		InnerEventJSON: innerJSON, GiftWrapEventJSON: outerJSON,
		RequestEventID: rebuiltInner.ID.Hex(), PublishedEventID: outer.ID.Hex(),
		CorrelationID: correlationIDFromRequest(rebuilt), State: mutationqueue.StatePending,
	}
	stored, err := store.Rebase(ctx, previous.QueueID, replacement)
	if err != nil {
		return result, classifyQueueError("queue_rebase_failed", err)
	}
	result.Entry = stored
	result.MutationResult = MutationResult{
		Operation: stored.CLIOperation, RequestEventID: stored.RequestEventID,
		CorrelationID:        stored.CorrelationID,
		SubmittedEvidenceIDs: []string{}, EvidenceIDs: []string{},
		Queued: true, QueueID: stored.QueueID, QueueState: string(stored.State),
	}
	return result, nil
}

// CLIOperationForMethod resolves a ContextVM method back to its stable CLI
// operation. The registry stays the only mapping in either direction.
func CLIOperationForMethod(method string) (string, bool) {
	method = strings.TrimSpace(method)
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if descriptor.Name == method {
			return descriptor.CLIOperation, true
		}
		for _, alias := range descriptor.Aliases {
			if alias == method {
				return descriptor.CLIOperation, true
			}
		}
	}
	return "", false
}

func operationExpectsTaskRevision(operation string) bool {
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if descriptor.CLIOperation == operation {
			return descriptor.Revision == taskfabric.RevisionTask
		}
	}
	return false
}

func (r *Runtime) openQueue(workspaceRoot string) (QueueStore, error) {
	root := strings.TrimSpace(workspaceRoot)
	if root == "" {
		return nil, Usage("workspace_required",
			fmt.Errorf("the mutation queue requires a Manifest workspace; run manifest init"))
	}
	factory := r.queueFactory
	if factory == nil {
		factory = durableQueueFactory{}
	}
	store, err := factory.Open(root)
	if err != nil {
		return nil, classifyQueueError("queue_unavailable", err)
	}
	return store, nil
}

// ResolveSigner resolves the signing identity through the runtime's seam.
//
// Commands that build and sign their own payload -- a memory operation event,
// for example -- must resolve identity here rather than calling the package
// function directly, so one invocation can never end up signing its payload
// with one identity and its request with another.
func (r *Runtime) ResolveSigner(ctx context.Context, options SignerOptions, required bool) (nip34.Signer, bool, error) {
	return r.resolveSigner(ctx, options, required)
}

func (r *Runtime) resolveSigner(ctx context.Context, options SignerOptions, required bool) (nip34.Signer, bool, error) {
	if r != nil && r.signers != nil {
		return r.signers.Resolve(ctx, options, required)
	}
	return ResolveSigner(ctx, options, required)
}

func queueEligibility(operation string, event *gonostr.Event, params map[string]any) error {
	resolved := strings.TrimSpace(operation)
	if event != nil {
		if _, method, err := storedRequestParams(event); err == nil {
			if fromMethod, ok := CLIOperationForMethod(method); ok {
				resolved = fromMethod
			}
		}
	}
	effective := params
	if event != nil {
		if decoded, _, err := storedRequestParams(event); err == nil {
			effective = decoded
		}
	}
	if err := taskfabric.QueueEligibilityForCLIOperation(resolved, effective); err != nil {
		return Usage("queue_ineligible", err)
	}
	return nil
}

// storedRequestParams decodes the ContextVM request an event carries.
func storedRequestParams(event *gonostr.Event) (map[string]any, string, error) {
	if event == nil {
		return nil, "", Usage("request_event_required", fmt.Errorf("a built request event is required"))
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(event.Content), &request); err != nil {
		return nil, "", Usage("request_malformed", fmt.Errorf("decode ContextVM request: %w", err))
	}
	if request.Params == nil {
		request.Params = map[string]any{}
	}
	return request.Params, strings.TrimSpace(request.Method), nil
}

func correlationIDFromRequest(event *gonostr.Event) string {
	var request cascontextvm.Request
	if json.Unmarshal([]byte(event.Content), &request) != nil {
		return ""
	}
	return strings.Trim(strings.TrimSpace(string(request.ID)), "\"")
}

func decodeStoredEvent(raw json.RawMessage) (gonostr.Event, error) {
	var event gonostr.Event
	if err := json.Unmarshal(raw, &event); err != nil {
		return gonostr.Event{}, Integrity("queue_entry_corrupt", fmt.Errorf("decode stored request: %w", err))
	}
	return event, nil
}

func acknowledgementFromResult(entry mutationqueue.Entry, exchange StoredExchangeResult, at time.Time) mutationqueue.Acknowledgement {
	ack := mutationqueue.Acknowledgement{
		ResponseEventID: strings.ToLower(strings.TrimSpace(exchange.ResponseEventID)),
		ReceivedAt:      at,
		EvidenceIDs:     EvidenceIDsFromResult(exchange.Result),
	}
	ack.Revision = acknowledgedRevision(entry, exchange.Result)
	return ack
}

// acknowledgedRevision extracts the identity a later local probe must prove.
func acknowledgedRevision(entry mutationqueue.Entry, raw json.RawMessage) string {
	var body struct {
		Revision         string `json:"revision"`
		EventID          string `json:"event_id"`
		SnapshotEventID  string `json:"snapshot_event_id"`
		CurrentOperation string `json:"current_operation_id"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &body) != nil {
		return ""
	}
	if entry.Resource.Kind == string(taskfabric.MutationMemory) {
		if id := strings.TrimSpace(body.SnapshotEventID); id != "" {
			return id
		}
		return strings.TrimSpace(body.CurrentOperation)
	}
	if id := strings.TrimSpace(body.Revision); id != "" {
		return id
	}
	return strings.TrimSpace(body.EventID)
}

func queueFailureCode(kind ErrorKind) string {
	switch kind {
	case ErrorConflict:
		return "remote_conflict"
	case ErrorNotFound:
		return "remote_not_found"
	case ErrorIncomplete:
		return "remote_incomplete"
	default:
		return "remote_rejected"
	}
}

func queueEntryConflicts(flush QueueFlushResult) []QueueEntryConflict {
	details := make([]QueueEntryConflict, 0, flush.Conflicted)
	for _, outcome := range flush.Outcomes {
		if outcome.State != mutationqueue.StateConflicted {
			continue
		}
		reason := strings.TrimSpace(outcome.Reason)
		if reason == "" {
			reason = strings.TrimSpace(outcome.Code)
		}
		details = append(details, QueueEntryConflict{EntryID: outcome.QueueID, Reason: reason})
	}
	return details
}

func queueEntryRejections(flush QueueFlushResult) []QueueEntryConflict {
	details := make([]QueueEntryConflict, 0, flush.Rejected)
	for _, outcome := range flush.Outcomes {
		if outcome.State != mutationqueue.StateRejected {
			continue
		}
		reason := strings.TrimSpace(outcome.Reason)
		if reason == "" {
			reason = strings.TrimSpace(outcome.Code)
		}
		details = append(details, QueueEntryConflict{EntryID: outcome.QueueID, Reason: reason})
	}
	return details
}

func queueEntryFailures(flush QueueFlushResult) []QueueEntryConflict {
	details := make([]QueueEntryConflict, 0, flush.Failed)
	for _, outcome := range flush.Outcomes {
		if outcome.State == mutationqueue.StateConflicted || outcome.State == mutationqueue.StateRejected || outcome.Acknowledged || outcome.Materialized {
			continue
		}
		reason := strings.TrimSpace(outcome.Reason)
		if reason == "" {
			reason = strings.TrimSpace(outcome.Code)
		}
		details = append(details, QueueEntryConflict{EntryID: outcome.QueueID, Reason: reason})
	}
	return details
}

func queueEntryUnproven(flush QueueFlushResult) []QueueEntryConflict {
	details := make([]QueueEntryConflict, 0, flush.Published)
	for _, outcome := range flush.Outcomes {
		if !outcome.Acknowledged || outcome.Materialized {
			continue
		}
		reason := strings.TrimSpace(outcome.Reason)
		if reason == "" {
			reason = strings.TrimSpace(outcome.Code)
		}
		details = append(details, QueueEntryConflict{EntryID: outcome.QueueID, Reason: reason})
	}
	return details
}

// flushOutcomeError reports the most consequential outcome so the caller's exit
// table can classify a mixed flush deterministically.
func flushOutcomeError(flush QueueFlushResult) error {
	switch {
	case flush.Conflicted > 0:
		return ConflictWithDetails(ReasonQueueFlushConflicted, queueEntryConflicts(flush),
			fmt.Errorf("%d queued mutation(s) conflicted with the authoritative revision", flush.Conflicted))
	case flush.Rejected > 0:
		err := Rejected("queue_flush_rejected",
			fmt.Errorf("%d queued mutation(s) were rejected", flush.Rejected))
		if outcome, ok := err.(*OutcomeError); ok {
			outcome.ConflictDetails = queueEntryRejections(flush)
		}
		return err
	case flush.Failed > 0:
		err := Timeout("queue_flush_incomplete",
			fmt.Errorf("%d queued mutation(s) could not be delivered", flush.Failed))
		if outcome, ok := err.(*OutcomeError); ok {
			outcome.ConflictDetails = queueEntryFailures(flush)
		}
		return err
	case flush.Published > 0:
		err := Incomplete("queue_flush_unproven",
			"sync the index and run manifest queue flush again to reconcile",
			fmt.Errorf("%d queued mutation(s) were acknowledged but are not proven locally", flush.Published))
		if outcome, ok := err.(*OutcomeError); ok {
			outcome.ConflictDetails = queueEntryUnproven(flush)
		}
		return err
	default:
		return nil
	}
}

func classifyQueueError(code RefusalCode, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, taskfabric.ErrQueueIneligible):
		return Usage("queue_ineligible", err)
	case errors.Is(err, mutationqueue.ErrNotFound):
		return NotFound(code, err)
	case errors.Is(err, mutationqueue.ErrLocked):
		return Conflict(ReasonQueueLocked, err)
	case errors.Is(err, mutationqueue.ErrVersionConflict):
		return Conflict(ReasonQueueVersionConflict, err)
	case errors.Is(err, mutationqueue.ErrLeased):
		return Conflict(ReasonQueueLeased, err)
	case errors.Is(err, mutationqueue.ErrTerminal), errors.Is(err, mutationqueue.ErrInvalidTransition):
		return Usage(code, err)
	case errors.Is(err, mutationqueue.ErrIncompleteEvidence):
		return Incomplete(code, "sync the index and reconcile the entry", err)
	case errors.Is(err, mutationqueue.ErrIntegrity):
		return Integrity("queue_integrity", err)
	default:
		return Outcome(ErrorInternal, code, "", err)
	}
}

// safeReason bounds and redacts a message before it is persisted or rendered.
func safeReason(err error) string {
	if err == nil {
		return ""
	}
	return mutationqueue.SanitizeMessage(err.Error())
}

func leaseTTL(timeout time.Duration) time.Duration {
	ttl := 4 * timeout
	if ttl < defaultLeaseTTL {
		ttl = defaultLeaseTTL
	}
	return ttl
}

func flushOwner() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		host = "unknown-host"
	}
	return fmt.Sprintf("%s/%d", host, os.Getpid())
}

func newAttemptID(entry mutationqueue.Entry, now time.Time) string {
	return fmt.Sprintf("%s-%d", entry.QueueID[:8], now.UTC().UnixNano())
}

func stringParam(params map[string]any, key string) string {
	value, ok := params[key]
	if !ok || value == nil {
		return ""
	}
	text, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(text)
}

// durableQueueFactory is the production queue: a workspace-local file store.
type durableQueueFactory struct{}

func (durableQueueFactory) Open(workspaceRoot string) (QueueStore, error) {
	return mutationqueue.Open(workspaceRoot)
}

type defaultSignerResolver struct{}

func (defaultSignerResolver) Resolve(ctx context.Context, options SignerOptions, required bool) (nip34.Signer, bool, error) {
	return ResolveSigner(ctx, options, required)
}

// relayStoredTransport republishes the exact stored gift wrap.
//
// It never rebuilds or re-signs: the waiter is prepared from the stored inner
// event so a response that arrives immediately cannot be missed, and the bytes
// on the wire are the ones the operator queued.
type relayStoredTransport struct{}

func (relayStoredTransport) ExchangeStored(ctx context.Context, request StoredExchangeRequest) (StoredExchangeResult, error) {
	var result StoredExchangeResult
	relays := RelaysWithEnv(request.Relays)
	if len(relays) == 0 {
		return result, Usage("relay_required", fmt.Errorf("at least one --relay or NOSTR_RELAY is required"))
	}
	if request.Timeout <= 0 {
		return result, Usage("timeout_invalid", fmt.Errorf("--response-timeout must be positive"))
	}
	inner, err := decodeStoredEvent(request.Entry.InnerEventJSON)
	if err != nil {
		return result, err
	}
	outer, err := decodeStoredEvent(request.Entry.GiftWrapEventJSON)
	if err != nil {
		return result, err
	}
	contextSigner, err := ContextVMSigner(request.Signer)
	if err != nil {
		return result, err
	}
	recipient, _ := nip34.TagFirst(&inner, "p")

	bounded, cancel := context.WithTimeout(ctx, request.Timeout)
	defer cancel()

	var waiter *taskfabric.ContextVMResponseWaiter
	if !request.NoWait {
		waiter, err = taskfabric.PrepareWrappedContextVMResponseWait(
			bounded, relays, &inner, recipient, request.Timeout, contextSigner)
		if err != nil {
			return result, err
		}
		defer waiter.Close()
	}
	accepted, err := casnostr.Publish(bounded, relays, outer)
	result.AcceptedRelays = accepted
	if err != nil {
		result.Ambiguous = accepted > 0
		return result, err
	}
	if accepted == 0 {
		return result, errors.New("no relay accepted ContextVM gift wrap")
	}
	if request.NoWait {
		result.Ambiguous = true
		return result, nil
	}
	response, waitErr := waiter.Wait()
	if waitErr != nil {
		result.Ambiguous = true
		if errors.Is(waitErr, context.DeadlineExceeded) ||
			strings.Contains(strings.ToLower(waitErr.Error()), "deadline exceeded") {
			return result, Timeout("queue_flush_timeout", waitErr)
		}
		return result, waitErr
	}
	result.Acknowledged = true
	if response.Event != nil {
		result.ResponseEventID = response.Event.ID.Hex()
	}
	if response.Result != nil {
		result.Result = append(json.RawMessage(nil), (*response.Result)...)
	}
	result.Error, result.ErrorCode, result.ErrorData = response.Error, response.ErrorCode, append(json.RawMessage(nil), response.ErrorData...)
	return result, nil
}

// indexedMaterializationProbe proves materialization from the workspace's own
// read-only index. It never contacts a relay and never writes.
type indexedMaterializationProbe struct{ runtime *Runtime }

func (p indexedMaterializationProbe) Observe(ctx context.Context, entry mutationqueue.Entry, indexPath string) (MaterializationEvidence, error) {
	if entry.ACK == nil {
		return MaterializationEvidence{Reason: "the entry has no acknowledgement to prove"}, nil
	}
	revision := strings.TrimSpace(entry.ACK.Revision)
	if revision == "" {
		return MaterializationEvidence{Reason: "the acknowledgement named no revision to prove"}, nil
	}
	if strings.TrimSpace(indexPath) == "" {
		return MaterializationEvidence{Reason: "no workspace index is configured to prove the acknowledgement"}, nil
	}
	store, err := p.runtime.storeOpener.OpenReadOnly(ctx, strings.TrimSpace(indexPath))
	if err != nil {
		return MaterializationEvidence{Reason: safeReason(err)}, nil
	}
	defer store.Close()

	switch entry.Resource.Kind {
	case string(taskfabric.MutationTask), string(taskfabric.MutationComment):
		return taskMaterialization(ctx, store, entry, revision)
	case string(taskfabric.MutationMemory):
		return memoryMaterialization(ctx, store, entry, revision)
	default:
		return MaterializationEvidence{Reason: "no local proof exists for this mutation kind"}, nil
	}
}

// taskMaterialization requires the local projection to be authoritative and to
// stand exactly at the acknowledged revision. An incomplete projection is not
// proof, and a newer revision is not proof either: the queued mutation must be
// the one the index reflects.
func taskMaterialization(ctx context.Context, store indexstore.Store, entry mutationqueue.Entry,
	revision string) (MaterializationEvidence, error) {

	key := indexstore.TaskKey{Repository: entry.Repository, TaskID: entry.Resource.ResourceID}
	show, found, err := indexer.ReadTaskShow(ctx, store, key)
	if err != nil {
		return MaterializationEvidence{Reason: safeReason(err)}, nil
	}
	if !found {
		return MaterializationEvidence{Reason: "the task is not present in the active generation"}, nil
	}
	if err := QualifyEvidence(show.Evidence, false); err != nil {
		return MaterializationEvidence{Reason: safeReason(err)}, nil
	}
	if strings.TrimSpace(show.ProjectionRevision) != revision {
		return MaterializationEvidence{Reason: fmt.Sprintf(
			"the local projection is at revision %s, not the acknowledged revision",
			strings.TrimSpace(show.ProjectionRevision))}, nil
	}
	return MaterializationEvidence{
		Observed: true, Revision: revision,
		EvidenceIDs: append([]string(nil), entry.ACK.EvidenceIDs...),
		IndexKeys:   append([]string(nil), entry.Resource.IndexKeys...),
	}, nil
}

// memoryMaterialization requires the acknowledged snapshot or winning operation
// to be part of the locally indexed memory record.
func memoryMaterialization(ctx context.Context, store indexstore.Store, entry mutationqueue.Entry,
	revision string) (MaterializationEvidence, error) {

	var evidence MaterializationEvidence
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, entry.Repository)
		if err != nil {
			return err
		}
		if !ok {
			evidence.Reason = "the repository has no active generation"
			return nil
		}
		record, found, err := tx.Memory(ctx, indexstore.MemoryKey{
			Repository: entry.Repository, MemoryID: entry.Resource.ResourceID,
		}, generation)
		if err != nil {
			return err
		}
		if !found {
			evidence.Reason = "the memory is not present in the active generation"
			return nil
		}
		if record.Completeness != indexstore.CompletenessComplete {
			evidence.Reason = "the local memory projection is not complete"
			return nil
		}
		for _, id := range record.Frontier {
			if id == revision {
				evidence = MaterializationEvidence{
					Observed: true, Revision: revision,
					EvidenceIDs: append([]string(nil), entry.ACK.EvidenceIDs...),
					IndexKeys:   append([]string(nil), entry.Resource.IndexKeys...),
				}
				return nil
			}
		}
		if record.SnapshotDigest != "" && record.SnapshotDigest == revision {
			evidence = MaterializationEvidence{Observed: true, Revision: revision}
			return nil
		}
		evidence.Reason = "the acknowledged memory revision is not in the local frontier"
		return nil
	})
	if err != nil {
		return MaterializationEvidence{Reason: safeReason(err)}, nil
	}
	return evidence, nil
}

// SortQueuedEntries applies the stable inspection order shared by every
// renderer: creation time, then queue id.
func SortQueuedEntries(entries []mutationqueue.Entry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if !entries[i].CreatedAt.Equal(entries[j].CreatedAt) {
			return entries[i].CreatedAt.Before(entries[j].CreatedAt)
		}
		return entries[i].QueueID < entries[j].QueueID
	})
}
