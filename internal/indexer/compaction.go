package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// ErrCompactionUnsafe reports a compaction refused because removing its
// candidate events would have changed a current projection.
var ErrCompactionUnsafe = errors.New("compaction would change a current projection")

// ErrNoRetentionPolicy reports a compaction attempted with no signed policy.
var ErrNoRetentionPolicy = errors.New("repository has no signed retention policy")

// ErrNoCompactionRecord reports an apply attempted with nothing authorizing it.
//
// It is a refusal rather than a no-op for the same reason an absent retention
// policy is: an operator who ran an apply and was told "0 events" would conclude
// their index is already reclaimed, when the truth is that nobody has signed
// anything authorizing a deletion.
var ErrNoCompactionRecord = errors.New("repository has no accepted compaction record")

// ErrCompactionPolicyStale reports an apply refused because a compaction
// record names a retention-policy revision that is not the currently active one.
var ErrCompactionPolicyStale = errors.New("compaction record references a retention policy revision that is not current")

// CompactionCandidate is one event a plan proposes to delete, and the reason it
// is proposed.
//
// The basis checkpoint is carried per candidate rather than per plan because it
// is the thing that makes deletion safe: the event's whole contribution to the
// current projection is already folded into that checkpoint's signed state, so
// a fold seeded from the checkpoint reaches the same answer without it.
type CompactionCandidate struct {
	EventID string `json:"event_id"`
	TaskID  string `json:"task_id"`
	// Family is the retention family whose signed window admitted this event.
	Family protocol.RetentionFamily `json:"family"`
	// BasisCheckpoint is the checkpoint event whose replay basis already
	// incorporates this event. Empty for entity-revision candidates.
	BasisCheckpoint string `json:"basis_checkpoint"`
	CreatedAt       int64  `json:"created_at"`
	// SupersededBy is the winning entity revision that supersedes this one,
	// set only for entity-revision candidates. The winner is never itself a
	// candidate.
	SupersededBy string `json:"superseded_by,omitempty"`
	// EntityType is the kind-30910 entity type for entity-revision candidates.
	EntityType protocol.EntityType `json:"entity_type,omitempty"`
}

// CompactionPlan is what a compaction proposes, before anything is proven.
type CompactionPlan struct {
	Repository string `json:"repository"`
	// PolicyEventID is the exact retention-policy revision this plan acted
	// under. A compaction is authorized by a signed revision, never by the
	// projection of one, so the event ID is what the record carries.
	PolicyEventID string `json:"policy_event_id"`
	// RepositoryPolicy and RepositoryPolicyEventID are the repository policy
	// coordinate and revision the compaction record's operation envelope is
	// authorized under. They are the retention policy's OWN pins, carried
	// forward rather than re-resolved: a record signed under a policy revision
	// other than the one its retention windows were authorized under would be
	// authorized by a document nobody checked against the windows.
	RepositoryPolicy        string                `json:"repository_policy"`
	RepositoryPolicyEventID string                `json:"repository_policy_event_id"`
	Candidates              []CompactionCandidate `json:"candidates"`
	// BasisCheckpoints is the sorted set of checkpoints the plan relies on.
	BasisCheckpoints []string `json:"basis_checkpoints"`
	// EvaluatedAt is the instant the age windows were measured against.
	EvaluatedAt time.Time `json:"evaluated_at"`
	// Skipped counts events the windows would have admitted but that no
	// checkpoint covers, so an operator can tell "nothing is old enough" from
	// "nothing has been checkpointed".
	SkippedUncheckpointed int `json:"skipped_uncheckpointed"`
	// Truncated counts candidates left for a later run because one signed record
	// cannot carry them all. It is reported rather than silent so an operator who
	// expected one compaction to finish the job learns that it did not.
	Truncated int `json:"truncated,omitempty"`
	// EntityFamily is the retention family for entity-revision sweeps.
	// It is empty for task-operation compactions.
	EntityFamily protocol.RetentionFamily `json:"entity_family,omitempty"`
	// EntityTypes is the set of entity types this sweep covered.
	EntityTypes []protocol.EntityType `json:"entity_types,omitempty"`
	// SupersededBy maps each pruned entity-revision event to the winning
	// revision that supersedes it.
	SupersededBy map[string]string `json:"superseded_by,omitempty"`
}

