package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	gonostr "fiatjaf.com/nostr"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable cycle conflict reasons. They are constants because a client decides
// whether to retry, refetch, or stop on them, and a reworded string would be a
// silent behaviour change on the far side of the wire.
const (
	// CycleConflictStaleProjection means the caller's expected revision is not
	// the projected one.
	CycleConflictStaleProjection = "stale_projection"
	// CycleConflictStaleRevision means the payload's lineage claim disagrees
	// with the projection.
	CycleConflictStaleRevision = "stale_revision"
	// CycleConflictStaleTimestamp means the successor is stamped at or before
	// the revision it replaces, so no reader would ever prefer it.
	CycleConflictStaleTimestamp = "stale_timestamp"
	// CycleConflictUnknownPreviousRevision means the payload cites a predecessor
	// this workspace has never projected.
	CycleConflictUnknownPreviousRevision = "unknown_previous_revision"
	// CycleConflictAlreadyExists means a create names a coordinate that is
	// already projected.
	CycleConflictAlreadyExists = "cycle_already_exists"
	// CycleConflictAbsent means an update names a coordinate that is not
	// projected at all.
	CycleConflictAbsent = "cycle_absent"
	// CycleConflictClosed means the cycle is closed and terminal.
	CycleConflictClosed = "cycle_closed"
	// CycleConflictIdentityConflict means the logical identity this cycle claims
	// is already held by a different author's root. Only the winning root's
	// coordinate resolves as canonical.
	CycleConflictIdentityConflict = "cycle_identity_conflict"
)

// CycleEntityPublishRequest carries one caller-signed cycle entity unchanged.
// The service never authors a cycle: when a timebox starts, how long it runs,
// and what it targets are statements by an identified author, so they are signed
// by that author on the wire and republished byte for byte.
type CycleEntityPublishRequest struct {
	Repository string
	// ExpectedEventID is the current projected revision the caller believes it
	// is replacing. It is the optimistic-concurrency token; the payload's own
	// previous_event_id is the lineage claim, and both must agree with the
	// projection.
	ExpectedEventID string
	SignedEntity    gonostr.Event
	CommandID       string
	CommandSigner   string
}

// CyclePreparingLedger is the optional preparation seam.
type CyclePreparingLedger interface {
	PrepareCycleCreate(context.Context, CycleEntityPublishRequest) (*MutationBundle, error)
	PrepareCycleUpdate(context.Context, CycleEntityPublishRequest) (*MutationBundle, error)
}

// CycleStateRepository reads the projected cycle evidence a publication or query
// needs. The generation-scoped projection that satisfies it is owned by the
// indexer workstream; this package only states what it needs to read.
type CycleStateRepository interface {
	LoadCycle(ctx context.Context, repository, coordinate string) (cycle.Revision, bool, error)
	ListCycles(ctx context.Context, query cycle.ListQuery) ([]cycle.Revision, error)
}

// IndexstoreCycleStateRepository reads projected cycle state from the same index
// the indexer writes, always from the active generation and always inside one
// transaction snapshot.
//
// It closes the read seam item 1 declared: the preparer states what it needs,
// and this is the projection that satisfies it.
type IndexstoreCycleStateRepository struct{ Store indexstore.Store }

func (r IndexstoreCycleStateRepository) LoadCycle(ctx context.Context, repository, coordinate string) (cycle.Revision, bool, error) {
	if r.Store == nil {
		return cycle.Revision{}, false, fmt.Errorf("cycle indexstore is unavailable")
	}
	key, err := indexstore.CycleKeyForCoordinate(coordinate)
	if err != nil {
		return cycle.Revision{}, false, err
	}
	if key.Repository != repository {
		return cycle.Revision{}, false, fmt.Errorf("cycle %s is not anchored in repository %s", coordinate, repository)
	}
	var record indexstore.CycleRecord
	var found bool
	var generation string
	err = r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var ok bool
		var e error
		generation, ok, e = tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		record, found, e = tx.Cycle(ctx, key, generation)
		return e
	})
	if err != nil || !found {
		return cycle.Revision{}, false, err
	}
	// The returned revision carries its own coordinate. When the identity is
	// projected but its canonical root is another author's, the caller sees the
	// winner and can refuse with a real conflict; reporting "not found" would let
	// a losing root be created a second time.
	return cycleRevisionFromRecord(record, generation), true, nil
}

