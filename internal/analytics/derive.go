package analytics

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Request is one series question: a measure, a dimension, a window of signed
// instants, and a bucket width. The window end is the evaluation cut — only
// operations signed strictly before it participate, so the derivation is a
// pure function of the retained corpus and the question, never of the wall
// clock.
type Request struct {
	Repository string
	Measure    MeasureV1
	Dimension  DimensionV1
	WindowFrom int64
	WindowTo   int64
	Bucket     BucketV1
}

// replayConfig names the fold this derivation runs. Fold semantics are the
// materializer's, identical in every workspace; the version string is
// descriptive only and never enters any digest.
var replayConfig = materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "analytics-series-v1"}

// timelineEntry is the derived task state immediately after one applied
// operation in causal order. Its instant is the SIGNED created_at of that
// operation — the operation that effected whatever changed.
type timelineEntry struct {
	at       int64
	eventID  string
	category protocol.StatusCategory
	deleted  bool
	archived bool
	estimate *int32
	team     string
	cycleID  string
	assignee string
	projects []string
}

// tierAttribution is one task's customer-tier attribution and the evidence
// event IDs that prove it.
type tierAttribution struct {
	tier      string
	decidedAt int64
	decision  string
	evidence  []string
}

// Derive reads one complete series from the local index at its current
// evidence frontier.
//
// Everything is read in one transaction: the per-relay coverage, every task's
// retained operation history, and — for the customer-tier dimension — the
// intake and customer revision history that decides attribution. Incomplete
// coverage or unsettled evidence never silently shrinks a number: the series
// flips to bounded_incomplete and names every reason.
func Derive(ctx context.Context, store indexstore.Store, request Request) (SeriesFacts, error) {
	if store == nil {
		return SeriesFacts{}, fmt.Errorf("analytics evidence is unavailable")
	}
	var series SeriesFacts
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		series, e = deriveSeriesInTx(ctx, tx, request)
		return e
	})
	if err != nil {
		return SeriesFacts{}, err
	}
	return series, nil
}

