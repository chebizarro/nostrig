package project

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

var updateWebRoadmapVectors = flag.Bool("update-web-roadmap-vectors", false, "rewrite the local web roadmap golden vector")

const webRoadmapVectorPath = "testdata/web/v1/roadmap.json"

type webRoadmapCorpus struct {
	Schema  string             `json:"schema"`
	Vectors []webRoadmapVector `json:"vectors"`
}
type webRoadmapVector struct {
	Name   string           `json:"name"`
	About  string           `json:"about"`
	Input  webRoadmapInput  `json:"input"`
	Result webRoadmapResult `json:"result"`
}
type webProjectFact struct {
	Coordinate   string                  `json:"coordinate"`
	Name         string                  `json:"name"`
	Scope        string                  `json:"scope"`
	Parent       string                  `json:"parent,omitempty"`
	Rank         int64                   `json:"rank"`
	Status       protocol.ProjectStatus  `json:"status"`
	StartAt      *int64                  `json:"start_at,omitempty"`
	TargetAt     *int64                  `json:"target_at,omitempty"`
	ArchivedAt   *int64                  `json:"archived_at,omitempty"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
}
type webCycleFact struct {
	Coordinate   string                  `json:"coordinate"`
	Name         string                  `json:"name"`
	TimeZone     string                  `json:"time_zone"`
	StartAt      *int64                  `json:"start_at,omitempty"`
	EndAt        *int64                  `json:"end_at,omitempty"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
}
type webTaskFact struct {
	TaskID         string                  `json:"task_id"`
	ProjectIDs     []string                `json:"project_ids,omitempty"`
	CycleID        string                  `json:"cycle_id,omitempty"`
	StatusCategory protocol.StatusCategory `json:"status_category"`
	EstimatePoints *int32                  `json:"estimate_points,omitempty"`
	Deleted        bool                    `json:"deleted,omitempty"`
	Archived       bool                    `json:"archived,omitempty"`
	Completeness   indexstore.Completeness `json:"completeness"`
}
type webRoadmapInput struct {
	Repository       string           `json:"repository"`
	Generation       string           `json:"generation"`
	TimeZone         string           `json:"time_zone"`
	Projects         []webProjectFact `json:"projects"`
	Cycles           []webCycleFact   `json:"cycles"`
	Tasks            []webTaskFact    `json:"tasks"`
	ExpectedTaskIDs  []string         `json:"expected_task_ids,omitempty"`
	CoverageComplete bool             `json:"coverage_complete"`
}
type webRoadmapRow struct {
	Kind              string   `json:"kind"`
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	ParentID          string   `json:"parent_id,omitempty"`
	StartAt           *int64   `json:"start_at,omitempty"`
	EndAt             *int64   `json:"end_at,omitempty"`
	TimeZone          string   `json:"time_zone"`
	TaskIDs           []string `json:"task_ids"`
	Complete          bool     `json:"complete"`
	IncompleteReasons []string `json:"incomplete_reasons,omitempty"`
}
type webRoadmapRollup struct {
	Kind              string     `json:"kind"`
	ID                string     `json:"id"`
	Tasks             TaskRollup `json:"tasks"`
	EstimatePoints    *int64     `json:"estimate_points,omitempty"`
	Complete          bool       `json:"complete"`
	IncompleteReasons []string   `json:"incomplete_reasons,omitempty"`
}
type webRoadmapResult struct {
	Rows               []webRoadmapRow    `json:"rows"`
	Rollups            []webRoadmapRollup `json:"rollups"`
	UnscheduledTaskIDs []string           `json:"unscheduled_task_ids"`
	Complete           bool               `json:"complete"`
	IncompleteReasons  []string           `json:"incomplete_reasons,omitempty"`
}

func webPtr64(value int64) *int64 { return &value }
func webPtr32(value int32) *int32 { return &value }

