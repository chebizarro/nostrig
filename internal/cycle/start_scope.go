package cycle

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// MaxCycleStartScopeCandidates bounds how many tasks one start-scope reading
// will replay.
//
// It is the same bound a close snapshot can carry, because a start scope that
// found more start members than a signed record can hold would have to be
// truncated, and a truncated denominator is worse than none.
const MaxCycleStartScopeCandidates = protocol.MaxCycleTaskFacts

// StartScopeSource replays task membership at a past instant.
//
// It is separate from TaskSnapshotSource rather than an extension of it, and
// that separation is the point: a close reads the current projection, while a
// start scope reads retained operations and re-derives from them. A deployment
// whose store cannot answer the second still closes cycles exactly as before.
type StartScopeSource interface {
	// CycleMembershipOperations returns every retained, authorized operation
	// that named this cycle coordinate in its targets, oldest first, together
	// with the generation they were read from.
	//
	// Membership is discoverable by the cycle because the protocol requires a
	// membership operation -- including a departure -- to name its cycle in
	// targets. That requirement exists for exactly this: without it, a task that
	// left would be invisible to the cycle it left.
	CycleMembershipOperations(ctx context.Context, repository, coordinate string) ([]MembershipOperation, string, error)

	// ReplayTaskAt re-derives one task from its own retained operations, applying
	// only those signed at or before instant.
	ReplayTaskAt(ctx context.Context, repository, taskID string, instant int64) (ReplayedTask, bool, error)
}

// MembershipOperation is one signed statement about a task's membership of one
// cycle. It is discovery evidence, not the answer: whether the task was a
// member at any given instant is decided by replaying the task, under the same
// last-writer rules the live projection uses.
type MembershipOperation struct {
	TaskID    string
	EventID   string
	CreatedAt int64
	// Assign is true for the operation that puts a task into the cycle and
	// false for the departure that takes it out.
	Assign bool
}

// ReplayedTask is one task as it stood at a past instant.
type ReplayedTask struct {
	TaskID string
	State  protocol.TaskStateV3
	// LastEventID is the last operation applied at or before the instant, and
	// FrontierDigest pins the causal position the state was read at. They are
	// what makes the reading checkable by another workspace.
	LastEventID    string
	Frontier       []string
	FrontierDigest string
	// Settled is false when the replay could not produce a complete task state
	// at that instant, which refuses the whole reading rather than contributing
	// a guess to it.
	Settled bool
}

// StartScope is one proof-bound reading of what a cycle held when it began.
type StartScope struct {
	Repository   string
	Coordinate   string
	Generation   string
	StartInstant int64
	// Members is every task that was in the cycle at the start instant, in task
	// order, as each stood at that instant.
	Members []ReplayedTask
	// Departed names the members that had left again before the close.
	Departed map[string]string
	Frontier []string
	Digest   string
}