// deriveSeriesInTx derives one series from a single already-open transaction
// snapshot, so a dashboard render can answer many questions at one shared
// evidence frontier.
func deriveSeriesInTx(ctx context.Context, tx indexstore.ReadTx, request Request) (SeriesFacts, error) {
	if request.Repository == "" || request.WindowFrom <= 0 || request.WindowTo <= request.WindowFrom {
		return SeriesFacts{}, fmt.Errorf("an analytics series requires a repository and a from..to window")
	}
	if !request.Measure.Valid() {
		return SeriesFacts{}, fmt.Errorf("%q is not a v1 analytics measure; the vocabulary is closed and an extension is a new schema name", request.Measure)
	}
	if !request.Dimension.Valid() {
		return SeriesFacts{}, fmt.Errorf("%q is not a v1 analytics dimension; the vocabulary is closed and an extension is a new schema name", request.Dimension)
	}
	if request.Bucket == "" {
		request.Bucket = BucketWindow
	}
	if !request.Bucket.Valid() {
		return SeriesFacts{}, fmt.Errorf("%q is not a v1 bucket width", request.Bucket)
	}
	grid, err := bucketGrid(request.WindowFrom, request.WindowTo, request.Bucket)
	if err != nil {
		return SeriesFacts{}, err
	}

	var generation string
	var reasons []string
	completeness := indexstore.CompletenessComplete
	var facts []TaskFactV1
	var samples []sample
	var frontier []string

	run := func() error {
		var ok bool
		var err error
		generation, ok, err = tx.ActiveGeneration(ctx, request.Repository)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("repository %s has no active generation", request.Repository)
		}

		// Per-relay coverage first: a series over unproven relays is a series
		// with a named hole, not a smaller series.
		coverage, err := tx.Coverage(ctx, request.Repository)
		if err != nil {
			return err
		}
		gaps, err := tx.OpenGaps(ctx, request.Repository)
		if err != nil {
			return err
		}
		if state, reason := indexstore.AggregateCoverage(coverage, gaps); state != indexstore.CompletenessComplete {
			completeness = indexstore.CompletenessBoundedIncomplete
			reasons = append(reasons, fmt.Sprintf("coverage:%s:%s", state, reason))
			for _, gap := range gaps {
				if gap.ClosedAt == nil {
					reasons = append(reasons, fmt.Sprintf("gap:%s:%s:%s", gap.Key.Relay, gap.ID, gap.Reason))
				}
			}
		}

		tasks, err := listAllTasks(ctx, tx, generation, request.Repository)
		if err != nil {
			return err
		}

		tiers := map[string]tierAttribution{}
		if request.Dimension == DimensionCustomerTier {
			tiers, err = deriveTierAttributions(ctx, tx, generation, request)
			if err != nil {
				return err
			}
		}

		for _, record := range tasks {
			if record.MaterializerCompleteness != indexstore.CompletenessComplete {
				completeness = indexstore.CompletenessBoundedIncomplete
				reasons = append(reasons, "task-evidence-unsettled:"+record.Key.TaskID)
			}
			timeline, taskFrontier, pending, err := replayTask(ctx, tx, record.Key, request.WindowTo)
			if err != nil {
				return err
			}
			if pending {
				completeness = indexstore.CompletenessBoundedIncomplete
				reasons = append(reasons, "task-replay-pending:"+record.Key.TaskID)
			}
			if len(timeline) == 0 {
				// The task has no applied operation inside the cut: it did not
				// exist at the evaluation instant and states no facts.
				continue
			}
			fact := factFromTimeline(record.Key.TaskID, timeline, taskFrontier)
			facts = append(facts, fact)
			frontier = append(frontier, taskFrontier...)

			attribution := tiers[record.Key.TaskID]
			if request.Dimension == DimensionCustomerTier && attribution.tier != "" {
				frontier = append(frontier, attribution.evidence...)
			}
			samples = append(samples, measureSamples(request, grid, fact, timeline, attribution)...)
		}
		return nil
	}
	if err := run(); err != nil {
		return SeriesFacts{}, err
	}
	return buildSeries(request.Repository, request.Measure, request.Dimension,
		request.WindowFrom, request.WindowTo, request.Bucket,
		completeness, reasons, facts, samples, frontier, generation)
}

// listAllTasks pages the full projected task set, including soft-deleted
// tasks — a deleted task is evidence, not absence. More tasks than a series
// can carry is a refusal: a series over a prefix would not be the truth.
func listAllTasks(ctx context.Context, tx indexstore.ReadTx, generation, repository string) ([]indexstore.TaskRecord, error) {
	const pageSize = 500
	var out []indexstore.TaskRecord
	cursor := ""
	for {
		page, err := tx.QueryTasks(ctx, generation, indexstore.TaskQuery{
			Repository: repository, IncludeDeleted: true,
			Sort: indexstore.TaskSortCreatedAt, Direction: indexstore.SortAscending,
			Limit: pageSize, Cursor: cursor,
		})
		if err != nil {
			return nil, err
		}
		out = append(out, page.Tasks...)
		if len(out) > MaxSeriesTasks {
			return nil, fmt.Errorf("repository holds more than %d tasks; a series over a prefix would not be the truth", MaxSeriesTasks)
		}
		if page.NextCursor == "" {
			return out, nil
		}
		cursor = page.NextCursor
	}
}