// CompactionResult is what a compaction did, and the evidence that it was safe.
type CompactionResult struct {
	Plan CompactionPlan `json:"plan"`
	// ProjectionDigest is the repository projection the compaction preserved.
	// It is recorded so a restore can assert it reached the same answer rather
	// than assuming it.
	ProjectionDigest string `json:"projection_digest"`
	// Verified is whether the simulation proved the projection unchanged. A
	// compaction never deletes anything unless this is true.
	Verified bool `json:"verified"`
	// Deleted is how many events were removed. Zero on a dry run.
	Deleted int `json:"deleted"`
	// DryRun reports that nothing was deleted regardless of the verdict.
	DryRun bool `json:"dry_run"`
}

// CompactionOptions configures one compaction.
type CompactionOptions struct {
	// DryRun plans and proves but deletes nothing. It is the honest default for
	// an operator meeting this feature for the first time.
	DryRun bool
	// Now overrides the instant retention windows are measured against.
	Now func() time.Time
}

// planCompaction computes which retained events a signed retention policy
// admits for deletion.
//
// It proposes; it never concludes. A candidate here is an event that (a) is in
// a family the owner published a window for, (b) is older than that window, and
// (c) is already folded into a retained checkpoint's replay basis. Whether
// removing the whole set actually leaves every projection unchanged is a
// different question, answered by VerifyCompaction, and no candidate is deleted
// on the strength of this function alone.
func (i *Indexer) planCompaction(ctx context.Context, repository, generation string, options CompactionOptions) (CompactionPlan, error) {
	now := time.Now().UTC
	if options.Now != nil {
		now = options.Now
	}
	evaluatedAt := now().UTC()

	// Events an accepted record already pruned are not candidates again. They may
	// still be on disk here -- a record is authority, and the bytes are removed
	// only when an operator applies it -- but proposing them twice would produce a
	// second record naming the same events, and a reader folding both would count
	// one deletion as two.
	alreadyPruned, err := i.compactionPrunedEvents(ctx, repository)
	if err != nil {
		return CompactionPlan{}, err
	}

	var policyRecord indexstore.RetentionPolicyRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		policyRecord, found, e = tx.RetentionPolicy(ctx, repository, generation)
		return e
	}); err != nil {
		return CompactionPlan{}, err
	}
	// Absent policy means keep everything forever. Refusing loudly rather than
	// compacting nothing is deliberate: an operator who ran a compaction and
	// was told "0 events" would reasonably conclude their history is already
	// tidy, when the truth is that nobody has authorized any deletion at all.
	if !found {
		return CompactionPlan{}, fmt.Errorf("%w: %s", ErrNoRetentionPolicy, repository)
	}
	policy := policyRecord.RetentionPolicy

	plan := CompactionPlan{
		Repository: repository, PolicyEventID: policyRecord.EventID, EvaluatedAt: evaluatedAt,
		RepositoryPolicy: policy.Policy, RepositoryPolicyEventID: policy.PolicyEventID,
		Candidates: []CompactionCandidate{},
	}

	// coveredBy maps an event to the checkpoint whose replay basis folded it.
	// It is built per task from the retained checkpoint candidates, so an event
	// with no checkpoint over it is never a candidate however old it is.
	coveredBy, err := i.checkpointCoverage(ctx, repository)
	if err != nil {
		return CompactionPlan{}, err
	}

	if err := i.streamReplayInputs(ctx, repository, indexstore.ReplayOrderTaskGrouped, alreadyPruned, func(input indexstore.ReplayInput) error {
		if input.Event.Kind != protocol.KindOperation || input.Event.TaskID == "" {
			return nil
		}
		family, prunable := protocol.RetentionFamilyForDomain(input.Event.OperationDomain)
		if !prunable {
			return nil
		}
		window, declared := protocol.RetentionWindow(policy, family)
		if !declared {
			return nil
		}
		age := evaluatedAt.Sub(time.Unix(input.Event.CreatedAt, 0).UTC())
		if age < time.Duration(window.RetainDays)*24*time.Hour {
			return nil
		}
		checkpoint, covered := coveredBy[input.Event.EventID]
		if !covered {
			plan.SkippedUncheckpointed++
			return nil
		}
		plan.Candidates = append(plan.Candidates, CompactionCandidate{
			EventID: input.Event.EventID, TaskID: input.Event.TaskID, Family: family,
			BasisCheckpoint: checkpoint, CreatedAt: input.Event.CreatedAt,
		})
		return nil
	}); err != nil {
		return CompactionPlan{}, err
	}

	// Entity-revision scan: enumerate kind-30910 events whose entity type
	// maps to the entity-revision retention family, group by entity identity,
	// and propose superseded revisions past their per-type window.
	entityPlan, err := i.planEntityRevisionCompaction(ctx, repository, policy, evaluatedAt, alreadyPruned)
	if err != nil {
		return CompactionPlan{}, err
	}
	plan.Candidates = append(plan.Candidates, entityPlan.Candidates...)
	if len(entityPlan.EntityTypes) > 0 {
		plan.EntityFamily = entityPlan.EntityFamily
		plan.EntityTypes = entityPlan.EntityTypes
		plan.SupersededBy = entityPlan.SupersededBy
	}

	// A record's deletion set is bounded by the wire, so a plan larger than one
	// record can carry is truncated to its OLDEST candidates rather than refused.
	// Refusing would make compaction stop working at exactly the corpus size that
	// needs it; truncating means a repository with a large backlog is compacted
	// over several runs, each one proved on its own.
	//
	// Oldest-first is chosen by (created_at, event_id) so the truncation is
	// deterministic: two nodes planning against the same corpus and the same
	// instant select the same candidates, and a compaction is reproducible rather
	// than dependent on which events a scan happened to reach first.
	if len(plan.Candidates) > protocol.MaxCompactionPrunedEvents {
		sort.Slice(plan.Candidates, func(a, b int) bool {
			if plan.Candidates[a].CreatedAt != plan.Candidates[b].CreatedAt {
				return plan.Candidates[a].CreatedAt < plan.Candidates[b].CreatedAt
			}
			return plan.Candidates[a].EventID < plan.Candidates[b].EventID
		})
		plan.Truncated = len(plan.Candidates) - protocol.MaxCompactionPrunedEvents
		plan.Candidates = plan.Candidates[:protocol.MaxCompactionPrunedEvents]
	}
	sort.Slice(plan.Candidates, func(a, b int) bool { return plan.Candidates[a].EventID < plan.Candidates[b].EventID })
	used := map[string]struct{}{}
	for _, candidate := range plan.Candidates {
		if candidate.BasisCheckpoint != "" {
			used[candidate.BasisCheckpoint] = struct{}{}
		}
	}
	for checkpoint := range used {
		plan.BasisCheckpoints = append(plan.BasisCheckpoints, checkpoint)
	}
	sort.Strings(plan.BasisCheckpoints)
	return plan, nil
}

