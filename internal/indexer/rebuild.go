package indexer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// rebuildCorpus is what a rebuild holds about a repository while it folds.
//
// Everything in it is bounded by how many *entities* the repository has, never
// by how many events. The per-entity inputs -- the task and comment operations,
// which are the volume in any real repository -- are not here: they are
// streamed from the store one entity at a time. See docs/designs/streaming-rebuild.md
// for what remains bounded by what.
type rebuildCorpus struct {
	repository string
	// entityInputs are the inputs no per-entity fold consumes: the owner-signed
	// configuration documents and the entity families. They are held because
	// each family rebuilder still takes a slice, and they are a small fraction
	// of a repository's events -- a policy is published rarely, a comment often.
	entityInputs     []indexstore.ReplayInput
	candidates       map[indexstore.TaskKey][]indexstore.CheckpointCandidate
	keys             []indexstore.TaskKey
	memoryCandidates map[indexstore.MemoryKey][]indexstore.MemorySnapshotCandidate
	memoryKeys       []indexstore.MemoryKey
	watermark        uint64
	digest           string
	// excluded is the event set this plan pretends is already deleted. It is
	// empty for every ordinary rebuild; a compaction simulation sets it to the
	// events it proposes to remove.
	excluded map[string]struct{}
	// eventCount is how many retained events the plan scan saw. It is counted
	// rather than measured with len() because the events are no longer held.
	eventCount int
}

// RebuildRepository builds disposable projections in a staging generation and
// atomically activates them only after tail catch-up and deterministic checks.
// A cancellation or process exit before activation leaves the prior generation
// active and the partial staging generation inspectable.
func (i *Indexer) RebuildRepository(ctx context.Context, repository string, options RebuildOptions) (result RebuildResult, err error) {
	if i == nil || i.store == nil {
		return RebuildResult{}, fmt.Errorf("indexer is not initialized")
	}
	if repository == "" {
		return RebuildResult{}, fmt.Errorf("repository is required")
	}
	// Contained per repository for the same reason Ingest is: a rebuild folds
	// the entire corpus, so it is the most likely place for one tenant's data to
	// reach a fold bug, and the least acceptable place to take the host down.
	// A contained panic leaves the previous generation active, exactly as any
	// other pre-activation failure does.
	err = containFold(repository, func() error {
		var foldErr error
		result, foldErr = i.rebuildRepository(ctx, repository, options)
		return foldErr
	})
	return result, err
}

func (i *Indexer) rebuildRepository(ctx context.Context, repository string, options RebuildOptions) (RebuildResult, error) {
	if options.Mode == "" {
		options.Mode = indexstore.RebuildAuto
	}
	if !validRebuildMode(options.Mode) {
		return RebuildResult{}, fmt.Errorf("unsupported rebuild mode %q", options.Mode)
	}
	result := RebuildResult{Repository: repository, Mode: options.Mode}
	var scanErr error
	for _, stream := range options.Streams {
		if stream.Repository == "" {
			stream.Repository = repository
		}
		if stream.Repository != repository {
			return result, fmt.Errorf("rebuild stream repository %s does not match %s", stream.Repository, repository)
		}
		scan, err := i.BackfillStream(ctx, stream)
		result.Scans = append(result.Scans, scan)
		scanErr = errors.Join(scanErr, err)
	}
	// Local ceilings are advisory. They bounded memory when the fold
	// materialized the corpus; it streams now, so a corpus above one is a fact
	// the operator is told rather than a reason to refuse the operation that
	// repairs their index. The measurement still runs as a paged scan before
	// any generation exists, so it costs a scan and commits nothing.
	advisories, err := i.assessRebuildCeilings(ctx, repository)
	if err != nil {
		return result, errors.Join(scanErr, err)
	}
	result.CeilingAdvisories = advisories
	for _, advisory := range advisories {
		if i.options.Logger != nil {
			i.options.Logger.Info("rebuild corpus above advisory ceiling",
				"repository", advisory.Repository, "ceiling", advisory.Ceiling,
				"limit", advisory.Limit, "measured", advisory.Measured, "mode", "streaming")
		}
	}
	oldActive, err := i.ensureActiveGeneration(ctx, repository)
	if err != nil {
		return result, errors.Join(scanErr, err)
	}
	result.PreviousGeneration = oldActive
	corpus, err := i.loadRebuildCorpus(ctx, repository)
	if err != nil {
		return result, errors.Join(scanErr, err)
	}
	result.InputWatermark, result.InputSetDigest = corpus.watermark, corpus.digest
	generation := fmt.Sprintf("rebuild-%s-%d", corpus.digest[:12], time.Now().UTC().UnixNano())
	result.Generation = generation
	started := time.Now().UTC()
	generationRecord := indexstore.GenerationRecord{
		Repository: repository, GenerationID: generation, Status: indexstore.GenerationStaging,
		Mode: options.Mode, InputSetDigest: corpus.digest, StartedAt: started,
	}
	if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error { return tx.CreateGeneration(ctx, generationRecord) }); err != nil {
		return result, errors.Join(scanErr, err)
	}
	stats, err := i.buildGeneration(ctx, generation, options.Mode, corpus)
	if err != nil {
		i.failGeneration(ctx, repository, generation, err)
		return result, errors.Join(scanErr, err)
	}
	result.PeakEntityInputs = stats.PeakEntityInputs
	result.RetainedEntityInputs = len(corpus.entityInputs)
	if options.BeforeActivation != nil {
		if err := options.BeforeActivation(ctx, generation); err != nil {
			// Deliberately retain staging state: this models cancellation or a kill
			// between partial construction and the activation transaction.
			return result, errors.Join(scanErr, err)
		}
	}

	gate := i.repositoryGate(repository)
	gate.Lock()
	defer gate.Unlock()
	finalCorpus, err := i.loadRebuildCorpus(ctx, repository)
	if err != nil {
		i.failGeneration(ctx, repository, generation, err)
		return result, errors.Join(scanErr, err)
	}
	if finalCorpus.digest != corpus.digest {
		if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error { return tx.ResetGeneration(ctx, repository, generation) }); err != nil {
			i.failGeneration(ctx, repository, generation, err)
			return result, errors.Join(scanErr, err)
		}
		finalStats, err := i.buildGeneration(ctx, generation, options.Mode, finalCorpus)
		if err != nil {
			i.failGeneration(ctx, repository, generation, err)
			return result, errors.Join(scanErr, err)
		}
		result.PeakEntityInputs = finalStats.PeakEntityInputs
		result.RetainedEntityInputs = len(finalCorpus.entityInputs)
	}
	result.InputWatermark, result.InputSetDigest = finalCorpus.watermark, finalCorpus.digest
	comparisons, activeInputDigest, err := i.compareGenerations(ctx, repository, oldActive, generation, finalCorpus.keys)
	if err != nil {
		i.failGeneration(ctx, repository, generation, err)
		return result, errors.Join(scanErr, err)
	}
	result.Comparisons = comparisons
	memoryComparisons, err := i.compareMemoryGenerations(ctx, repository, oldActive, generation, finalCorpus.memoryKeys)
	if err != nil {
		i.failGeneration(ctx, repository, generation, err)
		return result, errors.Join(scanErr, err)
	}
	result.MemoryComparisons = memoryComparisons
	intakeComparisons, err := i.compareIntakeGenerations(ctx, repository, oldActive, generation)
	if err != nil {
		i.failGeneration(ctx, repository, generation, err)
		return result, errors.Join(scanErr, err)
	}
	result.IntakeComparisons = intakeComparisons
	if activeInputDigest == finalCorpus.digest {
		for _, comparison := range comparisons {
			if comparison.ActiveUnreadable {
				// The served row could not be read, so nothing can be concluded
				// about determinism from it. Refusing here would make a corrupt
				// projection permanently unrepairable by the very operation whose
				// job is to repair it.
				continue
			}
			if !comparison.Equivalent {
				err := fmt.Errorf("%w: identical input set produced different projection for %s", indexstore.ErrIntegrityViolation, comparison.Task.TaskID)
				i.failGeneration(ctx, repository, generation, err)
				return result, errors.Join(scanErr, err)
			}
		}
		for _, comparison := range memoryComparisons {
			if !comparison.Equivalent {
				err := fmt.Errorf("%w: identical input set produced different memory projection for %s", indexstore.ErrIntegrityViolation, comparison.Memory.MemoryID)
				i.failGeneration(ctx, repository, generation, err)
				return result, errors.Join(scanErr, err)
			}
		}
		for _, comparison := range intakeComparisons {
			if !comparison.Equivalent {
				err := fmt.Errorf("%w: identical input set produced different intake projection for %s", indexstore.ErrIntegrityViolation, comparison.Coordinate)
				i.failGeneration(ctx, repository, generation, err)
				return result, errors.Join(scanErr, err)
			}
		}
	}
	comparisonJSON, err := json.Marshal(struct {
		Schema   string                    `json:"schema"`
		Tasks    []TaskRebuildComparison   `json:"tasks"`
		Memories []MemoryRebuildComparison `json:"memories"`
		Intakes  []IntakeRebuildComparison `json:"intakes"`
	}{"nostrig.rebuild-comparison.v3", comparisons, memoryComparisons, intakeComparisons})
	if err != nil {
		return result, errors.Join(scanErr, err)
	}
	comparisonJSON, err = indexstore.CanonicalJSON(comparisonJSON)
	if err != nil {
		return result, errors.Join(scanErr, err)
	}
	completed := time.Now().UTC()
	generationRecord.InputSetDigest = finalCorpus.digest
	generationRecord.ComparisonJSON = comparisonJSON
	generationRecord.CompletedAt = &completed
	err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.FinalizeGeneration(ctx, generationRecord); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, repository, generation, oldActive)
	})
	if err != nil {
		i.failGeneration(ctx, repository, generation, err)
		return result, errors.Join(scanErr, err)
	}
	result.Activated = true
	scanErr = errors.Join(scanErr, i.syncSeedGaps(ctx, generation, finalCorpus.keys))
	return result, scanErr
}

