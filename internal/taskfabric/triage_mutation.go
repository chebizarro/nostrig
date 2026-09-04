package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable triage conflict reasons.
const (
	// TriageConflictIntakeAbsent means the intake this decision is about has
	// not been projected here.
	TriageConflictIntakeAbsent = "intake_absent"
	// TriageConflictStaleRevision means the decision pins an intake revision
	// that is not one this workspace retained.
	TriageConflictStaleRevision = "stale_intake_revision"
	// TriageConflictStaleFrontier means the decision's causal parents are not
	// the intake's observed triage frontier, so it would land beside the
	// current head rather than after it.
	TriageConflictStaleFrontier = "stale_triage_frontier"
	// TriageConflictUnsettledFrontier means the observed frontier still holds
	// decisions this workspace could not resolve. Extending it would fork the
	// stream past a branch the author cannot see.
	TriageConflictUnsettledFrontier = "unsettled_triage_frontier"
	// TriageConflictClockSkew means the signed instant is outside the accepted
	// window.
	TriageConflictClockSkew = "clock_skew"
	// TriageConflictStalePolicy means the decision pins a policy revision other
	// than the one admission was derived against.
	TriageConflictStalePolicy = "stale_policy_revision"
	// TriageConflictIncoherent means the decision's own pins do not bind: most
	// often it was signed before the revision it claims to have decided, or it
	// merges into a survivor that is not where it says it is.
	TriageConflictIncoherent = "incoherent_decision"
	// TriageConflictFrontierReserved means another durable command already
	// reserved this exact intake frontier for conversion. The reservation is
	// acquired atomically with the task-first mutation group, before either
	// child can be published.
	TriageConflictFrontierReserved = "triage_frontier_reserved"
)

// DefaultTriageSkew bounds how far a decision's signed instant may be from the
// service clock at preparation. Indexing and rebuild never apply it: a
// historical decision must stay valid forever, and only preparation has a "now"
// to compare against.
const DefaultTriageSkew = 5 * time.Minute

// TriageDecisionPublishRequest carries one caller-signed triage operation
// unchanged. The service never authors a decision: whether a request is
// accepted is a judgement by an identified triager, so it is signed by them.
type TriageDecisionPublishRequest struct {
	Repository string
	// ExpectedFrontierDigest is the triage frontier the caller believes it is
	// extending. It is optimistic concurrency over the stream; the operation's
	// own parents are the causal claim, and both must agree with the fold.
	ExpectedFrontierDigest string
	SignedOperation        gonostr.Event
	CommandID              string
	CommandSigner          string
	Now                    time.Time
}

// TriagePreparingLedger is the optional preparation seam.
type TriagePreparingLedger interface {
	PrepareTriageDecision(context.Context, TriageDecisionPublishRequest) (*MutationBundle, error)
}

// IntakeStateRepository reads the projected intake a decision is judged
// against.
type IntakeStateRepository interface {
	LoadIntakeTriage(ctx context.Context, repository, coordinate string) (indexstore.IntakeTriageRecord, bool, error)
	LoadIntakeRequestRevision(ctx context.Context, repository, eventID string) (indexstore.IntakeRequestRecord, bool, error)
	ListIntakeTriage(ctx context.Context, query indexstore.IntakeRequestQuery) ([]indexstore.IntakeTriageRecord, error)
}

// IndexstoreIntakeStateRepository reads intake state from the same index the
// indexer writes.
type IndexstoreIntakeStateRepository struct{ Store indexstore.Store }

var _ IntakeStateRepository = IndexstoreIntakeStateRepository{}

func (r IndexstoreIntakeStateRepository) LoadIntakeTriage(ctx context.Context, repository, coordinate string) (indexstore.IntakeTriageRecord, bool, error) {
	if r.Store == nil {
		return indexstore.IntakeTriageRecord{}, false, fmt.Errorf("intake indexstore is unavailable")
	}
	key, err := indexstore.IntakeRequestKeyForCoordinate(coordinate)
	if err != nil {
		return indexstore.IntakeTriageRecord{}, false, err
	}
	var record indexstore.IntakeTriageRecord
	var found bool
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.IntakeTriage(ctx, key, generation)
		return e
	})
	return record, found, err
}