// replayTask folds one task's retained authorized operations through the
// materializer in causal order, up to but excluding the evaluation cut, and
// returns the derived state after every applied operation.
func replayTask(ctx context.Context, tx indexstore.ReadTx, key indexstore.TaskKey, windowTo int64) ([]timelineEntry, []string, bool, error) {
	inputs, err := tx.ListReplayInputs(ctx, indexstore.ReplayQuery{Repository: key.Repository, Task: &key})
	if err != nil {
		return nil, nil, false, err
	}
	// The store already orders by (created_at, event_id); sorting again keeps
	// the causal order a property of this derivation rather than of a backend.
	sort.SliceStable(inputs, func(a, b int) bool {
		if inputs[a].Event.CreatedAt != inputs[b].Event.CreatedAt {
			return inputs[a].Event.CreatedAt < inputs[b].Event.CreatedAt
		}
		return inputs[a].Event.EventID < inputs[b].Event.EventID
	})
	engine, err := materializer.NewTask(materializer.TaskCoordinate{Repository: key.Repository, TaskID: key.TaskID}, replayConfig)
	if err != nil {
		return nil, nil, false, err
	}
	var timeline []timelineEntry
	for _, input := range inputs {
		if input.Event.Kind != protocol.KindOperation || input.Event.TaskID != key.TaskID {
			continue
		}
		if input.Event.CreatedAt >= windowTo {
			// The evaluation cut: an operation signed at or after the window
			// end is outside this question.
			continue
		}
		if input.Authorization.Resolution != indexstore.AuthorizationAllowed ||
			input.Authorization.Decision.Outcome != materializer.AuthorizationAllow {
			continue
		}
		var event gonostr.Event
		if err := json.Unmarshal(input.Event.Raw, &event); err != nil {
			return nil, nil, false, fmt.Errorf("%w: decode task event %s: %v", indexstore.ErrCorruptCanonicalJSON, input.Event.EventID, err)
		}
		result := engine.Apply(&event, input.Authorization.Decision)
		if result.Status != materializer.StatusApplied {
			// Pending or rejected operations change nothing yet. If a later
			// event releases a pending one, that later event's Apply carries
			// the cascade, and its signed created_at is the instant — the
			// winning op defines the instant.
			continue
		}
		state, err := engine.State()
		if err != nil {
			return nil, nil, false, fmt.Errorf("derive task %s state after %s: %v", key.TaskID, input.Event.EventID, err)
		}
		timeline = append(timeline, timelineEntry{
			at: input.Event.CreatedAt, eventID: input.Event.EventID,
			category: state.StatusCategory,
			deleted:  state.DeletedAt != nil, archived: state.ArchivedAt != nil,
			estimate: cloneEstimate(state.EstimatePoints),
			team:     state.TeamID, cycleID: state.CycleID, assignee: state.Assignee,
			projects: append([]string(nil), state.ProjectIDs...),
		})
	}
	if len(timeline) == 0 {
		return nil, nil, false, nil
	}
	pending := len(engine.Pending()) > 0
	return timeline, sortedUnique(engine.Frontier()), pending, nil
}

// factFromTimeline states one task's transition standing at the cut. Every
// instant is the signed created_at of the operation that effected it.
func factFromTimeline(taskID string, timeline []timelineEntry, taskFrontier []string) TaskFactV1 {
	created := timeline[0]
	final := timeline[len(timeline)-1]
	fact := TaskFactV1{
		TaskID:    taskID,
		CreatedAt: created.at, CreatedEventID: created.eventID,
		FinalCategory: final.category, Deleted: final.deleted, Archived: final.archived,
		EstimatePoints: cloneEstimate(final.estimate),
		FrontierDigest: protocol.FrontierDigest(taskFrontier),
	}
	previous := protocol.StatusCategory("")
	for _, entry := range timeline {
		if entry.category == protocol.StatusStarted && previous != protocol.StatusStarted && fact.FirstStartedAt == 0 {
			fact.FirstStartedAt, fact.FirstStartedEventID = entry.at, entry.eventID
		}
		if entry.category == protocol.StatusCompleted && previous != protocol.StatusCompleted {
			fact.Completions++
			fact.LastCompletedAt, fact.LastCompletedEventID = entry.at, entry.eventID
			fact.EstimateAtCompletion = cloneEstimate(entry.estimate)
		}
		previous = entry.category
	}
	return fact
}

// entryByEvent returns the timeline entry one exact operation effected.
func entryByEvent(timeline []timelineEntry, eventID string) *timelineEntry {
	if eventID == "" {
		return nil
	}
	for index := range timeline {
		if timeline[index].eventID == eventID {
			return &timeline[index]
		}
	}
	return nil
}

// stateAt returns the last timeline entry effected strictly before an
// instant, or nil when the task did not yet exist.
func stateAt(timeline []timelineEntry, at int64) *timelineEntry {
	var current *timelineEntry
	for index := range timeline {
		if timeline[index].at >= at {
			break
		}
		current = &timeline[index]
	}
	return current
}