func validRebuildMode(mode indexstore.RebuildMode) bool {
	switch mode {
	case indexstore.RebuildFullHistory, indexstore.RebuildExactCheckpointBasis, indexstore.RebuildCheckpointOnly, indexstore.RebuildAuto:
		return true
	default:
		return false
	}
}

// loadRebuildCorpus plans a rebuild by streaming the retained corpus.
//
// It reads every event exactly once, in a task-grouped total order the store
// serves from an index, and retains only what is bounded by entity count: the
// task and memory keys, their seed candidates, and the inputs no per-entity
// fold consumes. The input-set digest is accumulated as the scan runs rather
// than assembled from a token set afterwards.
func (i *Indexer) loadRebuildCorpus(ctx context.Context, repository string) (rebuildCorpus, error) {
	return i.loadRebuildCorpusExcluding(ctx, repository, nil)
}

// loadRebuildCorpusExcluding plans a rebuild over the corpus minus a set.
//
// The exclusion exists for compaction: the only honest way to answer "would
// deleting these events change any projection" is to fold the corpus without
// them and compare, and folding it without them must use the same fold that
// serves everything else.
func (i *Indexer) loadRebuildCorpusExcluding(ctx context.Context, repository string, excluded map[string]struct{}) (rebuildCorpus, error) {
	// Every accepted compaction record's deletion set is excluded from every
	// fold, on top of whatever the caller asked to exclude.
	//
	// This is what makes a compaction reproducible rather than merely recorded.
	// A reader that still holds a pruned event -- because it was compacted
	// elsewhere, or because a relay served the event again after the compaction
	// -- folds the same corpus as one that does not, so both reach byte-identical
	// projections. Without it, "restore from an archive and then sync" would
	// diverge from the source it restored, which is precisely the reconstruction
	// property the archive contract sells.
	//
	// It applies to the compaction simulation too, and must: a shadow fold that
	// saw events the active fold excludes would be comparing two different
	// corpora and calling the difference unsafe.
	pruned, err := i.compactionPrunedEvents(ctx, repository)
	if err != nil {
		return rebuildCorpus{}, err
	}
	excluded = unionExcluded(excluded, pruned)
	corpus := rebuildCorpus{
		excluded:         excluded,
		repository:       repository,
		candidates:       make(map[indexstore.TaskKey][]indexstore.CheckpointCandidate),
		memoryCandidates: make(map[indexstore.MemoryKey][]indexstore.MemorySnapshotCandidate),
	}
	digest := newRebuildDigest(i.options.Materializer)
	taskSeen := make(map[indexstore.TaskKey]struct{})
	memorySeen := make(map[indexstore.MemoryKey]struct{})

	// The task-grouped order visits every retained event exactly once -- events
	// belonging to no task simply sort together under the empty group -- so one
	// scan serves the digest, the key sets, the watermark, and the
	// entity-family inputs.
	if err := i.streamReplayInputs(ctx, repository, indexstore.ReplayOrderTaskGrouped, excluded, func(input indexstore.ReplayInput) error {
		digest.writeEvent(input)
		corpus.eventCount++
		if input.Event.TaskID != "" {
			key := indexstore.TaskKey{Repository: repository, TaskID: input.Event.TaskID}
			if _, seen := taskSeen[key]; !seen {
				taskSeen[key] = struct{}{}
				corpus.keys = append(corpus.keys, key)
			}
		}
		if input.Event.MemoryID != "" {
			key := indexstore.MemoryKey{Repository: repository, MemoryID: input.Event.MemoryID}
			if _, seen := memorySeen[key]; !seen {
				memorySeen[key] = struct{}{}
				corpus.memoryKeys = append(corpus.memoryKeys, key)
			}
		}
		if input.Event.InputSequence > corpus.watermark {
			corpus.watermark = input.Event.InputSequence
		}
		if routeReplayInput(input) == bucketEntity {
			corpus.entityInputs = append(corpus.entityInputs, input)
		}
		return nil
	}); err != nil {
		return rebuildCorpus{}, err
	}

	sort.Slice(corpus.keys, func(left, right int) bool { return corpus.keys[left].TaskID < corpus.keys[right].TaskID })
	sort.Slice(corpus.memoryKeys, func(left, right int) bool {
		return corpus.memoryKeys[left].MemoryID < corpus.memoryKeys[right].MemoryID
	})

	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		for _, key := range corpus.keys {
			candidates, err := tx.ListCheckpointCandidates(ctx, key)
			if err != nil {
				return err
			}
			corpus.candidates[key] = candidates
		}
		for _, key := range corpus.memoryKeys {
			candidates, err := tx.ListMemorySnapshotCandidates(ctx, key)
			if err != nil {
				return err
			}
			corpus.memoryCandidates[key] = candidates
		}
		return nil
	}); err != nil {
		return rebuildCorpus{}, err
	}

	// Seed tokens follow the events, in sorted key order, so the token sequence
	// is a total order without needing to be sorted as a whole.
	for _, key := range corpus.keys {
		winner := selectCheckpointCandidate(corpus.candidates[key])
		if winner == "" {
			continue
		}
		candidate := checkpointCandidateByID(corpus.candidates[key], winner)
		digest.writeToken(fmt.Sprintf("seed=%s:%s:%s:%s", winner, candidate.SeedQuality, candidate.CheckpointDigest, candidate.ReplayBasisDigest))
	}
	for _, key := range corpus.memoryKeys {
		winner := selectMemorySnapshotCandidate(corpus.memoryCandidates[key])
		if winner.EventID == "" {
			continue
		}
		digest.writeToken(fmt.Sprintf("memory-seed=%s:%s:%s:%s", winner.EventID, winner.SeedQuality, winner.SnapshotDigest, winner.ReplayBasisDigest))
	}
	corpus.digest = digest.sum()
	return corpus, nil
}

// buildStats is what one generation build actually held in memory, so the
// bound is reported rather than asserted in a comment.
type buildStats struct {
	// PeakEntityInputs is the most inputs held for any single task or memory.
	// It is the bound that replaced "the whole corpus": a streaming rebuild's
	// footprint is the largest one entity's history.
	PeakEntityInputs int
}

func (i *Indexer) buildGeneration(ctx context.Context, generation string, mode indexstore.RebuildMode, corpus rebuildCorpus) (buildStats, error) {
	var stats buildStats
	taskPeak, err := i.foldTaskGroups(ctx, generation, mode, corpus)
	if err != nil {
		return stats, err
	}
	memoryPeak, err := i.foldMemoryGroups(ctx, generation, mode, corpus)
	if err != nil {
		return stats, err
	}
	stats.PeakEntityInputs = max(taskPeak, memoryPeak)
	if err := i.rebuildFormulaMoleculeGateProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildTeamPolicyProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildWorkflowConfigurationProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	// Templates rebuild before intake because an intake fold resolves the exact
	// form definition each request pinned. Folding intake first would evaluate
	// conformance against a projection this rebuild has not written yet, and
	// every pinned request would come back `incomplete` -- a live-versus-rebuild
	// divergence produced entirely by ordering.
	if err := i.rebuildTemplateProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	// Projects rebuild before health because a health fold's seed is the winning
	// project revision's immutable initial health. Folding health first would
	// seed it from a projection this rebuild has not written yet.
	if err := i.rebuildConversationOriginsProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildSLAPolicyProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildAbuseBudgetProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildPolicyProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildRetentionPolicyProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildIdentityProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildRoutingRulesProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildProjectProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildCustomerProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildProjectHealthProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildCycleProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildSavedViewProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildDashboardProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	// App registrations follow the conversation-origins rebuild above, because
	// each one's admission is decided against the exact allowlist revision it
	// pins and that revision must already be projected.
	if err := i.rebuildAppRegistrationProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildViewUserIntentProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildNotificationPreferencesProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildInboxStateProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	if err := i.rebuildNotificationItemProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	// Intake precedes conversation links because intake targets must exist before
	// their independent conversation stream can settle.
	if err := i.rebuildIntakeProjections(ctx, generation, corpus.entityInputs); err != nil {
		return stats, err
	}
	// An empty corpus has no conversations to refresh. The guard is on the
	// event count rather than on the retained slice, which no longer exists.
	if corpus.eventCount == 0 {
		return stats, nil
	}
	return stats, i.refreshRepositoryConversations(ctx, generation, corpus.repository)
}

// foldTaskGroups folds every task, one at a time, from a task-grouped scan.
//
// Only one task's operations are held at any moment. That is the bound that
// replaced the old one: a rebuild's footprint is the largest single task's
// history rather than the whole corpus.
func (i *Indexer) foldTaskGroups(ctx context.Context, generation string, mode indexstore.RebuildMode, corpus rebuildCorpus) (int, error) {
	return i.streamGroups(ctx, corpus.repository, indexstore.ReplayOrderTaskGrouped, bucketTask, corpus.excluded,
		func(input indexstore.ReplayInput) string { return input.Event.TaskID },
		func(group string, operations []indexstore.ReplayInput) error {
			key := indexstore.TaskKey{Repository: corpus.repository, TaskID: group}
			return i.foldOneTask(ctx, generation, mode, key, operations, corpus.candidates[key])
		})
}

