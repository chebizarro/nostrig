package analytics

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// SchemaBurnupV1 names the derived burnup/burndown series on CLI output. It
// is a sibling of manifest.analytics-series.v1 because the shape genuinely
// differs: each sampled instant carries two simultaneous tallies — total scope
// and completed scope — plus the remaining difference, where a series bucket
// carries one.
const SchemaBurnupV1 = "manifest.analytics-burnup.v1"

// BurnupRequest is one burnup question: a cycle and a bucket width. There is
// deliberately no window parameter — the window is the cycle's own signed
// start and end dates resolved in its own signed time zone, so the derivation
// is a pure function of the corpus and the coordinate, never of the wall
// clock.
type BurnupRequest struct {
	Repository string
	Cycle      string
	Bucket     BucketV1
}

// BurnupTaskFactV1 is one candidate task's standing at the cycle's end
// instant: everything the bucket samples were read from, pinned to the causal
// position it was read at.
type BurnupTaskFactV1 struct {
	TaskID string `json:"task_id"`
	// MemberAtEnd reports whether the task's signed cycle_id scalar named this
	// cycle at the end-instant cut.
	MemberAtEnd    bool                    `json:"member_at_end"`
	FinalCategory  protocol.StatusCategory `json:"final_category,omitempty"`
	EstimatePoints *int32                  `json:"estimate_points,omitempty"`
	Deleted        bool                    `json:"deleted,omitempty"`
	Archived       bool                    `json:"archived,omitempty"`
	FrontierDigest string                  `json:"frontier_digest"`
}

// BurnupBucketV1 is one sampled instant: the derived state at the bucket's
// closing boundary, from operations signed strictly before it. Scope is every
// task whose signed cycle_id scalar named the cycle at that instant, not
// deleted and not archived; Completed is the subset in the completed
// category; Remaining is their difference — the burndown reading of the same
// facts.
type BurnupBucketV1 struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`

	ScopeTasks     int32 `json:"scope_tasks"`
	ScopeEstimated int32 `json:"scope_estimated"`
	ScopePoints    int64 `json:"scope_points"`

	CompletedTasks  int32 `json:"completed_tasks"`
	CompletedPoints int64 `json:"completed_points"`

	RemainingTasks  int32 `json:"remaining_tasks"`
	RemainingPoints int64 `json:"remaining_points"`

	MemberTaskIDs    []string `json:"member_task_ids,omitempty"`
	CompletedTaskIDs []string `json:"completed_task_ids,omitempty"`
}

// BurnupFacts is one derived burnup. Completeness and its reasons are
// workspace-local and OUTSIDE the facts digest, as everywhere in this package.
type BurnupFacts struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`
	Cycle      string `json:"cycle"`
	// CycleEventID pins the exact projected cycle revision whose signed dates
	// and membership rules this burnup was read under.
	CycleEventID string   `json:"cycle_event_id"`
	TimeZone     string   `json:"time_zone"`
	StartDate    string   `json:"start_date"`
	EndDate      string   `json:"end_date"`
	WindowFrom   int64    `json:"window_from"`
	WindowTo     int64    `json:"window_to"`
	Bucket       BucketV1 `json:"bucket"`

	Completeness        indexstore.Completeness `json:"completeness"`
	CompletenessReasons []string                `json:"completeness_reasons,omitempty"`

	TaskFacts []BurnupTaskFactV1 `json:"task_facts,omitempty"`
	Buckets   []BurnupBucketV1   `json:"buckets"`

	EvidenceFrontier       []string `json:"evidence_frontier,omitempty"`
	EvidenceFrontierDigest string   `json:"evidence_frontier_digest"`
	EvidenceGeneration     string   `json:"evidence_generation,omitempty"`
	FactsDigest            string   `json:"facts_digest"`
}