func webRoadmapVectors() webRoadmapCorpus {
	complete := indexstore.CompletenessComplete
	root, child, later := "project:root", "project:child", "project:later"
	return webRoadmapCorpus{Schema: "manifest.web-roadmap.v1", Vectors: []webRoadmapVector{
		{Name: "nested-cycles-and-unscheduled", About: "nested projects, cycles, same-date ordering, unscheduled work, deleted and archived tasks, and nil estimates", Input: webRoadmapInput{
			Repository: "repo", Generation: "generation-1", TimeZone: "America/Los_Angeles", CoverageComplete: true,
			Projects: []webProjectFact{
				{Coordinate: child, Name: "Child", Scope: "repo", Parent: root, Rank: 20, Status: protocol.ProjectStatusInProgress, StartAt: webPtr64(1_767_225_600), TargetAt: webPtr64(1_769_904_000), Completeness: complete},
				{Coordinate: later, Name: "Same rank", Scope: "repo", Rank: 20, Status: protocol.ProjectStatusBacklog, StartAt: webPtr64(1_767_225_600), TargetAt: webPtr64(1_770_508_800), Completeness: complete},
				{Coordinate: root, Name: "Root", Scope: "repo", Rank: 10, Status: protocol.ProjectStatusInProgress, StartAt: webPtr64(1_766_620_800), TargetAt: webPtr64(1_772_150_400), Completeness: complete},
			},
			Cycles: []webCycleFact{
				{Coordinate: "cycle:b", Name: "Cycle B", TimeZone: "America/Los_Angeles", StartAt: webPtr64(1_767_225_600), EndAt: webPtr64(1_768_435_200), Completeness: complete},
				{Coordinate: "cycle:a", Name: "Cycle A", TimeZone: "America/Los_Angeles", StartAt: webPtr64(1_767_225_600), EndAt: webPtr64(1_768_435_200), Completeness: complete},
			},
			Tasks: []webTaskFact{
				{TaskID: "active", ProjectIDs: []string{root}, CycleID: "cycle:a", StatusCategory: protocol.StatusStarted, EstimatePoints: webPtr32(5), Completeness: complete},
				{TaskID: "child-done", ProjectIDs: []string{child}, CycleID: "cycle:b", StatusCategory: protocol.StatusCompleted, EstimatePoints: webPtr32(3), Completeness: complete},
				{TaskID: "deleted", ProjectIDs: []string{root}, StatusCategory: protocol.StatusStarted, EstimatePoints: webPtr32(8), Deleted: true, Completeness: complete},
				{TaskID: "archived", ProjectIDs: []string{root}, StatusCategory: protocol.StatusCompleted, EstimatePoints: webPtr32(2), Archived: true, Completeness: complete},
				{TaskID: "nil-estimate", ProjectIDs: []string{later}, StatusCategory: protocol.StatusUnstarted, Completeness: complete},
				{TaskID: "unscheduled", StatusCategory: protocol.StatusBacklog, EstimatePoints: webPtr32(1), Completeness: complete},
			},
		}},
		{Name: "incomplete-and-missing-facts", About: "missing projects, cycles, task projections, stale coverage, and incomplete task evidence stay unknown", Input: webRoadmapInput{
			Repository: "repo", Generation: "generation-2", TimeZone: "UTC", CoverageComplete: false,
			Projects:        []webProjectFact{{Coordinate: root, Name: "Incomplete root", Scope: "repo", Rank: 1, Status: protocol.ProjectStatusPlanned, Completeness: indexstore.CompletenessBoundedIncomplete, Reason: indexstore.ReasonIncompleteProjectEvidence}},
			Cycles:          []webCycleFact{{Coordinate: "cycle:known", Name: "Undated", TimeZone: "UTC", Completeness: indexstore.CompletenessBoundedIncomplete, Reason: indexstore.ReasonIncompleteProjectEvidence}},
			Tasks:           []webTaskFact{{TaskID: "partial", ProjectIDs: []string{root, "project:missing"}, CycleID: "cycle:missing", StatusCategory: protocol.StatusUnstarted, Completeness: indexstore.CompletenessBoundedIncomplete}},
			ExpectedTaskIDs: []string{"partial", "not-observed"},
		}},
		{Name: "proven-empty", About: "complete empty facts are a proven empty roadmap rather than unknown zero work", Input: webRoadmapInput{
			Repository: "repo", Generation: "generation-3", TimeZone: "UTC", CoverageComplete: true,
			Projects: []webProjectFact{}, Cycles: []webCycleFact{}, Tasks: []webTaskFact{},
		}},
	}}
}