func (i *Indexer) foldOneTask(ctx context.Context, generation string, mode indexstore.RebuildMode, key indexstore.TaskKey, operations []indexstore.ReplayInput, candidates []indexstore.CheckpointCandidate) error {
	record, available, dispositions, err := i.rebuildTask(key, generation, mode, operations, candidates)
	if err != nil {
		return err
	}
	if !available {
		return nil
	}
	return i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
			return err
		}
		for eventID, disposition := range dispositions {
			if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{
				Repository: key.Repository, GenerationID: generation, EventID: eventID,
				Task: key, Disposition: disposition.Disposition, Reason: disposition.Reason, AppliedAt: time.Now().UTC(),
			}); err != nil {
				return err
			}
		}
		winner := selectCheckpointCandidate(candidates)
		for _, candidate := range candidates {
			disposition, reason := indexstore.DispositionCheckpointRetained, candidate.SelectionReason
			if candidate.EventID == winner && checkpointCandidateEligible(candidate) {
				disposition, reason = indexstore.DispositionCheckpointSelected, ""
			}
			if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{
				Repository: key.Repository, GenerationID: generation, EventID: candidate.EventID,
				Task: key, Disposition: disposition, Reason: reason, AppliedAt: time.Now().UTC(),
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// foldMemoryGroups folds every memory, one at a time, from a memory-grouped
// scan. Memory operations group by memory rather than by task, so they need
// their own order; the store has an index for it.
func (i *Indexer) foldMemoryGroups(ctx context.Context, generation string, mode indexstore.RebuildMode, corpus rebuildCorpus) (int, error) {
	return i.streamGroups(ctx, corpus.repository, indexstore.ReplayOrderMemoryGrouped, bucketMemory, corpus.excluded,
		func(input indexstore.ReplayInput) string { return input.Event.MemoryID },
		func(group string, operations []indexstore.ReplayInput) error {
			key := indexstore.MemoryKey{Repository: corpus.repository, MemoryID: group}
			return i.foldOneMemory(ctx, generation, mode, key, operations, corpus.memoryCandidates[key])
		})
}

func (i *Indexer) foldOneMemory(ctx context.Context, generation string, mode indexstore.RebuildMode, key indexstore.MemoryKey, operations []indexstore.ReplayInput, candidates []indexstore.MemorySnapshotCandidate) error {
	record, available, dispositions, err := i.rebuildMemory(key, generation, mode, operations, candidates)
	if err != nil {
		return err
	}
	if !available {
		return nil
	}
	return i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		if _, err := tx.ReplaceMemoryProjection(ctx, record, 0); err != nil {
			return err
		}
		for eventID, disposition := range dispositions {
			if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: key.Repository, GenerationID: generation, EventID: eventID, Memory: key, Disposition: disposition.Disposition, Reason: disposition.Reason, AppliedAt: time.Now().UTC()}); err != nil {
				return err
			}
		}
		winner := selectMemorySnapshotCandidate(candidates)
		for _, candidate := range candidates {
			disposition := indexstore.DispositionCheckpointRetained
			if candidate.EventID == winner.EventID {
				disposition = indexstore.DispositionCheckpointSelected
			}
			if err := tx.SetDisposition(ctx, indexstore.DispositionRecord{Repository: key.Repository, GenerationID: generation, EventID: candidate.EventID, Memory: key, Disposition: disposition, AppliedAt: time.Now().UTC()}); err != nil {
				return err
			}
		}
		return nil
	})
}