func (r IndexstoreIntakeStateRepository) LoadIntakeRequestRevision(ctx context.Context, repository, eventID string) (indexstore.IntakeRequestRecord, bool, error) {
	if r.Store == nil {
		return indexstore.IntakeRequestRecord{}, false, fmt.Errorf("intake indexstore is unavailable")
	}
	var record indexstore.IntakeRequestRecord
	var found bool
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.IntakeRequestRevision(ctx, repository, generation, eventID)
		return e
	})
	return record, found, err
}

func (r IndexstoreIntakeStateRepository) ListIntakeTriage(ctx context.Context, query indexstore.IntakeRequestQuery) ([]indexstore.IntakeTriageRecord, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("intake indexstore is unavailable")
	}
	var records []indexstore.IntakeTriageRecord
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListIntakeTriage(ctx, generation, query)
		return e
	})
	return records, err
}

// TriageMutationPreparer verifies a caller-signed triage operation and
// assembles an immutable publication plan. It never signs or rewrites bytes.
type TriageMutationPreparer struct {
	Intakes IntakeStateRepository
	// Skew bounds the accepted signed instant; zero uses the default.
	Skew time.Duration
}

var _ TriagePreparingLedger = (*TriageMutationPreparer)(nil)

// PrepareTriageDecision validates one signed decision against the intake it
// decides and the stream it extends.
func (p *TriageMutationPreparer) PrepareTriageDecision(ctx context.Context, request TriageDecisionPublishRequest) (*MutationBundle, error) {
	if p == nil || p.Intakes == nil {
		return nil, fmt.Errorf("triage mutation state is unavailable")
	}
	operation, payload, err := validateTriageOperation(request.SignedOperation)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || operation.Repository != repository {
		return nil, fmt.Errorf("triage decision repository mismatch")
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != request.SignedOperation.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal triage decision signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("triage command ID is required")
	}

	now := request.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	skew := p.Skew
	if skew <= 0 {
		skew = DefaultTriageSkew
	}
	decidedAt := time.Unix(int64(request.SignedOperation.CreatedAt), 0).UTC()
	if decidedAt.After(now.Add(skew)) || decidedAt.Before(now.Add(-skew)) {
		// A decision stamped far from now was either replayed or backdated.
		// Refusing it at preparation is the only place a clock comparison is
		// meaningful; the index must keep accepting historical events forever.
		return nil, &ConflictError{
			Resource: triageConflictResource(payload.Intake), Reason: TriageConflictClockSkew,
			ExpectedEventID: fmt.Sprintf("within %s of %d", skew, now.Unix()),
			ActualEventID:   fmt.Sprintf("created_at %d", int64(request.SignedOperation.CreatedAt)),
		}
	}

	if err := p.checkIntakeState(ctx, repository, operation, payload, request.ExpectedFrontierDigest, int64(request.SignedOperation.CreatedAt)); err != nil {
		return nil, err
	}

	eventID := request.SignedOperation.ID.Hex()
	bundle := &MutationBundle{
		BundleID:     stableMutationID("triage", request.CommandID, string(operation.Op), payload.Intake, eventID),
		Repository:   repository,
		ResourceKind: ResourceKindTriage,
		ResourceID:   payload.Intake,
		Operations: []PreparedOperation{{
			Event:          cloneBundleEvent(request.SignedOperation),
			Authorization:  triageAuthorization(),
			LogicalOrdinal: 0,
		}},
		LegacyResult: triageResult(operation.Op, payload, eventID, request.SignedOperation.PubKey.Hex(), int64(request.SignedOperation.CreatedAt)),
	}
	return cloneMutationBundle(bundle), nil
}