// burnupFactsDigest covers the question, the facts, every bucket, and the
// evidence frontier — never evidence_generation or completeness.
func burnupFactsDigest(facts BurnupFacts) (string, error) {
	payload := struct {
		Repository   string             `json:"repository"`
		Cycle        string             `json:"cycle"`
		CycleEventID string             `json:"cycle_event_id"`
		WindowFrom   int64              `json:"window_from"`
		WindowTo     int64              `json:"window_to"`
		Bucket       BucketV1           `json:"bucket"`
		Facts        []BurnupTaskFactV1 `json:"facts"`
		Buckets      []BurnupBucketV1   `json:"buckets"`
		Frontier     []string           `json:"frontier"`
	}{
		Repository: facts.Repository, Cycle: facts.Cycle, CycleEventID: facts.CycleEventID,
		WindowFrom: facts.WindowFrom, WindowTo: facts.WindowTo, Bucket: facts.Bucket,
		Facts: facts.TaskFacts, Buckets: facts.Buckets, Frontier: facts.EvidenceFrontier,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(encoded), nil
}

// VerifyBurnupFacts proves a carried burnup states the same facts this
// workspace derives, with the same three-step discipline as
// VerifyAnalyticsSeries.
func VerifyBurnupFacts(derived, submitted BurnupFacts) error {
	if submitted.EvidenceFrontierDigest != derived.EvidenceFrontierDigest {
		return fmt.Errorf("burnup pins a different evidence frontier than this workspace observes")
	}
	recomputed, err := burnupFactsDigest(submitted)
	if err != nil {
		return err
	}
	if recomputed != submitted.FactsDigest {
		return fmt.Errorf("burnup's facts digest does not describe the facts it carries")
	}
	if submitted.FactsDigest != derived.FactsDigest {
		return fmt.Errorf("burnup states facts this workspace does not derive from the same evidence")
	}
	return nil
}

// DeriveBurnup reads one cycle's burnup/burndown from retained operations at
// explicit sampled instants — each bucket's closing boundary — in one
// transaction snapshot.
//
// Candidates are the tasks whose signed membership operations ever named the
// cycle in their targets, the same discovery rule the start-scope replay uses;
// whether each one counts at a given instant is decided by re-deriving the
// task through the materializer and reading its signed cycle_id scalar at
// that instant. Incomplete coverage or unsettled evidence never silently
// shrinks a number: the burnup flips to bounded_incomplete and names every
// reason.
func DeriveBurnup(ctx context.Context, store indexstore.Store, request BurnupRequest) (BurnupFacts, error) {
	if store == nil {
		return BurnupFacts{}, fmt.Errorf("burnup evidence is unavailable")
	}
	var facts BurnupFacts
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		facts, e = deriveBurnupInTx(ctx, tx, request)
		return e
	})
	if err != nil {
		return BurnupFacts{}, err
	}
	return facts, nil
}