// rebuildNotificationPreferencesProjections re-derives every principal's
// preference document for a staging generation.
func (i *Indexer) rebuildNotificationPreferencesProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	identities := map[indexstore.NotificationPreferencesKey][]indexstore.NotificationPreferencesRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, err := replayCollaborationEntity(input, protocol.EntityNotificationPreferences)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		payload, err := protocol.DecodeNotificationPreferences(*entity)
		if err != nil {
			return err
		}
		key := indexstore.NotificationPreferencesKey{Repository: payload.Repository, Owner: payload.Owner}
		record, err := indexstore.CanonicalNotificationPreferencesRecord(indexstore.NotificationPreferencesRecord{
			Key: key, ProjectionGeneration: generation, Preferences: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		identities[key] = append(identities[key], record)
	}
	keys := make([]indexstore.NotificationPreferencesKey, 0, len(identities))
	for key := range identities {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool { return keys[a].Owner < keys[b].Owner })
	for _, key := range keys {
		fold := foldNotificationPreferencesLineage(identities[key], indexstore.NotificationPreferencesRecord{})
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutNotificationPreferencesRevision(ctx, revision); err != nil {
					return err
				}
			}
			if !fold.hasWinner {
				return nil
			}
			_, err := tx.ReplaceNotificationPreferencesProjection(ctx, fold.winner, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// rebuildInboxStateProjections re-derives every inbox bucket for a staging
// generation.
func (i *Indexer) rebuildInboxStateProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	identities := map[indexstore.InboxStateKey][]indexstore.InboxStateRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, err := replayCollaborationEntity(input, protocol.EntityInboxState)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		payload, err := protocol.DecodeInboxState(*entity)
		if err != nil {
			return err
		}
		key := indexstore.InboxStateKey{Repository: payload.Repository, Owner: payload.Owner, Bucket: payload.Bucket}
		record, err := indexstore.CanonicalInboxStateRecord(indexstore.InboxStateRecord{
			Key: key, ProjectionGeneration: generation, State: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		identities[key] = append(identities[key], record)
	}
	keys := make([]indexstore.InboxStateKey, 0, len(identities))
	for key := range identities {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].Owner != keys[b].Owner {
			return keys[a].Owner < keys[b].Owner
		}
		return keys[a].Bucket < keys[b].Bucket
	})
	for _, key := range keys {
		fold := foldInboxStateLineage(identities[key], indexstore.InboxStateRecord{})
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutInboxStateRevision(ctx, revision); err != nil {
					return err
				}
			}
			if !fold.hasWinner {
				return nil
			}
			_, err := tx.ReplaceInboxStateProjection(ctx, fold.winner, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// rebuildNotificationItemProjections re-coalesces every retained delivery for a
// staging generation.
//
// The gift wrap a delivery arrived in is not replayed, because a wrap is not
// durable evidence this index keeps: it is a local observation of how the rumor
// reached us. The item's identity is the idempotency key and its content is the
// signed rumor, so a rebuilt inbox is identical to the one it replaces.
func (i *Indexer) rebuildNotificationItemProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	identities := map[indexstore.NotificationDeliveryKey][]indexstore.NotificationDeliveryRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		operation, payload, err := replayNotificationDelivery(input)
		if err != nil {
			return err
		}
		if operation == nil {
			continue
		}
		key := indexstore.NotificationDeliveryKey{
			Repository: payload.Repository, Recipient: payload.Recipient, IdempotencyKey: payload.IdempotencyKey,
		}
		record, err := indexstore.CanonicalNotificationDeliveryRecord(indexstore.NotificationDeliveryRecord{
			Key: key, ProjectionGeneration: generation, Delivery: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt, Policy: operation.Policy,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		identities[key] = append(identities[key], record)
	}
	keys := make([]indexstore.NotificationDeliveryKey, 0, len(identities))
	for key := range identities {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].Recipient != keys[b].Recipient {
			return keys[a].Recipient < keys[b].Recipient
		}
		return keys[a].IdempotencyKey < keys[b].IdempotencyKey
	})
	for _, key := range keys {
		// A rebuild replays signed deliveries only. A locally derived item is
		// not a signed event, so it is re-derived by whoever derived it rather
		// than reconstructed here.
		fold := foldNotificationDeliveries(identities[key], indexstore.NotificationDeliveryRecord{}, generation, false)
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutNotificationDeliveryRevision(ctx, revision); err != nil {
					return err
				}
			}
			if !fold.hasItem {
				return nil
			}
			_, err := tx.ReplaceNotificationItemProjection(ctx, fold.item, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// replayNotificationDelivery decodes one replay input as an inner delivery
// rumor, or reports that it is not one.
func replayNotificationDelivery(input indexstore.ReplayInput) (*protocol.Operation, protocol.NotificationDeliveryV1, error) {
	if input.Event.Kind != protocol.KindOperation || input.Event.OperationDomain != protocol.DomainNotification {
		return nil, protocol.NotificationDeliveryV1{}, nil
	}
	var event gonostr.Event
	if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
		return nil, protocol.NotificationDeliveryV1{}, fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
	}
	decoded, err := protocol.DecodeEvent(&event)
	if err != nil {
		return nil, protocol.NotificationDeliveryV1{}, fmt.Errorf("%w: decode replay protocol %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
	}
	operation, ok := decoded.(*protocol.Operation)
	if !ok || operation.Domain != protocol.DomainNotification {
		return nil, protocol.NotificationDeliveryV1{}, nil
	}
	payload, err := protocol.DecodeNotificationDelivery(*operation, int64(event.CreatedAt))
	if err != nil {
		return nil, protocol.NotificationDeliveryV1{}, err
	}
	return operation, payload, nil
}

// rebuildSavedViewProjections re-derives every saved-view identity for a
// staging generation from the same retained inputs live ingestion folded, so a
// rebuild reaches the same current revision -- including a tombstone -- rather
// than copying one.
func (i *Indexer) rebuildSavedViewProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	identities := map[indexstore.SavedViewKey][]indexstore.SavedViewRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, payload, err := replaySavedViewEntity(input)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		key, err := indexstore.SavedViewKeyForCoordinate(payload.ViewCoordinate)
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalSavedViewRecord(indexstore.SavedViewRecord{
			Key: key, ProjectionGeneration: generation, View: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		identities[key] = append(identities[key], record)
	}
	for _, key := range sortedSavedViewKeys(identities) {
		fold := foldSavedViewLineage(identities[key], indexstore.SavedViewRecord{})
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutSavedViewRevision(ctx, revision); err != nil {
					return err
				}
			}
			if !fold.hasWinner {
				return nil
			}
			_, err := tx.ReplaceSavedViewProjection(ctx, fold.winner, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// rebuildViewUserIntentProjections re-derives every principal's intent for a
// staging generation.
func (i *Indexer) rebuildViewUserIntentProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	identities := map[indexstore.ViewUserIntentKey][]indexstore.ViewUserIntentRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, payload, err := replayViewUserIntentEntity(input)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		key := indexstore.ViewUserIntentKey{
			Repository: payload.Repository, Owner: payload.Owner, IntentID: payload.IntentID,
		}
		record, err := indexstore.CanonicalViewUserIntentRecord(indexstore.ViewUserIntentRecord{
			Key: key, ProjectionGeneration: generation, Intent: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		identities[key] = append(identities[key], record)
	}
	keys := make([]indexstore.ViewUserIntentKey, 0, len(identities))
	for key := range identities {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].Owner != keys[b].Owner {
			return keys[a].Owner < keys[b].Owner
		}
		return keys[a].IntentID < keys[b].IntentID
	})
	for _, key := range keys {
		fold := foldViewUserIntentLineage(identities[key], indexstore.ViewUserIntentRecord{})
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutViewUserIntentRevision(ctx, revision); err != nil {
					return err
				}
			}
			if !fold.hasWinner {
				return nil
			}
			_, err := tx.ReplaceViewUserIntentProjection(ctx, fold.winner, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// replaySavedViewEntity decodes one replay input as a saved-view entity, or
// reports that it is not one.
func replaySavedViewEntity(input indexstore.ReplayInput) (*protocol.CollaborationEntity, protocol.SavedViewV1, error) {
	entity, err := replayCollaborationEntity(input, protocol.EntitySavedView)
	if err != nil || entity == nil {
		return nil, protocol.SavedViewV1{}, err
	}
	payload, err := protocol.DecodeSavedView(*entity)
	if err != nil {
		return nil, protocol.SavedViewV1{}, err
	}
	return entity, payload, nil
}

// replayViewUserIntentEntity decodes one replay input as an intent entity, or
// reports that it is not one.
func replayViewUserIntentEntity(input indexstore.ReplayInput) (*protocol.CollaborationEntity, protocol.ViewUserIntentV1, error) {
	entity, err := replayCollaborationEntity(input, protocol.EntityViewUserIntent)
	if err != nil || entity == nil {
		return nil, protocol.ViewUserIntentV1{}, err
	}
	payload, err := protocol.DecodeViewUserIntent(*entity)
	if err != nil {
		return nil, protocol.ViewUserIntentV1{}, err
	}
	return entity, payload, nil
}

// replayCollaborationEntity decodes one replay input as a typed entity of the
// requested family, or reports that it is not one.
func replayCollaborationEntity(input indexstore.ReplayInput, entityType protocol.EntityType) (*protocol.CollaborationEntity, error) {
	if input.Event.Kind != protocol.KindCollaborationEntity || input.Event.EntityType != entityType {
		return nil, nil
	}
	var event gonostr.Event
	if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
		return nil, fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
	}
	decoded, err := protocol.DecodeEvent(&event)
	if err != nil {
		return nil, fmt.Errorf("%w: decode replay protocol %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
	}
	entity, ok := decoded.(*protocol.CollaborationEntity)
	if !ok || entity.Type != entityType {
		return nil, nil
	}
	return entity, nil
}

// replayIntakeNonceTargets recovers a retained intake event's NIP-13
// commitment from its raw bytes.
func replayIntakeNonceTargets(input indexstore.ReplayInput) ([]int, error) {
	var event gonostr.Event
	if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
		return nil, fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
	}
	evidence, err := protocol.IntakeEventEvidence(&event)
	if err != nil {
		return nil, fmt.Errorf("%w: replay intake evidence %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
	}
	return evidence.NonceTargets, nil
}

// replayTriageOperation decodes one retained triage operation.
func replayTriageOperation(input indexstore.ReplayInput) (*protocol.Operation, error) {
	return replayDomainOperation(input, protocol.DomainTriage)
}

// replayDomainOperation decodes one retained operation of a named domain,
// returning (nil, nil) for an input that is not one.
//
// The domain is checked twice on purpose: once against the index's recorded
// discriminator, to skip the decode entirely for the overwhelming majority of
// inputs, and once against the decoded body, because the recorded column is a
// projection of the bytes and the bytes are what carry the signature.
func replayDomainOperation(input indexstore.ReplayInput, domain protocol.OperationDomain) (*protocol.Operation, error) {
	if input.Event.Kind != protocol.KindOperation || input.Event.OperationDomain != domain {
		return nil, nil
	}
	var event gonostr.Event
	if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
		return nil, fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
	}
	decoded, err := protocol.DecodeEvent(&event)
	if err != nil {
		return nil, fmt.Errorf("%w: decode replay protocol %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
	}
	operation, ok := decoded.(*protocol.Operation)
	if !ok || operation.Domain != domain {
		return nil, nil
	}
	return operation, nil
}

func sortedSavedViewKeys[T any](values map[indexstore.SavedViewKey]T) []indexstore.SavedViewKey {
	keys := make([]indexstore.SavedViewKey, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].ScopeToken != keys[b].ScopeToken {
			return keys[a].ScopeToken < keys[b].ScopeToken
		}
		return keys[a].EntityID < keys[b].EntityID
	})
	return keys
}

// rebuildCycleProjections re-derives every cycle scope for a staging generation
// from the same retained inputs live ingestion folded, so a rebuild reaches the
// same current cycles and the same sequence-chain qualifications rather than
// copying them.
//
// The unit is the scope, not the cycle, for the same reason live ingestion's is:
// a chain is decided across coordinates, and rebuilding one identity at a time
// would reach a different answer than the fold it is supposed to reproduce.
func (i *Indexer) rebuildCycleProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	scopes := map[indexstore.CycleKey][]indexstore.CycleRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, payload, err := replayCycleEntity(input)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		key, err := indexstore.CycleKeyForCoordinate(payload.CycleCoordinate)
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalCycleRecord(indexstore.CycleRecord{
			Key: key, ProjectionGeneration: generation, Cycle: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		scopeKey := indexstore.CycleKey{Repository: key.Repository, Scope: key.Scope}
		scopes[scopeKey] = append(scopes[scopeKey], record)
	}
	for _, scope := range sortedCycleKeys(scopes) {
		fold := foldCycleScope(scopes[scope], indexstore.CycleRecord{})
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutCycleRevision(ctx, revision); err != nil {
					return err
				}
			}
			for _, winner := range fold.winners {
				if _, err := tx.ReplaceCycleProjection(ctx, winner, 0); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// replayCycleEntity decodes one replay input as a cycle entity, or reports that
// it is not one.
func replayCycleEntity(input indexstore.ReplayInput) (*protocol.CollaborationEntity, protocol.CycleV1, error) {
	if input.Event.Kind != protocol.KindCollaborationEntity || input.Event.EntityType != protocol.EntityCycle {
		return nil, protocol.CycleV1{}, nil
	}
	var event gonostr.Event
	if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
		return nil, protocol.CycleV1{}, fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
	}
	decoded, err := protocol.DecodeEvent(&event)
	if err != nil {
		return nil, protocol.CycleV1{}, fmt.Errorf("%w: decode replay protocol %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
	}
	entity, ok := decoded.(*protocol.CollaborationEntity)
	if !ok || entity.Type != protocol.EntityCycle {
		return nil, protocol.CycleV1{}, nil
	}
	payload, err := protocol.DecodeCycle(*entity)
	if err != nil {
		return nil, protocol.CycleV1{}, err
	}
	return entity, payload, nil
}

func (i *Indexer) rebuildConversationOriginsProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	revisions := map[string][]indexstore.ConversationOriginsRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, err := replayCollaborationEntity(input, protocol.EntityConversationOrigins)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		payload, err := protocol.DecodeConversationOrigins(*entity)
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalConversationOriginsRecord(indexstore.ConversationOriginsRecord{
			Repository: payload.Repository, ProjectionGeneration: generation, Origins: payload,
			EventID: input.Event.EventID, Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		revisions[payload.Repository] = append(revisions[payload.Repository], record)
	}
	for repository, records := range revisions {
		// Route the winner through replaceableEntityWins so this rebuild agrees
		// with the live conversation-origins fold on the NIP-01 tie-break (lowest
		// event id on an equal created_at); an ascending sort + last element would
		// pick the highest id and diverge from live.
		winner := records[0]
		for _, r := range records[1:] {
			if replaceableEntityWins(winner.CreatedAt, winner.EventID, r.CreatedAt, r.EventID) {
				winner = r
			}
		}
		if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, record := range records {
				if err := tx.PutConversationOriginsRevision(ctx, record); err != nil {
					return err
				}
			}
			_, err := tx.ReplaceConversationOriginsProjection(ctx, winner, 0)
			return err
		}); err != nil {
			return fmt.Errorf("rebuild conversation origins %s: %w", repository, err)
		}
	}
	return nil
}

// rebuildProjectProjections re-derives every project identity for a staging
// generation from the same retained inputs live ingestion folded, so a rebuild
// reaches the same current revision rather than copying one.
func (i *Indexer) rebuildProjectProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	revisions := map[indexstore.ProjectKey][]indexstore.ProjectRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, payload, err := replayProjectEntity(input)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		key, err := indexstore.ProjectKeyForCoordinate(payload.ProjectCoordinate)
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalProjectRecord(indexstore.ProjectRecord{
			Key: key, ProjectionGeneration: generation, Project: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		revisions[key] = append(revisions[key], record)
	}
	for _, key := range sortedProjectKeys(revisions) {
		fold := foldProjectRevisions(revisions[key], indexstore.ProjectRecord{})
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutProjectRevision(ctx, revision); err != nil {
					return err
				}
			}
			if !fold.hasWinner {
				return nil
			}
			_, err := tx.ReplaceProjectProjection(ctx, fold.winner, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// rebuildCustomerProjections re-derives every customer lineage and its
// normalized request links from the retained signed entity inputs.
func (i *Indexer) rebuildCustomerProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	revisions := map[indexstore.CustomerKey][]indexstore.CustomerRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		entity, err := replayCollaborationEntity(input, protocol.EntityCustomer)
		if err != nil {
			return err
		}
		if entity == nil {
			continue
		}
		payload, err := protocol.DecodeCustomer(*entity)
		if err != nil {
			return err
		}
		key, err := indexstore.CustomerKeyForCoordinate(payload.CustomerCoordinate)
		if err != nil {
			return err
		}
		record, err := indexstore.CanonicalCustomerRecord(indexstore.CustomerRecord{
			Key: key, ProjectionGeneration: generation, Customer: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		revisions[key] = append(revisions[key], record)
	}
	keys := make([]indexstore.CustomerKey, 0, len(revisions))
	for key := range revisions {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool { return keys[a].ID < keys[b].ID })
	for _, key := range keys {
		fold := foldCustomerRevisions(revisions[key], indexstore.CustomerRecord{})
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutCustomerRevision(ctx, revision); err != nil {
					return err
				}
			}
			if !fold.hasWinner {
				return nil
			}
			_, err := tx.ReplaceCustomerProjection(ctx, fold.winner, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// rebuildProjectHealthProjections re-derives every project's health fold from
// the same retained updates live ingestion folded.
func (i *Indexer) rebuildProjectHealthProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	updates := map[string][]indexstore.ProjectHealthRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		if input.Event.Kind != protocol.KindOperation || input.Event.OperationDomain != protocol.DomainProjectHealth {
			continue
		}
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		operation, err := protocol.ValidateOperationEvent(&event)
		if err != nil {
			return fmt.Errorf("%w: revalidate project health event %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
		}
		payload, err := protocol.DecodeProjectHealthAppend(*operation, input.Event.CreatedAt)
		if err != nil {
			return fmt.Errorf("%w: decode project health payload %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
		}
		record, err := indexstore.CanonicalProjectHealthRecord(indexstore.ProjectHealthRecord{
			Repository: input.Event.Repository, ProjectionGeneration: generation, EventID: input.Event.EventID,
			Project: payload.Project, ProjectEventID: payload.ProjectEventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt, Health: payload.Health,
			Narrative: payload.Narrative, Parents: operation.Parents,
			PreviousFrontierDigest:          payload.PreviousFrontierDigest,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		updates[payload.Project] = append(updates[payload.Project], record)
	}
	for _, coordinate := range sortedProjectCoordinates(updates) {
		repository, err := protocol.ProjectCoordinateRepository(coordinate)
		if err != nil {
			return err
		}
		seed, err := i.stagingProjectHealthSeed(ctx, generation, coordinate)
		if err != nil {
			return err
		}
		fold := project.FoldHealth(healthUpdates(updates[coordinate], indexstore.ProjectHealthRecord{}), seed)
		err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			return writeProjectHealthFold(ctx, tx, repository, generation, coordinate,
				updates[coordinate], indexstore.ProjectHealthRecord{}, fold,
				indexstore.ProjectHealthProjectionRecord{}, false)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// stagingProjectHealthSeed reads the seed from the staging generation this
// rebuild has just written, not from the active one.
func (i *Indexer) stagingProjectHealthSeed(ctx context.Context, generation, coordinate string) (protocol.ProjectHealth, error) {
	key, err := indexstore.ProjectKeyForCoordinate(coordinate)
	if err != nil {
		return "", err
	}
	var record indexstore.ProjectRecord
	var found bool
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		record, found, e = tx.Project(ctx, key, generation)
		return e
	}); err != nil {
		return "", err
	}
	if !found || record.Coordinate != coordinate {
		return protocol.ProjectHealthOnTrack, nil
	}
	return record.Project.Health, nil
}

// replayProjectEntity decodes one replay input as a project-family entity, or
// reports that it is not one.
func replayProjectEntity(input indexstore.ReplayInput) (*protocol.CollaborationEntity, protocol.ProjectV1, error) {
	if input.Event.Kind != protocol.KindCollaborationEntity {
		return nil, protocol.ProjectV1{}, nil
	}
	if input.Event.EntityType != protocol.EntityProject && input.Event.EntityType != protocol.EntityInitiative {
		return nil, protocol.ProjectV1{}, nil
	}
	var event gonostr.Event
	if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
		return nil, protocol.ProjectV1{}, fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
	}
	decoded, err := protocol.DecodeEvent(&event)
	if err != nil {
		return nil, protocol.ProjectV1{}, fmt.Errorf("%w: decode replay protocol %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
	}
	entity, ok := decoded.(*protocol.CollaborationEntity)
	if !ok || (entity.Type != protocol.EntityProject && entity.Type != protocol.EntityInitiative) {
		return nil, protocol.ProjectV1{}, nil
	}
	payload, err := protocol.DecodeProject(*entity)
	if err != nil {
		return nil, protocol.ProjectV1{}, err
	}
	return entity, payload, nil
}

func sortedProjectKeys(values map[indexstore.ProjectKey][]indexstore.ProjectRecord) []indexstore.ProjectKey {
	keys := make([]indexstore.ProjectKey, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].EntityType != keys[b].EntityType {
			return keys[a].EntityType < keys[b].EntityType
		}
		return keys[a].ID < keys[b].ID
	})
	return keys
}

func sortedProjectCoordinates(values map[string][]indexstore.ProjectHealthRecord) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// rebuildWorkflowConfigurationProjections re-derives every workflow scope for a
// staging generation from the same retained inputs live ingestion folded, so a
// rebuild reaches the same current revision rather than copying one.
func (i *Indexer) rebuildWorkflowConfigurationProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	revisions := map[indexstore.WorkflowConfigurationKey][]indexstore.WorkflowConfigurationRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		decoded, err := protocol.DecodeEvent(&event)
		if err != nil {
			return fmt.Errorf("%w: decode replay protocol %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
		}
		entity, ok := decoded.(*protocol.CollaborationEntity)
		if !ok || entity.Type != protocol.EntityWorkflowConfiguration {
			continue
		}
		payload, err := protocol.DecodeWorkflowConfiguration(*entity)
		if err != nil {
			return err
		}
		scope, err := payload.Scope()
		if err != nil {
			return err
		}
		key := indexstore.WorkflowConfigurationKey{Repository: payload.Repository, Scope: scope}
		record, err := indexstore.CanonicalWorkflowConfigurationRecord(indexstore.WorkflowConfigurationRecord{
			Key: key, ProjectionGeneration: generation, Configuration: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		revisions[key] = append(revisions[key], record)
	}
	for _, key := range sortedWorkflowConfigurationKeys(revisions) {
		fold := foldWorkflowRevisions(revisions[key], indexstore.WorkflowConfigurationRecord{})
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutWorkflowConfigurationRevision(ctx, revision); err != nil {
					return err
				}
			}
			if !fold.hasWinner {
				return nil
			}
			_, err := tx.ReplaceWorkflowConfigurationProjection(ctx, fold.winner, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// rebuildTemplateProjections re-derives every template identity for a staging
// generation from the same retained inputs live ingestion folded, so a rebuild
// reaches the same current revision -- and the same set of retained revisions
// -- rather than copying either.
//
// Retained revisions matter as much as the winner here. An exact provenance
// reference and an intake form pin both name an event ID, so a rebuild that
// kept only the current revision would silently turn every settled pin into an
// unresolved one.
func (i *Indexer) rebuildTemplateProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	revisions := map[indexstore.TemplateKey][]indexstore.TemplateRecord{}
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		decoded, err := protocol.DecodeEvent(&event)
		if err != nil {
			return fmt.Errorf("%w: decode replay protocol %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
		}
		entity, ok := decoded.(*protocol.CollaborationEntity)
		if !ok || entity.Type != protocol.EntityTemplate {
			continue
		}
		payload, err := protocol.DecodeTemplate(*entity)
		if err != nil {
			return err
		}
		scope, err := payload.Scope()
		if err != nil {
			return err
		}
		key := indexstore.TemplateKey{Repository: payload.Repository, Scope: scope, TemplateID: payload.TemplateID}
		record, err := indexstore.CanonicalTemplateRecord(indexstore.TemplateRecord{
			Key: key, ProjectionGeneration: generation, Template: payload, EventID: input.Event.EventID,
			Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
			AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
		})
		if err != nil {
			return err
		}
		revisions[key] = append(revisions[key], record)
	}
	for _, key := range sortedTemplateKeys(revisions) {
		fold := foldTemplateRevisions(revisions[key], indexstore.TemplateRecord{})
		err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, revision := range fold.retained {
				if err := tx.PutTemplateRevision(ctx, revision); err != nil {
					return err
				}
			}
			if !fold.hasWinner {
				return nil
			}
			_, err := tx.ReplaceTemplateProjection(ctx, fold.winner, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func sortedTemplateKeys(values map[indexstore.TemplateKey][]indexstore.TemplateRecord) []indexstore.TemplateKey {
	keys := make([]indexstore.TemplateKey, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].Repository != keys[b].Repository {
			return keys[a].Repository < keys[b].Repository
		}
		if keys[a].Scope != keys[b].Scope {
			return keys[a].Scope < keys[b].Scope
		}
		return keys[a].TemplateID < keys[b].TemplateID
	})
	return keys
}

func sortedWorkflowConfigurationKeys(values map[indexstore.WorkflowConfigurationKey][]indexstore.WorkflowConfigurationRecord) []indexstore.WorkflowConfigurationKey {
	keys := make([]indexstore.WorkflowConfigurationKey, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].Repository != keys[b].Repository {
			return keys[a].Repository < keys[b].Repository
		}
		return keys[a].Scope < keys[b].Scope
	})
	return keys
}

// rebuildTeamPolicyProjections reconstructs organization, team, grant, and
// security state for a staging generation from the same retained inputs live
// ingestion used, so a rebuild is a re-derivation rather than a copy.
func (i *Indexer) rebuildTeamPolicyProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	organizations := map[indexstore.OrganizationKey]indexstore.OrganizationRecord{}
	teams := map[indexstore.TeamKey]indexstore.TeamRecord{}
	securityByTeam := map[string][]indexstore.ReplayInput{}
	snapshotAttestations := map[indexstore.RoleGrantKey]protocol.RoleGrantSnapshotV1{}
	snapshotEvents := map[indexstore.RoleGrantKey]string{}
	var repository string
	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		repository = input.Event.Repository
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		decoded, err := protocol.DecodeEvent(&event)
		if err != nil {
			return fmt.Errorf("%w: decode replay protocol %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
		}
		evidence := evidenceCoordinate(input.Authorization)
		switch body := decoded.(type) {
		case *protocol.CollaborationEntity:
			switch body.Type {
			case protocol.EntityOrganization, protocol.EntityTeam:
				payload, err := protocol.DecodeOrganizationTeam(*body)
				if err != nil {
					return err
				}
				coordinate, err := protocol.EntityCoordinate(body.Type, input.Event.PubKey, body.Scope, body.ID)
				if err != nil {
					return err
				}
				if body.Type == protocol.EntityOrganization {
					key := indexstore.OrganizationKey{Repository: payload.AuthorityRepository, Coordinate: coordinate}
					candidate, err := indexstore.CanonicalOrganizationRecord(indexstore.OrganizationRecord{
						Key: key, ProjectionGeneration: generation, Organization: payload, EventID: input.Event.EventID,
						Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
						AuthorizationEvidenceCoordinate: evidence, Completeness: indexstore.CompletenessComplete,
					})
					if err != nil {
						return err
					}
					current, ok := organizations[key]
					if !ok || replaceableEntityWins(current.CreatedAt, current.EventID, candidate.CreatedAt, candidate.EventID) {
						organizations[key] = candidate
					}
					continue
				}
				key := indexstore.TeamKey{Repository: payload.AuthorityRepository, Coordinate: coordinate}
				candidate, err := indexstore.CanonicalTeamRecord(indexstore.TeamRecord{
					Key: key, ProjectionGeneration: generation, Team: payload, HierarchyDepth: 1, EventID: input.Event.EventID,
					Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
					AuthorizationEvidenceCoordinate: evidence, Completeness: indexstore.CompletenessPendingParents,
					Reason: indexstore.ReasonTeamHierarchyUnresolved,
				})
				if err != nil {
					return err
				}
				current, ok := teams[key]
				if !ok || replaceableEntityWins(current.CreatedAt, current.EventID, candidate.CreatedAt, candidate.EventID) {
					teams[key] = candidate
				}
			case protocol.EntityRoleGrantSnapshot:
				payload, err := protocol.DecodeRoleGrantSnapshot(*body)
				if err != nil {
					return err
				}
				anchor, err := protocol.TeamAnchorRepository(payload.Team)
				if err != nil {
					return err
				}
				key := indexstore.RoleGrantKey{Repository: anchor, Team: payload.Team, Principal: payload.Principal}
				snapshotAttestations[key] = payload
				snapshotEvents[key] = input.Event.EventID
			}
		case *protocol.Operation:
			if body.Domain != protocol.DomainSecurity {
				continue
			}
			payload, err := protocol.DecodeSecurityOperation(*body, input.Event.CreatedAt)
			if err != nil {
				return err
			}
			team := payload.TeamCoordinate()
			securityByTeam[team] = append(securityByTeam[team], input)
		}
	}
	if repository == "" {
		return nil
	}
	err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, key := range sortedOrganizationKeys(organizations) {
			if _, err := tx.ReplaceOrganizationProjection(ctx, organizations[key], 0); err != nil {
				return err
			}
		}
		for _, key := range sortedTeamKeys(teams) {
			if _, err := tx.ReplaceTeamProjection(ctx, teams[key], 0); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, team := range sortedTeamCoordinates(securityByTeam) {
		projection, err := foldSecurityInputs(team, securityByTeam[team], nil)
		if err != nil {
			return err
		}
		anchor, err := protocol.TeamAnchorRepository(team)
		if err != nil {
			return err
		}
		security, grants := teamPolicyRecords(anchor, generation, team, projection)
		err = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, grant := range grants {
				if attestation, ok := snapshotAttestations[grant.Key]; ok && teamPolicySnapshotAgrees(grant, attestation) {
					grant.SnapshotEventID = snapshotEvents[grant.Key]
					canonical, err := indexstore.CanonicalRoleGrantRecord(grant)
					if err != nil {
						return err
					}
					grant = canonical
				}
				if _, err := tx.ReplaceRoleGrantProjection(ctx, grant, 0); err != nil {
					return err
				}
			}
			_, err := tx.ReplaceTeamSecurityProjection(ctx, security, 0)
			return err
		})
		if err != nil {
			return err
		}
	}
	return i.refreshTeamHierarchy(ctx, repository, generation)
}

func teamPolicySnapshotAgrees(record indexstore.RoleGrantRecord, payload protocol.RoleGrantSnapshotV1) bool {
	return record.GrantID == payload.GrantID && record.State == payload.State &&
		record.ScopeDigest == protocol.GrantScopeDigest(payload.Roles, payload.RepositoryScopes, payload.ProjectScopes, payload.TaskScopes, payload.MethodScopes, payload.WorkerIdentity, payload.ReviewerIdentity) &&
		protocol.GrantOperationFrontierDigest(record.SecurityFrontier) == protocol.GrantOperationFrontierDigest(payload.GrantOperationFrontier)
}

func sortedOrganizationKeys(values map[indexstore.OrganizationKey]indexstore.OrganizationRecord) []indexstore.OrganizationKey {
	keys := make([]indexstore.OrganizationKey, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Coordinate < keys[j].Coordinate })
	return keys
}

func sortedTeamKeys(values map[indexstore.TeamKey]indexstore.TeamRecord) []indexstore.TeamKey {
	keys := make([]indexstore.TeamKey, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Coordinate < keys[j].Coordinate })
	return keys
}

func sortedTeamCoordinates(values map[string][]indexstore.ReplayInput) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (i *Indexer) rebuildFormulaMoleculeGateProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	formulas := map[indexstore.FormulaKey]indexstore.FormulaRecord{}
	molecules := map[indexstore.MoleculeRunKey][]indexstore.MoleculeRunRecord{}
	gates := map[indexstore.GateKey]indexstore.GateStateRecord{}
	for _, input := range inputs {
		if input.Authorization.Resolution != indexstore.AuthorizationAllowed || input.Authorization.Decision.Outcome != materializer.AuthorizationAllow {
			continue
		}
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		decoded, err := protocol.DecodeEvent(&event)
		if err != nil {
			return fmt.Errorf("%w: decode replay protocol %s: %v", indexstore.ErrIntegrityViolation, input.Event.EventID, err)
		}
		evidence := evidenceCoordinate(input.Authorization)
		switch body := decoded.(type) {
		case *protocol.CollaborationEntity:
			switch body.Type {
			case protocol.EntityFormula:
				formula, err := protocol.DecodeFormula(*body)
				if err != nil {
					return err
				}
				key := indexstore.FormulaKey{Repository: body.Scope, FormulaID: formula.FormulaID}
				candidate, err := indexstore.CanonicalFormulaRecord(indexstore.FormulaRecord{Key: key, ProjectionGeneration: generation, Formula: formula, EventID: input.Event.EventID, Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt, AuthorizationEvidenceCoordinate: evidence, Completeness: indexstore.CompletenessComplete})
				if err != nil {
					return err
				}
				current, ok := formulas[key]
				// Same NIP-01 replaceable resolution as the live processFormula fold:
				// the lowest event id wins the created_at tie (replaceableEntityWins),
				// so rebuild and live agree with web supersedes() (nostrig-9xac).
				if !ok || replaceableEntityWins(current.CreatedAt, current.EventID, candidate.CreatedAt, candidate.EventID) {
					formulas[key] = candidate
				}
			case protocol.EntityMoleculeRun:
				run, err := protocol.DecodeMoleculeRun(*body)
				if err != nil {
					return err
				}
				key := indexstore.MoleculeRunKey{Repository: run.Repository, RunID: run.RunID}
				candidate, err := indexstore.CanonicalMoleculeRunRecord(indexstore.MoleculeRunRecord{Key: key, ProjectionGeneration: generation, Run: run, EventID: input.Event.EventID, Author: input.Event.PubKey, EventCreatedAt: input.Event.CreatedAt, AuthorizationEvidenceCoordinate: evidence, Completeness: indexstore.CompletenessComplete})
				if err != nil {
					return err
				}
				molecules[key] = append(molecules[key], candidate)
			}
		case *protocol.Operation:
			if body.Domain != protocol.DomainGate || body.Op != protocol.OpGateRespond {
				continue
			}
			response, _, err := protocol.CanonicalGateResponseV1(body.Value)
			if err != nil {
				return err
			}
			key := indexstore.GateKey{Repository: body.Repository, SourceTaskID: body.TaskID, GateID: response.GateID}
			state := gates[key]
			if state.Key.Repository == "" {
				state = indexstore.GateStateRecord{Key: key, ProjectionGeneration: generation, RunID: response.RunID, Completeness: indexstore.CompletenessComplete, Responses: []indexstore.GateResponseEvent{}}
			}
			if state.RunID != response.RunID {
				continue
			}
			state.Responses = append(state.Responses, indexstore.GateResponseEvent{EventID: input.Event.EventID, PubKey: input.Event.PubKey, CreatedAt: input.Event.CreatedAt, Parents: append([]string(nil), body.Parents...), Response: response, AuthorizationEvidenceCoordinate: evidence})
			gates[key] = state
		}
	}
	for key, candidates := range molecules {
		// Molecule-run winner selection folds through the SAME moleculeRunSupersedes
		// predicate the live processMoleculeRun fold uses, so a full rebuild converges
		// on exactly the run live selected instead of the two walks drifting apart
		// (nostrig-38sr). The ascending sort makes the fold deterministic; the winner
		// advances only on a strictly higher lifecycle revision (unchanged plan digest,
		// non-decreasing lifecycle rank), and a changed-content run at an unchanged
		// revision is a rejected conflict that never overwrites the incumbent. This
		// walk previously used a permissive '>=' comparison that silently accepted such
		// a same-revision run, so a rebuild could converge on different state than live.
		// Byte-identical duplicates keep the highest (created_at,event_id).
		sort.Slice(candidates, func(a, b int) bool {
			if candidates[a].Run.LifecycleRevision != candidates[b].Run.LifecycleRevision {
				return candidates[a].Run.LifecycleRevision < candidates[b].Run.LifecycleRevision
			}
			if candidates[a].EventCreatedAt != candidates[b].EventCreatedAt {
				return candidates[a].EventCreatedAt < candidates[b].EventCreatedAt
			}
			return candidates[a].EventID < candidates[b].EventID
		})
		winner := candidates[0]
		for _, candidate := range candidates[1:] {
			if moleculeRunSupersedes(winner, candidate) {
				winner = candidate
			}
		}
		molecules[key] = []indexstore.MoleculeRunRecord{winner}
	}
	return i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, record := range formulas {
			if _, err := tx.ReplaceFormulaProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		for _, records := range molecules {
			if _, err := tx.ReplaceMoleculeRunProjection(ctx, records[0], 0); err != nil {
				return err
			}
		}
		for _, state := range gates {
			state = reduceGateState(state)
			if _, err := tx.ReplaceGateStateProjection(ctx, state, 0); err != nil {
				return err
			}
		}
		return nil
	})
}

type rebuildDisposition struct {
	Disposition indexstore.EventDisposition
	Reason      indexstore.ReasonCode
}

func (i *Indexer) rebuildTask(key indexstore.TaskKey, generation string, mode indexstore.RebuildMode, operations []indexstore.ReplayInput, candidates []indexstore.CheckpointCandidate) (indexstore.TaskRecord, bool, map[string]rebuildDisposition, error) {
	buildFull := func() (*materializer.TaskMaterializer, map[string]rebuildDisposition, error) {
		engine, err := materializer.NewTask(materializer.TaskCoordinate{Repository: key.Repository, TaskID: key.TaskID}, i.options.Materializer)
		if err != nil {
			return nil, nil, err
		}
		dispositions, err := applyReplayInputs(engine, operations)
		return engine, dispositions, err
	}
	buildSeed := func(candidate indexstore.CheckpointCandidate, exact bool) (*materializer.TaskMaterializer, map[string]rebuildDisposition, error) {
		var checkpoint protocol.TaskCheckpointV3
		if err := json.Unmarshal(candidate.CheckpointJSON, &checkpoint); err != nil {
			return nil, nil, fmt.Errorf("%w: decode checkpoint %s: %v", indexstore.ErrCorruptCanonicalJSON, candidate.EventID, err)
		}
		var basis *materializer.ReplayBasis
		if exact {
			basis = &materializer.ReplayBasis{}
			if err := json.Unmarshal(candidate.ReplayBasisJSON, basis); err != nil {
				return nil, nil, fmt.Errorf("%w: decode basis %s: %v", indexstore.ErrCorruptReplayBasis, candidate.EventID, err)
			}
		}
		engine, err := materializer.RestoreTask(i.options.Materializer, localCheckpointEvent(checkpoint), basis, allowMutationDecision())
		if err != nil {
			return nil, nil, err
		}
		dispositions, err := applyReplayInputs(engine, operations)
		return engine, dispositions, err
	}

	var engine *materializer.TaskMaterializer
	var dispositions map[string]rebuildDisposition
	var err error
	winnerID := selectCheckpointCandidate(candidates)
	winner := checkpointCandidateByID(candidates, winnerID)
	switch mode {
	case indexstore.RebuildFullHistory:
		if len(operations) == 0 {
			return indexstore.TaskRecord{}, false, nil, nil
		}
		engine, dispositions, err = buildFull()
	case indexstore.RebuildExactCheckpointBasis:
		if winnerID == "" || winner.SeedQuality != indexstore.SeedQualityExactBasis {
			return indexstore.TaskRecord{}, false, nil, fmt.Errorf("task %s has no exact checkpoint basis", key.TaskID)
		}
		engine, dispositions, err = buildSeed(winner, true)
	case indexstore.RebuildCheckpointOnly:
		if winnerID == "" {
			return indexstore.TaskRecord{}, false, nil, fmt.Errorf("task %s has no checkpoint", key.TaskID)
		}
		engine, dispositions, err = buildSeed(winner, false)
	case indexstore.RebuildAuto:
		if len(operations) != 0 {
			full, fullDispositions, fullErr := buildFull()
			if fullErr != nil {
				return indexstore.TaskRecord{}, false, nil, fullErr
			}
			fullRecord, available, buildErr := buildTaskRecord(key, generation, full, i.options.Materializer)
			if buildErr != nil {
				return indexstore.TaskRecord{}, false, nil, buildErr
			}
			if available {
				return fullRecord, true, fullDispositions, nil
			}
		}
		if winnerID == "" {
			return indexstore.TaskRecord{}, false, nil, nil
		}
		engine, dispositions, err = buildSeed(winner, winner.SeedQuality == indexstore.SeedQualityExactBasis)
	}
	if err != nil {
		return indexstore.TaskRecord{}, false, nil, err
	}
	record, available, err := buildTaskRecord(key, generation, engine, i.options.Materializer)
	if err != nil {
		return indexstore.TaskRecord{}, false, nil, err
	}
	if !available {
		return indexstore.TaskRecord{}, false, dispositions, fmt.Errorf("task %s projection is unavailable after %s rebuild", key.TaskID, mode)
	}
	return record, true, dispositions, nil
}

func applyReplayInputs(engine *materializer.TaskMaterializer, inputs []indexstore.ReplayInput) (map[string]rebuildDisposition, error) {
	output := make(map[string]rebuildDisposition, len(inputs))
	for _, input := range inputs {
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return nil, fmt.Errorf("%w: decode replay event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		result := engine.Apply(&event, input.Authorization.Decision)
		_, disposition, reason := mapApplyResult(result)
		output[input.Event.EventID] = rebuildDisposition{Disposition: disposition, Reason: reason}
		for _, cascade := range result.Cascade {
			cascadeDisposition := indexstore.DispositionApplied
			cascadeReason := indexstore.ReasonCode("")
			if cascade.Status == materializer.StatusRejected {
				cascadeDisposition, cascadeReason = indexstore.DispositionRejectedMaterializer, indexstore.ReasonMaterializerRejected
			}
			output[cascade.EventID] = rebuildDisposition{Disposition: cascadeDisposition, Reason: cascadeReason}
		}
	}
	return output, nil
}

func (i *Indexer) compareGenerations(ctx context.Context, repository, active, staging string, keys []indexstore.TaskKey) ([]TaskRebuildComparison, string, error) {
	comparisons := make([]TaskRebuildComparison, 0, len(keys))
	var activeDigest string
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		activeRecord, found, err := tx.Generation(ctx, repository, active)
		if err != nil {
			return err
		}
		if found {
			activeDigest = activeRecord.InputSetDigest
		}
		for _, key := range keys {
			// The ACTIVE side is read tolerantly, and this is what makes a corrupt
			// projection recoverable.
			//
			// A row that cannot be read canonically used to fail the whole rebuild,
			// which meant corruption blocked the one operation that repairs it: the
			// contract says projections are disposable and rebuild re-derives them,
			// and that contract was void precisely when it was needed. An unreadable
			// served row is now treated as not-comparable -- the staging side is
			// still built and still activated -- so recovery works.
			//
			// It also cannot weaken the nondeterminism guard below: that guard only
			// fires on a comparison where both sides were readable, and refusing to
			// claim "identical inputs produced different projections" when one side
			// could not be read is the honest reading, not a relaxation.
			left, leftFound, leftErr := tx.Task(ctx, key, active)
			if leftErr != nil {
				left, leftFound = indexstore.TaskRecord{}, false
			}
			right, rightFound, err := tx.Task(ctx, key, staging)
			if err != nil {
				// The staging side was just built by this process. A failure there is
				// a bug in the rebuild, not a finding about the served index.
				return err
			}
			comparison := compareTaskProjection(key, left, leftFound, right, rightFound)
			if leftErr != nil {
				// Marked non-equivalent and non-comparable, so the comparison record
				// says the served row was unreadable rather than absent.
				comparison.Equivalent = false
				comparison.ActiveUnreadable = true
			}
			comparisons = append(comparisons, comparison)
		}
		return nil
	})
	return comparisons, activeDigest, err
}