func deriveWebRoadmap(input webRoadmapInput) webRoadmapResult {
	projects := make([]indexstore.ProjectRecord, 0, len(input.Projects))
	for _, fact := range input.Projects {
		projects = append(projects, indexstore.ProjectRecord{Coordinate: fact.Coordinate, EventID: "event:" + fact.Coordinate, Completeness: fact.Completeness, Reason: fact.Reason, Project: protocol.ProjectV1{
			Variant: protocol.ProjectVariantProject, ProjectCoordinate: fact.Coordinate, Repository: input.Repository, Team: fact.Scope,
			Name: fact.Name, Status: fact.Status, StartAt: fact.StartAt, TargetAt: fact.TargetAt, Parent: fact.Parent,
			RoadmapRank: fact.Rank, ArchivedAt: fact.ArchivedAt,
			RollupPolicy: protocol.ProjectRollupPolicy{IncludeTasks: true, Subprojects: protocol.ProjectSubprojectRollupRecursive, IncludeArchivedSubprojects: true},
		}})
	}
	memberships := make([]GraphTaskMembership, 0, len(input.Tasks))
	for _, fact := range input.Tasks {
		memberships = append(memberships, GraphTaskMembership{Task: GraphTask{TaskID: fact.TaskID, StatusCategory: fact.StatusCategory, Deleted: fact.Deleted, Archived: fact.Archived, Completeness: fact.Completeness}, Projects: append([]string(nil), fact.ProjectIDs...)})
	}
	snapshot := BuildGraph(GraphInput{Repository: input.Repository, Generation: input.Generation, Projects: projects, Tasks: memberships, CoverageIncomplete: !input.CoverageComplete, CoverageReason: indexstore.ReasonIncompleteProjectEvidence})
	ordered := ListRoadmap(snapshot, RoadmapQuery{Repository: input.Repository, IncludeRollup: true})
	result := webRoadmapResult{Rows: []webRoadmapRow{}, Rollups: []webRoadmapRollup{}, UnscheduledTaskIDs: []string{}, Complete: true}
	reasons := map[string]struct{}{}
	addReason := func(reason string) {
		if reason != "" {
			reasons[reason] = struct{}{}
		}
	}
	for _, gap := range snapshot.Gaps {
		addReason(string(gap.Reason))
	}
	projectsByID := map[string]webProjectFact{}
	for _, fact := range input.Projects {
		projectsByID[fact.Coordinate] = fact
	}
	tasksByID := map[string]webTaskFact{}
	for _, fact := range input.Tasks {
		tasksByID[fact.TaskID] = fact
	}
	for _, entry := range ordered.Entries {
		fact := projectsByID[entry.Coordinate]
		rollup := ComputeRollup(snapshot, entry.Coordinate)
		rowReasons := map[string]struct{}{}
		if entry.Completeness != indexstore.CompletenessComplete {
			rowReasons[string(entry.Reason)] = struct{}{}
		}
		if fact.StartAt == nil || fact.TargetAt == nil {
			rowReasons["project-dates-missing"] = struct{}{}
		}
		estimate, estimateKnown := int64(0), true
		for _, taskID := range rollup.IncludedTaskIDs {
			task := tasksByID[taskID]
			if task.Deleted || task.Archived {
				continue
			}
			if task.EstimatePoints == nil {
				estimateKnown = false
				rowReasons["nil-estimate"] = struct{}{}
				continue
			}
			estimate += int64(*task.EstimatePoints)
		}
		rowReasonList := sortedWebReasons(rowReasons)
		for _, reason := range rowReasonList {
			addReason(reason)
		}
		row := webRoadmapRow{Kind: "project", ID: entry.Coordinate, Name: entry.Name, ParentID: entry.Parent, StartAt: fact.StartAt, EndAt: fact.TargetAt, TimeZone: input.TimeZone, TaskIDs: append([]string(nil), rollup.IncludedTaskIDs...), Complete: len(rowReasonList) == 0 && rollup.Proof.Authoritative, IncompleteReasons: rowReasonList}
		result.Rows = append(result.Rows, row)
		projectRollup := webRoadmapRollup{Kind: "project", ID: entry.Coordinate, Tasks: rollup.Tasks, Complete: row.Complete, IncompleteReasons: append([]string(nil), rowReasonList...)}
		if estimateKnown {
			projectRollup.EstimatePoints = &estimate
		}
		result.Rollups = append(result.Rollups, projectRollup)
	}
	cycles := append([]webCycleFact(nil), input.Cycles...)
	sort.Slice(cycles, func(i, j int) bool {
		left, right := cycles[i], cycles[j]
		if left.StartAt == nil && right.StartAt != nil {
			return false
		}
		if left.StartAt != nil && right.StartAt == nil {
			return true
		}
		if left.StartAt != nil && *left.StartAt != *right.StartAt {
			return *left.StartAt < *right.StartAt
		}
		return left.Coordinate < right.Coordinate
	})
	cycleKnown := map[string]bool{}
	for _, cycle := range cycles {
		cycleKnown[cycle.Coordinate] = true
		rowReasons := map[string]struct{}{}
		if cycle.Completeness != indexstore.CompletenessComplete {
			rowReasons[string(cycle.Reason)] = struct{}{}
		}
		if cycle.StartAt == nil || cycle.EndAt == nil {
			rowReasons["cycle-dates-missing"] = struct{}{}
		}
		if cycle.TimeZone == "" {
			rowReasons["cycle-time-zone-missing"] = struct{}{}
		}
		rollup := TaskRollup{}
		taskIDs := []string{}
		estimate, estimateKnown := int64(0), true
		for _, task := range input.Tasks {
			if task.CycleID != cycle.Coordinate {
				continue
			}
			taskIDs = append(taskIDs, task.TaskID)
			accumulateTask(&rollup, GraphTask{TaskID: task.TaskID, StatusCategory: task.StatusCategory, Deleted: task.Deleted, Archived: task.Archived, Completeness: task.Completeness})
			if task.Completeness != indexstore.CompletenessComplete {
				rowReasons["incomplete-task"] = struct{}{}
			}
			if !task.Deleted && !task.Archived {
				if task.EstimatePoints == nil {
					estimateKnown = false
					rowReasons["nil-estimate"] = struct{}{}
				} else {
					estimate += int64(*task.EstimatePoints)
				}
			}
		}
		sort.Strings(taskIDs)
		rollup.ProgressPPM = progressPPM(rollup.CompletedNumerator, rollup.ActionableDenominator)
		rowReasonList := sortedWebReasons(rowReasons)
		for _, reason := range rowReasonList {
			addReason(reason)
		}
		row := webRoadmapRow{Kind: "cycle", ID: cycle.Coordinate, Name: cycle.Name, StartAt: cycle.StartAt, EndAt: cycle.EndAt, TimeZone: cycle.TimeZone, TaskIDs: taskIDs, Complete: len(rowReasonList) == 0, IncompleteReasons: rowReasonList}
		result.Rows = append(result.Rows, row)
		cycleRollup := webRoadmapRollup{Kind: "cycle", ID: cycle.Coordinate, Tasks: rollup, Complete: row.Complete, IncompleteReasons: append([]string(nil), rowReasonList...)}
		if estimateKnown {
			cycleRollup.EstimatePoints = &estimate
		}
		result.Rollups = append(result.Rollups, cycleRollup)
	}
	projectKnown := map[string]bool{}
	for _, project := range input.Projects {
		projectKnown[project.Coordinate] = true
	}
	seenTasks := map[string]bool{}
	for _, task := range input.Tasks {
		seenTasks[task.TaskID] = true
		if task.Completeness != indexstore.CompletenessComplete {
			addReason("incomplete-task")
		}
		for _, project := range task.ProjectIDs {
			if !projectKnown[project] {
				addReason("missing-project")
			}
		}
		if task.CycleID != "" && !cycleKnown[task.CycleID] {
			addReason("missing-cycle")
		}
		if !task.Deleted && !task.Archived && len(task.ProjectIDs) == 0 && task.CycleID == "" {
			result.UnscheduledTaskIDs = append(result.UnscheduledTaskIDs, task.TaskID)
		}
	}
	for _, expected := range input.ExpectedTaskIDs {
		if !seenTasks[expected] {
			addReason("missing-task-projection")
		}
	}
	if !input.CoverageComplete {
		addReason("incomplete-facts")
	}
	if input.TimeZone == "" {
		addReason("entity-time-zone-missing")
	}
	sort.Strings(result.UnscheduledTaskIDs)
	result.IncompleteReasons = sortedWebReasons(reasons)
	result.Complete = len(result.IncompleteReasons) == 0
	return result
}