// checkIntakeState proves the decision is about a request this workspace has,
// pins a revision it retained, and extends the stream's current head.
func (p *TriageMutationPreparer) checkIntakeState(ctx context.Context, repository string, operation *protocol.Operation, payload protocol.IntakeDecisionV1, expected string, decidedAt int64) error {
	record, found, err := p.Intakes.LoadIntakeTriage(ctx, repository, payload.Intake)
	if err != nil {
		return err
	}
	if !found {
		return &ConflictError{Resource: triageConflictResource(payload.Intake), Reason: TriageConflictIntakeAbsent}
	}
	if !record.HasRequest {
		// Decisions can be observed before the request they decide. Deciding
		// one this workspace has never seen the words of would be triaging a
		// title nobody read.
		return &ConflictError{
			Resource: triageConflictResource(payload.Intake), Reason: TriageConflictIntakeAbsent,
			ActualEventID: record.CurrentEventID,
		}
	}
	// The policy revision the decision pins must be the one admission was
	// derived against. A decision signed against a stale read would be
	// published here and then judged by the indexer under a different policy,
	// which is a disagreement no later retry can repair: the signature is over
	// the stale pin.
	if applied := strings.TrimSpace(record.AppliedPolicyEventID); applied != "" && operation.PolicyEventID != applied {
		return &ConflictError{
			Resource: triageConflictResource(payload.Intake), Reason: TriageConflictStalePolicy,
			ExpectedEventID: operation.PolicyEventID, ActualEventID: applied,
		}
	}

	// The pinned revision must be one this workspace retained. A pin it cannot
	// resolve would be admitted here and then sit pending in the projection
	// forever, reporting success for a decision that never takes effect.
	revision, revisionFound, err := p.Intakes.LoadIntakeRequestRevision(ctx, repository, payload.IntakeEventID)
	if err != nil {
		return err
	}
	if !revisionFound || revision.Coordinate != payload.Intake {
		return &ConflictError{
			Resource: triageConflictResource(payload.Intake), Reason: TriageConflictStaleRevision,
			ExpectedEventID: payload.IntakeEventID, ActualEventID: record.CurrentEventID,
		}
	}

	// A merge names a survivor, and that survivor is pinned to an exact
	// revision. Resolving it here rather than trusting it is the difference
	// between refusing a merge and publishing one that then sits pending in the
	// projection forever -- which is worse than a refusal, because it becomes a
	// head every later decision has to descend from.
	var survivor *protocol.ResolvedIntakeRevisionV1
	if target := payload.MergeTarget; target != nil && target.Type == protocol.IntakeMergeIntoIntake {
		record, found, err := p.Intakes.LoadIntakeRequestRevision(ctx, repository, target.IntakeEventID)
		if err != nil {
			return err
		}
		if !found || record.Coordinate != target.Intake {
			return &ConflictError{
				Resource: triageConflictResource(payload.Intake), Reason: TriageConflictStaleRevision,
				ExpectedEventID: target.IntakeEventID, ActualEventID: target.Intake,
			}
		}
		survivor = &protocol.ResolvedIntakeRevisionV1{
			Coordinate: record.Coordinate, EventID: record.EventID,
			CreatedAt: record.CreatedAt, Request: record.Request,
		}
	}
	// The same binding the indexer's fold applies, applied here so a decision
	// the fold would refuse is refused before it is published. In particular it
	// catches a decision signed before the revision it claims to have decided,
	// which a submitter can arrange because the submission's instant is theirs.
	if err := protocol.ValidateIntakeDecisionPins(payload, decidedAt, protocol.ResolvedIntakeRevisionV1{
		Coordinate: revision.Coordinate, EventID: revision.EventID,
		CreatedAt: revision.CreatedAt, Request: revision.Request,
	}, survivor); err != nil {
		return &ConflictError{
			Resource: triageConflictResource(payload.Intake), Reason: TriageConflictIncoherent,
			ExpectedEventID: err.Error(),
		}
	}

	// The observed frontier is what a new decision must extend, not the applied
	// one. Parenting onto the applied frontier alone would silently fork past a
	// branch this workspace has merely failed to resolve, and the next reader
	// would see two concurrent heads where the author believed there was one.
	frontier := protocol.FrontierDigest(record.ObservedFrontier)
	if payload.PreviousFrontierDigest != frontier {
		return &ConflictError{
			Resource: triageConflictResource(payload.Intake), Reason: TriageConflictStaleFrontier,
			ExpectedEventID: payload.PreviousFrontierDigest, ActualEventID: frontier,
		}
	}
	if trimmed := strings.TrimSpace(expected); trimmed != "" && trimmed != frontier {
		return &ConflictError{
			Resource: triageConflictResource(payload.Intake), Reason: TriageConflictStaleFrontier,
			ExpectedEventID: trimmed, ActualEventID: frontier,
		}
	}
	// Every head being extended must itself have applied. Testing the whole
	// pending set instead would refuse a decision over history that no longer
	// matters, and would miss a head that is unapplied for some other reason.
	applied := make(map[string]struct{}, len(record.AppliedEventIDs))
	for _, eventID := range record.AppliedEventIDs {
		applied[eventID] = struct{}{}
	}
	var unresolved []string
	for _, head := range record.ObservedFrontier {
		if _, ok := applied[head]; !ok {
			unresolved = append(unresolved, head)
		}
	}
	if len(unresolved) > 0 {
		// A head this workspace could not resolve may still change what the
		// stream says, so extending it now would decide against a state nobody
		// can yet read -- and every later decision would inherit the problem.
		return &ConflictError{
			Resource: triageConflictResource(payload.Intake), Reason: TriageConflictUnsettledFrontier,
			ActualEventID: strings.Join(unresolved, ","),
		}
	}
	return nil
}