func (r IndexstoreCycleStateRepository) ListCycles(ctx context.Context, query cycle.ListQuery) ([]cycle.Revision, error) {
	if r.Store == nil {
		return nil, fmt.Errorf("cycle indexstore is unavailable")
	}
	var records []indexstore.CycleRecord
	var generation string
	err := r.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var ok bool
		var e error
		generation, ok, e = tx.ActiveGeneration(ctx, query.Repository)
		if e != nil || !ok {
			return e
		}
		records, e = tx.ListCycles(ctx, generation, indexstore.CycleQuery{
			Repository: query.Repository, Scope: query.Scope,
			IncludeClosed: query.IncludeClosed, Limit: query.Limit,
		})
		return e
	})
	if err != nil {
		return nil, err
	}
	out := make([]cycle.Revision, 0, len(records))
	for _, record := range records {
		out = append(out, cycleRevisionFromRecord(record, generation))
	}
	return out, nil
}

func cycleRevisionFromRecord(record indexstore.CycleRecord, generation string) cycle.Revision {
	clone := record.Clone()
	return cycle.Revision{
		Key:             cycle.Key{Repository: clone.Key.Repository, Coordinate: clone.Coordinate},
		EventID:         clone.EventID,
		PreviousEventID: clone.PreviousEventID,
		Author:          clone.Author,
		CreatedAt:       clone.CreatedAt,
		Cycle:           clone.Cycle,
		Generation:      generation,
		Completeness:    clone.Completeness,
		Reason:          clone.Reason,
	}
}

// CycleMutationPreparer verifies caller-signed cycle entities and assembles an
// immutable publication plan. It never signs, rewrites, or reorders a caller's
// bytes.
type CycleMutationPreparer struct {
	State CycleStateRepository
}

var _ CyclePreparingLedger = (*CycleMutationPreparer)(nil)

// PrepareCycleCreate validates one signed root revision.
//
// A create is the revision that fixes the stable coordinate, so the entity's own
// coordinate must be the one this author would produce: a create claiming
// somebody else's root coordinate would attach a new lineage to an identity it
// does not own.
func (p *CycleMutationPreparer) PrepareCycleCreate(ctx context.Context, request CycleEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, cycleMutationCreate)
}

// PrepareCycleUpdate validates one signed successor revision.
func (p *CycleMutationPreparer) PrepareCycleUpdate(ctx context.Context, request CycleEntityPublishRequest) (*MutationBundle, error) {
	return p.prepare(ctx, request, cycleMutationUpdate)
}

type cycleMutationMode string

const (
	cycleMutationCreate cycleMutationMode = "create"
	cycleMutationUpdate cycleMutationMode = "update"
)

// cycleModeActions is the exact signed action each command accepts.
//
// The command and the payload must agree about which transition is happening,
// because the action is what a signed grant's method scope is checked against.
// Closing and rollover actions are deliberately absent: their commands do not
// exist yet, and admitting their payloads here would let a terminal revision be
// published under an ordinary create or update authority.
var cycleModeActions = map[cycleMutationMode]protocol.CycleRevisionAction{
	cycleMutationCreate: protocol.CycleActionCreate,
	cycleMutationUpdate: protocol.CycleActionUpdate,
}