func (i *Indexer) compareMemoryGenerations(ctx context.Context, repository, active, staging string, keys []indexstore.MemoryKey) ([]MemoryRebuildComparison, error) {
	comparisons := make([]MemoryRebuildComparison, 0, len(keys))
	err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		for _, key := range keys {
			left, leftFound, err := tx.Memory(ctx, key, active)
			if err != nil {
				return err
			}
			right, rightFound, err := tx.Memory(ctx, key, staging)
			if err != nil {
				return err
			}
			comparisons = append(comparisons, compareMemoryProjection(key, left, leftFound, right, rightFound))
		}
		return nil
	})
	return comparisons, err
}

func (i *Indexer) failGeneration(ctx context.Context, repository, generation string, cause error) {
	_ = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.MarkGenerationFailed(ctx, repository, generation, cause.Error())
	})
}

func (i *Indexer) syncSeedGaps(ctx context.Context, generation string, keys []indexstore.TaskKey) error {
	var gapErr error
	for _, key := range keys {
		var task indexstore.TaskRecord
		var found bool
		_ = i.store.View(ctx, func(tx indexstore.ReadTx) error {
			var err error
			task, found, err = tx.Task(ctx, key, generation)
			return err
		})
		if !found {
			continue
		}
		if task.MissingSeedProvenance {
			_ = i.store.Write(ctx, func(tx indexstore.WriteTx) error {
				return tx.OpenGap(ctx, taskGap(key, "checkpoint-seed", SourceEnvelope{}, indexstore.ReasonMissingSeedProvenance, "checkpoint-only rebuild has no exact replay basis"))
			})
		} else {
			gapErr = errors.Join(gapErr, i.closeGap(ctx, taskGapID(key, "checkpoint-seed")))
		}
	}
	return gapErr
}

