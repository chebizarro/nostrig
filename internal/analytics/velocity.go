package analytics

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// SchemaVelocityTrendV1 names the derived velocity trend on CLI output. It is
// a sibling of manifest.analytics-series.v1 rather than the same schema
// because the shape genuinely differs: a trend point is one cycle carrying the
// signed scope aggregates of its close snapshot, not a bucketed tally over a
// window.
const SchemaVelocityTrendV1 = "manifest.analytics-velocity-trend.v1"

// MaxVelocityChain bounds one trend. A chain longer than this is a different
// question, not a truncated answer.
const MaxVelocityChain = 500

// VelocityRequest is one trend question: the repository and any cycle on the
// chain. The walk finds the chain root through the predecessor pins and
// follows successors forward, so every entry point onto one chain states the
// same points.
type VelocityRequest struct {
	Repository string
	Cycle      string
}

// VelocityStartScopeV1 is the start-instant companion reading of one closed
// point, re-derived from retained operations under the exact rules
// manifest.cycle-start-scope.v1 signs. It is attached only when the replay
// succeeds: a source that could not replay simply has no start scope, and
// nothing here estimates one.
type VelocityStartScopeV1 struct {
	StartInstant int64 `json:"start_instant"`
	// StartScope is what the cycle held on day one; DepartedScope is the
	// subset that had left by the close — the fact the close snapshot cannot
	// carry.
	StartScope    protocol.CycleScopeAggregateV1 `json:"start_scope"`
	DepartedScope protocol.CycleScopeAggregateV1 `json:"departed_scope"`
	// FactsDigest and EvidenceFrontierDigest are the record's own proof pins,
	// so the reading is checkable against any independently derived
	// manifest.cycle-start-scope.v1 record.
	FactsDigest            string `json:"facts_digest"`
	EvidenceFrontierDigest string `json:"evidence_frontier_digest"`
}

// VelocityRolloverV1 states the mutual pins of one rollover: the closing
// revision's rollover_result pointing forward and the successor's
// rollover_intent pointing back. Both are verified against the retained
// revisions, and a pin that does not hold is reported, never repaired.
type VelocityRolloverV1 struct {
	SuccessorCycle string `json:"successor_cycle"`
	MovedTasks     int32  `json:"moved_tasks"`
	ManifestDigest string `json:"manifest_digest"`
	// ResultPinHolds: this close's rollover_result names the next point's
	// coordinate and its exact root revision.
	ResultPinHolds bool `json:"result_pin_holds"`
	// IntentPinHolds: the successor's rollover_intent names this cycle and the
	// exact revision the close was derived against.
	IntentPinHolds bool `json:"intent_pin_holds"`
}

// VelocityPointV1 is one cycle on the trend.
//
// For a closed cycle every aggregate is copied from the SIGNED close snapshot
// — a closed cycle's velocity is never recomputed from live state, because by
// now the tasks that were in it have moved on and a recomputation would answer
// a different question every time it was asked (§5.3.3). The open tip of a
// chain, if any, carries a live reading instead and says so.
type VelocityPointV1 struct {
	Coordinate   string `json:"coordinate"`
	Sequence     uint32 `json:"sequence"`
	Name         string `json:"name"`
	StartDate    string `json:"start_date"`
	EndDate      string `json:"end_date"`
	TimeZone     string `json:"time_zone"`
	CycleEventID string `json:"cycle_event_id"`

	Closed   bool  `json:"closed"`
	ClosedAt int64 `json:"closed_at,omitempty"`

	InitialScope   protocol.CycleScopeAggregateV1 `json:"initial_scope"`
	FinalScope     protocol.CycleScopeAggregateV1 `json:"final_scope"`
	CompletedScope protocol.CycleScopeAggregateV1 `json:"completed_scope"`

	// CloseFactsDigest and CloseEvidenceFrontierDigest are the signed
	// snapshot's own pins, carried so a reader can hold the point against the
	// close event without re-deriving anything.
	CloseFactsDigest            string `json:"close_facts_digest,omitempty"`
	CloseEvidenceFrontierDigest string `json:"close_evidence_frontier_digest,omitempty"`
	// LiveEvidenceDigest pins the membership frontier an open point's reading
	// was derived at.
	LiveEvidenceDigest string `json:"live_evidence_digest,omitempty"`
	// LiveScopeUnavailable marks an open point whose membership evidence could
	// not be read; its aggregates are zero and mean nothing. Stated rather
	// than omitted so an open tip never silently disappears from its chain.
	LiveScopeUnavailable bool `json:"live_scope_unavailable,omitempty"`

	Rollover   *VelocityRolloverV1   `json:"rollover,omitempty"`
	StartScope *VelocityStartScopeV1 `json:"start_scope,omitempty"`
}

