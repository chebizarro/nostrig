// Package analytics derives measure/dimension series from retained canonical
// history, under the same §5.3.3 discipline the customer report and the cycle
// close facts follow: every number pins the evidence frontier it was read at,
// the facts digest covers the canonical facts and every aggregate derived from
// them, and a verifier recomputes before it compares. A series is a derivation
// — nothing here is stored, and any reader replaying the same events
// recomputes the same figures.
//
// # Instant semantics
//
// Every instant a series states is the SIGNED created_at of the operation that
// effected the transition, read in materializer causal order — ascending
// (created_at, event_id), with the materializer's own conflict resolution
// deciding what each prefix derives. Relay arrival order never defines an
// instant, and a retained loser never does either: the winning operation is
// the one whose application changed the derived state, and its signed
// created_at is the instant.
//
//   - The created instant is the signed created_at of the first applied
//     operation in the evaluation cut — the operation that brought the task
//     into observable existence.
//   - The started instant is the FIRST transition of the derived status
//     category into `started` within the cut.
//   - The completed instant is the LAST transition into `completed` within
//     the cut. A task that regressed (completed → reopened → completed) is
//     therefore counted once, at its last completion; cycle time is honestly
//     first-start → last-completion, and says so.
//
// The evaluation cut is the window end: only operations signed strictly
// before window_to participate, so the derivation is a pure function of the
// retained corpus and the question, never of the wall clock. In the rare
// pathological corpus where a child operation is signed earlier than a parent
// it depends on, the state change becomes derivable only when the causally
// later parent applies, and that operation's signed created_at is the
// instant — the winning op defines the instant.
package analytics

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// SchemaAnalyticsSeriesV1 names the derived series shape on CLI output. It is
// not a Nostr entity: a series is recomputed, never published.
const SchemaAnalyticsSeriesV1 = "manifest.analytics-series.v1"

// MaxSeriesTasks bounds one series. More tasks than a series can carry would
// make the answer a prefix of the truth.
const MaxSeriesTasks = 10_000

// MaxSeriesBuckets bounds the bucket grid. A window that does not fit is a
// different question, not a truncated answer.
const MaxSeriesBuckets = 1_000

// MeasureV1 is the CLOSED v1 measure vocabulary. Extending it is a new schema
// name, never a new value here.
type MeasureV1 string

const (
	// MeasureThroughput counts tasks completed in each bucket: a task counts
	// once, in the bucket of its LAST completion, and only when it is still
	// completed — not deleted, not archived — at the evaluation cut.
	MeasureThroughput MeasureV1 = "throughput"
	// MeasureCycleTime sums started→completed durations: last completion minus
	// first start, bucketed by the completion instant. Tasks that never passed
	// through `started` contribute no sample.
	MeasureCycleTime MeasureV1 = "cycle_time"
	// MeasureLeadTime sums created→completed durations: last completion minus
	// the created instant, bucketed by the completion instant.
	MeasureLeadTime MeasureV1 = "lead_time"
	// MeasureWIP counts tasks whose derived status category is `started` at
	// each bucket's closing boundary — the state derived from operations
	// signed strictly before the boundary instant.
	MeasureWIP MeasureV1 = "wip"
	// MeasureScopeChange sums estimate points added and removed by estimate
	// transitions effected inside each bucket, for tasks not deleted at the
	// cut. Setting a nil estimate adds the full value; clearing one removes
	// it; a change contributes its delta to added or removed by sign. Deleting
	// a task is not itself a scope removal in v1.
	MeasureScopeChange MeasureV1 = "scope_change"
	// MeasurePoints sums estimate points delivered per bucket: over the same
	// population throughput counts, the task's estimate as of its last
	// completion instant. A task nobody sized counts as a task and no points —
	// a different fact from a task sized at zero.
	MeasurePoints MeasureV1 = "points"
)

// Valid reports whether the measure is one of the frozen v1 values.
func (m MeasureV1) Valid() bool {
	switch m {
	case MeasureThroughput, MeasureCycleTime, MeasureLeadTime, MeasureWIP, MeasureScopeChange, MeasurePoints:
		return true
	default:
		return false
	}
}

// DimensionV1 is the CLOSED v1 dimension vocabulary. Extending it is a new
// schema name, never a new value here.
type DimensionV1 string

