package beads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/taskmodel"
)

func TestScanImportHashesExactBytesAndReportsPerRecordErrors(t *testing.T) {
	input := "{\"_type\":\"issue\",\"id\":\"a\",\"title\":\"Alpha\",\"status\":\"open\",\"priority\":2}\n" +
		"{\"_type\":\"future.record\",\"id\":\"x\"}\n"
	scanned, err := ScanImport(context.Background(), strings.NewReader(input), "-", DefaultInterchangeLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer scanned.Close()
	sum := sha256.Sum256([]byte(input))
	if scanned.SourceDigest != hex.EncodeToString(sum[:]) || scanned.BatchID != "imp-"+scanned.SourceDigest || scanned.ByteCount != int64(len(input)) {
		t.Fatalf("identity=%#v", scanned)
	}
	if len(scanned.Records) != 1 || scanned.Records[0].Line != 1 || scanned.Records[0].Offset != 0 || !scanned.Records[0].Presence["priority"] {
		t.Fatalf("records=%#v", scanned.Records)
	}
	if len(scanned.Diagnostics) != 1 || scanned.Diagnostics[0].Line != 2 || scanned.Diagnostics[0].Code != "unknown_type" {
		t.Fatalf("diagnostics=%#v", scanned.Diagnostics)
	}
}

func TestScanImportRejectsOversizedRecordWithoutScannerLimit(t *testing.T) {
	limits := DefaultInterchangeLimits()
	limits.MaxRecordBytes = 32
	scanned, err := ScanImport(context.Background(), strings.NewReader(`{"_type":"issue","id":"a","title":"`+strings.Repeat("x", 80)+`"}`), "input", limits)
	if err != nil {
		t.Fatal(err)
	}
	defer scanned.Close()
	if len(scanned.Diagnostics) != 1 || scanned.Diagnostics[0].Code != "record_limit" {
		t.Fatalf("diagnostics=%#v", scanned.Diagnostics)
	}
}

func TestPlanImportTitleDeduplicatesMapsForwardReferencesAndAliases(t *testing.T) {
	input := "{\"_type\":\"issue\",\"id\":\"source-a\",\"title\":\" Same   TITLE \",\"status\":\"open\",\"priority\":2,\"dependencies\":[{\"issue_id\":\"source-a\",\"depends_on_id\":\"source-b\",\"type\":\"blocks\"}]}\n" +
		"{\"_type\":\"issue\",\"id\":\"source-b\",\"title\":\"Beta\",\"status\":\"open\",\"priority\":1}\n"
	scanned, err := ScanImport(context.Background(), strings.NewReader(input), "input.jsonl", DefaultInterchangeLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer scanned.Close()
	current := taskIssue("current-a", "same title")
	source := ExportSourceFunc(func(context.Context, string, time.Time, bool) (ExportSnapshot, error) {
		return ExportSnapshot{Repository: "repo", GenerationID: "generation-1", Issues: []taskmodel.IssueDocument{current}, TaskRevisions: map[string]string{"current-a": strings.Repeat("a", 64)}}, nil
	})
	plan, err := PlanImport(context.Background(), source, scanned, ImportPlanOptions{Repository: "repo", Policy: "policy", PolicyEventID: strings.Repeat("b", 64), Owner: strings.Repeat("c", 64), DeduplicateByTitle: true})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Executable || plan.Mapping["source-a"] != "current-a" || plan.Mapping["source-b"] != "source-b" || len(plan.Tasks) != 2 {
		t.Fatalf("plan=%#v", plan)
	}
	var mapped PlannedTaskImport
	for _, task := range plan.Tasks {
		if task.SourceID == "source-a" {
			mapped = task
		}
	}
	if mapped.Desired.ID != "current-a" || mapped.BaseEventID == "" || len(mapped.Desired.Dependencies) != 1 || mapped.Desired.Dependencies[0].DependsOnID != "source-b" {
		t.Fatalf("mapped=%#v", mapped)
	}
	if got := issueAliases(mapped.Desired); len(got) != 1 || got[0] != "source-a" {
		t.Fatalf("aliases=%v", got)
	}
}

func TestPlanImportRejectsAmbiguousInputTitlesBeforeMutation(t *testing.T) {
	input := "{\"_type\":\"issue\",\"id\":\"a\",\"title\":\"Same\",\"status\":\"open\"}\n{\"_type\":\"issue\",\"id\":\"b\",\"title\":\" same \",\"status\":\"open\"}\n"
	scanned, _ := ScanImport(context.Background(), strings.NewReader(input), "-", DefaultInterchangeLimits())
	defer scanned.Close()
	source := ExportSourceFunc(func(context.Context, string, time.Time, bool) (ExportSnapshot, error) {
		return ExportSnapshot{Repository: "repo", GenerationID: "g", TaskRevisions: map[string]string{}}, nil
	})
	plan, err := PlanImport(context.Background(), source, scanned, ImportPlanOptions{Repository: "repo", DeduplicateByTitle: true})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Executable || !hasImportErrors(plan.Diagnostics) {
		t.Fatalf("plan=%#v", plan)
	}
}

func taskIssue(id, title string) taskmodel.IssueDocument {
	return taskmodel.IssueDocument{RecordType: "issue", ID: id, Title: title, Status: "open", Priority: "P2", Repository: "repo"}
}

type recordingImportExecutor struct {
	calls       []string
	failPrepare string
}

func (e *recordingImportExecutor) record(name string) error {
	e.calls = append(e.calls, name)
	if name == e.failPrepare {
		return errors.New("rejected")
	}
	return nil
}
func (e *recordingImportExecutor) PrepareTask(_ context.Context, v PlannedTaskImport) (PreparedImportOperation, error) {
	err := e.record("prepare-task:" + v.SourceID)
	return PreparedImportOperation{EventIDs: []string{v.CommandID}}, err
}
func (e *recordingImportExecutor) ApplyTask(_ context.Context, v PlannedTaskImport) (AppliedImportOperation, error) {
	err := e.record("apply-task:" + v.SourceID)
	return AppliedImportOperation{EventIDs: []string{v.CommandID}}, err
}
func (e *recordingImportExecutor) PrepareComment(_ context.Context, v PlannedCommentImport) (PreparedImportOperation, error) {
	err := e.record("prepare-comment:" + v.SourceID)
	return PreparedImportOperation{EventIDs: []string{v.CommandID}}, err
}
func (e *recordingImportExecutor) ApplyComment(_ context.Context, v PlannedCommentImport) (AppliedImportOperation, error) {
	err := e.record("apply-comment:" + v.SourceID)
	return AppliedImportOperation{EventIDs: []string{v.CommandID}}, err
}
func (e *recordingImportExecutor) PrepareMemory(_ context.Context, v PlannedMemoryImport) (PreparedImportOperation, error) {
	err := e.record("prepare-memory:" + v.SourceID)
	return PreparedImportOperation{EventIDs: []string{v.CommandID}}, err
}
func (e *recordingImportExecutor) ApplyMemory(_ context.Context, v PlannedMemoryImport) (AppliedImportOperation, error) {
	err := e.record("apply-memory:" + v.SourceID)
	return AppliedImportOperation{EventIDs: []string{v.CommandID}}, err
}

func TestExecuteImportCompletesAllPreparationBeforeAnyApply(t *testing.T) {
	plan := ImportPlan{Repository: "repo", BatchID: "imp-x", Source: "beads.v1.0.3", Executable: true,
		Tasks:    []PlannedTaskImport{{SourceID: "a", CommandID: "1", Desired: taskIssue("a", "A")}},
		Comments: []PlannedCommentImport{{SourceID: "c", CommandID: "2", TaskID: "a"}},
		Memories: []PlannedMemoryImport{{SourceID: "m", CommandID: "3"}}}
	executor := &recordingImportExecutor{}
	report, err := ExecuteImport(context.Background(), plan, executor, false)
	if err != nil {
		t.Fatal(err)
	}
	want := "prepare-task:a,prepare-comment:c,prepare-memory:m,apply-task:a,apply-comment:c,apply-memory:m"
	if strings.Join(executor.calls, ",") != want || report.Counts.Applied != 3 {
		t.Fatalf("calls=%v report=%#v", executor.calls, report)
	}
}

func TestExecuteImportPreflightFailurePerformsNoApply(t *testing.T) {
	plan := ImportPlan{Repository: "repo", Executable: true, Tasks: []PlannedTaskImport{{SourceID: "a", CommandID: "1", Desired: taskIssue("a", "A")}}, Memories: []PlannedMemoryImport{{SourceID: "m", CommandID: "2"}}}
	executor := &recordingImportExecutor{failPrepare: "prepare-memory:m"}
	report, err := ExecuteImport(context.Background(), plan, executor, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.Executable || report.Counts.Rejected != 1 || strings.Contains(strings.Join(executor.calls, ","), "apply-") {
		t.Fatalf("calls=%v report=%#v", executor.calls, report)
	}
}

// An interchange file names the repository it was exported from, in the record's
// repository field and again in the mirrored legacy metadata key. Rebinding only
// the first made every record fail normalization, so a file exported from one
// repository could never be imported into another -- which is the whole point of
// an interchange format.
func TestImportRebindsBothRepresentationsOfTheRepository(t *testing.T) {
	source := "30617:" + strings.Repeat("a", 64) + ":source"
	destination := "30617:" + strings.Repeat("b", 64) + ":destination"
	document := &taskmodel.IssueDocument{
		ID: "task-1", Title: "moved", Status: "open", Repository: source,
		Metadata: map[string]string{"nip34.repo_addr": source},
	}
	rebindImportedRepository(document, destination)
	if document.Repository != destination || document.Metadata["nip34.repo_addr"] != destination {
		t.Fatalf("record was not fully rebound: %#v", document)
	}
	if _, err := taskmodel.Normalize(document); err != nil {
		t.Fatalf("a rebound record does not normalize: %v", err)
	}
	// A record that never carried the legacy mirror does not gain one.
	bare := &taskmodel.IssueDocument{ID: "task-2", Title: "bare", Status: "open", Repository: source}
	rebindImportedRepository(bare, destination)
	if bare.Metadata != nil {
		t.Fatalf("import invented legacy metadata: %#v", bare.Metadata)
	}
}

// An import's mutations are stamped with the invocation time. A digest-derived
// instant landed anywhere in a thirty-year window, so imported state was
// routinely stamped before a reader's relay cursor and never seen again -- or
// pinned in the future, where no later mutation could supersede it.
func TestImportIsStampedWithTheInvocationTime(t *testing.T) {
	fixed := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if got := importTime(func() time.Time { return fixed }); !got.Equal(fixed) {
		t.Fatalf("import time = %s, want %s", got, fixed)
	}
	near := importTime(nil)
	if time.Since(near) > time.Minute || time.Since(near) < -time.Minute {
		t.Fatalf("a nil clock produced %s, which is not the invocation time", near)
	}
}

// An imported comment is exported under its import source ID -- that is how one
// comment keeps one identity across repositories. The plan therefore carries
// the comment's own ID there and namespaces only the command key, so a comment
// survives export, import, and re-export as itself.
func TestPlanImportCarriesCommentIdentityAsItsImportSourceID(t *testing.T) {
	commentID := strings.Repeat("d", 64)
	input := "{\"_type\":\"issue\",\"id\":\"source-a\",\"title\":\"Commented\",\"status\":\"open\"," +
		"\"comments\":[{\"id\":\"" + commentID + "\",\"issue_id\":\"source-a\",\"author\":\"" + strings.Repeat("e", 64) +
		"\",\"text\":\"a comment\",\"created_at\":\"2026-03-04T05:06:07Z\"}]}\n"
	scanned, err := ScanImport(context.Background(), strings.NewReader(input), "input.jsonl", DefaultInterchangeLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer scanned.Close()
	source := ExportSourceFunc(func(context.Context, string, time.Time, bool) (ExportSnapshot, error) {
		return ExportSnapshot{Repository: "repo", GenerationID: "generation-1"}, nil
	})
	plan, err := PlanImport(context.Background(), source, scanned, ImportPlanOptions{
		Repository: "repo", Policy: "policy", PolicyEventID: strings.Repeat("b", 64), Owner: strings.Repeat("c", 64)})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Comments) != 1 {
		t.Fatalf("plan carried %d comments, want 1: %#v", len(plan.Comments), plan.Diagnostics)
	}
	planned := plan.Comments[0]
	if planned.Import.SourceID != commentID {
		t.Fatalf("import source ID = %q, want the comment's own identity %q", planned.Import.SourceID, commentID)
	}
	if planned.SourceID != commentID || planned.TaskID != "source-a" {
		t.Fatalf("planned comment does not name its source: %#v", planned)
	}
	// The command key still namespaces the comment against the issue record of
	// the same batch, so two records of one batch cannot share a command.
	if planned.CommandID == "" || planned.CommandID == plan.Tasks[0].CommandID {
		t.Fatalf("comment and issue share command %q", planned.CommandID)
	}
}

func TestPlanImportDoesNotDeduplicateSentinelTitles(t *testing.T) {
	input := "{\"_type\":\"issue\",\"id\":\"a\",\"title\":\"[purged]\",\"status\":\"open\"}\n" +
		"{\"_type\":\"issue\",\"id\":\"b\",\"title\":\"[purged]\",\"status\":\"open\"}\n"
	scanned, _ := ScanImport(context.Background(), strings.NewReader(input), "-", DefaultInterchangeLimits())
	defer scanned.Close()
	source := ExportSourceFunc(func(context.Context, string, time.Time, bool) (ExportSnapshot, error) {
		return ExportSnapshot{Repository: "repo", GenerationID: "g", TaskRevisions: map[string]string{}}, nil
	})
	plan, err := PlanImport(context.Background(), source, scanned, ImportPlanOptions{Repository: "repo", DeduplicateByTitle: true})
	if err != nil {
		t.Fatal(err)
	}
	if !plan.Executable {
		t.Fatalf("sentinel titles caused false collision: %#v", plan.Diagnostics)
	}
	if plan.Mapping["a"] != "a" || plan.Mapping["b"] != "b" {
		t.Fatalf("sentinel titles caused dedup: mapping=%#v", plan.Mapping)
	}
}
