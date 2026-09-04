package cycle

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// MaxCycleMemberScan bounds how much of a repository one close may read. A cycle
// with more members than a close snapshot can carry cannot be closed at all, so
// scanning further would only find more work to refuse.
const MaxCycleMemberScan = 10_000

// cycleMemberPageSize is one page of that scan. It is the largest page the
// landed index store accepts, and it is deliberately smaller than
// MaxCycleMemberScan: the bound is on how much of a repository one close reads
// in total, and a store is entitled to refuse a single query that large.
const cycleMemberPageSize = 500

// TaskSnapshotSource reads the task evidence a close or rollover rests on.
//
// It is deliberately narrow. A cycle service must not be able to reach into
// unrelated task machinery, and a deployment that cannot enumerate a cycle's
// members has to refuse rather than sign a velocity record over the members it
// happened to see.
type TaskSnapshotSource interface {
	// CycleMembers returns every task whose projected cycle_id names coordinate,
	// from one active-generation snapshot, together with that generation.
	CycleMembers(ctx context.Context, repository, coordinate string) (members []MemberTask, generation string, complete bool, err error)
}

// MemberTask is one task a cycle owns, with the proof its facts were read at.
type MemberTask struct {
	TaskID string
	State  protocol.TaskStateV3
	// FrontierDigest pins the causal position this task's state was read at. It
	// is what makes a signed velocity fact reproducible: the numbers can be
	// recomputed from the same events and compared.
	FrontierDigest string
	Frontier       []string
	Completeness   indexstore.Completeness
}

// Live reports whether the task is work the cycle still owns: not deleted, not
// archived, not finished, not abandoned.
func (m MemberTask) Live() bool {
	return m.ExclusionReason() == ""
}

// ExclusionReason reports why this task is not live work, or "" when it is.
//
// The order is deliberate. A deleted task is excluded for being deleted even if
// it was also completed, because "deleted" is the fact an operator needs; a
// reader that saw "completed" would count it toward velocity.
func (m MemberTask) ExclusionReason() protocol.CycleTaskExclusionReason {
	switch {
	case m.State.DeletedAt != nil:
		return protocol.CycleExclusionDeleted
	case m.State.ArchivedAt != nil:
		return protocol.CycleExclusionArchived
	case m.State.StatusCategory == protocol.StatusCompleted:
		return protocol.CycleExclusionCompleted
	case m.State.StatusCategory == protocol.StatusCanceled:
		return protocol.CycleExclusionCanceled
	default:
		return ""
	}
}

// Completed reports whether the task finished inside this cycle. A deleted or
// archived task is not counted: it is not work anyone can point at afterwards.
func (m MemberTask) Completed() bool {
	return m.State.StatusCategory == protocol.StatusCompleted &&
		m.State.DeletedAt == nil && m.State.ArchivedAt == nil
}

// OptedOut reports whether the task has signed itself out of rollover.
func (m MemberTask) OptedOut() bool {
	if m.State.Metadata == nil {
		return false
	}
	return m.State.Metadata[protocol.CycleRolloverOptOutMetadataKey] == protocol.CycleRolloverOptOutValue
}

// TaskStateFromRecord decodes the projected checkpoint one task record carries.
// It is one function so every cycle reader decodes the same bytes the same way.
func TaskStateFromRecord(record indexstore.TaskRecord) (protocol.TaskStateV3, error) {
	if len(record.CheckpointJSON) == 0 {
		return protocol.TaskStateV3{}, fmt.Errorf("task %s has no projected checkpoint", record.Key.TaskID)
	}
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
		return protocol.TaskStateV3{}, fmt.Errorf("decode task %s checkpoint: %w", record.Key.TaskID, err)
	}
	return checkpoint.Task, nil
}

// Snapshot is one proof-bound reading of a cycle's membership.
type Snapshot struct {
	Repository string
	Coordinate string
	Generation string
	Members    []MemberTask
	// Frontier is the sorted union of every member's frontier, and Digest is its
	// digest. Together they are the evidence pin a close snapshot signs: two
	// readers replaying the same events reach the same frontier and can check
	// the numbers.
	Frontier []string
	Digest   string
}