const (
	// DimensionTeam groups by the task's team_id at the attribution instant.
	DimensionTeam DimensionV1 = "team"
	// DimensionProject groups by each project coordinate in the task's project
	// set at the attribution instant. A task in two projects contributes to
	// both groups; totals count it once.
	DimensionProject DimensionV1 = "project"
	// DimensionCycle groups by the task's cycle_id at the attribution instant.
	DimensionCycle DimensionV1 = "cycle"
	// DimensionStateCategory groups by the derived status category at the
	// attribution instant. For completion-bucketed measures every sample lands
	// in `completed` — degenerate, but well defined.
	DimensionStateCategory DimensionV1 = "state_category"
	// DimensionAssignee groups by the task's assignee at the attribution
	// instant.
	DimensionAssignee DimensionV1 = "assignee"
	// DimensionCustomerTier groups by the tier of the customer attributed to
	// the task through an applied triage/accept decision, read at the intake's
	// admission cut — the same attribution rule the customer report uses.
	// Where several accepted intakes link one task, the earliest decision by
	// (created_at, event_id) attributes it.
	DimensionCustomerTier DimensionV1 = "customer_tier"
)

// Valid reports whether the dimension is one of the frozen v1 values.
func (d DimensionV1) Valid() bool {
	switch d {
	case DimensionTeam, DimensionProject, DimensionCycle, DimensionStateCategory, DimensionAssignee, DimensionCustomerTier:
		return true
	default:
		return false
	}
}

// BucketV1 is the closed bucket-width vocabulary. Buckets are anchored at
// window_from and step a fixed width; the last bucket is truncated at
// window_to. Anchoring at the window rather than a calendar keeps the grid a
// pure function of the question.
type BucketV1 string

const (
	// BucketWindow is one bucket spanning the whole window.
	BucketWindow BucketV1 = "window"
	// BucketDay is 86400-second buckets anchored at window_from.
	BucketDay BucketV1 = "day"
	// BucketWeek is 604800-second buckets anchored at window_from.
	BucketWeek BucketV1 = "week"
)

// Width returns the bucket width in seconds, or 0 for the whole window.
func (b BucketV1) Width() int64 {
	switch b {
	case BucketDay:
		return 86_400
	case BucketWeek:
		return 604_800
	default:
		return 0
	}
}

// Valid reports whether the bucket width is one of the frozen values.
func (b BucketV1) Valid() bool {
	switch b {
	case BucketWindow, BucketDay, BucketWeek:
		return true
	default:
		return false
	}
}

// TaskFactV1 is one task's complete transition standing at the evaluation
// cut. Every instant is the signed created_at of the effecting operation and
// every instant carries the event ID that effected it, so the fact is
// reproducible rather than asserted.
type TaskFactV1 struct {
	TaskID string `json:"task_id"`

	CreatedAt      int64  `json:"created_at"`
	CreatedEventID string `json:"created_event_id"`

	FirstStartedAt      int64  `json:"first_started_at,omitempty"`
	FirstStartedEventID string `json:"first_started_event_id,omitempty"`

	LastCompletedAt      int64  `json:"last_completed_at,omitempty"`
	LastCompletedEventID string `json:"last_completed_event_id,omitempty"`
	// Completions counts every transition into the completed category inside
	// the cut, so a regressed task is visibly a regressed task even though
	// throughput counts it once.
	Completions int32 `json:"completions,omitempty"`

	// FinalCategory, Deleted, and Archived describe the task at the cut.
	FinalCategory protocol.StatusCategory `json:"final_category,omitempty"`
	Deleted       bool                    `json:"deleted,omitempty"`
	Archived      bool                    `json:"archived,omitempty"`

	// EstimatePoints is the estimate at the cut; EstimateAtCompletion is the
	// estimate as of the last completion instant, which is what the points
	// measure sums.
	EstimatePoints       *int32 `json:"estimate_points,omitempty"`
	EstimateAtCompletion *int32 `json:"estimate_at_completion,omitempty"`

	// FrontierDigest pins the causal position this task's history was read at.
	FrontierDigest string `json:"frontier_digest"`
}

// BucketAggregateV1 is one fixed-shape tally. Every measure fills only the
// fields it defines and leaves the rest zero; the shape is closed so honest
// derivers cannot disagree about what a bucket carries.
type BucketAggregateV1 struct {
	// Tasks: throughput and points count completed tasks; wip counts started
	// tasks at the boundary; scope_change counts distinct contributing tasks;
	// cycle_time and lead_time leave it zero.
	Tasks int32 `json:"tasks"`
	// EstimatedTasks counts how many of those carried an estimate.
	EstimatedTasks int32 `json:"estimated_tasks"`
	// Points: points sums estimate at completion, wip sums estimate at the
	// boundary.
	Points int64 `json:"points"`
	// Samples and SumSeconds carry cycle_time / lead_time durations.
	Samples    int32 `json:"samples"`
	SumSeconds int64 `json:"sum_seconds"`
	// PointsAdded and PointsRemoved carry scope_change deltas.
	PointsAdded   int64 `json:"points_added"`
	PointsRemoved int64 `json:"points_removed"`
}