// completedAtCut reports whether the task counts as delivered work at the
// evaluation cut: completed, not deleted, not archived — a deleted task is
// not work anyone can point at afterwards, exactly as the cycle close facts
// state it.
func completedAtCut(fact TaskFactV1) bool {
	return fact.FinalCategory == protocol.StatusCompleted && !fact.Deleted && !fact.Archived &&
		fact.LastCompletedAt > 0
}

// measureSamples attributes one task's contributions to the requested
// measure. The dimension value is read from the derived state at the
// attribution instant: the last completion for completion-bucketed measures,
// the bucket boundary for WIP, and the change instant for scope changes.
func measureSamples(request Request, grid []BucketFactV1, fact TaskFactV1,
	timeline []timelineEntry, tier tierAttribution) []sample {
	var out []sample
	completionEntry := entryByEvent(timeline, fact.LastCompletedEventID)
	switch request.Measure {
	case MeasureThroughput:
		if !completedAtCut(fact) {
			return nil
		}
		aggregate := BucketAggregateV1{Tasks: 1}
		if fact.EstimateAtCompletion != nil {
			aggregate.EstimatedTasks = 1
		}
		out = appendInstantSample(out, request, fact.TaskID, fact.LastCompletedAt, completionEntry, tier, aggregate)
	case MeasurePoints:
		if !completedAtCut(fact) {
			return nil
		}
		aggregate := BucketAggregateV1{Tasks: 1}
		if fact.EstimateAtCompletion != nil {
			aggregate.EstimatedTasks = 1
			aggregate.Points = int64(*fact.EstimateAtCompletion)
		}
		out = appendInstantSample(out, request, fact.TaskID, fact.LastCompletedAt, completionEntry, tier, aggregate)
	case MeasureCycleTime:
		if !completedAtCut(fact) || fact.FirstStartedAt == 0 || fact.LastCompletedAt < fact.FirstStartedAt {
			return nil
		}
		aggregate := BucketAggregateV1{Samples: 1, SumSeconds: fact.LastCompletedAt - fact.FirstStartedAt}
		out = appendInstantSample(out, request, fact.TaskID, fact.LastCompletedAt, completionEntry, tier, aggregate)
	case MeasureLeadTime:
		if !completedAtCut(fact) || fact.LastCompletedAt < fact.CreatedAt {
			return nil
		}
		aggregate := BucketAggregateV1{Samples: 1, SumSeconds: fact.LastCompletedAt - fact.CreatedAt}
		out = appendInstantSample(out, request, fact.TaskID, fact.LastCompletedAt, completionEntry, tier, aggregate)
	case MeasureWIP:
		for index, bucket := range grid {
			entry := stateAt(timeline, bucket.To)
			if entry == nil || entry.category != protocol.StatusStarted || entry.deleted || entry.archived {
				continue
			}
			aggregate := BucketAggregateV1{Tasks: 1}
			if entry.estimate != nil {
				aggregate.EstimatedTasks = 1
				aggregate.Points = int64(*entry.estimate)
			}
			out = append(out, sample{
				taskID: fact.TaskID, bucket: index,
				values:    dimensionValues(request.Dimension, entry, tier),
				aggregate: aggregate,
			})
		}
	case MeasureScopeChange:
		if fact.Deleted {
			return nil
		}
		// Coalesce per bucket: one sample per (task, bucket), attributed at
		// the task's last estimate change inside that bucket.
		perBucket := map[int]*sample{}
		var previous *int32
		for index := range timeline {
			entry := &timeline[index]
			added, removed := estimateDelta(previous, entry.estimate)
			previous = entry.estimate
			if added == 0 && removed == 0 {
				continue
			}
			bucket := bucketIndex(request.WindowFrom, request.WindowTo, request.Bucket, entry.at)
			if bucket < 0 {
				continue
			}
			if perBucket[bucket] == nil {
				perBucket[bucket] = &sample{taskID: fact.TaskID, bucket: bucket, aggregate: BucketAggregateV1{Tasks: 1}}
			}
			s := perBucket[bucket]
			s.aggregate.PointsAdded += added
			s.aggregate.PointsRemoved += removed
			s.values = dimensionValues(request.Dimension, entry, tier)
		}
		buckets := make([]int, 0, len(perBucket))
		for bucket := range perBucket {
			buckets = append(buckets, bucket)
		}
		sort.Ints(buckets)
		for _, bucket := range buckets {
			out = append(out, *perBucket[bucket])
		}
	}
	return out
}