// ReadStartScope replays every task that ever named one cycle and keeps those
// that were members at the instant the cycle began.
//
// The candidate set comes from the membership operations, and the answer comes
// from the replay. That asymmetry is deliberate. An operation naming the cycle
// proves the task touched it at some point, which is enough to make the task
// worth replaying; it does not prove the task was a member on day one, because
// a later operation may have moved it elsewhere and a concurrent one may have
// lost. Only re-deriving the task decides that, and re-deriving it through the
// same materializer the live projection uses is what stops a start-instant
// answer and a close-cutoff answer from being computed by two different rules.
func ReadStartScope(ctx context.Context, source StartScopeSource, current protocol.CycleV1, closeMembers []MemberTask) (StartScope, error) {
	if source == nil {
		return StartScope{}, fmt.Errorf("cycle start-scope evidence is unavailable")
	}
	start, err := protocol.CycleStartInstant(current)
	if err != nil {
		return StartScope{}, err
	}
	instant := start.Unix()
	operations, generation, err := source.CycleMembershipOperations(ctx, current.Repository, current.CycleCoordinate)
	if err != nil {
		return StartScope{}, err
	}
	candidates := map[string]struct{}{}
	for _, operation := range operations {
		candidates[operation.TaskID] = struct{}{}
	}
	// A task still in the cycle at the close must have joined it by a signed
	// operation, so it is already a candidate. It is added anyway: a workspace
	// missing that operation has incomplete evidence, and discovering that here
	// -- where the reading is refused -- is better than silently measuring a
	// denominator with a hole in it.
	closed := map[string]struct{}{}
	for _, member := range closeMembers {
		closed[member.TaskID] = struct{}{}
		candidates[member.TaskID] = struct{}{}
	}
	if len(candidates) > MaxCycleStartScopeCandidates {
		return StartScope{}, fmt.Errorf("cycle %s has %d tasks to replay, more than the %d a start scope can carry",
			current.CycleCoordinate, len(candidates), MaxCycleStartScopeCandidates)
	}

	scope := StartScope{
		Repository: current.Repository, Coordinate: current.CycleCoordinate,
		Generation: generation, StartInstant: instant, Departed: map[string]string{},
	}
	frontier := map[string]struct{}{}
	for _, taskID := range sortedKeys(candidates) {
		replayed, found, err := source.ReplayTaskAt(ctx, current.Repository, taskID, instant)
		if err != nil {
			return StartScope{}, err
		}
		if !found {
			// The task did not exist yet at the start instant, so it cannot have
			// been committed to at the start. That is an answer, not a gap.
			continue
		}
		if !replayed.Settled {
			return StartScope{}, fmt.Errorf("task %s could not be replayed to the start of cycle %s: refusing to measure a start scope over partial evidence",
				taskID, current.CycleCoordinate)
		}
		if replayed.State.CycleID != current.CycleCoordinate {
			continue
		}
		scope.Members = append(scope.Members, replayed)
		for _, id := range replayed.Frontier {
			frontier[id] = struct{}{}
		}
		if _, stillMember := closed[taskID]; !stillMember {
			scope.Departed[taskID] = departureEventID(operations, taskID, instant)
		}
	}
	sort.Slice(scope.Members, func(a, b int) bool { return scope.Members[a].TaskID < scope.Members[b].TaskID })
	scope.Frontier = indexstore.SortedUniqueStrings(keys(frontier))
	if len(scope.Frontier) > protocol.MaxCycleEvidenceFrontier {
		return StartScope{}, fmt.Errorf("cycle %s start-scope frontier holds %d events, more than the %d a record can pin",
			current.CycleCoordinate, len(scope.Frontier), protocol.MaxCycleEvidenceFrontier)
	}
	scope.Digest = protocol.FrontierDigest(scope.Frontier)
	return scope, nil
}

// departureEventID names the operation that took a start member back out of the
// cycle: the last departure signed after the start instant.
//
// The last rather than the first, because a task may leave, be re-added, and
// leave again; what the record states is how it came to be outside the cycle at
// the close, which is the departure nothing followed.
func departureEventID(operations []MembershipOperation, taskID string, instant int64) string {
	eventID := ""
	var at int64
	for _, operation := range operations {
		if operation.TaskID != taskID || operation.Assign || operation.CreatedAt < instant {
			continue
		}
		if eventID == "" || operation.CreatedAt > at || (operation.CreatedAt == at && operation.EventID > eventID) {
			eventID, at = operation.EventID, operation.CreatedAt
		}
	}
	return eventID
}