// planEntityRevisionCompaction enumerates kind-30910 entity events whose entity
// type maps to the entity-revision retention family, groups them by entity
// identity, and proposes superseded revisions past their per-type window.
//
// The fold-supersedence criterion: an old revision is safe to expire iff a
// LATER revision of the same (entity_type, pubkey) coordinate exists within the
// retained set AND the window boundary has passed. The CURRENT (newest)
// revision of any coordinate is NEVER expired.
func (i *Indexer) planEntityRevisionCompaction(ctx context.Context, repository string, policy protocol.RetentionPolicyV1, evaluatedAt time.Time, alreadyPruned map[string]struct{}) (CompactionPlan, error) {
	plan := CompactionPlan{
		EntityFamily: protocol.RetentionFamilyEntityRevision,
		SupersededBy: map[string]string{},
	}
	entityTypes := map[protocol.EntityType]struct{}{}

	// entityRevision maps each entity identity to its revisions in (created_at, event_id) order.
	type entityRevision struct {
		EventID   string
		CreatedAt int64
	}
	type entityIdentity struct {
		EntityType protocol.EntityType
		PubKey     string
	}
	identityRevisions := map[entityIdentity][]entityRevision{}

	if err := i.streamReplayInputs(ctx, repository, indexstore.ReplayOrderArrival, alreadyPruned, func(input indexstore.ReplayInput) error {
		if input.Event.Kind != protocol.KindCollaborationEntity || input.Event.EntityType == "" {
			return nil
		}
		family, prunable := protocol.RetentionFamilyForEntity(input.Event.EntityType)
		if !prunable || family != protocol.RetentionFamilyEntityRevision {
			return nil
		}
		identity := entityIdentity{EntityType: input.Event.EntityType, PubKey: input.Event.PubKey}
		identityRevisions[identity] = append(identityRevisions[identity], entityRevision{
			EventID: input.Event.EventID, CreatedAt: input.Event.CreatedAt,
		})
		entityTypes[input.Event.EntityType] = struct{}{}
		return nil
	}); err != nil {
		return CompactionPlan{}, err
	}

	plan.EntityTypes = make([]protocol.EntityType, 0, len(entityTypes))
	for et := range entityTypes {
		plan.EntityTypes = append(plan.EntityTypes, et)
	}
	sort.Slice(plan.EntityTypes, func(a, b int) bool { return plan.EntityTypes[a] < plan.EntityTypes[b] })

	for identity, revisions := range identityRevisions {
		if len(revisions) < 2 {
			continue
		}
		// Select the current revision with replaceableEntityWins so compaction
		// keeps the exact revision the live fold and rebuild treat as current
		// (NIP-01: lowest event id on an equal created_at). An ascending sort +
		// last element would keep the highest-id revision and could GC the one
		// live considers current -- breaking the "winner is NEVER expired"
		// guarantee below on a same-second pair.
		winner := revisions[0]
		for _, r := range revisions[1:] {
			if replaceableEntityWins(winner.CreatedAt, winner.EventID, r.CreatedAt, r.EventID) {
				winner = r
			}
		}
		// The winner is NEVER expired: it is excluded from the candidates below.
		// Only superseded revisions past the window for this entity type are
		// candidates.
		window, declared := protocol.RetentionWindowForEntity(policy, identity.EntityType)
		if !declared {
			continue
		}
		for _, r := range revisions {
			if r.EventID == winner.EventID {
				continue
			}
			age := evaluatedAt.Sub(time.Unix(r.CreatedAt, 0).UTC())
			if age < time.Duration(window.RetainDays)*24*time.Hour {
				continue
			}
			plan.Candidates = append(plan.Candidates, CompactionCandidate{
				EventID:      r.EventID,
				Family:       protocol.RetentionFamilyEntityRevision,
				SupersededBy: winner.EventID,
				EntityType:   identity.EntityType,
				CreatedAt:    r.CreatedAt,
			})
			plan.SupersededBy[r.EventID] = winner.EventID
		}
	}
	return plan, nil
}