// ReadSnapshot reads one cycle's membership from a single active generation.
//
// Incomplete evidence is refused rather than recorded as an exclusion. A task
// whose materialization has not settled might be completed, might be deleted,
// might not be in this cycle at all -- and a velocity record is signed forever,
// so a guess baked into one would outlive every chance to correct it.
func ReadSnapshot(ctx context.Context, source TaskSnapshotSource, repository, coordinate string) (Snapshot, error) {
	if source == nil {
		return Snapshot{}, fmt.Errorf("cycle task evidence is unavailable")
	}
	members, generation, complete, err := source.CycleMembers(ctx, repository, coordinate)
	if err != nil {
		return Snapshot{}, err
	}
	if !complete {
		return Snapshot{}, fmt.Errorf("cycle %s task coverage has not settled: refusing to sign velocity facts over partial evidence", coordinate)
	}
	if len(members) > protocol.MaxCycleTaskFacts {
		return Snapshot{}, fmt.Errorf("cycle %s holds %d tasks, more than the %d a signed close snapshot can carry",
			coordinate, len(members), protocol.MaxCycleTaskFacts)
	}
	snapshot := Snapshot{Repository: repository, Coordinate: coordinate, Generation: generation}
	frontier := map[string]struct{}{}
	for _, member := range members {
		if member.Completeness != indexstore.CompletenessComplete {
			return Snapshot{}, fmt.Errorf("task %s evidence is %s: refusing to sign velocity facts over it",
				member.TaskID, member.Completeness)
		}
		for _, id := range member.Frontier {
			frontier[id] = struct{}{}
		}
		snapshot.Members = append(snapshot.Members, member)
	}
	sort.Slice(snapshot.Members, func(a, b int) bool {
		return snapshot.Members[a].TaskID < snapshot.Members[b].TaskID
	})
	snapshot.Frontier = indexstore.SortedUniqueStrings(keys(frontier))
	if len(snapshot.Frontier) > protocol.MaxCycleEvidenceFrontier {
		// A frontier that does not fit cannot be signed, and a truncated one
		// would be a proof of nothing.
		return Snapshot{}, fmt.Errorf("cycle %s evidence frontier holds %d events, more than the %d a close snapshot can pin",
			coordinate, len(snapshot.Frontier), protocol.MaxCycleEvidenceFrontier)
	}
	snapshot.Digest = protocol.FrontierDigest(snapshot.Frontier)
	return snapshot, nil
}

// CloseSnapshot derives the signed velocity facts of one cycle from a snapshot.
//
// The three aggregates measure the same membership three ways, all at the close
// cutoff: what the cycle held, what it did not finish, and what it did. They are
// reproducible because every fact pins the frontier its numbers were read at.
func CloseSnapshot(snapshot Snapshot, closedAt int64) (protocol.CycleCloseSnapshotV1, error) {
	facts := make([]protocol.CycleTaskFactV1, 0, len(snapshot.Members))
	exclusions := map[protocol.CycleTaskExclusionReason]int32{}
	var initial, final, completed aggregateBuilder
	for _, member := range snapshot.Members {
		reason := member.ExclusionReason()
		fact := protocol.CycleTaskFactV1{
			TaskID: member.TaskID, FinalCategory: member.State.StatusCategory,
			FinalFrontierDigest: member.FrontierDigest, MemberAtClose: true,
			FinalEstimate: cloneEstimate(member.State.EstimatePoints),
		}
		if reason == "" {
			fact.Eligible = true
		} else {
			fact.Excluded = reason
			exclusions[reason]++
		}
		if member.Completed() {
			fact.Completed = true
		}
		facts = append(facts, fact)

		initial.add(member)
		if reason == "" {
			final.add(member)
		}
		if member.Completed() {
			completed.add(member)
		}
	}

	out := protocol.CycleCloseSnapshotV1{
		ClosedAt: closedAt, EvidenceGeneration: snapshot.Generation, TaskFacts: facts,
		InitialScope: initial.build(), FinalScope: final.build(), CompletedScope: completed.build(),
		EvidenceFrontier: snapshot.Frontier, EvidenceFrontierDigest: snapshot.Digest,
	}
	if len(exclusions) > 0 {
		out.Exclusions = make([]protocol.CycleExclusionCountV1, 0, len(exclusions))
		for reason, count := range exclusions {
			out.Exclusions = append(out.Exclusions, protocol.CycleExclusionCountV1{Reason: reason, Tasks: count})
		}
		sort.Slice(out.Exclusions, func(a, b int) bool { return out.Exclusions[a].Reason < out.Exclusions[b].Reason })
	}
	digest, err := factsDigest(out)
	if err != nil {
		return protocol.CycleCloseSnapshotV1{}, err
	}
	out.FactsDigest = digest
	return out, nil
}