// VelocityTrend is one derived trend across a cycle sequence chain.
//
// Completeness and its reasons are workspace-local operational statements and
// are OUTSIDE the facts digest, exactly as in the analytics series: honest
// derivers of one corpus must digest-agree even when their relay coverage
// states differ.
type VelocityTrend struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`

	Completeness        indexstore.Completeness `json:"completeness"`
	CompletenessReasons []string                `json:"completeness_reasons,omitempty"`

	Points []VelocityPointV1 `json:"points"`

	EvidenceFrontier       []string `json:"evidence_frontier,omitempty"`
	EvidenceFrontierDigest string   `json:"evidence_frontier_digest"`
	EvidenceGeneration     string   `json:"evidence_generation,omitempty"`
	FactsDigest            string   `json:"facts_digest"`
}

// velocityFactsDigest covers the repository, every point, and the evidence
// frontier. The requested entry coordinate is deliberately outside: every
// entry point onto one chain derives the same points, and the digest must say
// so. evidence_generation, completeness, and the digest itself are outside as
// always.
func velocityFactsDigest(trend VelocityTrend) (string, error) {
	payload := struct {
		Repository string            `json:"repository"`
		Points     []VelocityPointV1 `json:"points"`
		Frontier   []string          `json:"frontier"`
	}{Repository: trend.Repository, Points: trend.Points, Frontier: trend.EvidenceFrontier}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(encoded), nil
}

// VerifyVelocityTrend proves a carried trend states the same facts this
// workspace derives from its own evidence, with the same three-step discipline
// as VerifyAnalyticsSeries: frontier equality, then the submitted digest
// recomputed over the submitted facts, then digest equality.
func VerifyVelocityTrend(derived, submitted VelocityTrend) error {
	if submitted.EvidenceFrontierDigest != derived.EvidenceFrontierDigest {
		return fmt.Errorf("velocity trend pins a different evidence frontier than this workspace observes")
	}
	recomputed, err := velocityFactsDigest(submitted)
	if err != nil {
		return err
	}
	if recomputed != submitted.FactsDigest {
		return fmt.Errorf("velocity trend's facts digest does not describe the facts it carries")
	}
	if submitted.FactsDigest != derived.FactsDigest {
		return fmt.Errorf("velocity trend states facts this workspace does not derive from the same evidence")
	}
	return nil
}

// DeriveVelocityTrend reads one chain's velocity trend from the local index in
// one transaction snapshot.
func DeriveVelocityTrend(ctx context.Context, store indexstore.Store, request VelocityRequest) (VelocityTrend, error) {
	if store == nil {
		return VelocityTrend{}, fmt.Errorf("velocity evidence is unavailable")
	}
	var trend VelocityTrend
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		trend, e = deriveVelocityTrendInTx(ctx, tx, request)
		return e
	})
	if err != nil {
		return VelocityTrend{}, err
	}
	return trend, nil
}

// deriveVelocityTrendInTx derives one trend from a single already-open
// transaction snapshot, so a dashboard render can answer many questions at
// one shared evidence frontier.
func deriveVelocityTrendInTx(ctx context.Context, tx indexstore.ReadTx, request VelocityRequest) (VelocityTrend, error) {
	if request.Repository == "" || request.Cycle == "" {
		return VelocityTrend{}, fmt.Errorf("a velocity trend requires a repository and a cycle coordinate on the chain")
	}
	scope, _, _, _, err := protocol.ParseCycleCoordinate(request.Cycle)
	if err != nil {
		return VelocityTrend{}, fmt.Errorf("cycle coordinate: %w", err)
	}

	trend := VelocityTrend{Schema: SchemaVelocityTrendV1, Repository: request.Repository, Completeness: indexstore.CompletenessComplete}
	var reasons []string
	var frontier []string

	run := func() error {
		generation, ok, err := tx.ActiveGeneration(ctx, request.Repository)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("repository %s has no active generation", request.Repository)
		}
		trend.EvidenceGeneration = generation

		coverage, err := tx.Coverage(ctx, request.Repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, request.Repository)
		if err != nil {
			return err
		}
		if state, reason := indexstore.AggregateCoverage(coverage, gaps); state != indexstore.CompletenessComplete {
			trend.Completeness = indexstore.CompletenessBoundedIncomplete
			reasons = append(reasons, fmt.Sprintf("coverage:%s:%s", state, reason))
			for _, gap := range gaps {
				if gap.ClosedAt == nil {
					reasons = append(reasons, fmt.Sprintf("gap:%s:%s:%s", gap.Key.Relay, gap.ID, gap.Reason))
				}
			}
		}

		chain, chainReasons, err := walkCycleChain(ctx, tx, generation, request.Repository, scope, request.Cycle)
		if err != nil {
			return err
		}
		if len(chainReasons) > 0 {
			trend.Completeness = indexstore.CompletenessBoundedIncomplete
			reasons = append(reasons, chainReasons...)
		}

		for index, record := range chain {
			point := VelocityPointV1{
				Coordinate: record.Coordinate, Sequence: record.Cycle.Sequence, Name: record.Cycle.Name,
				StartDate: record.Cycle.StartDate, EndDate: record.Cycle.EndDate, TimeZone: record.Cycle.TimeZone,
				CycleEventID: record.EventID, Closed: record.Closed(),
			}
			frontier = append(frontier, record.EventID)
			if record.Completeness != indexstore.CompletenessComplete {
				trend.Completeness = indexstore.CompletenessBoundedIncomplete
				reasons = append(reasons, "cycle-projection-unsettled:"+record.Coordinate)
			}
			if record.ChainReason != "" {
				trend.Completeness = indexstore.CompletenessBoundedIncomplete
				reasons = append(reasons, fmt.Sprintf("cycle-chain:%s:%s", record.Coordinate, record.ChainReason))
			}

			if snapshot := record.Cycle.CloseSnapshot; snapshot != nil {
				// The whole point of a signed close: copy, never recompute.
				point.ClosedAt = snapshot.ClosedAt
				point.InitialScope = cloneScopeAggregate(snapshot.InitialScope)
				point.FinalScope = cloneScopeAggregate(snapshot.FinalScope)
				point.CompletedScope = cloneScopeAggregate(snapshot.CompletedScope)
				point.CloseFactsDigest = snapshot.FactsDigest
				point.CloseEvidenceFrontierDigest = snapshot.EvidenceFrontierDigest

				if result := snapshot.RolloverResult; result != nil {
					rollover := &VelocityRolloverV1{
						SuccessorCycle: result.SuccessorCycle,
						MovedTasks:     int32(len(result.MovedTaskIDs)),
						ManifestDigest: result.ManifestDigest,
					}
					if index+1 < len(chain) {
						rollover.ResultPinHolds, rollover.IntentPinHolds, err =
							verifyRolloverPins(ctx, tx, generation, record, chain[index+1])
						if err != nil {
							return err
						}
						if !rollover.ResultPinHolds || !rollover.IntentPinHolds {
							trend.Completeness = indexstore.CompletenessBoundedIncomplete
							reasons = append(reasons, "cycle-rollover-pin-broken:"+record.Coordinate)
						}
					}
					point.Rollover = rollover
				}

				startScope, startFrontier, startErr := deriveStartScope(ctx, tx, generation, record)
				if startErr != nil {
					// Omitted, not faked: a source that could not replay the
					// start instant has no start scope. The gap is named.
					trend.Completeness = indexstore.CompletenessBoundedIncomplete
					reasons = append(reasons, "cycle-start-scope-unavailable:"+record.Coordinate)
				} else {
					point.StartScope = startScope
					frontier = append(frontier, startFrontier...)
				}
			} else {
				live, liveFrontier, liveErr := deriveLiveScope(ctx, tx, generation, record)
				if liveErr != nil {
					point.LiveScopeUnavailable = true
					trend.Completeness = indexstore.CompletenessBoundedIncomplete
					reasons = append(reasons, "cycle-live-scope-unavailable:"+record.Coordinate)
				} else {
					point.InitialScope, point.FinalScope, point.CompletedScope = live.InitialScope, live.FinalScope, live.CompletedScope
					point.LiveEvidenceDigest = live.EvidenceDigest
					frontier = append(frontier, liveFrontier...)
				}
			}
			trend.Points = append(trend.Points, point)
		}
		return nil
	}
	if err := run(); err != nil {
		return VelocityTrend{}, err
	}
	trend.CompletenessReasons = sortedUnique(reasons)
	trend.EvidenceFrontier = sortedUnique(frontier)
	trend.EvidenceFrontierDigest = protocol.FrontierDigest(trend.EvidenceFrontier)
	digest, err := velocityFactsDigest(trend)
	if err != nil {
		return VelocityTrend{}, err
	}
	trend.FactsDigest = digest
	return trend, nil
}

// walkCycleChain orders the sequence chain containing one cycle: back through
// each revision's own predecessor pin to the root, then forward by following
// the unique successor claiming each coordinate. Ambiguity — two cycles
// claiming one predecessor — is walked deterministically (lowest sequence,
// then coordinate) and named.
func walkCycleChain(ctx context.Context, tx indexstore.ReadTx, generation, repository, scope, entry string) ([]indexstore.CycleRecord, []string, error) {
	records, err := tx.ListCycles(ctx, generation, indexstore.CycleQuery{Repository: repository, Scope: scope, IncludeClosed: true})
	if err != nil {
		return nil, nil, err
	}
	byCoordinate := map[string]indexstore.CycleRecord{}
	successors := map[string][]indexstore.CycleRecord{}
	for _, record := range records {
		byCoordinate[record.Coordinate] = record
		if predecessor := record.Cycle.PredecessorCycle; predecessor != "" {
			successors[predecessor] = append(successors[predecessor], record)
		}
	}
	start, ok := byCoordinate[entry]
	if !ok {
		return nil, nil, fmt.Errorf("cycle %s is not projected in repository %s", entry, repository)
	}

	var reasons []string
	// Backwards to the root.
	root := start
	visited := map[string]struct{}{root.Coordinate: {}}
	for root.Cycle.PredecessorCycle != "" {
		predecessor, ok := byCoordinate[root.Cycle.PredecessorCycle]
		if !ok {
			reasons = append(reasons, "cycle-chain-predecessor-missing:"+root.Cycle.PredecessorCycle)
			break
		}
		if _, seen := visited[predecessor.Coordinate]; seen {
			reasons = append(reasons, "cycle-chain-cycle-detected:"+predecessor.Coordinate)
			break
		}
		visited[predecessor.Coordinate] = struct{}{}
		root = predecessor
	}
	// Forwards from the root.
	chain := []indexstore.CycleRecord{root}
	seen := map[string]struct{}{root.Coordinate: {}}
	for {
		if len(chain) > MaxVelocityChain {
			return nil, nil, fmt.Errorf("cycle chain holds more than %d cycles; a trend over a prefix would not be the truth", MaxVelocityChain)
		}
		next := successors[chain[len(chain)-1].Coordinate]
		if len(next) == 0 {
			break
		}
		sort.Slice(next, func(a, b int) bool {
			if next[a].Cycle.Sequence != next[b].Cycle.Sequence {
				return next[a].Cycle.Sequence < next[b].Cycle.Sequence
			}
			return next[a].Coordinate < next[b].Coordinate
		})
		if len(next) > 1 {
			reasons = append(reasons, "cycle-chain-ambiguous-successor:"+chain[len(chain)-1].Coordinate)
		}
		if _, looped := seen[next[0].Coordinate]; looped {
			reasons = append(reasons, "cycle-chain-cycle-detected:"+next[0].Coordinate)
			break
		}
		seen[next[0].Coordinate] = struct{}{}
		chain = append(chain, next[0])
	}
	return chain, reasons, nil
}

// verifyRolloverPins checks a rollover's mutual pins between two adjacent
// chain points against retained revisions: the close's rollover_result must
// name the successor's coordinate and exact root revision, and the successor's
// rollover_intent must name the closed cycle and the exact revision its close
// was derived against.
func verifyRolloverPins(ctx context.Context, tx indexstore.ReadTx, generation string,
	closed, successor indexstore.CycleRecord) (resultHolds, intentHolds bool, err error) {
	result := closed.Cycle.CloseSnapshot.RolloverResult
	if result.SuccessorCycle == successor.Coordinate {
		root, found, rootErr := cycleRootRevision(ctx, tx, generation, closed.Key.Repository, successor.Coordinate)
		if rootErr != nil {
			return false, false, rootErr
		}
		resultHolds = found && result.SuccessorEventID == root
	}
	// The successor's rollover_intent is signed on its root revision. The
	// current projection may be a later revision (an update, or its own close)
	// that still carries it; read it from the retained root when the
	// projection has dropped it.
	intent := successor.Cycle.RolloverIntent
	if intent == nil {
		revisions, listErr := tx.ListCycleRevisions(ctx, generation, indexstore.CycleQuery{
			Repository: closed.Key.Repository, Coordinate: successor.Coordinate, IncludeClosed: true,
		})
		if listErr != nil {
			return resultHolds, false, listErr
		}
		for index := range revisions {
			if revisions[index].Cycle.RolloverIntent != nil {
				intent = revisions[index].Cycle.RolloverIntent
				break
			}
		}
	}
	if intent != nil {
		intentHolds = intent.PredecessorCycle == closed.Coordinate &&
			intent.PredecessorEventID == closed.Cycle.PreviousEventID &&
			intent.ManifestDigest == result.ManifestDigest
	}
	return resultHolds, intentHolds, nil
}

// cycleRootRevision returns the event ID of one cycle's retained root revision
// — the revision with no previous event, which is the identity a rollover
// result pins.
func cycleRootRevision(ctx context.Context, tx indexstore.ReadTx, generation, repository, coordinate string) (string, bool, error) {
	revisions, err := tx.ListCycleRevisions(ctx, generation, indexstore.CycleQuery{
		Repository: repository, Coordinate: coordinate, IncludeClosed: true,
	})
	if err != nil {
		return "", false, err
	}
	for _, revision := range revisions {
		if revision.Cycle.PreviousEventID == "" {
			return revision.EventID, true, nil
		}
	}
	return "", false, nil
}

// deriveStartScope re-derives one closed cycle's start-scope record from
// retained operations, under the exact rules manifest.cycle-start-scope.v1
// signs. The close membership comes from the SIGNED snapshot's task facts —
// never from live state, which by now answers a different question.
func deriveStartScope(ctx context.Context, tx indexstore.ReadTx, generation string,
	record indexstore.CycleRecord) (*VelocityStartScopeV1, []string, error) {
	snapshot := record.Cycle.CloseSnapshot
	closeMembers := make([]cycle.MemberTask, 0, len(snapshot.TaskFacts))
	for _, fact := range snapshot.TaskFacts {
		closeMembers = append(closeMembers, cycle.MemberTask{TaskID: fact.TaskID})
	}
	source := txStartScopeSource{tx: tx, generation: generation}
	scope, err := cycle.ReadStartScope(ctx, source, record.Cycle, closeMembers)
	if err != nil {
		return nil, nil, err
	}
	// The revision the close was derived against is the closing revision's own
	// previous event — the same pin PlanClose hands to StartScopeRecord.
	cycleEventID := record.Cycle.PreviousEventID
	if cycleEventID == "" {
		cycleEventID = record.EventID
	}
	startRecord, err := cycle.StartScopeRecord(scope, cycleEventID, closeMembers)
	if err != nil {
		return nil, nil, err
	}
	return &VelocityStartScopeV1{
		StartInstant:  startRecord.StartInstant,
		StartScope:    startRecord.StartScope,
		DepartedScope: startRecord.DepartedScope,
		FactsDigest:   startRecord.FactsDigest, EvidenceFrontierDigest: startRecord.EvidenceFrontierDigest,
	}, append([]string(nil), startRecord.EvidenceFrontier...), nil
}

// deriveLiveScope measures an open cycle by the same rules its close will
// eventually sign, from the same transaction snapshot the rest of the trend
// reads.
func deriveLiveScope(ctx context.Context, tx indexstore.ReadTx, generation string,
	record indexstore.CycleRecord) (cycle.LiveScope, []string, error) {
	source := txSnapshotSource{tx: tx, generation: generation}
	snapshot, err := cycle.ReadSnapshot(ctx, source, record.Key.Repository, record.Coordinate)
	if err != nil {
		return cycle.LiveScope{}, nil, err
	}
	return cycle.MeasureLiveScope(record.Cycle, snapshot), append([]string(nil), snapshot.Frontier...), nil
}

// txSnapshotSource answers cycle.TaskSnapshotSource from one already-open read
// transaction, so the whole trend is read from a single snapshot.
type txSnapshotSource struct {
	tx         indexstore.ReadTx
	generation string
}

func (s txSnapshotSource) CycleMembers(ctx context.Context, repository, coordinate string) ([]cycle.MemberTask, string, bool, error) {
	const pageSize = 500
	var members []cycle.MemberTask
	cursor := ""
	for {
		page, err := s.tx.QueryTasks(ctx, s.generation, indexstore.TaskQuery{
			Repository: repository, CycleIDs: []string{coordinate},
			IncludeDeleted: true, Limit: pageSize, Cursor: cursor,
		})
		if err != nil {
			return nil, "", false, err
		}
		for _, record := range page.Tasks {
			state, err := cycle.TaskStateFromRecord(record)
			if err != nil {
				return nil, "", false, err
			}
			members = append(members, cycle.MemberTask{
				TaskID: record.Key.TaskID, State: state,
				FrontierDigest: record.FrontierDigest,
				Frontier:       append([]string(nil), record.Frontier...),
				Completeness:   record.MaterializerCompleteness,
			})
		}
		if page.NextCursor == "" {
			break
		}
		if len(members) > MaxSeriesTasks {
			return nil, "", false, nil
		}
		cursor = page.NextCursor
	}
	sort.Slice(members, func(a, b int) bool { return members[a].TaskID < members[b].TaskID })
	return members, s.generation, true, nil
}

// txStartScopeSource answers cycle.StartScopeSource from one already-open read
// transaction.
//
// Its replay is deliberately stricter than the store-backed source in one
// respect: a task holding operations at or before the instant that remain
// causally pending — parents this corpus does not contain — is reported
// unsettled rather than replayed around. An operation we hold but cannot place
// means the state at that instant is not established, and a start scope must
// refuse rather than guess.
type txStartScopeSource struct {
	tx         indexstore.ReadTx
	generation string
}

func (s txStartScopeSource) CycleMembershipOperations(ctx context.Context, repository, coordinate string) ([]cycle.MembershipOperation, string, error) {
	inputs, err := s.tx.ListReplayInputs(ctx, indexstore.ReplayQuery{
		Repository:         repository,
		OperationSelectors: []string{string(protocol.OpFieldSet), string(protocol.OpFieldClear)},
	})
	if err != nil {
		return nil, "", err
	}
	var operations []cycle.MembershipOperation
	for _, input := range inputs {
		operation, ok, err := decodeReplayOperation(input)
		if err != nil {
			return nil, "", err
		}
		if !ok || operation.Field != protocol.CycleMembershipField {
			continue
		}
		if len(operation.Targets) != 1 || operation.Targets[0] != coordinate {
			continue
		}
		operations = append(operations, cycle.MembershipOperation{
			TaskID: operation.TaskID, EventID: input.Event.EventID,
			CreatedAt: input.Event.CreatedAt, Assign: operation.Op == protocol.OpFieldSet,
		})
	}
	sort.Slice(operations, func(a, b int) bool {
		if operations[a].CreatedAt != operations[b].CreatedAt {
			return operations[a].CreatedAt < operations[b].CreatedAt
		}
		return operations[a].EventID < operations[b].EventID
	})
	return operations, s.generation, nil
}

func (s txStartScopeSource) ReplayTaskAt(ctx context.Context, repository, taskID string, instant int64) (cycle.ReplayedTask, bool, error) {
	key := indexstore.TaskKey{Repository: repository, TaskID: taskID}
	inputs, err := s.tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: repository, Task: &key})
	if err != nil {
		return cycle.ReplayedTask{}, false, err
	}
	sort.SliceStable(inputs, func(a, b int) bool {
		if inputs[a].Event.CreatedAt != inputs[b].Event.CreatedAt {
			return inputs[a].Event.CreatedAt < inputs[b].Event.CreatedAt
		}
		return inputs[a].Event.EventID < inputs[b].Event.EventID
	})
	engine, err := materializer.NewTask(materializer.TaskCoordinate{Repository: repository, TaskID: taskID}, replayConfig)
	if err != nil {
		return cycle.ReplayedTask{}, false, err
	}
	attempted := 0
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
			return cycle.ReplayedTask{}, false, fmt.Errorf("%w: decode replay event %s: %v",
				indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		result := engine.Apply(&event, input.Authorization.Decision)
		attempted++
		if result.Status == materializer.StatusApplied {
			if lastEventID == "" || input.Event.EventID > lastEventID {
				lastEventID = input.Event.EventID
			}
		}
	}
	if attempted == 0 {
		return cycle.ReplayedTask{}, false, nil
	}
	if len(engine.Pending()) > 0 {
		return cycle.ReplayedTask{TaskID: taskID}, true, nil
	}
	state, err := engine.State()
	if err != nil {
		return cycle.ReplayedTask{TaskID: taskID}, true, nil
	}
	frontier := sortedUnique(engine.Frontier())
	return cycle.ReplayedTask{
		TaskID: taskID, State: state, LastEventID: lastEventID,
		Frontier: frontier, FrontierDigest: protocol.FrontierDigest(frontier), Settled: true,
	}, true, nil
}

// decodeReplayOperation decodes one retained input as an authorized task
// operation, or reports that it is not one.
func decodeReplayOperation(input indexstore.ReplayInput) (protocol.Operation, bool, error) {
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

func cloneScopeAggregate(in protocol.CycleScopeAggregateV1) protocol.CycleScopeAggregateV1 {
	out := in
	out.Categories = append([]protocol.CycleCategoryCountV1(nil), in.Categories...)
	return out
}

// cycleBoundaryInstant resolves one of a cycle's local dates to the instant it
// begins, in the cycle's own signed time zone — the same rule
// protocol.CycleStartInstant applies to the start date.
func cycleBoundaryInstant(timeZone, date string) (int64, error) {
	if timeZone == "" || timeZone == "Local" {
		return 0, fmt.Errorf("cycle time_zone must name an IANA zone")
	}
	location, err := time.LoadLocation(timeZone)
	if err != nil {
		return 0, fmt.Errorf("cycle time_zone: %w", err)
	}
	parsed, err := time.ParseInLocation("2006-01-02", date, time.UTC)
	if err != nil {
		return 0, fmt.Errorf("cycle date %q must be YYYY-MM-DD", date)
	}
	return time.Date(parsed.Year(), parsed.Month(), parsed.Day(), 0, 0, 0, 0, location).Unix(), nil
}