// checkpointCoverage maps each event a retained checkpoint already folded to
// that checkpoint.
//
// Only exact-basis checkpoints count. A checkpoint without an exact replay
// basis states what the task looked like but not which events produced it, so
// it cannot license deleting any particular one of them.
func (i *Indexer) checkpointCoverage(ctx context.Context, repository string) (map[string]string, error) {
	coveredBy := map[string]string{}
	corpus, err := i.loadRebuildCorpus(ctx, repository)
	if err != nil {
		return nil, err
	}
	for _, key := range corpus.keys {
		candidates := corpus.candidates[key]
		winnerID := selectCheckpointCandidate(candidates)
		if winnerID == "" {
			continue
		}
		winner := checkpointCandidateByID(candidates, winnerID)
		if winner.SeedQuality != indexstore.SeedQualityExactBasis || len(winner.ReplayBasisJSON) == 0 {
			continue
		}
		var basis materializer.ReplayBasis
		if err := json.Unmarshal(winner.ReplayBasisJSON, &basis); err != nil {
			return nil, fmt.Errorf("%w: decode replay basis %s: %v", indexstore.ErrCorruptReplayBasis, winnerID, err)
		}
		for _, node := range basis.Nodes {
			if node.Context.EventID == "" || node.Context.EventID == winnerID {
				continue
			}
			coveredBy[node.Context.EventID] = winnerID
		}
	}
	return coveredBy, nil
}

