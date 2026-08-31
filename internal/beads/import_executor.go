package beads

import (
	"context"
	"errors"
	"fmt"
	"sort"
)

type ImportAmbiguousError struct{ Err error }

func (e *ImportAmbiguousError) Error() string {
	if e == nil || e.Err == nil {
		return "import outcome is ambiguous"
	}
	return e.Err.Error()
}
func (e *ImportAmbiguousError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func ambiguousImportError(err error) bool {
	var target *ImportAmbiguousError
	return errors.As(err, &target)
}

type PreparedImportOperation struct {
	EventIDs []string `json:"event_ids"`
	Already  bool     `json:"already,omitempty"`
}

type AppliedImportOperation struct {
	EventIDs []string `json:"event_ids"`
	Already  bool     `json:"already,omitempty"`
}

// ImportExecutor is deliberately typed and closed: every preparation and apply
// crosses the signed ContextVM adapter; implementations cannot mutate indexes.
type ImportExecutor interface {
	PrepareTask(context.Context, PlannedTaskImport) (PreparedImportOperation, error)
	ApplyTask(context.Context, PlannedTaskImport) (AppliedImportOperation, error)
	PrepareComment(context.Context, PlannedCommentImport) (PreparedImportOperation, error)
	ApplyComment(context.Context, PlannedCommentImport) (AppliedImportOperation, error)
	PrepareMemory(context.Context, PlannedMemoryImport) (PreparedImportOperation, error)
	ApplyMemory(context.Context, PlannedMemoryImport) (AppliedImportOperation, error)
}

type ImportCounts struct {
	Scanned   int `json:"scanned"`
	Valid     int `json:"valid"`
	Planned   int `json:"planned"`
	Applied   int `json:"applied"`
	Already   int `json:"already"`
	Skipped   int `json:"skipped"`
	Rejected  int `json:"rejected"`
	Blocked   int `json:"blocked"`
	NotRun    int `json:"not_run"`
	Ambiguous int `json:"ambiguous"`
}

type ImportReport struct {
	Schema          string             `json:"schema"`
	Repository      string             `json:"repository"`
	BatchID         string             `json:"batch_id"`
	Source          string             `json:"source"`
	SourceName      string             `json:"source_name"`
	SourceDigest    string             `json:"source_digest"`
	GenerationToken string             `json:"generation_token"`
	DryRun          bool               `json:"dry_run"`
	Executable      bool               `json:"executable"`
	Counts          ImportCounts       `json:"counts"`
	EventIDs        []string           `json:"event_ids"`
	Diagnostics     []ImportDiagnostic `json:"diagnostics"`
}

type preparedTask struct {
	value  PlannedTaskImport
	result PreparedImportOperation
}
type preparedComment struct {
	value  PlannedCommentImport
	result PreparedImportOperation
}
type preparedMemory struct {
	value  PlannedMemoryImport
	result PreparedImportOperation
}

func ExecuteImport(ctx context.Context, plan ImportPlan, executor ImportExecutor, dryRun bool) (ImportReport, error) {
	report := ImportReport{Schema: InterchangeImportSchema, Repository: plan.Repository, BatchID: plan.BatchID, Source: plan.Source, SourceName: plan.SourceName,
		SourceDigest: plan.SourceDigest, GenerationToken: plan.GenerationToken, DryRun: dryRun, Executable: plan.Executable,
		Diagnostics: append([]ImportDiagnostic(nil), plan.Diagnostics...), EventIDs: []string{}}
	report.Counts.Valid = plan.ValidRecordCount
	report.Counts.Scanned = plan.ScannedCount
	report.Counts.Skipped = plan.SkippedCount
	if !plan.Executable {
		report.Counts.Rejected = countImportErrors(plan.Diagnostics)
		report.Counts.NotRun = len(plan.Tasks) + len(plan.Comments) + len(plan.Memories)
		return report, nil
	}
	if executor == nil {
		return ImportReport{}, fmt.Errorf("import executor is required")
	}
	var tasks []preparedTask
	var comments []preparedComment
	var memories []preparedMemory
	preflightFailed := false
	var ambiguousErr error
	for _, value := range plan.Tasks {
		prepared, err := executor.PrepareTask(ctx, value)
		if err != nil {
			preflightFailed = true
			if ambiguousImportError(err) {
				report.Counts.Ambiguous++
				if ambiguousErr == nil {
					ambiguousErr = err
				}
			} else {
				report.Counts.Rejected++
			}
			report.Diagnostics = append(report.Diagnostics, executionDiagnostic(RecordTypeIssue, value.SourceID, "prepare_rejected", err))
			continue
		}
		tasks = append(tasks, preparedTask{value, prepared})
		report.EventIDs = append(report.EventIDs, prepared.EventIDs...)
	}
	for _, value := range plan.Comments {
		prepared, err := executor.PrepareComment(ctx, value)
		if err != nil {
			preflightFailed = true
			if ambiguousImportError(err) {
				report.Counts.Ambiguous++
				if ambiguousErr == nil {
					ambiguousErr = err
				}
			} else {
				report.Counts.Rejected++
			}
			report.Diagnostics = append(report.Diagnostics, executionDiagnostic(RecordTypeComment, value.SourceID, "prepare_rejected", err))
			continue
		}
		comments = append(comments, preparedComment{value, prepared})
		report.EventIDs = append(report.EventIDs, prepared.EventIDs...)
	}
	for _, value := range plan.Memories {
		prepared, err := executor.PrepareMemory(ctx, value)
		if err != nil {
			preflightFailed = true
			if ambiguousImportError(err) {
				report.Counts.Ambiguous++
				if ambiguousErr == nil {
					ambiguousErr = err
				}
			} else {
				report.Counts.Rejected++
			}
			report.Diagnostics = append(report.Diagnostics, executionDiagnostic(RecordTypeMemory, value.SourceID, "prepare_rejected", err))
			continue
		}
		memories = append(memories, preparedMemory{value, prepared})
		report.EventIDs = append(report.EventIDs, prepared.EventIDs...)
	}
	report.Counts.Planned = len(tasks) + len(comments) + len(memories)
	if preflightFailed {
		report.Executable = false
		report.Counts.NotRun = report.Counts.Planned
		sort.Strings(report.EventIDs)
		report.EventIDs = uniqueStrings(report.EventIDs)
		sortImportDiagnostics(report.Diagnostics)
		return report, ambiguousErr
	}
	if dryRun {
		for _, value := range tasks {
			if value.result.Already {
				report.Counts.Already++
			}
		}
		for _, value := range comments {
			if value.result.Already {
				report.Counts.Already++
			}
		}
		for _, value := range memories {
			if value.result.Already {
				report.Counts.Already++
			}
		}
		sort.Strings(report.EventIDs)
		report.EventIDs = uniqueStrings(report.EventIDs)
		sortImportDiagnostics(report.Diagnostics)
		return report, nil
	}
	failedTasks := map[string]bool{}
	for _, value := range tasks {
		if err := ctx.Err(); err != nil {
			report.Counts.NotRun += len(tasks) + len(comments) + len(memories) - report.Counts.Applied - report.Counts.Already - report.Counts.Rejected - report.Counts.Blocked
			return report, err
		}
		applied, err := executor.ApplyTask(ctx, value.value)
		if err != nil {
			failedTasks[value.value.Desired.ID] = true
			if ambiguousImportError(err) {
				report.Counts.Ambiguous++
				report.Diagnostics = append(report.Diagnostics, executionDiagnostic(RecordTypeIssue, value.value.SourceID, "apply_ambiguous", err))
				return report, err
			}
			report.Counts.Rejected++
			report.Diagnostics = append(report.Diagnostics, executionDiagnostic(RecordTypeIssue, value.value.SourceID, "apply_rejected", err))
			continue
		}
		if applied.Already {
			report.Counts.Already++
		} else {
			report.Counts.Applied++
		}
		report.EventIDs = append(report.EventIDs, applied.EventIDs...)
	}
	for _, value := range comments {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		if failedTasks[value.value.TaskID] {
			report.Counts.Blocked++
			report.Diagnostics = append(report.Diagnostics, ImportDiagnostic{Type: RecordTypeComment, SourceID: value.value.SourceID, Severity: ImportSeverityError, Code: "dependency_blocked", Message: "owning task import failed"})
			continue
		}
		applied, err := executor.ApplyComment(ctx, value.value)
		if err != nil {
			if ambiguousImportError(err) {
				report.Counts.Ambiguous++
				report.Diagnostics = append(report.Diagnostics, executionDiagnostic(RecordTypeComment, value.value.SourceID, "apply_ambiguous", err))
				return report, err
			}
			report.Counts.Rejected++
			report.Diagnostics = append(report.Diagnostics, executionDiagnostic(RecordTypeComment, value.value.SourceID, "apply_rejected", err))
			continue
		}
		if applied.Already {
			report.Counts.Already++
		} else {
			report.Counts.Applied++
		}
		report.EventIDs = append(report.EventIDs, applied.EventIDs...)
	}
	for _, value := range memories {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		applied, err := executor.ApplyMemory(ctx, value.value)
		if err != nil {
			if ambiguousImportError(err) {
				report.Counts.Ambiguous++
				report.Diagnostics = append(report.Diagnostics, executionDiagnostic(RecordTypeMemory, value.value.SourceID, "apply_ambiguous", err))
				return report, err
			}
			report.Counts.Rejected++
			report.Diagnostics = append(report.Diagnostics, executionDiagnostic(RecordTypeMemory, value.value.SourceID, "apply_rejected", err))
			continue
		}
		if applied.Already {
			report.Counts.Already++
		} else {
			report.Counts.Applied++
		}
		report.EventIDs = append(report.EventIDs, applied.EventIDs...)
	}
	sort.Strings(report.EventIDs)
	report.EventIDs = uniqueStrings(report.EventIDs)
	sortImportDiagnostics(report.Diagnostics)
	return report, nil
}

func executionDiagnostic(kind RecordType, sourceID, code string, err error) ImportDiagnostic {
	return ImportDiagnostic{Type: kind, SourceID: sourceID, Severity: ImportSeverityError, Code: code, Message: err.Error()}
}
func countImportErrors(values []ImportDiagnostic) int {
	count := 0
	for _, value := range values {
		if value.Severity == ImportSeverityError {
			count++
		}
	}
	return count
}
func uniqueStrings(values []string) []string {
	if len(values) == 0 {
		return []string{}
	}
	out := values[:1]
	for _, value := range values[1:] {
		if value != out[len(out)-1] {
			out = append(out, value)
		}
	}
	return out
}
