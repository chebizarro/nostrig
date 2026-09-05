package analytics

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// SchemaProjectTrendV1 names the derived project/initiative trend on CLI
// output. One schema serves both variants — the root's projected variant is
// carried in the trend and an initiative differs from a project only in what
// the roadmap graph nests beneath it, never in the shape of a sample.
//
// Rollout notes — NO FORECASTING IN V1. Every number in this trend is a
// derivation from retained signed history at explicit sampled instants.
// Projection forward — burn-down forecasts, completion-date estimates, linear
// extrapolation of any kind — is an EXTENSION: it rests on stated assumptions
// (velocity stationarity, scope freeze, working calendars) that signed history
// cannot supply, so it must arrive under a new schema name that states those
// assumptions explicitly. Do not smuggle a naive trend line into charts or
// CLI output on top of this schema; a reader must never mistake an assumption
// for a fact.
const SchemaProjectTrendV1 = "manifest.analytics-project-trend.v1"

// MaxTrendHealthPoints bounds the health history one trend carries.
const MaxTrendHealthPoints = 10_000

// ProjectTrendRequest is one trend question: a root project or initiative and
// a bucket width. The window may be given explicitly; when omitted it is
// derived from the corpus — from the root's own root revision instant to just
// past the last signed instant consulted — so the derivation never reads the
// wall clock.
type ProjectTrendRequest struct {
	Repository string
	// Root is the project-family coordinate, or a project ID unique in the
	// repository.
	Root       string
	Bucket     BucketV1
	WindowFrom int64
	WindowTo   int64
}

// ProjectHealthPointV1 is one retained health revision, displayed as the
// discrete signed reading it is. Health is asserted by an author at a signed
// instant; the value between two readings is UNKNOWN, not interpolated, and a
// renderer must draw steps or points, never a slope.
type ProjectHealthPointV1 struct {
	At             int64                  `json:"at"`
	EventID        string                 `json:"event_id"`
	Health         protocol.ProjectHealth `json:"health"`
	Narrative      string                 `json:"narrative,omitempty"`
	ProjectEventID string                 `json:"project_event_id"`
	Author         string                 `json:"author"`
}