// verifyCompaction proves, or disproves, that a plan changes nothing.
//
// It folds the corpus WITHOUT the plan's candidates into a throwaway shadow
// generation and compares the resulting repository projection snapshot, byte
// for byte, against the one being served. That comparison is the criterion
// itself rather than a proxy for it: the reconstruction property this system
// owes its users is that an archive reproduces byte-identical projections, and
// this asks exactly that question of exactly the events at risk.
//
// The shadow is discarded on every path out, including the error paths.
func (i *Indexer) verifyCompaction(ctx context.Context, plan CompactionPlan, active string) (string, error) {
	repository := plan.Repository
	excluded := make(map[string]struct{}, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		excluded[candidate.EventID] = struct{}{}
	}

	var activeSnapshot []byte
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		snapshot, e := tx.RepositoryProjectionSnapshot(ctx, repository, active)
		if e != nil {
			return e
		}
		activeSnapshot, e = json.Marshal(snapshot)
		return e
	}); err != nil {
		return "", err
	}
	activeDigest := indexstore.DigestBytes(normalizeSnapshotGeneration(activeSnapshot, active))

	// An empty plan is trivially safe and must not build a shadow: a compaction
	// that deletes nothing should cost nothing.
	if len(excluded) == 0 {
		return activeDigest, nil
	}

	corpus, err := i.loadRebuildCorpusExcluding(ctx, repository, excluded)
	if err != nil {
		return "", err
	}
	shadow := fmt.Sprintf("compact-%s-%d", corpus.digest[:12], time.Now().UTC().UnixNano())
	record := indexstore.GenerationRecord{
		Repository: repository, GenerationID: shadow, Status: indexstore.GenerationStaging,
		Mode: indexstore.RebuildAuto, InputSetDigest: corpus.digest, StartedAt: time.Now().UTC(),
	}
	if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error { return tx.CreateGeneration(ctx, record) }); err != nil {
		return "", err
	}
	defer i.discardShadowGeneration(ctx, repository, shadow)

	// RebuildAuto so each task folds from its checkpoint where one exists,
	// which is the whole basis on which these events are deletable.
	if _, err := i.buildGeneration(ctx, shadow, indexstore.RebuildAuto, corpus); err != nil {
		return "", fmt.Errorf("%w: shadow fold failed: %v", ErrCompactionUnsafe, err)
	}

	var shadowSnapshot []byte
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		snapshot, e := tx.RepositoryProjectionSnapshot(ctx, repository, shadow)
		if e != nil {
			return e
		}
		shadowSnapshot, e = json.Marshal(snapshot)
		return e
	}); err != nil {
		return "", err
	}
	shadowDigest := indexstore.DigestBytes(normalizeSnapshotGeneration(shadowSnapshot, shadow))
	if shadowDigest != activeDigest {
		return "", fmt.Errorf("%w: %d candidate events are still load-bearing (active %s, without them %s)",
			ErrCompactionUnsafe, len(excluded), activeDigest[:12], shadowDigest[:12])
	}
	return activeDigest, nil
}

// normalizeSnapshotGeneration replaces the generation identity in a rendered
// snapshot.
//
// Two folds of one corpus necessarily land in differently named generations,
// and the name is embedded in every projected record. Comparing with it
// replaced compares what the fold decided, which is the thing at issue.
func normalizeSnapshotGeneration(rendered []byte, generation string) []byte {
	if generation == "" {
		return rendered
	}
	return []byte(strings.ReplaceAll(string(rendered), generation, "<generation>"))
}

// CompactRepository plans a compaction and proves it changes nothing.
//
// It deletes NOTHING, and that is what v4zf changed about it. jifg's version
// planned, proved, and deleted in one call, which made every node that could run
// a compaction its own deletion authority: two operators compacting the same
// repository would each remove history on their own say-so, and no third reader
// could learn what either had done. Deletion is now authorized by a signed
// compaction record the repository owner publishes through the coordinator and
// every reader folds, and it is carried out by ApplyCompactionRecords.
//
// What has NOT changed is the order, which was always the design: plan -> prove
// -> delete. The proof still runs here, before any record can be signed, and it
// runs AGAIN in ApplyCompactionRecords before a byte is removed. A record is the
// authority to delete; it is never the proof that deleting is safe. Those are
// different claims, and only the second one can be answered by the corpus doing
// the deleting.
//
// It is contained per repository for the same reason a rebuild is: it folds the
// whole corpus, and a fold bug reached here must not take a multi-tenant host
// down.
func (i *Indexer) CompactRepository(ctx context.Context, repository string, options CompactionOptions) (result CompactionResult, err error) {
	if i == nil || i.store == nil {
		return CompactionResult{}, fmt.Errorf("indexer is not initialized")
	}
	if repository == "" {
		return CompactionResult{}, fmt.Errorf("repository is required")
	}
	err = containFold(repository, func() error {
		var compactErr error
		result, compactErr = i.compactRepository(ctx, repository, options)
		return compactErr
	})
	return result, err
}