// validateTriageOperation proves a submitted event is a structurally valid,
// correctly identified, caller-signed triage decision before any state is
// consulted.
func validateTriageOperation(event gonostr.Event) (*protocol.Operation, protocol.IntakeDecisionV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.IntakeDecisionV1{}, fmt.Errorf("triage decision has an invalid NIP-01 identity or signature")
	}
	operation, err := protocol.ValidateOperationEvent(&event)
	if err != nil {
		return nil, protocol.IntakeDecisionV1{}, err
	}
	if operation.Domain != protocol.DomainTriage {
		return nil, protocol.IntakeDecisionV1{}, fmt.Errorf("expected a triage operation, got %s", operation.Op)
	}
	payload, err := protocol.DecodeIntakeDecision(*operation, int64(event.CreatedAt))
	if err != nil {
		return nil, protocol.IntakeDecisionV1{}, err
	}
	return operation, payload, nil
}

// triageAuthorization is the decision the bundle carries. A triage decision is
// an ordinary authorized mutation, not a coordination act: it asserts no lease
// and grants nothing.
func triageAuthorization() materializer.AuthorizationDecision {
	return materializer.AuthorizationDecision{
		Outcome:      materializer.AuthorizationAllow,
		Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
	}
}

func triageConflictResource(coordinate string) string { return "triage:" + coordinate }

func triageResult(op protocol.OperationName, payload protocol.IntakeDecisionV1, eventID, author string, decidedAt int64) json.RawMessage {
	result := map[string]any{
		"intake": payload.Intake, "intake_event_id": payload.IntakeEventID,
		"operation": string(op), "operation_id": eventID, "author": author,
		"reason": string(payload.Reason), "decided_at": decidedAt,
	}
	if state, ok := protocol.IntakeDecisionState(op); ok {
		result["state"] = string(state)
	}
	if payload.Note != "" {
		result["note"] = payload.Note
	}
	if payload.LinkedTask != "" {
		result["linked_task"] = payload.LinkedTask
	}
	if payload.SnoozeUntil != 0 {
		result["snooze_until"] = payload.SnoozeUntil
	}
	if payload.Disposition != "" {
		result["disposition"] = string(payload.Disposition)
	}
	if target := payload.MergeTarget; target != nil {
		merged := map[string]any{"type": string(target.Type)}
		if target.Intake != "" {
			merged["intake"], merged["intake_event_id"] = target.Intake, target.IntakeEventID
		}
		if target.Task != "" {
			merged["task"] = target.Task
		}
		result["merge_target"] = merged
	}
	if target := payload.RouteTarget; target != nil {
		result["route_target"] = map[string]any{"type": string(target.Type), "queue": target.Queue}
	}
	encoded, _ := json.Marshal(result)
	return encoded
}

// triageMethodOperations is the frozen method/operation pairing.
//
// A method and the signed decision it carries must agree, or a grant scoped to
// one capability would publish another: `triage/snooze` admitting a decline
// would make the method scope decorative.
var triageMethodOperations = map[string]protocol.OperationName{
	"triage/accept":  protocol.OpTriageAccept,
	"triage/decline": protocol.OpTriageDecline,
	"triage/merge":   protocol.OpTriageMerge,
	"triage/snooze":  protocol.OpTriageSnooze,
	"triage/route":   protocol.OpTriageRoute,
}

// triageOperationForMethod reports the operation one registry method carries.
func triageOperationForMethod(method string) (protocol.OperationName, bool) {
	op, ok := triageMethodOperations[strings.TrimSpace(method)]
	return op, ok
}