// appendInstantSample attributes one completion-bucketed sample, dropping it
// silently only when the instant falls outside the window — that is the
// window doing its job, not a hole.
func appendInstantSample(out []sample, request Request, taskID string, at int64,
	entry *timelineEntry, tier tierAttribution, aggregate BucketAggregateV1) []sample {
	bucket := bucketIndex(request.WindowFrom, request.WindowTo, request.Bucket, at)
	if bucket < 0 {
		return out
	}
	return append(out, sample{
		taskID: taskID, bucket: bucket,
		values:    dimensionValues(request.Dimension, entry, tier),
		aggregate: aggregate,
	})
}

// estimateDelta splits one estimate transition into points added and removed.
func estimateDelta(before, after *int32) (added, removed int64) {
	var from, to int64
	if before != nil {
		from = int64(*before)
	}
	if after != nil {
		to = int64(*after)
	}
	switch {
	case to > from:
		return to - from, 0
	case from > to:
		return 0, from - to
	default:
		return 0, 0
	}
}

// dimensionValues reads the requested dimension from the derived state at the
// attribution instant. An empty value is a sample nobody attributed: it
// appears in totals and in no group.
func dimensionValues(dimension DimensionV1, entry *timelineEntry, tier tierAttribution) []string {
	if entry == nil {
		return nil
	}
	switch dimension {
	case DimensionTeam:
		return []string{entry.team}
	case DimensionProject:
		return append([]string(nil), entry.projects...)
	case DimensionCycle:
		return []string{entry.cycleID}
	case DimensionStateCategory:
		return []string{string(entry.category)}
	case DimensionAssignee:
		return []string{entry.assignee}
	case DimensionCustomerTier:
		return []string{tier.tier}
	default:
		return nil
	}
}

// deriveTierAttributions maps tasks to customer tiers through applied
// triage/accept decisions, with the customer report's attribution rule: the
// current projection decides WHICH customer owns the intake (the first
// unarchived link by coordinate order), the retained revision history decides
// WHAT tier it had at the admission cut. Where several accepted intakes link
// one task, the earliest decision by (created_at, event_id) attributes it.
func deriveTierAttributions(ctx context.Context, tx indexstore.ReadTx, generation string, request Request) (map[string]tierAttribution, error) {
	records, err := tx.ListIntakeTriage(ctx, generation, indexstore.IntakeRequestQuery{
		Repository: request.Repository, Disposition: indexstore.IntakeDispositionFilterAll, Limit: MaxSeriesTasks + 1,
	})
	if err != nil {
		return nil, err
	}
	if len(records) > MaxSeriesTasks {
		return nil, fmt.Errorf("repository holds more than %d intake requests; tier attribution over a prefix would not be the truth", MaxSeriesTasks)
	}
	out := map[string]tierAttribution{}
	customerRevisions := map[string][]indexstore.CustomerRecord{}
	for _, record := range records {
		if !record.HasRequest {
			continue
		}
		applied := make(map[string]struct{}, len(record.AppliedEventIDs))
		for _, id := range record.AppliedEventIDs {
			applied[id] = struct{}{}
		}
		decisions, err := tx.ListIntakeDecisions(ctx, generation, indexstore.IntakeDecisionQuery{
			Repository: request.Repository, Intake: record.Coordinate,
		})
		if err != nil {
			return nil, err
		}
		for _, decision := range decisions {
			if decision.Op != protocol.OpTriageAccept || decision.Decision.LinkedTask == "" {
				continue
			}
			if _, ok := applied[decision.EventID]; !ok {
				continue
			}
			if decision.CreatedAt >= request.WindowTo {
				// The evaluation cut applies to attribution evidence too.
				continue
			}
			taskID := decision.Decision.LinkedTask
			if key, found, err := tx.ResolveTaskIdentifier(ctx, generation, request.Repository, taskID); err != nil {
				return nil, err
			} else if found {
				taskID = key.TaskID
			}
			if existing, ok := out[taskID]; ok {
				if existing.decidedAt < decision.CreatedAt ||
					(existing.decidedAt == decision.CreatedAt && existing.decision <= decision.EventID) {
					continue
				}
			}
			attribution, err := attributeIntakeTier(ctx, tx, generation, request.Repository, record, customerRevisions)
			if err != nil {
				return nil, err
			}
			if attribution.tier == "" {
				continue
			}
			attribution.decidedAt, attribution.decision = decision.CreatedAt, decision.EventID
			attribution.evidence = append(attribution.evidence, decision.EventID, record.CurrentEventID)
			out[taskID] = attribution
		}
	}
	return out, nil
}

