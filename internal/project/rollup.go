package project

import (
	"sort"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// TaskRollup counts the tasks a project's policy includes.
//
// Every category is reported explicitly rather than as an open-ended map, so a
// client never has to guess which buckets exist. Deleted and archived are
// counted separately from the status categories because a deleted task still
// had a status and both facts are worth knowing.
type TaskRollup struct {
	TotalCount     int `json:"total_count"`
	TriageCount    int `json:"triage_count"`
	BacklogCount   int `json:"backlog_count"`
	UnstartedCount int `json:"unstarted_count"`
	StartedCount   int `json:"started_count"`
	CompletedCount int `json:"completed_count"`
	CanceledCount  int `json:"canceled_count"`
	DeletedCount   int `json:"deleted_count"`
	ArchivedCount  int `json:"archived_count"`
	// ActionableDenominator excludes deleted, archived, and canceled tasks:
	// none of them is work anyone can still do, so counting them would make a
	// project look less finished the more work it abandoned.
	ActionableDenominator int   `json:"actionable_denominator"`
	CompletedNumerator    int   `json:"completed_numerator"`
	ProgressPPM           int32 `json:"progress_ppm"`
}

// SubprojectRollup counts the projects beneath a root under its policy.
type SubprojectRollup struct {
	TotalCount            int   `json:"total_count"`
	DirectCount           int   `json:"direct_count"`
	BacklogCount          int   `json:"backlog_count"`
	UnstartedCount        int   `json:"unstarted_count"`
	StartedCount          int   `json:"started_count"`
	CompletedCount        int   `json:"completed_count"`
	CanceledCount         int   `json:"canceled_count"`
	ArchivedCount         int   `json:"archived_count"`
	ActionableDenominator int   `json:"actionable_denominator"`
	CompletedNumerator    int   `json:"completed_numerator"`
	ProgressPPM           int32 `json:"progress_ppm"`
}

// RollupResult is one project's computed progress and the evidence it rests on.
//
// Task and subproject progress are reported separately and never combined. A
// single blended percentage would count the same finished work twice -- once as
// a completed task and once inside a completed subproject -- and no reader could
// unpick which.
type RollupResult struct {
	Repository       string                       `json:"repository"`
	Coordinate       string                       `json:"coordinate"`
	Policy           protocol.ProjectRollupPolicy `json:"policy"`
	Tasks            TaskRollup                   `json:"tasks"`
	Subprojects      SubprojectRollup             `json:"subprojects"`
	IncludedTaskIDs  []string                     `json:"included_task_ids"`
	IncludedProjects []string                     `json:"included_projects"`
	Proof            GraphProof                   `json:"proof"`
	Gaps             []GraphGap                   `json:"gaps"`
}

// ComputeRollup aggregates one project's progress under its own signed policy.
//
// The policy is part of the project rather than the request, so two readers of
// the same project always compute the same number. Tasks and subprojects are
// deduplicated by canonical id: a task in a project and in its child, or a
// project reachable by two paths, is one thing counted once.
func ComputeRollup(snapshot GraphSnapshot, root string) RollupResult {
	result := RollupResult{
		Repository: snapshot.Repository, Coordinate: root,
		IncludedTaskIDs: []string{}, IncludedProjects: []string{},
		Proof: snapshot.Proof, Gaps: append([]GraphGap(nil), snapshot.Gaps...),
	}
	node, ok := snapshot.Nodes[root]
	if !ok {
		result.Gaps = append(result.Gaps, GraphGap{Coordinate: root, Reason: ReasonProjectAbsent,
			Detail: "the rollup root has not been observed"})
		result.Proof.Completeness = indexstore.CompletenessBoundedIncomplete
		result.Proof.Reason = ReasonProjectAbsent
		result.Proof.Authoritative = false
		return result
	}
	policy := node.Project.RollupPolicy
	result.Policy = policy

	// Which projects contribute is decided once, here, so the task walk and the
	// subproject walk can never disagree about the scope they are counting.
	scope := []string{root}
	switch policy.Subprojects {
	case protocol.ProjectSubprojectRollupDirect:
		scope = append(scope, snapshot.Descendants(root, false)...)
	case protocol.ProjectSubprojectRollupRecursive:
		scope = append(scope, snapshot.Descendants(root, true)...)
	}

	includedProjects := map[string]struct{}{}
	for _, coordinate := range scope {
		child, known := snapshot.Nodes[coordinate]
		if !known {
			continue
		}
		if coordinate != root && child.Project.Archived() && !policy.IncludeArchivedSubprojects {
			continue
		}
		includedProjects[coordinate] = struct{}{}
	}

	seenTasks := map[string]GraphTask{}
	if policy.IncludeTasks {
		for coordinate := range includedProjects {
			for _, task := range snapshot.Members[coordinate] {
				// A task in a project and in its subproject is one task. Counting
				// it twice would report progress over work that does not exist.
				seenTasks[task.TaskID] = task
			}
		}
	}
	for taskID := range seenTasks {
		result.IncludedTaskIDs = append(result.IncludedTaskIDs, taskID)
	}
	sort.Strings(result.IncludedTaskIDs)
	for _, taskID := range result.IncludedTaskIDs {
		accumulateTask(&result.Tasks, seenTasks[taskID])
		if seenTasks[taskID].Completeness != indexstore.CompletenessComplete {
			result.Gaps = append(result.Gaps, GraphGap{Coordinate: root, Reference: taskID,
				Reason: indexstore.ReasonIncompleteProjectEvidence, Detail: "a counted task's projection has not settled"})
		}
	}
	result.Tasks.ProgressPPM = progressPPM(result.Tasks.CompletedNumerator, result.Tasks.ActionableDenominator)

	direct := map[string]struct{}{}
	for _, child := range snapshot.Descendants(root, false) {
		direct[child] = struct{}{}
	}
	for coordinate := range includedProjects {
		if coordinate == root {
			continue
		}
		result.IncludedProjects = append(result.IncludedProjects, coordinate)
	}
	sort.Strings(result.IncludedProjects)
	for _, coordinate := range result.IncludedProjects {
		_, isDirect := direct[coordinate]
		accumulateSubproject(&result.Subprojects, snapshot.Nodes[coordinate], isDirect)
	}
	result.Subprojects.ProgressPPM = progressPPM(result.Subprojects.CompletedNumerator, result.Subprojects.ActionableDenominator)

	if len(result.Gaps) > 0 {
		result.Proof.Completeness = indexstore.CompletenessBoundedIncomplete
		if result.Proof.Reason == "" {
			result.Proof.Reason = result.Gaps[0].Reason
		}
	}
	result.Proof.Authoritative = result.Proof.Completeness == indexstore.CompletenessComplete
	return result
}

func accumulateTask(rollup *TaskRollup, task GraphTask) {
	rollup.TotalCount++
	switch task.StatusCategory {
	case protocol.StatusTriage:
		rollup.TriageCount++
	case protocol.StatusBacklog:
		rollup.BacklogCount++
	case protocol.StatusStarted:
		rollup.StartedCount++
	case protocol.StatusCompleted:
		rollup.CompletedCount++
	case protocol.StatusCanceled:
		rollup.CanceledCount++
	default:
		rollup.UnstartedCount++
	}
	if task.Deleted {
		rollup.DeletedCount++
		return
	}
	if task.Archived {
		rollup.ArchivedCount++
		return
	}
	switch task.StatusCategory {
	case protocol.StatusCompleted:
		// A completed task is both numerator and denominator: it is finished
		// work that was in scope.
		rollup.CompletedNumerator++
		rollup.ActionableDenominator++
	case protocol.StatusCanceled:
		// Canceled work is neither done nor outstanding.
	default:
		rollup.ActionableDenominator++
	}
}

func accumulateSubproject(rollup *SubprojectRollup, node GraphNode, direct bool) {
	rollup.TotalCount++
	if direct {
		rollup.DirectCount++
	}
	category, _ := node.Project.Status.StatusCategory()
	switch category {
	case protocol.StatusBacklog:
		rollup.BacklogCount++
	case protocol.StatusUnstarted:
		rollup.UnstartedCount++
	case protocol.StatusStarted:
		rollup.StartedCount++
	case protocol.StatusCompleted:
		rollup.CompletedCount++
	case protocol.StatusCanceled:
		rollup.CanceledCount++
	}
	if node.Project.Archived() {
		rollup.ArchivedCount++
		return
	}
	switch category {
	case protocol.StatusCompleted:
		rollup.CompletedNumerator++
		rollup.ActionableDenominator++
	case protocol.StatusCanceled:
	default:
		rollup.ActionableDenominator++
	}
}

// progressPPM reports parts per million rather than a percentage so a caller
// never has to decide how to round a ratio that has to compare equal across
// two independent readers.
func progressPPM(numerator, denominator int) int32 {
	if denominator <= 0 {
		return 0
	}
	return int32((int64(numerator) * 1_000_000) / int64(denominator))
}