// StartScopeRecord derives the signed-shaped start-scope facts of one cycle.
//
// The aggregates are built by the same builder a close snapshot uses, so the
// two readings are comparable: start_scope and initial_scope differ because
// they were measured at different instants, never because they were counted by
// different rules.
func StartScopeRecord(scope StartScope, cycleEventID string, closeMembers []MemberTask) (protocol.CycleStartScopeV1, error) {
	closed := map[string]struct{}{}
	for _, member := range closeMembers {
		closed[member.TaskID] = struct{}{}
	}
	facts := make([]protocol.CycleStartTaskFactV1, 0, len(scope.Members))
	var startScope, departedScope aggregateBuilder
	for _, member := range scope.Members {
		_, stillMember := closed[member.TaskID]
		fact := protocol.CycleStartTaskFactV1{
			TaskID: member.TaskID, MemberAtStart: true, MemberAtClose: stillMember,
			StartCategory: member.State.StatusCategory,
			StartEstimate: cloneEstimate(member.State.EstimatePoints),
			StartEventID:  member.LastEventID, StartFrontierDigest: member.FrontierDigest,
		}
		if !stillMember {
			fact.DepartedEventID = scope.Departed[member.TaskID]
		}
		facts = append(facts, fact)
		measured := MemberTask{TaskID: member.TaskID, State: member.State}
		startScope.add(measured)
		if !stillMember {
			departedScope.add(measured)
		}
	}
	return protocol.CanonicalCycleStartScopeV1(protocol.CycleStartScopeV1{
		Schema: protocol.SchemaCycleStartScopeV1, Repository: scope.Repository,
		CycleCoordinate: scope.Coordinate, CycleEventID: cycleEventID,
		StartInstant: scope.StartInstant, EvidenceGeneration: scope.Generation,
		TaskFacts: facts, StartScope: startScope.build(), DepartedScope: departedScope.build(),
		EvidenceFrontier: scope.Frontier,
	})
}

// VerifyStartScopeFacts proves a submitted start-scope record states the same
// facts this workspace derives from its own evidence.
//
// It mirrors VerifyCloseFacts exactly, including recomputing the submitted
// digest over the submitted record before comparing: comparing digests alone
// would accept an inflated denominator carrying an honest digest copied from
// somewhere else.
func VerifyStartScopeFacts(derived, submitted protocol.CycleStartScopeV1) error {
	if submitted.EvidenceFrontierDigest != derived.EvidenceFrontierDigest {
		return fmt.Errorf("start scope pins a different evidence frontier than this workspace observes")
	}
	recomputed, err := protocol.CycleStartScopeFactsDigest(submitted)
	if err != nil {
		return err
	}
	if recomputed != submitted.FactsDigest {
		return fmt.Errorf("start scope's facts digest does not describe the facts it carries")
	}
	if submitted.FactsDigest != derived.FactsDigest {
		return fmt.Errorf("start scope states figures this workspace does not derive from the same evidence")
	}
	return nil
}

// IndexstoreStartScopeSource answers both start-scope questions from one index.
type IndexstoreStartScopeSource struct {
	Store  indexstore.Store
	Config materializer.Config
}

// CycleMembershipOperations reads the operations that named one cycle.
//
// The scan is narrowed to the two operation names membership is written by, so
// the cost is proportional to a repository's membership churn rather than to
// its whole corpus. Each candidate row is then decoded and kept only if it
// really is a membership operation naming this cycle: the selector index tells
// the store which rows to hand over, and the protocol -- not the index -- says
// what they mean.
func (s IndexstoreStartScopeSource) CycleMembershipOperations(ctx context.Context, repository, coordinate string) ([]MembershipOperation, string, error) {
	if s.Store == nil {
		return nil, "", fmt.Errorf("cycle start-scope evidence is unavailable")
	}
	var operations []MembershipOperation
	var generation string
	err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var ok bool
		var e error
		generation, ok, e = tx.ActiveGeneration(ctx, repository)
		if e != nil || !ok {
			return e
		}
		inputs, e := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{
			Repository:         repository,
			OperationSelectors: []string{string(protocol.OpFieldSet), string(protocol.OpFieldClear)},
		})
		if e != nil {
			return e
		}
		for _, input := range inputs {
			operation, ok, e := decodeTaskOperation(input)
			if e != nil {
				return e
			}
			if !ok || operation.Field != protocol.CycleMembershipField {
				continue
			}
			if len(operation.Targets) != 1 || operation.Targets[0] != coordinate {
				continue
			}
			operations = append(operations, MembershipOperation{
				TaskID: operation.TaskID, EventID: input.Event.EventID,
				CreatedAt: input.Event.CreatedAt, Assign: operation.Op == protocol.OpFieldSet,
			})
		}
		return nil
	})
	if err != nil {
		return nil, "", err
	}
	sort.Slice(operations, func(a, b int) bool {
		if operations[a].CreatedAt != operations[b].CreatedAt {
			return operations[a].CreatedAt < operations[b].CreatedAt
		}
		return operations[a].EventID < operations[b].EventID
	})
	return operations, generation, nil
}