func (i *Indexer) compactRepository(ctx context.Context, repository string, options CompactionOptions) (CompactionResult, error) {
	// The shared round resolves the generation inside the repository gate and
	// holds it across plan, proof, and deletion. A compaction that read one
	// generation and deleted against another would prove the wrong thing safe.
	generation, release, err := i.beginRepositoryRound(ctx, repository)
	if err != nil {
		return CompactionResult{}, err
	}
	defer release()

	plan, err := i.planCompaction(ctx, repository, generation, options)
	if err != nil {
		return CompactionResult{}, err
	}
	result := CompactionResult{Plan: plan, DryRun: options.DryRun}

	digest, err := i.verifyCompaction(ctx, plan, generation)
	if err != nil {
		return result, err
	}
	result.ProjectionDigest, result.Verified = digest, true
	return result, nil
}

// CompactionRecord renders a verified plan as the payload an owner signs.
//
// It refuses an unverified result outright. The record's whole value to a reader
// is that it asserts a projection digest reached WITHOUT the events it names,
// and a digest taken from a compaction that never ran its shadow fold would be
// the digest of the corpus WITH them -- a statement that looks checkable, passes
// the check trivially, and means nothing.
func CompactionRecord(result CompactionResult, compactedAt int64) (protocol.CompactionRecordV1, error) {
	if !result.Verified {
		return protocol.CompactionRecordV1{}, fmt.Errorf("refusing to record an unverified compaction")
	}
	if len(result.Plan.Candidates) == 0 {
		return protocol.CompactionRecordV1{}, fmt.Errorf("refusing to record a compaction that prunes nothing")
	}
	pruned := make([]string, 0, len(result.Plan.Candidates))
	for _, candidate := range result.Plan.Candidates {
		pruned = append(pruned, candidate.EventID)
	}
	sort.Strings(pruned)
	checkpoints := append([]string(nil), result.Plan.BasisCheckpoints...)
	sort.Strings(checkpoints)
	record := protocol.CompactionRecordV1{
		Schema:                 protocol.SchemaCompactionRecordV1,
		Repository:             result.Plan.Repository,
		RetentionPolicyEventID: result.Plan.PolicyEventID,
		BasisCheckpoints:       checkpoints,
		PrunedEvents:           pruned,
		ProjectionDigest:       result.ProjectionDigest,
		CompactedAt:            compactedAt,
		EntityFamily:           result.Plan.EntityFamily,
		EntityTypes:            result.Plan.EntityTypes,
		SupersededBy:           result.Plan.SupersededBy,
	}
	if err := protocol.ValidateCompactionRecord(record); err != nil {
		return protocol.CompactionRecordV1{}, err
	}
	return record, nil
}

// ApplyCompactionRecords removes the bytes every accepted compaction record
// authorizes removing, and refuses to remove any that are still load-bearing.
//
// This is the only path in the system that destroys retained history, and it
// asks BOTH questions before it does. The record answers "was this authorized",
// which no local computation can decide. The shadow fold answers "is it safe
// here", which no remote signature can decide: a record signed against one
// corpus says nothing about a reader whose corpus contains a task the compacting
// node had never seen. A reader that honoured the signature alone would delete
// history that is load-bearing for it and serve a projection nobody proved.
//
// A reader with none of the named events -- the ordinary case for a restore from
// a post-compaction archive -- deletes nothing and succeeds. The pruning is
// already reproduced there by the fold exclusion; there is simply nothing left
// to reclaim.
func (i *Indexer) ApplyCompactionRecords(ctx context.Context, repository string, options CompactionOptions) (result CompactionResult, err error) {
	if i == nil || i.store == nil {
		return CompactionResult{}, fmt.Errorf("indexer is not initialized")
	}
	if repository == "" {
		return CompactionResult{}, fmt.Errorf("repository is required")
	}
	err = containFold(repository, func() error {
		var applyErr error
		result, applyErr = i.applyCompactionRecords(ctx, repository, options)
		return applyErr
	})
	return result, err
}