func (a *BucketAggregateV1) merge(other BucketAggregateV1) {
	a.Tasks += other.Tasks
	a.EstimatedTasks += other.EstimatedTasks
	a.Points += other.Points
	a.Samples += other.Samples
	a.SumSeconds += other.SumSeconds
	a.PointsAdded += other.PointsAdded
	a.PointsRemoved += other.PointsRemoved
}

// BucketFactV1 is one bucket of one group: the bounded task IDs it counts and
// the tally over them.
type BucketFactV1 struct {
	From      int64             `json:"from"`
	To        int64             `json:"to"`
	TaskIDs   []string          `json:"task_ids,omitempty"`
	Aggregate BucketAggregateV1 `json:"aggregate"`
}

// GroupSeriesV1 is one dimension value's full bucket series and its window
// total.
type GroupSeriesV1 struct {
	Value     string            `json:"value"`
	Buckets   []BucketFactV1    `json:"buckets"`
	Aggregate BucketAggregateV1 `json:"aggregate"`
}

// SeriesFacts is one derived series.
//
// Completeness and its reasons are workspace-local operational statements —
// this relay set, these gaps, this projection's settledness — and are
// therefore OUTSIDE the facts digest, exactly as evidence_generation is: two
// honest derivers holding the same signed corpus must reach the same digest
// even when their relay coverage states differ. What must agree is content:
// the question, the facts, the buckets, and the evidence frontier.
type SeriesFacts struct {
	Schema     string      `json:"schema"`
	Repository string      `json:"repository"`
	Measure    MeasureV1   `json:"measure"`
	Dimension  DimensionV1 `json:"dimension"`
	WindowFrom int64       `json:"window_from"`
	WindowTo   int64       `json:"window_to"`
	Bucket     BucketV1    `json:"bucket"`

	// Completeness is "complete" or "bounded_incomplete", never silently
	// partial: an unproven relay or an unsettled task names itself here.
	Completeness        indexstore.Completeness `json:"completeness"`
	CompletenessReasons []string                `json:"completeness_reasons,omitempty"`

	TaskFacts []TaskFactV1    `json:"task_facts,omitempty"`
	Groups    []GroupSeriesV1 `json:"groups,omitempty"`
	// Totals is the same series over every sample, including those whose
	// dimension value is empty — a sample nobody attributed appears here and
	// in no group, the same rule the customer report applies.
	Totals GroupSeriesV1 `json:"totals"`

	EvidenceFrontier       []string `json:"evidence_frontier,omitempty"`
	EvidenceFrontierDigest string   `json:"evidence_frontier_digest"`
	// EvidenceGeneration is carried because knowing which local projection
	// produced a reading is useful; it is excluded from the digest because a
	// generation identifier is workspace-local and no two workspaces ever
	// share one (the jfn rule).
	EvidenceGeneration string `json:"evidence_generation,omitempty"`
	FactsDigest        string `json:"facts_digest"`
}