// ReplayTaskAt re-derives one task from its retained operations, stopping at the
// instant.
//
// The replay starts from an empty task rather than from the stored projection,
// because the projection is the task as it is now and no amount of subtraction
// recovers what it was. Only operations signed at or before the instant are
// applied, and the ones that are applied go through the same materializer the
// live path uses, so the past state is derived by the rules that derived the
// present one.
func (s IndexstoreStartScopeSource) ReplayTaskAt(ctx context.Context, repository, taskID string, instant int64) (ReplayedTask, bool, error) {
	if s.Store == nil {
		return ReplayedTask{}, false, fmt.Errorf("cycle start-scope evidence is unavailable")
	}
	key := indexstore.TaskKey{Repository: repository, TaskID: taskID}
	var inputs []indexstore.ReplayInput
	if err := s.Store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		inputs, e = tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: repository, Task: &key})
		return e
	}); err != nil {
		return ReplayedTask{}, false, err
	}
	engine, err := materializer.NewTask(materializer.TaskCoordinate{Repository: repository, TaskID: taskID}, s.Config)
	if err != nil {
		return ReplayedTask{}, false, err
	}
	applied := 0
	lastEventID := ""
	for _, input := range inputs {
		if input.Event.CreatedAt > instant {
			continue
		}
		if input.Event.Kind != protocol.KindOperation ||
			input.Authorization.Resolution != indexstore.AuthorizationAllowed ||
			input.Authorization.Decision.Outcome != materializer.AuthorizationAllow {
			continue
		}
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return ReplayedTask{}, false, fmt.Errorf("%w: decode replay event %s: %v",
				indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		engine.Apply(&event, input.Authorization.Decision)
		applied++
		if lastEventID == "" || input.Event.EventID > lastEventID {
			lastEventID = input.Event.EventID
		}
	}
	if applied == 0 {
		// Nothing had been signed about this task by the start instant, so the
		// task did not exist yet.
		return ReplayedTask{}, false, nil
	}
	state, err := engine.State()
	if err != nil {
		// A task whose replay cannot produce a state at that instant is not a
		// task this reading may guess about.
		return ReplayedTask{TaskID: taskID}, true, nil
	}
	frontier := append([]string(nil), engine.Frontier()...)
	sorted := indexstore.SortedUniqueStrings(frontier)
	return ReplayedTask{
		TaskID: taskID, State: state, LastEventID: lastEventID,
		Frontier: sorted, FrontierDigest: protocol.FrontierDigest(sorted), Settled: true,
	}, true, nil
}

// decodeTaskOperation decodes one retained input as a task operation, or reports
// that it is not one.
func decodeTaskOperation(input indexstore.ReplayInput) (protocol.Operation, bool, error) {
	if input.Event.Kind != protocol.KindOperation ||
		input.Authorization.Resolution != indexstore.AuthorizationAllowed ||
		input.Authorization.Decision.Outcome != materializer.AuthorizationAllow {
		return protocol.Operation{}, false, nil
	}
	var event gonostr.Event
	if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
		return protocol.Operation{}, false, fmt.Errorf("%w: decode replay event %s: %v",
			indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
	}
	decoded, err := protocol.DecodeEvent(&event)
	if err != nil {
		return protocol.Operation{}, false, nil
	}
	operation, ok := decoded.(*protocol.Operation)
	if !ok {
		return protocol.Operation{}, false, nil
	}
	return *operation, true, nil
}

func sortedKeys(values map[string]struct{}) []string {
	out := keys(values)
	sort.Strings(out)
	return out
}