// factsDigest covers every derived field of a close snapshot: the canonical
// facts, all three aggregates, the exclusion tallies, and the evidence frontier.
//
// Everything the index derives is inside it so that a snapshot with any edited
// number cannot present itself as the same reading. Three things are outside:
// closed_at, because it is the author's own statement rather than a derived
// fact; the digest field itself; and evidence_generation.
//
// That last exclusion is the point of this function, so it is worth stating
// plainly rather than leaving to be discovered. A generation identifier is
// workspace-local -- `rebuild-<corpus digest>-<nanoseconds>` -- so two
// workspaces holding the identical signed corpus name their projections
// differently, and always will. A digest that covered it would therefore be a
// digest no two workspaces could ever agree on, which is exactly what
// §5.3.3 of the protocol forbids when it requires that "any reader replaying
// the same events recomputes the same figures" and defines facts_digest as
// covering "the canonical facts and all three aggregates". The generation was
// never in that definition.
//
// What pins the reading is content, not provenance: the evidence frontier and
// its digest, plus each fact's own final frontier digest, all of which are
// event IDs every workspace derives identically from the same events. The
// snapshot still carries evidence_generation, because knowing which local
// projection produced a reading is useful; it is simply not evidence anybody
// else can check, and so it is not evidence anybody else is asked to check.
func factsDigest(snapshot protocol.CycleCloseSnapshotV1) (string, error) {
	payload := struct {
		Facts      []protocol.CycleTaskFactV1       `json:"facts"`
		Aggregates []protocol.CycleScopeAggregateV1 `json:"aggregates"`
		Exclusions []protocol.CycleExclusionCountV1 `json:"exclusions"`
		Frontier   []string                         `json:"frontier"`
	}{
		Facts:      snapshot.TaskFacts,
		Aggregates: []protocol.CycleScopeAggregateV1{snapshot.InitialScope, snapshot.FinalScope, snapshot.CompletedScope},
		Exclusions: snapshot.Exclusions, Frontier: snapshot.EvidenceFrontier,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(encoded), nil
}

// aggregateBuilder accumulates one fixed-category measurement.
type aggregateBuilder struct {
	tasks     map[protocol.StatusCategory]int32
	estimated map[protocol.StatusCategory]int32
	points    map[protocol.StatusCategory]int64
}

func (b *aggregateBuilder) add(member MemberTask) {
	if b.tasks == nil {
		b.tasks = map[protocol.StatusCategory]int32{}
		b.estimated = map[protocol.StatusCategory]int32{}
		b.points = map[protocol.StatusCategory]int64{}
	}
	category := member.State.StatusCategory
	b.tasks[category]++
	// A nil estimate counts as a task and no points. It is a task nobody sized,
	// which is a different fact from a task sized at zero, and a velocity figure
	// that could not tell them apart would be a velocity figure nobody could act
	// on.
	if member.State.EstimatePoints != nil {
		b.estimated[category]++
		b.points[category] += int64(*member.State.EstimatePoints)
	}
}

func (b *aggregateBuilder) build() protocol.CycleScopeAggregateV1 {
	out := protocol.CycleScopeAggregateV1{}
	categories := protocol.CycleStatusCategories()
	out.Categories = make([]protocol.CycleCategoryCountV1, 0, len(categories))
	for _, category := range categories {
		bucket := protocol.CycleCategoryCountV1{
			Category: category, Tasks: b.tasks[category],
			EstimatedTasks: b.estimated[category], Points: b.points[category],
		}
		out.Categories = append(out.Categories, bucket)
		out.Tasks += bucket.Tasks
		out.EstimatedTasks += bucket.EstimatedTasks
		out.Points += bucket.Points
	}
	return out
}

// LiveScope measures a cycle's membership without closing it, using the same
// definitions the close snapshot signs. One implementation means a reader's
// "capacity used" and the number eventually signed cannot disagree.
type LiveScope struct {
	Generation     string                           `json:"generation,omitempty"`
	Members        int32                            `json:"members"`
	InitialScope   protocol.CycleScopeAggregateV1   `json:"initial_scope"`
	FinalScope     protocol.CycleScopeAggregateV1   `json:"final_scope"`
	CompletedScope protocol.CycleScopeAggregateV1   `json:"completed_scope"`
	Exclusions     []protocol.CycleExclusionCountV1 `json:"exclusions,omitempty"`
	// CapacityPoints and the targets are the cycle's own signed thresholds,
	// repeated here so an over-target reading is one object rather than two.
	CapacityPoints    *int32 `json:"capacity_points,omitempty"`
	ScopeTargetTasks  *int32 `json:"scope_target_tasks,omitempty"`
	ScopeTargetPoints *int32 `json:"scope_target_points,omitempty"`
	// OverCapacity and the over-target flags report against those thresholds.
	// They are reported, never enforced: a cycle over its target is a fact worth
	// showing, not a reason to refuse the next task.
	OverCapacity         bool   `json:"over_capacity"`
	OverScopeTaskTarget  bool   `json:"over_scope_task_target"`
	OverScopePointTarget bool   `json:"over_scope_point_target"`
	EvidenceDigest       string `json:"evidence_digest,omitempty"`
}

// MeasureLiveScope derives the current scope of one cycle from a snapshot.
func MeasureLiveScope(payload protocol.CycleV1, snapshot Snapshot) LiveScope {
	facts, err := CloseSnapshot(snapshot, 1)
	// A live reading is the same computation a close signs, evaluated at an
	// arbitrary instant. One implementation means the number a team watches and
	// the number eventually signed cannot disagree.
	scope := LiveScope{
		Generation: snapshot.Generation, Members: int32(len(snapshot.Members)),
		CapacityPoints:    cloneEstimate(payload.CapacityPoints),
		ScopeTargetTasks:  cloneEstimate(payload.ScopeTargetTasks),
		ScopeTargetPoints: cloneEstimate(payload.ScopeTargetPoints),
		EvidenceDigest:    snapshot.Digest,
	}
	if err != nil {
		return scope
	}
	scope.InitialScope, scope.FinalScope, scope.CompletedScope = facts.InitialScope, facts.FinalScope, facts.CompletedScope
	scope.Exclusions = facts.Exclusions
	if payload.CapacityPoints != nil {
		scope.OverCapacity = facts.InitialScope.Points > int64(*payload.CapacityPoints)
	}
	if payload.ScopeTargetTasks != nil {
		scope.OverScopeTaskTarget = facts.InitialScope.Tasks > *payload.ScopeTargetTasks
	}
	if payload.ScopeTargetPoints != nil {
		scope.OverScopePointTarget = facts.InitialScope.Points > int64(*payload.ScopeTargetPoints)
	}
	return scope
}

func cloneEstimate(in *int32) *int32 {
	if in == nil {
		return nil
	}
	value := *in
	return &value
}

func keys(values map[string]struct{}) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	return out
}