// rebuildIntakeProjections re-derives every intake in a repository from the
// retained corpus.
//
// It runs the same fold live ingestion runs, against the same immutable policy
// snapshot, so a rebuilt generation and a live one differ only if the inputs
// did. Configurations are replayed before requests because a request's pinned
// window resolves against a configuration revision, and requests before
// decisions because a decision's pin resolves against a request revision.
//
// It also recovers events an item-1 binary retained as an unsupported typed
// entity. Rediscovery alone would not: ingest short-circuits on an event it has
// already seen, so those requests only become projections by being replayed
// from the retained corpus rather than re-fetched from a relay.
func (i *Indexer) rebuildIntakeProjections(ctx context.Context, generation string, inputs []indexstore.ReplayInput) error {
	repositories := map[string]struct{}{}
	configurations := []indexstore.IntakeConfigurationRecord{}
	requests := []indexstore.IntakeRequestRecord{}
	decisions := []indexstore.IntakeDecisionRecord{}

	for _, input := range inputs {
		if !effectiveAllow(input.Authorization) {
			continue
		}
		switch {
		case input.Event.Kind == protocol.KindCollaborationEntity && input.Event.EntityType == protocol.EntityIntakeConfiguration:
			entity, err := replayCollaborationEntity(input, protocol.EntityIntakeConfiguration)
			if err != nil {
				return err
			}
			if entity == nil {
				continue
			}
			payload, err := protocol.DecodeIntakeConfiguration(*entity)
			if err != nil {
				return err
			}
			record, err := indexstore.CanonicalIntakeConfigurationRecord(indexstore.IntakeConfigurationRecord{
				ProjectionGeneration: generation, Configuration: payload, EventID: input.Event.EventID,
				Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
				AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
			})
			if err != nil {
				return err
			}
			configurations = append(configurations, record)
			repositories[record.Repository] = struct{}{}
		case input.Event.Kind == protocol.KindCollaborationEntity && input.Event.EntityType == protocol.EntityIntake:
			entity, err := replayCollaborationEntity(input, protocol.EntityIntake)
			if err != nil {
				return err
			}
			if entity == nil {
				continue
			}
			payload, err := protocol.DecodeIntakeRequest(*entity)
			if err != nil {
				return err
			}
			// The proof-of-work commitment lives in the event's tags rather
			// than its payload, so it is recovered from the retained raw event
			// -- the same bytes the live path read it from.
			targets, err := replayIntakeNonceTargets(input)
			if err != nil {
				return err
			}
			record, err := indexstore.CanonicalIntakeRequestRecord(indexstore.IntakeRequestRecord{
				ProjectionGeneration: generation, Request: payload, EventID: input.Event.EventID,
				Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
				HasProofOfWork:                  len(targets) == 1,
				DeclaredDifficultyBits:          firstOrZero(targets),
				AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
			})
			if err != nil {
				return err
			}
			requests = append(requests, record)
			repositories[record.Key.Repository] = struct{}{}
		case input.Event.Kind == protocol.KindOperation && input.Event.OperationDomain == protocol.DomainTriage:
			operation, err := replayTriageOperation(input)
			if err != nil {
				return err
			}
			if operation == nil {
				continue
			}
			payload, err := protocol.DecodeIntakeDecision(*operation, input.Event.CreatedAt)
			if err != nil {
				return err
			}
			record, err := indexstore.CanonicalIntakeDecisionRecord(indexstore.IntakeDecisionRecord{
				ProjectionGeneration: generation, EventID: input.Event.EventID, Op: operation.Op,
				Decision: payload, Author: input.Event.PubKey, CreatedAt: input.Event.CreatedAt,
				Parents: operation.Parents, Policy: operation.Policy, PolicyEventID: operation.PolicyEventID,
				Grant:                           operation.Grant,
				AuthorizationEvidenceCoordinate: evidenceCoordinate(input.Authorization),
			})
			if err != nil {
				return err
			}
			decisions = append(decisions, record)
			repositories[record.Repository] = struct{}{}
		}
	}
	if len(repositories) == 0 {
		return nil
	}

	if err := i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, record := range configurations {
			if err := tx.PutIntakeConfigurationRevision(ctx, record); err != nil {
				return err
			}
		}
		for _, record := range requests {
			if err := tx.PutIntakeRequestRevision(ctx, record); err != nil {
				return err
			}
		}
		for _, record := range decisions {
			if err := tx.PutIntakeDecision(ctx, record); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}

	ordered := make([]string, 0, len(repositories))
	for repository := range repositories {
		ordered = append(ordered, repository)
	}
	sort.Strings(ordered)
	for _, repository := range ordered {
		if err := i.rebuildIntakeConfigurationProjection(ctx, generation, repository, configurations); err != nil {
			return err
		}
		// One snapshot per repository, resolved once, then held immutable for
		// every fold in the pass.
		if err := i.installIntakePolicySnapshot(ctx, generation, repository); err != nil {
			// Unresolvable policy leaves admission unresolved for the whole
			// repository rather than defaulting it either way.
			continue
		}
	}
	for _, repository := range ordered {
		if err := i.refreshRepositoryIntakes(ctx, generation, repository); err != nil {
			return err
		}
	}
	return nil
}