func (p *CycleMutationPreparer) prepare(ctx context.Context, request CycleEntityPublishRequest, mode cycleMutationMode) (*MutationBundle, error) {
	if p == nil || p.State == nil {
		return nil, fmt.Errorf("cycle mutation state is unavailable")
	}
	entity, payload, err := validateCycleEntity(request.SignedEntity)
	if err != nil {
		return nil, err
	}
	repository := strings.TrimSpace(request.Repository)
	if repository == "" || payload.Repository != repository {
		return nil, fmt.Errorf("cycle repository mismatch")
	}
	if err := requireCycleModeAction(mode, payload.Action); err != nil {
		return nil, err
	}
	signer := strings.ToLower(strings.TrimSpace(request.CommandSigner))
	if signer == "" || signer != request.SignedEntity.PubKey.Hex() {
		return nil, fmt.Errorf("command signer must equal cycle signer")
	}
	if strings.TrimSpace(request.CommandID) == "" {
		return nil, fmt.Errorf("cycle command ID is required")
	}

	coordinate := payload.CycleCoordinate
	current, found, err := p.State.LoadCycle(ctx, repository, coordinate)
	if err != nil {
		return nil, err
	}
	submitted := request.SignedEntity.ID.Hex()
	expected := strings.TrimSpace(request.ExpectedEventID)
	unchanged := false

	if found && current.Key.Coordinate != coordinate {
		// The identity exists under another author's root. Publishing here would
		// produce an event at a `d` value that root already owns, so a relay
		// would keep only one of them and this workspace would report a cycle no
		// reader could resolve.
		return nil, &ConflictError{
			Resource: cycleConflictResource(coordinate), Reason: CycleConflictIdentityConflict,
			ActualEventID: current.EventID,
		}
	}
	switch {
	case found && current.EventID == submitted:
		// An exact resubmission is the same statement, so a retried command is
		// idempotent rather than a conflict. This is checked before succession so
		// a retried revision is not refused for replacing itself.
		unchanged = true
	case mode == cycleMutationCreate:
		if found {
			return nil, &ConflictError{
				Resource: cycleConflictResource(coordinate), Reason: CycleConflictAlreadyExists,
				ActualEventID: current.EventID,
			}
		}
		if expected != "" {
			return nil, &ConflictError{Resource: cycleConflictResource(coordinate), Reason: CycleConflictStaleProjection, ExpectedEventID: expected}
		}
		if payload.PreviousEventID != "" {
			// A predecessor the projection has never seen cannot be verified, and
			// admitting it would let an unverifiable lineage claim through.
			return nil, &ConflictError{Resource: cycleConflictResource(coordinate), Reason: CycleConflictUnknownPreviousRevision, ExpectedEventID: payload.PreviousEventID}
		}
		scope, scopeErr := payload.Scope()
		if scopeErr != nil {
			return nil, scopeErr
		}
		// The root revision fixes the coordinate, so this signer must be the
		// author it names.
		rootCoordinate, coordinateErr := protocol.CycleCoordinate(signer, scope, payload.ID)
		if coordinateErr != nil {
			return nil, coordinateErr
		}
		if rootCoordinate != coordinate {
			return nil, fmt.Errorf("a cycle create must claim its own signer's root coordinate")
		}
	default:
		if !found {
			return nil, &ConflictError{Resource: cycleConflictResource(coordinate), Reason: CycleConflictAbsent, ExpectedEventID: expected}
		}
		if current.Cycle.Closed() {
			return nil, &ConflictError{Resource: cycleConflictResource(coordinate), Reason: CycleConflictClosed, ActualEventID: current.EventID}
		}
		if expected == "" || expected != current.EventID {
			return nil, &ConflictError{
				Resource: cycleConflictResource(coordinate), Reason: CycleConflictStaleProjection,
				ExpectedEventID: expected, ActualEventID: current.EventID,
			}
		}
		if payload.PreviousEventID != current.EventID {
			return nil, &ConflictError{
				Resource: cycleConflictResource(coordinate), Reason: CycleConflictStaleRevision,
				ExpectedEventID: payload.PreviousEventID, ActualEventID: current.EventID,
			}
		}
		if int64(request.SignedEntity.CreatedAt) <= current.CreatedAt {
			// Replaceable events resolve by created_at. A revision stamped at or
			// before the one it replaces would never win, so publishing it would
			// report success for a change no reader will ever see.
			return nil, &ConflictError{
				Resource: cycleConflictResource(coordinate), Reason: CycleConflictStaleTimestamp,
				ExpectedEventID: fmt.Sprintf("created_at > %d", current.CreatedAt),
				ActualEventID:   fmt.Sprintf("created_at %d", int64(request.SignedEntity.CreatedAt)),
			}
		}
		if err := protocol.ValidateCycleRevisionSuccession(current.Cycle, payload); err != nil {
			return nil, err
		}
	}

	bundle := &MutationBundle{
		BundleID:               stableMutationID("cycle", string(mode), request.CommandID, coordinate, submitted),
		Repository:             repository,
		ResourceKind:           ResourceKindCycle,
		ResourceID:             coordinate,
		Unchanged:              unchanged,
		EntityEvent:            cloneBundleEventPointer(&request.SignedEntity),
		LegacyResult:           cycleResult(payload, coordinate, submitted, mode, unchanged),
		ExpectedSnapshotDigest: indexstore.DigestBytes(entity.Data),
	}
	return cloneMutationBundle(bundle), nil
}