// attributeIntakeTier resolves one intake's customer tier at its admission cut.
func attributeIntakeTier(ctx context.Context, tx indexstore.ReadTx, generation, repository string,
	record indexstore.IntakeTriageRecord, cache map[string][]indexstore.CustomerRecord) (tierAttribution, error) {
	linked, err := tx.ListCustomers(ctx, generation, indexstore.CustomerQuery{
		Repository: repository, RequestKind: protocol.CustomerRequestIntake, RequestRef: record.Coordinate,
	})
	if err != nil {
		return tierAttribution{}, err
	}
	sort.Slice(linked, func(a, b int) bool { return linked[a].Coordinate < linked[b].Coordinate })
	for index := range linked {
		if linked[index].Customer.Archived() {
			continue
		}
		coordinate := linked[index].Coordinate
		if cache[coordinate] == nil {
			revisions, err := tx.ListCustomerRevisions(ctx, generation, indexstore.CustomerQuery{
				Repository: repository, Coordinate: coordinate,
			})
			if err != nil {
				return tierAttribution{}, err
			}
			cache[coordinate] = revisions
		}
		cut := customerRevisionAt(cache[coordinate], record.SubmittedAt)
		if cut == nil {
			return tierAttribution{}, nil
		}
		return tierAttribution{tier: cut.Customer.Tier, evidence: []string{cut.EventID}}, nil
	}
	return tierAttribution{}, nil
}

// customerRevisionAt returns the customer revision at the admission cut: the
// latest retained revision signed at or before the submission instant, by the
// same (created_at, event_id) order every replaceable winner uses — or the
// root revision when the whole customer was created later.
func customerRevisionAt(revisions []indexstore.CustomerRecord, at int64) *indexstore.CustomerRecord {
	if len(revisions) == 0 {
		return nil
	}
	ordered := append([]indexstore.CustomerRecord(nil), revisions...)
	sort.Slice(ordered, func(a, b int) bool {
		if ordered[a].CreatedAt != ordered[b].CreatedAt {
			return ordered[a].CreatedAt < ordered[b].CreatedAt
		}
		return ordered[a].EventID < ordered[b].EventID
	})
	cut := ordered[0]
	for _, revision := range ordered {
		if revision.CreatedAt > at {
			break
		}
		cut = revision
	}
	return &cut
}

func cloneEstimate(in *int32) *int32 {
	if in == nil {
		return nil
	}
	value := *in
	return &value
}

func parseInstant(value string) (int64, error) {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return seconds, nil
	}
	if at, err := time.Parse(time.RFC3339, value); err == nil {
		return at.Unix(), nil
	}
	return 0, fmt.Errorf("%q is neither unix seconds nor RFC3339", value)
}

// ParseWindow parses "<from>..<to>" where each bound is a unix-seconds
// integer or an RFC3339 instant.
func ParseWindow(window string) (int64, int64, error) {
	parts := strings.SplitN(strings.TrimSpace(window), "..", 2)
	if len(parts) != 2 {
		return 0, 0, fmt.Errorf("window must be <from>..<to>")
	}
	from, err := parseInstant(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("window from: %w", err)
	}
	to, err := parseInstant(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("window to: %w", err)
	}
	if to <= from {
		return 0, 0, fmt.Errorf("window end must be after its start")
	}
	return from, to, nil
}