func (i *Indexer) rebuildIntakeConfigurationProjection(ctx context.Context, generation, repository string, configurations []indexstore.IntakeConfigurationRecord) error {
	var winner indexstore.IntakeConfigurationRecord
	found := false
	for _, record := range configurations {
		if record.Repository != repository {
			continue
		}
		if !found || replaceableEntityWins(winner.CreatedAt, winner.EventID, record.CreatedAt, record.EventID) {
			winner, found = record, true
		}
	}
	if !found {
		return nil
	}
	return i.store.Write(ctx, func(tx indexstore.WriteTx) error {
		_, err := tx.ReplaceIntakeConfigurationProjection(ctx, winner, 0)
		return err
	})
}

// compareIntakeGenerations proves two generations built from one input set
// reached the same triage answers.
//
// Adding a rebuilder without adding this would let an activation succeed while
// the two generations disagreed about who was quarantined -- which is exactly
// the class of difference nobody would notice until somebody's request had
// silently vanished from a queue.
func (i *Indexer) compareIntakeGenerations(ctx context.Context, repository, active, staging string) ([]IntakeRebuildComparison, error) {
	if active == "" {
		return nil, nil
	}
	coordinates := map[string]struct{}{}
	var activeRows, stagingRows []indexstore.IntakeTriageRecord
	if err := i.store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		activeRows, err = tx.ListIntakeTriage(ctx, active, indexstore.IntakeRequestQuery{
			Repository: repository, Disposition: indexstore.IntakeDispositionFilterAll,
		})
		if err != nil {
			return err
		}
		stagingRows, err = tx.ListIntakeTriage(ctx, staging, indexstore.IntakeRequestQuery{
			Repository: repository, Disposition: indexstore.IntakeDispositionFilterAll,
		})
		return err
	}); err != nil {
		return nil, err
	}
	byCoordinate := map[string]indexstore.IntakeTriageRecord{}
	for _, row := range activeRows {
		coordinates[row.Coordinate] = struct{}{}
		byCoordinate[row.Coordinate] = row
	}
	stagingByCoordinate := map[string]indexstore.IntakeTriageRecord{}
	for _, row := range stagingRows {
		coordinates[row.Coordinate] = struct{}{}
		stagingByCoordinate[row.Coordinate] = row
	}
	ordered := make([]string, 0, len(coordinates))
	for coordinate := range coordinates {
		ordered = append(ordered, coordinate)
	}
	sort.Strings(ordered)

	comparisons := make([]IntakeRebuildComparison, 0, len(ordered))
	for _, coordinate := range ordered {
		activeRow, hasActive := byCoordinate[coordinate]
		stagingRow, hasStaging := stagingByCoordinate[coordinate]
		comparison := IntakeRebuildComparison{
			Coordinate: coordinate,
			Active:     intakeComparison(activeRow, hasActive),
			Staging:    intakeComparison(stagingRow, hasStaging),
		}
		comparison.Equivalent = comparison.Active == comparison.Staging
		comparisons = append(comparisons, comparison)
	}
	return comparisons, nil
}

// intakeComparison strips the operational metadata a comparison must not
// depend on: the row's local CAS revision, its generation, and when it was
// resolved. What is left is the answer a reader would act on.
func intakeComparison(record indexstore.IntakeTriageRecord, present bool) IntakeProjectionComparison {
	if !present {
		return IntakeProjectionComparison{}
	}
	return IntakeProjectionComparison{
		Present:              true,
		ProjectionDigest:     record.ProjectionDigest,
		State:                string(record.State),
		Disposition:          string(record.Disposition),
		BaselineDisposition:  string(record.BaselineDisposition),
		AppliedPolicyEventID: record.AppliedPolicyEventID,
		Completeness:         string(record.Completeness),
	}
}