func sortedWebReasons(reasons map[string]struct{}) []string {
	out := make([]string, 0, len(reasons))
	for reason := range reasons {
		if reason != "" {
			out = append(out, reason)
		}
	}
	sort.Strings(out)
	return out
}

func TestWebRoadmapGoldenVectors(t *testing.T) {
	corpus := webRoadmapVectors()
	for index := range corpus.Vectors {
		corpus.Vectors[index].Result = deriveWebRoadmap(corpus.Vectors[index].Input)
	}
	if *updateWebRoadmapVectors {
		if err := os.MkdirAll(filepath.Dir(webRoadmapVectorPath), 0o755); err != nil {
			t.Fatal(err)
		}
		raw, err := json.MarshalIndent(corpus, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(webRoadmapVectorPath, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(webRoadmapVectorPath)
	if err != nil {
		t.Fatalf("read roadmap vector: %v; run go test ./internal/project -run TestWebRoadmapGoldenVectors -update-web-roadmap-vectors", err)
	}
	var stored webRoadmapCorpus
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&stored); err != nil {
		t.Fatal(err)
	}
	want, err := json.MarshalIndent(corpus, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(append(want, '\n')) {
		t.Fatalf("web roadmap corpus drifted:\n%s", want)
	}
	for _, vector := range stored.Vectors {
		reversed := vector.Input
		reversed.Projects = reverseWeb(vector.Input.Projects)
		reversed.Cycles = reverseWeb(vector.Input.Cycles)
		reversed.Tasks = reverseWeb(vector.Input.Tasks)
		if !reflect.DeepEqual(deriveWebRoadmap(vector.Input), deriveWebRoadmap(reversed)) {
			t.Fatalf("%s changes under input permutation", vector.Name)
		}
	}
}

func reverseWeb[T any](values []T) []T {
	out := append([]T(nil), values...)
	for left, right := 0, len(out)-1; left < right; left, right = left+1, right-1 {
		out[left], out[right] = out[right], out[left]
	}
	return out
}