// validateCycleEntity proves a submitted event is a structurally valid,
// correctly identified, caller-signed cycle entity before any state is
// consulted.
func validateCycleEntity(event gonostr.Event) (*protocol.CollaborationEntity, protocol.CycleV1, error) {
	if event.ID == gonostr.ZeroID || !event.CheckID() || !casnostr.VerifyEvent((*casnostr.Event)(&event)) {
		return nil, protocol.CycleV1{}, fmt.Errorf("cycle has an invalid NIP-01 identity or signature")
	}
	entity, err := protocol.ValidateCollaborationEntityEvent(&event)
	if err != nil {
		return nil, protocol.CycleV1{}, err
	}
	if entity.Type != protocol.EntityCycle {
		return nil, protocol.CycleV1{}, fmt.Errorf("expected a cycle entity, got %s", entity.Type)
	}
	payload, err := protocol.DecodeCycle(*entity)
	if err != nil {
		return nil, protocol.CycleV1{}, err
	}
	return entity, payload, nil
}

// requireCycleModeAction proves a command and its signed entity agree about
// which transition is being written.
func requireCycleModeAction(mode cycleMutationMode, action protocol.CycleRevisionAction) error {
	want, ok := cycleModeActions[mode]
	if !ok {
		return fmt.Errorf("cycle mode %q has no registered action", mode)
	}
	if action != want {
		return fmt.Errorf("cycle %s requires a %q revision, got %q", mode, want, action)
	}
	return nil
}

func cycleConflictResource(coordinate string) string { return "cycle:" + coordinate }

func cycleResult(payload protocol.CycleV1, coordinate, eventID string, mode cycleMutationMode, unchanged bool) json.RawMessage {
	result := map[string]any{
		"repository": payload.Repository, "coordinate": coordinate, "id": payload.ID,
		"entity_event_id": eventID, "cycle_event_id": eventID,
		"operation": string(mode), "unchanged": unchanged,
		"action": string(payload.Action), "name": payload.Name,
		"sequence": payload.Sequence, "creator": payload.Creator,
		"time_zone": payload.TimeZone, "start_date": payload.StartDate, "end_date": payload.EndDate,
		"cooldown_days": payload.CooldownDays, "rollover_policy": string(payload.RolloverPolicy),
		"auto_assignment": string(payload.AutoAssignment), "closed": payload.Closed(),
	}
	if payload.Team != "" {
		result["team"] = payload.Team
	}
	if payload.PredecessorCycle != "" {
		result["predecessor_cycle"] = payload.PredecessorCycle
		result["predecessor_event_id"] = payload.PredecessorEventID
	}
	if payload.PreviousEventID != "" {
		result["previous_event_id"] = payload.PreviousEventID
	}
	if payload.CapacityPoints != nil {
		result["capacity_points"] = *payload.CapacityPoints
	}
	if payload.ScopeTargetTasks != nil {
		result["scope_target_tasks"] = *payload.ScopeTargetTasks
	}
	if payload.ScopeTargetPoints != nil {
		result["scope_target_points"] = *payload.ScopeTargetPoints
	}
	encoded, _ := json.Marshal(result)
	return encoded
}