// ProjectTrendSampleV1 is the roadmap rollup of the root at one sampled
// instant — the bucket's closing boundary, derived from operations and
// revisions signed strictly before it. The rollup itself is
// project.ComputeRollup over project.BuildGraph: the same single
// implementation every live roadmap answer uses, evaluated against the graph
// and memberships as they stood at the instant.
type ProjectTrendSampleV1 struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`

	// Present reports whether the root existed at the instant. A sample
	// before the root's creation is a stated zero, not a hole.
	Present bool `json:"present"`

	Tasks            project.TaskRollup       `json:"tasks"`
	Subprojects      project.SubprojectRollup `json:"subprojects"`
	IncludedTaskIDs  []string                 `json:"included_task_ids,omitempty"`
	IncludedProjects []string                 `json:"included_projects,omitempty"`

	// Gaps are corpus-derived declarations from the graph and rollup at this
	// instant — an unobserved project a task names, unsettled task evidence, a
	// refused edge. They are inside the facts digest because any honest
	// deriver of the same corpus reduces the same graph and declares the same
	// gaps. Missing child evidence therefore degrades the sample to
	// declared-incomplete here; it never silently narrows the rollup.
	Gaps []string `json:"gaps,omitempty"`
	// Complete is true when the sample rests on no declared gap.
	Complete bool `json:"complete"`
}

// ProjectTrend is one derived trend.
//
// Workspace-local statements — relay coverage, this projection's settledness —
// live in Completeness/CompletenessReasons OUTSIDE the facts digest, exactly
// as everywhere in this package: a relay gap qualifies the whole trend, while
// per-sample Gaps state what the corpus itself proves incomplete.
type ProjectTrend struct {
	Schema     string `json:"schema"`
	Repository string `json:"repository"`

	Root        string                  `json:"root"`
	RootEventID string                  `json:"root_event_id"`
	Variant     protocol.ProjectVariant `json:"variant"`

	WindowFrom int64    `json:"window_from"`
	WindowTo   int64    `json:"window_to"`
	Bucket     BucketV1 `json:"bucket"`

	Completeness        indexstore.Completeness `json:"completeness"`
	CompletenessReasons []string                `json:"completeness_reasons,omitempty"`

	Samples      []ProjectTrendSampleV1 `json:"samples"`
	HealthPoints []ProjectHealthPointV1 `json:"health_points,omitempty"`

	EvidenceFrontier       []string `json:"evidence_frontier,omitempty"`
	EvidenceFrontierDigest string   `json:"evidence_frontier_digest"`
	EvidenceGeneration     string   `json:"evidence_generation,omitempty"`
	FactsDigest            string   `json:"facts_digest"`
}

// projectTrendFactsDigest covers the question, every sample, the health
// history, and the evidence frontier — never evidence_generation or the
// workspace completeness statements.
func projectTrendFactsDigest(trend ProjectTrend) (string, error) {
	payload := struct {
		Repository  string                  `json:"repository"`
		Root        string                  `json:"root"`
		RootEventID string                  `json:"root_event_id"`
		Variant     protocol.ProjectVariant `json:"variant"`
		WindowFrom  int64                   `json:"window_from"`
		WindowTo    int64                   `json:"window_to"`
		Bucket      BucketV1                `json:"bucket"`
		Samples     []ProjectTrendSampleV1  `json:"samples"`
		Health      []ProjectHealthPointV1  `json:"health"`
		Frontier    []string                `json:"frontier"`
	}{
		Repository: trend.Repository, Root: trend.Root, RootEventID: trend.RootEventID, Variant: trend.Variant,
		WindowFrom: trend.WindowFrom, WindowTo: trend.WindowTo, Bucket: trend.Bucket,
		Samples: trend.Samples, Health: trend.HealthPoints, Frontier: trend.EvidenceFrontier,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return indexstore.DigestBytes(encoded), nil
}

// VerifyProjectTrend proves a carried trend states the same facts this
// workspace derives, with the package's three-step discipline.
func VerifyProjectTrend(derived, submitted ProjectTrend) error {
	if submitted.EvidenceFrontierDigest != derived.EvidenceFrontierDigest {
		return fmt.Errorf("project trend pins a different evidence frontier than this workspace observes")
	}
	recomputed, err := projectTrendFactsDigest(submitted)
	if err != nil {
		return err
	}
	if recomputed != submitted.FactsDigest {
		return fmt.Errorf("project trend's facts digest does not describe the facts it carries")
	}
	if submitted.FactsDigest != derived.FactsDigest {
		return fmt.Errorf("project trend states facts this workspace does not derive from the same evidence")
	}
	return nil
}

// DeriveProjectTrend reads one project or initiative trend from the local
// index in a single transaction snapshot.
func DeriveProjectTrend(ctx context.Context, store indexstore.Store, request ProjectTrendRequest) (ProjectTrend, error) {
	if store == nil {
		return ProjectTrend{}, fmt.Errorf("project trend evidence is unavailable")
	}
	var trend ProjectTrend
	err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var e error
		trend, e = deriveProjectTrendInTx(ctx, tx, request)
		return e
	})
	if err != nil {
		return ProjectTrend{}, err
	}
	return trend, nil
}

// deriveProjectTrendInTx derives one trend from a single already-open
// transaction snapshot, so a dashboard render can answer many questions at
// one shared evidence frontier.
func deriveProjectTrendInTx(ctx context.Context, tx indexstore.ReadTx, request ProjectTrendRequest) (ProjectTrend, error) {
	if request.Repository == "" || request.Root == "" {
		return ProjectTrend{}, fmt.Errorf("a project trend requires a repository and a root project or initiative")
	}
	if request.Bucket == "" {
		request.Bucket = BucketWindow
	}
	if !request.Bucket.Valid() {
		return ProjectTrend{}, fmt.Errorf("%q is not a v1 bucket width", request.Bucket)
	}
	if request.WindowTo != 0 && request.WindowTo <= request.WindowFrom {
		return ProjectTrend{}, fmt.Errorf("window end must be after its start")
	}

	trend := ProjectTrend{Schema: SchemaProjectTrendV1, Repository: request.Repository,
		Bucket: request.Bucket, Completeness: indexstore.CompletenessComplete}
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

		projects, err := tx.ListProjects(ctx, generation, indexstore.ProjectQuery{
			Repository: request.Repository, IncludeArchived: true,
		})
		if err != nil {
			return err
		}
		root, err := resolveTrendRoot(projects, request.Root)
		if err != nil {
			return err
		}
		trend.Root, trend.RootEventID, trend.Variant = root.Coordinate, root.EventID, root.Project.Variant
		if root.Completeness != indexstore.CompletenessComplete {
			trend.Completeness = indexstore.CompletenessBoundedIncomplete
			reasons = append(reasons, "project-projection-unsettled:"+root.Coordinate)
		}

		// Retained project revisions, grouped by coordinate, so the graph at
		// any instant is the revision cut at that instant — never today's
		// definition applied backwards.
		revisionsByCoordinate := map[string][]indexstore.ProjectRecord{}
		for _, record := range projects {
			revisions, err := tx.ListProjectRevisions(ctx, generation, indexstore.ProjectQuery{
				Repository: request.Repository, Coordinate: record.Coordinate, IncludeArchived: true,
			})
			if err != nil {
				return err
			}
			sortProjectRevisions(revisions)
			revisionsByCoordinate[record.Coordinate] = revisions
		}

		cut := request.WindowTo
		if cut == 0 {
			cut = math.MaxInt64
		}

		// Health history: the retained appends for the root, each one a
		// discrete signed reading pinned to its event.
		health, err := tx.ListProjectHealthUpdates(ctx, generation, indexstore.ProjectHealthQuery{
			Repository: request.Repository, Project: root.Coordinate, Limit: MaxTrendHealthPoints + 1,
		})
		if err != nil {
			return err
		}
		if len(health) > MaxTrendHealthPoints {
			return fmt.Errorf("project %s holds more than %d health updates; a history over a prefix would not be the truth", root.Coordinate, MaxTrendHealthPoints)
		}
		for _, record := range health {
			if record.CreatedAt >= cut {
				continue
			}
			trend.HealthPoints = append(trend.HealthPoints, ProjectHealthPointV1{
				At: record.CreatedAt, EventID: record.EventID,
				Health: record.Health, Narrative: record.Narrative,
				ProjectEventID: record.ProjectEventID, Author: record.Author,
			})
			frontier = append(frontier, record.EventID)
			if record.Completeness != indexstore.CompletenessComplete {
				trend.Completeness = indexstore.CompletenessBoundedIncomplete
				reasons = append(reasons, "project-health-unsettled:"+record.EventID)
			}
		}
		sort.Slice(trend.HealthPoints, func(a, b int) bool {
			if trend.HealthPoints[a].At != trend.HealthPoints[b].At {
				return trend.HealthPoints[a].At < trend.HealthPoints[b].At
			}
			return trend.HealthPoints[a].EventID < trend.HealthPoints[b].EventID
		})

		// Task timelines via the item-1 replay machinery: every instant is the
		// signed created_at of the operation that effected it, and membership
		// at an instant is the signed project_ids set at that instant.
		tasks, err := listAllTasks(ctx, tx, generation, request.Repository)
		if err != nil {
			return err
		}
		type taskTimeline struct {
			taskID   string
			timeline []timelineEntry
			pending  bool
		}
		var timelines []taskTimeline
		maxInstant := int64(0)
		for _, record := range tasks {
			timeline, taskFrontier, pending, err := replayTask(ctx, tx, record.Key, cut)
			if err != nil {
				return err
			}
			if pending {
				trend.Completeness = indexstore.CompletenessBoundedIncomplete
				reasons = append(reasons, "task-replay-pending:"+record.Key.TaskID)
			}
			if len(timeline) == 0 {
				continue
			}
			timelines = append(timelines, taskTimeline{taskID: record.Key.TaskID, timeline: timeline, pending: pending})
			frontier = append(frontier, taskFrontier...)
			if last := timeline[len(timeline)-1].at; last > maxInstant {
				maxInstant = last
			}
		}

		// The window: explicit, or derived from the corpus. The derived start
		// is the root's own root-revision instant; the derived end is one
		// second past the last signed instant consulted.
		rootRevisions := revisionsByCoordinate[root.Coordinate]
		if len(rootRevisions) == 0 {
			return fmt.Errorf("project %s has no retained revisions", root.Coordinate)
		}
		for _, revisions := range revisionsByCoordinate {
			for _, revision := range revisions {
				if revision.CreatedAt < cut {
					frontier = append(frontier, revision.EventID)
					if revision.CreatedAt > maxInstant {
						maxInstant = revision.CreatedAt
					}
				}
			}
		}
		for _, point := range trend.HealthPoints {
			if point.At > maxInstant {
				maxInstant = point.At
			}
		}
		trend.WindowFrom, trend.WindowTo = request.WindowFrom, request.WindowTo
		if trend.WindowFrom == 0 {
			trend.WindowFrom = rootRevisions[0].CreatedAt
		}
		if trend.WindowTo == 0 {
			trend.WindowTo = maxInstant + 1
		}
		if trend.WindowTo <= trend.WindowFrom {
			return fmt.Errorf("project %s trend window is empty", root.Coordinate)
		}
		grid, err := bucketGrid(trend.WindowFrom, trend.WindowTo, request.Bucket)
		if err != nil {
			return err
		}

		// One sample per bucket boundary: reduce the graph as it stood at the
		// instant and roll it up with the same code the live roadmap uses.
		for _, bucket := range grid {
			at := bucket.To
			input := project.GraphInput{Repository: request.Repository, Generation: generation}
			for _, coordinate := range sortedKeysOfProjectRevisions(revisionsByCoordinate) {
				revision := projectRevisionAt(revisionsByCoordinate[coordinate], at)
				if revision == nil {
					continue
				}
				input.Projects = append(input.Projects, *revision)
			}
			for _, task := range timelines {
				entry := stateAt(task.timeline, at)
				if entry == nil || len(entry.projects) == 0 {
					continue
				}
				completeness := indexstore.CompletenessComplete
				if task.pending {
					completeness = indexstore.CompletenessBoundedIncomplete
				}
				input.Tasks = append(input.Tasks, project.GraphTaskMembership{
					Task: project.GraphTask{
						TaskID: task.taskID, StatusCategory: entry.category,
						Deleted: entry.deleted, Archived: entry.archived,
						Completeness: completeness,
					},
					Projects: sortedUnique(entry.projects),
				})
			}
			snapshot := project.BuildGraph(input)
			rollup := project.ComputeRollup(snapshot, root.Coordinate)
			sample := ProjectTrendSampleV1{
				From: bucket.From, To: bucket.To,
				Present:         projectRevisionAt(rootRevisions, at) != nil,
				Tasks:           rollup.Tasks, Subprojects: rollup.Subprojects,
				IncludedTaskIDs: rollup.IncludedTaskIDs, IncludedProjects: rollup.IncludedProjects,
				Gaps:            gapStrings(rollup.Gaps),
			}
			sample.Complete = sample.Present && len(sample.Gaps) == 0
			trend.Samples = append(trend.Samples, sample)
		}
		frontier = append(frontier, root.EventID)
		return nil
	}
	if err := run(); err != nil {
		return ProjectTrend{}, err
	}
	trend.CompletenessReasons = sortedUnique(reasons)
	trend.EvidenceFrontier = sortedUnique(frontier)
	trend.EvidenceFrontierDigest = protocol.FrontierDigest(trend.EvidenceFrontier)
	digest, err := projectTrendFactsDigest(trend)
	if err != nil {
		return ProjectTrend{}, err
	}
	trend.FactsDigest = digest
	return trend, nil
}

// resolveTrendRoot resolves the requested root as an exact coordinate first,
// then as a project ID that must be unique in the repository.
func resolveTrendRoot(projects []indexstore.ProjectRecord, requested string) (indexstore.ProjectRecord, error) {
	if _, _, _, _, err := protocol.ParseProjectCoordinate(requested); err == nil {
		for _, record := range projects {
			if record.Coordinate == requested {
				return record, nil
			}
		}
		return indexstore.ProjectRecord{}, fmt.Errorf("project %s is not projected in this repository", requested)
	}
	var matches []indexstore.ProjectRecord
	for _, record := range projects {
		if record.Project.ID == requested {
			matches = append(matches, record)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return indexstore.ProjectRecord{}, fmt.Errorf("no project or initiative with id %q is projected in this repository", requested)
	default:
		return indexstore.ProjectRecord{}, fmt.Errorf("id %q names %d projects; use the exact coordinate", requested, len(matches))
	}
}

// projectRevisionAt returns the revision in force at an instant: the latest
// retained revision signed strictly before it, by the same (created_at,
// event_id) order replaceable resolution uses — or nil when the project did
// not yet exist.
func projectRevisionAt(revisions []indexstore.ProjectRecord, at int64) *indexstore.ProjectRecord {
	var cut *indexstore.ProjectRecord
	for index := range revisions {
		if revisions[index].CreatedAt >= at {
			break
		}
		cut = &revisions[index]
	}
	return cut
}

func sortProjectRevisions(revisions []indexstore.ProjectRecord) {
	sort.SliceStable(revisions, func(a, b int) bool {
		if revisions[a].CreatedAt != revisions[b].CreatedAt {
			return revisions[a].CreatedAt < revisions[b].CreatedAt
		}
		return revisions[a].EventID < revisions[b].EventID
	})
}

func sortedKeysOfProjectRevisions(byCoordinate map[string][]indexstore.ProjectRecord) []string {
	out := make([]string, 0, len(byCoordinate))
	for coordinate := range byCoordinate {
		out = append(out, coordinate)
	}
	sort.Strings(out)
	return out
}

// gapStrings flattens graph/rollup gaps into stable declaration strings. The
// free-text detail is deliberately excluded: the reason code, edge kind, and
// coordinates identify the gap, and prose must never enter a digest.
func gapStrings(gaps []project.GraphGap) []string {
	out := make([]string, 0, len(gaps))
	for _, gap := range gaps {
		out = append(out, fmt.Sprintf("%s:%s:%s:%s", gap.Reason, gap.Kind, gap.Coordinate, gap.Reference))
	}
	return sortedUnique(out)
}
