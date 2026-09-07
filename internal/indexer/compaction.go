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
	// incorporates this event.
	BasisCheckpoint string `json:"basis_checkpoint"`
	CreatedAt       int64  `json:"created_at"`
}

// CompactionPlan is what a compaction proposes, before anything is proven.
type CompactionPlan struct {
	Repository string `json:"repository"`
	// PolicyEventID is the exact retention-policy revision this plan acted
	// under. A compaction is authorized by a signed revision, never by the
	// projection of one, so the event ID is what the record carries.
	PolicyEventID string                `json:"policy_event_id"`
	Candidates    []CompactionCandidate `json:"candidates"`
	// BasisCheckpoints is the sorted set of checkpoints the plan relies on.
	BasisCheckpoints []string `json:"basis_checkpoints"`
	// EvaluatedAt is the instant the age windows were measured against.
	EvaluatedAt time.Time `json:"evaluated_at"`
	// Skipped counts events the windows would have admitted but that no
	// checkpoint covers, so an operator can tell "nothing is old enough" from
	// "nothing has been checkpointed".
	SkippedUncheckpointed int `json:"skipped_uncheckpointed"`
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
		Candidates: []CompactionCandidate{},
	}

	// coveredBy maps an event to the checkpoint whose replay basis folded it.
	// It is built per task from the retained checkpoint candidates, so an event
	// with no checkpoint over it is never a candidate however old it is.
	coveredBy, err := i.checkpointCoverage(ctx, repository)
	if err != nil {
		return CompactionPlan{}, err
	}

	if err := i.streamReplayInputs(ctx, repository, indexstore.ReplayOrderTaskGrouped, nil, func(input indexstore.ReplayInput) error {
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

	sort.Slice(plan.Candidates, func(a, b int) bool { return plan.Candidates[a].EventID < plan.Candidates[b].EventID })
	used := map[string]struct{}{}
	for _, candidate := range plan.Candidates {
		used[candidate.BasisCheckpoint] = struct{}{}
	}
	for checkpoint := range used {
		plan.BasisCheckpoints = append(plan.BasisCheckpoints, checkpoint)
	}
	sort.Strings(plan.BasisCheckpoints)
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

// CompactRepository plans a compaction, proves it changes nothing, and only
// then deletes.
//
// The order is the whole design. Nothing is deleted before the projection is
// proved unchanged without it, so a compaction that would have destroyed
// load-bearing history refuses while that history still exists. There is no
// path that deletes first and checks afterwards, because there is no way back
// from one.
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
	if options.DryRun || len(plan.Candidates) == 0 {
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