// factsDigest covers the question, the canonical facts, every bucket and
// aggregate, and the evidence frontier — and nothing workspace-local.
// evidence_generation, completeness, and the digest itself are outside; see
// SeriesFacts.
func factsDigest(series SeriesFacts) (string, error) {
	payload := struct {
		Repository string          `json:"repository"`
		Measure    MeasureV1       `json:"measure"`
		Dimension  DimensionV1     `json:"dimension"`
		WindowFrom int64           `json:"window_from"`
		WindowTo   int64           `json:"window_to"`
		Bucket     BucketV1        `json:"bucket"`
		Facts      []TaskFactV1    `json:"facts"`
		Groups     []GroupSeriesV1 `json:"groups"`
		Totals     GroupSeriesV1   `json:"totals"`
		Frontier   []string        `json:"frontier"`
	}{
		Repository: series.Repository, Measure: series.Measure, Dimension: series.Dimension,
		WindowFrom: series.WindowFrom, WindowTo: series.WindowTo, Bucket: series.Bucket,
		Facts: series.TaskFacts, Groups: series.Groups, Totals: series.Totals,
		Frontier: series.EvidenceFrontier,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(encoded), nil
}

// VerifyAnalyticsSeries proves a carried series states the same facts this
// workspace derives from its own evidence, mirroring VerifyCustomerReportFacts.
//
// The submitted digest is recomputed over the submitted facts before it is
// compared: comparing digests alone would accept inflated aggregates or
// stripped facts travelling under an honest digest copied from elsewhere. The
// digest covers every bucket and aggregate, so an edited tally is caught
// either way.
func VerifyAnalyticsSeries(derived, submitted SeriesFacts) error {
	if submitted.EvidenceFrontierDigest != derived.EvidenceFrontierDigest {
		return fmt.Errorf("analytics series pins a different evidence frontier than this workspace observes")
	}
	recomputed, err := factsDigest(submitted)
	if err != nil {
		return err
	}
	if recomputed != submitted.FactsDigest {
		return fmt.Errorf("analytics series' facts digest does not describe the facts it carries")
	}
	if submitted.FactsDigest != derived.FactsDigest {
		return fmt.Errorf("analytics series states facts this workspace does not derive from the same evidence")
	}
	return nil
}

// sample is one attributed contribution: which bucket, which dimension
// values, and what it adds to the tally.
type sample struct {
	taskID    string
	bucket    int
	values    []string
	aggregate BucketAggregateV1
}

// bucketGrid returns every bucket boundary pair covering the window.
func bucketGrid(windowFrom, windowTo int64, bucket BucketV1) ([]BucketFactV1, error) {
	width := bucket.Width()
	if width == 0 {
		return []BucketFactV1{{From: windowFrom, To: windowTo}}, nil
	}
	span := windowTo - windowFrom
	count := span / width
	if span%width != 0 {
		count++
	}
	if count > MaxSeriesBuckets {
		return nil, fmt.Errorf("window spans %d %s buckets, more than the %d one series can carry", count, bucket, MaxSeriesBuckets)
	}
	grid := make([]BucketFactV1, 0, count)
	for from := windowFrom; from < windowTo; from += width {
		to := from + width
		if to > windowTo {
			to = windowTo
		}
		grid = append(grid, BucketFactV1{From: from, To: to})
	}
	return grid, nil
}

// bucketIndex returns which bucket an instant falls in, or -1 outside the
// window.
func bucketIndex(windowFrom, windowTo int64, bucket BucketV1, at int64) int {
	if at < windowFrom || at >= windowTo {
		return -1
	}
	width := bucket.Width()
	if width == 0 {
		return 0
	}
	return int((at - windowFrom) / width)
}

// buildSeries assembles groups, totals, frontier, and digest from attributed
// samples.
func buildSeries(repository string, measure MeasureV1, dimension DimensionV1,
	windowFrom, windowTo int64, bucket BucketV1,
	completeness indexstore.Completeness, reasons []string,
	facts []TaskFactV1, samples []sample, frontier []string, generation string) (SeriesFacts, error) {
	grid, err := bucketGrid(windowFrom, windowTo, bucket)
	if err != nil {
		return SeriesFacts{}, err
	}
	sort.Slice(facts, func(a, b int) bool { return facts[a].TaskID < facts[b].TaskID })
	series := SeriesFacts{
		Schema: SchemaAnalyticsSeriesV1, Repository: repository,
		Measure: measure, Dimension: dimension,
		WindowFrom: windowFrom, WindowTo: windowTo, Bucket: bucket,
		Completeness: completeness, CompletenessReasons: sortedUnique(reasons),
		TaskFacts: facts, EvidenceGeneration: generation,
	}

	newGroup := func(value string) *GroupSeriesV1 {
		group := &GroupSeriesV1{Value: value, Buckets: make([]BucketFactV1, len(grid))}
		copy(group.Buckets, grid)
		return group
	}
	totals := newGroup("")
	byValue := map[string]*GroupSeriesV1{}
	apply := func(group *GroupSeriesV1, s sample) {
		fact := &group.Buckets[s.bucket]
		fact.TaskIDs = append(fact.TaskIDs, s.taskID)
		fact.Aggregate.merge(s.aggregate)
		group.Aggregate.merge(s.aggregate)
	}
	for _, s := range samples {
		if s.bucket < 0 || s.bucket >= len(grid) {
			continue
		}
		// Totals count each sample once even when several dimension values
		// claim it; a sample with no non-empty value lands only here.
		apply(totals, s)
		for _, value := range sortedUnique(s.values) {
			if value == "" {
				continue
			}
			if byValue[value] == nil {
				byValue[value] = newGroup(value)
			}
			apply(byValue[value], s)
		}
	}
	finish := func(group *GroupSeriesV1) {
		for index := range group.Buckets {
			group.Buckets[index].TaskIDs = sortedUnique(group.Buckets[index].TaskIDs)
		}
	}
	finish(totals)
	series.Totals = *totals
	for _, group := range byValue {
		finish(group)
		series.Groups = append(series.Groups, *group)
	}
	sort.Slice(series.Groups, func(a, b int) bool { return series.Groups[a].Value < series.Groups[b].Value })

	series.EvidenceFrontier = sortedUnique(frontier)
	series.EvidenceFrontierDigest = protocol.FrontierDigest(series.EvidenceFrontier)
	digest, err := factsDigest(series)
	if err != nil {
		return SeriesFacts{}, err
	}
	series.FactsDigest = digest
	return series, nil
}

func sortedUnique(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := append([]string(nil), values...)
	sort.Strings(out)
	deduped := out[:0]
	for index, value := range out {
		if index > 0 && out[index-1] == value {
			continue
		}
		deduped = append(deduped, value)
	}
	return append([]string(nil), deduped...)
}