func (i *Indexer) applyCompactionRecords(ctx context.Context, repository string, options CompactionOptions) (CompactionResult, error) {
	generation, release, err := i.beginRepositoryRound(ctx, repository)
	if err != nil {
		return CompactionResult{}, err
	}
	defer release()

	records, err := i.AcceptedCompactionRecords(ctx, repository)
	if err != nil {
		return CompactionResult{}, err
	}
	if len(records) == 0 {
		return CompactionResult{}, fmt.Errorf("%w: %s", ErrNoCompactionRecord, repository)
	}

	plan := CompactionPlan{Repository: repository, Candidates: []CompactionCandidate{}, EvaluatedAt: time.Now().UTC()}
	basis := map[string]struct{}{}
	retained := map[string]struct{}{}
	for _, accepted := range records {
		plan.PolicyEventID = accepted.Record.RetentionPolicyEventID
		for _, checkpoint := range accepted.Record.BasisCheckpoints {
			basis[checkpoint] = struct{}{}
		}
		if accepted.Record.EntityFamily != "" {
			plan.EntityFamily = accepted.Record.EntityFamily
			plan.EntityTypes = append(plan.EntityTypes, accepted.Record.EntityTypes...)
			if plan.SupersededBy == nil {
				plan.SupersededBy = map[string]string{}
			}
			for prunedID, winnerID := range accepted.Record.SupersededBy {
				plan.SupersededBy[prunedID] = winnerID
			}
		}
		for _, eventID := range accepted.Record.PrunedEvents {
			if _, seen := retained[eventID]; seen {
				continue
			}
			retained[eventID] = struct{}{}
			plan.Candidates = append(plan.Candidates, CompactionCandidate{EventID: eventID})
		}
	}
	sort.Slice(plan.Candidates, func(a, b int) bool { return plan.Candidates[a].EventID < plan.Candidates[b].EventID })
	for checkpoint := range basis {
		plan.BasisCheckpoints = append(plan.BasisCheckpoints, checkpoint)
	}
	sort.Strings(plan.BasisCheckpoints)

	// A record whose retention_policy_event_id does not reference the currently
	// active retention-policy revision is a record authorised under nobody's
	// current authority. Checking it here gives blobs -- which have no projection
	// to compare -- at least one backstop against tampering with the record's
	// policy reference.
	var policyRecord indexstore.RetentionPolicyRecord
	var policyFound bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		policyRecord, policyFound, e = tx.RetentionPolicy(ctx, repository, generation)
		return e
	}); err != nil {
		return CompactionResult{}, err
	}
	if !policyFound {
		return CompactionResult{}, fmt.Errorf("%w: %s", ErrNoRetentionPolicy, repository)
	}
	for _, accepted := range records {
		if accepted.Record.RetentionPolicyEventID != policyRecord.EventID {
			return CompactionResult{}, fmt.Errorf("%w: record %s references policy revision %s, current is %s",
				ErrCompactionPolicyStale, accepted.EventID, accepted.Record.RetentionPolicyEventID, policyRecord.EventID)
		}
	}

	// A record citing a basis checkpoint this workspace does not hold cannot be
	// honoured: the checkpoint is the reason the events under it were prunable,
	// and without it a fold seeded from nothing would not reach the same state.
	// Refusing here is what keeps a record exported from a richer workspace from
	// authorizing deletions a thinner one cannot support.
	missing, err := i.missingBasisCheckpoints(ctx, plan.BasisCheckpoints)
	if err != nil {
		return CompactionResult{}, err
	}
	if len(missing) != 0 {
		return CompactionResult{}, fmt.Errorf("%w: %d cited basis checkpoints are not retained here (first %s)",
			ErrCompactionUnsafe, len(missing), missing[0])
	}

	result := CompactionResult{Plan: plan, DryRun: options.DryRun}

	// The proof, again, on this reader's own corpus. The exclusion set the fold
	// already applies is the accepted records' union, so this compares the
	// projection being served against a fold that never saw the pruned events --
	// which is exactly the question deletion turns on.
	digest, err := i.verifyCompaction(ctx, plan, generation)
	if err != nil {
		return result, err
	}
	result.ProjectionDigest, result.Verified = digest, true
	if options.DryRun {
		return result, nil
	}

	eventIDs := make([]string, 0, len(plan.Candidates))
	for _, candidate := range plan.Candidates {
		eventIDs = append(eventIDs, candidate.EventID)
	}
	if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		deleted, deleteErr := tx.DeleteRetainedEvents(ctx, repository, eventIDs)
		result.Deleted = deleted
		return deleteErr
	}); err != nil {
		return result, err
	}
	return result, nil
}

// missingBasisCheckpoints reports which cited checkpoints this workspace does
// not retain, in sorted order.
func (i *Indexer) missingBasisCheckpoints(ctx context.Context, checkpoints []string) ([]string, error) {
	var missing []string
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		for _, checkpoint := range checkpoints {
			_, found, err := tx.ValidEvent(ctx, checkpoint)
			if err != nil {
				return err
			}
			if !found {
				missing = append(missing, checkpoint)
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	sort.Strings(missing)
	return missing, nil
}