// deriveBurnupInTx derives one burnup from a single already-open transaction
// snapshot, so a dashboard render can answer many questions at one shared
// evidence frontier.
func deriveBurnupInTx(ctx context.Context, tx indexstore.ReadTx, request BurnupRequest) (BurnupFacts, error) {
	if request.Repository == "" || request.Cycle == "" {
		return BurnupFacts{}, fmt.Errorf("a burnup requires a repository and a cycle coordinate")
	}
	if _, _, _, _, err := protocol.ParseCycleCoordinate(request.Cycle); err != nil {
		return BurnupFacts{}, fmt.Errorf("cycle coordinate: %w", err)
	}
	if request.Bucket == "" {
		request.Bucket = BucketWindow
	}
	if !request.Bucket.Valid() {
		return BurnupFacts{}, fmt.Errorf("%q is not a v1 bucket width", request.Bucket)
	}

	facts := BurnupFacts{
		Schema: SchemaBurnupV1, Repository: request.Repository, Cycle: request.Cycle,
		Bucket: request.Bucket, Completeness: indexstore.CompletenessComplete,
	}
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
		facts.EvidenceGeneration = generation

		coverage, err := tx.Coverage(ctx, request.Repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, request.Repository)
		if err != nil {
			return err
		}
		if state, reason := indexstore.AggregateCoverage(coverage, gaps); state != indexstore.CompletenessComplete {
			facts.Completeness = indexstore.CompletenessBoundedIncomplete
			reasons = append(reasons, fmt.Sprintf("coverage:%s:%s", state, reason))
			for _, gap := range gaps {
				if gap.ClosedAt == nil {
					reasons = append(reasons, fmt.Sprintf("gap:%s:%s:%s", gap.Key.Relay, gap.ID, gap.Reason))
				}
			}
		}

		key, err := indexstore.CycleKeyForCoordinate(request.Cycle)
		if err != nil {
			return err
		}
		record, found, err := tx.Cycle(ctx, key, generation)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("cycle %s is not projected in repository %s", request.Cycle, request.Repository)
		}
		if record.Completeness != indexstore.CompletenessComplete {
			facts.Completeness = indexstore.CompletenessBoundedIncomplete
			reasons = append(reasons, "cycle-projection-unsettled:"+record.Coordinate)
		}
		facts.CycleEventID = record.EventID
		facts.TimeZone, facts.StartDate, facts.EndDate = record.Cycle.TimeZone, record.Cycle.StartDate, record.Cycle.EndDate
		if facts.WindowFrom, err = cycleBoundaryInstant(record.Cycle.TimeZone, record.Cycle.StartDate); err != nil {
			return err
		}
		if facts.WindowTo, err = cycleBoundaryInstant(record.Cycle.TimeZone, record.Cycle.EndDate); err != nil {
			return err
		}
		if facts.WindowTo <= facts.WindowFrom {
			return fmt.Errorf("cycle %s has an empty window", request.Cycle)
		}
		grid, err := bucketGrid(facts.WindowFrom, facts.WindowTo, request.Bucket)
		if err != nil {
			return err
		}
		buckets := make([]BurnupBucketV1, len(grid))
		for index, bucket := range grid {
			buckets[index] = BurnupBucketV1{From: bucket.From, To: bucket.To}
		}

		// Candidate discovery: every task a signed membership operation ever
		// pointed at this cycle.
		source := txStartScopeSource{tx: tx, generation: generation}
		operations, _, err := source.CycleMembershipOperations(ctx, request.Repository, request.Cycle)
		if err != nil {
			return err
		}
		candidates := map[string]struct{}{}
		for _, operation := range operations {
			candidates[operation.TaskID] = struct{}{}
		}
		if len(candidates) > MaxSeriesTasks {
			return fmt.Errorf("cycle %s has more than %d candidate tasks; a burnup over a prefix would not be the truth", request.Cycle, MaxSeriesTasks)
		}

		ordered := make([]string, 0, len(candidates))
		for taskID := range candidates {
			ordered = append(ordered, taskID)
		}
		sort.Strings(ordered)
		for _, taskID := range ordered {
			taskKey := indexstore.TaskKey{Repository: request.Repository, TaskID: taskID}
			timeline, taskFrontier, pending, err := replayTask(ctx, tx, taskKey, facts.WindowTo)
			if err != nil {
				return err
			}
			if pending {
				facts.Completeness = indexstore.CompletenessBoundedIncomplete
				reasons = append(reasons, "task-replay-pending:"+taskID)
			}
			if len(timeline) == 0 {
				continue
			}
			final := timeline[len(timeline)-1]
			fact := BurnupTaskFactV1{
				TaskID:        taskID,
				MemberAtEnd:   final.cycleID == request.Cycle && !final.deleted && !final.archived,
				FinalCategory: final.category, EstimatePoints: cloneEstimate(final.estimate),
				Deleted: final.deleted, Archived: final.archived,
				FrontierDigest: protocol.FrontierDigest(taskFrontier),
			}
			facts.TaskFacts = append(facts.TaskFacts, fact)
			frontier = append(frontier, taskFrontier...)

			for index := range buckets {
				entry := stateAt(timeline, buckets[index].To)
				if entry == nil || entry.cycleID != request.Cycle || entry.deleted || entry.archived {
					continue
				}
				bucket := &buckets[index]
				bucket.ScopeTasks++
				bucket.MemberTaskIDs = append(bucket.MemberTaskIDs, taskID)
				var points int64
				if entry.estimate != nil {
					bucket.ScopeEstimated++
					points = int64(*entry.estimate)
					bucket.ScopePoints += points
				}
				if entry.category == protocol.StatusCompleted {
					bucket.CompletedTasks++
					bucket.CompletedPoints += points
					bucket.CompletedTaskIDs = append(bucket.CompletedTaskIDs, taskID)
				} else {
					bucket.RemainingTasks++
					bucket.RemainingPoints += points
				}
			}
		}
		for index := range buckets {
			buckets[index].MemberTaskIDs = sortedUnique(buckets[index].MemberTaskIDs)
			buckets[index].CompletedTaskIDs = sortedUnique(buckets[index].CompletedTaskIDs)
		}
		facts.Buckets = buckets
		frontier = append(frontier, record.EventID)
		return nil
	}
	if err := run(); err != nil {
		return BurnupFacts{}, err
	}
	sort.Slice(facts.TaskFacts, func(a, b int) bool { return facts.TaskFacts[a].TaskID < facts.TaskFacts[b].TaskID })
	facts.CompletenessReasons = sortedUnique(reasons)
	facts.EvidenceFrontier = sortedUnique(frontier)
	facts.EvidenceFrontierDigest = protocol.FrontierDigest(facts.EvidenceFrontier)
	digest, err := burnupFactsDigest(facts)
	if err != nil {
		return BurnupFacts{}, err
	}
	facts.FactsDigest = digest
	return facts, nil
}
