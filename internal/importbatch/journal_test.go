package importbatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

const journalTestRepository = "30617:aaaa:manifest/repo"

// countingImportExecutor answers with event IDs that are a pure function of
// the deterministic per-item command key — the coordinator's dedupe contract —
// and can be told to fail after a number of applies to model an interruption.
type countingImportExecutor struct {
	prepares    int
	applies     int
	failAfter   int // -1 disables
	failAlways  bool
	applied     []string
	alreadyDone map[string]bool
}

func (e *countingImportExecutor) result(commandID string) []string {
	return []string{"ev-" + commandID}
}

func (e *countingImportExecutor) prepare(commandID string) (beads.PreparedImportOperation, error) {
	e.prepares++
	return beads.PreparedImportOperation{EventIDs: e.result(commandID), Already: e.alreadyDone[commandID]}, nil
}

func (e *countingImportExecutor) apply(commandID string) (beads.AppliedImportOperation, error) {
	if e.failAlways {
		return beads.AppliedImportOperation{}, fmt.Errorf("the coordinator must not be asked again")
	}
	if e.failAfter >= 0 && e.applies >= e.failAfter {
		return beads.AppliedImportOperation{}, &beads.ImportAmbiguousError{Err: fmt.Errorf("interrupted mid-import")}
	}
	e.applies++
	e.applied = append(e.applied, commandID)
	already := e.alreadyDone[commandID]
	if e.alreadyDone == nil {
		e.alreadyDone = map[string]bool{}
	}
	e.alreadyDone[commandID] = true
	return beads.AppliedImportOperation{EventIDs: e.result(commandID), Already: already}, nil
}

func (e *countingImportExecutor) PrepareTask(_ context.Context, value beads.PlannedTaskImport) (beads.PreparedImportOperation, error) {
	return e.prepare(value.CommandID)
}
func (e *countingImportExecutor) ApplyTask(_ context.Context, value beads.PlannedTaskImport) (beads.AppliedImportOperation, error) {
	return e.apply(value.CommandID)
}
func (e *countingImportExecutor) PrepareComment(_ context.Context, value beads.PlannedCommentImport) (beads.PreparedImportOperation, error) {
	return e.prepare(value.CommandID)
}
func (e *countingImportExecutor) ApplyComment(_ context.Context, value beads.PlannedCommentImport) (beads.AppliedImportOperation, error) {
	return e.apply(value.CommandID)
}
func (e *countingImportExecutor) PrepareMemory(_ context.Context, value beads.PlannedMemoryImport) (beads.PreparedImportOperation, error) {
	return e.prepare(value.CommandID)
}
func (e *countingImportExecutor) ApplyMemory(_ context.Context, value beads.PlannedMemoryImport) (beads.AppliedImportOperation, error) {
	return e.apply(value.CommandID)
}

func journalTestPlan() beads.ImportPlan {
	tasks := make([]beads.PlannedTaskImport, 0, 3)
	for _, id := range []string{"t1", "t2", "t3"} {
		tasks = append(tasks, beads.PlannedTaskImport{CommandID: "cmd-" + id, SourceID: "issue/" + id,
			Desired: taskmodel.IssueDocument{ID: id, Title: id, Repository: journalTestRepository}})
	}
	return beads.ImportPlan{Repository: journalTestRepository, BatchID: "imp-journal", Source: "test.interchange.v1",
		GenerationToken: "generation-1", Executable: true, Tasks: tasks}
}

func runJournaledImport(t *testing.T, path string, inner *countingImportExecutor) (beads.ImportReport, error) {
	t.Helper()
	journal, err := OpenJournal(path, journalTestRepository, "imp-journal")
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	return beads.ExecuteImport(context.Background(), journalTestPlan(),
		&JournaledExecutor{Inner: inner, Journal: journal}, false)
}

func TestJournalResumeAppliesExactlyTheMissingRemainderByteIdentically(t *testing.T) {
	dir := t.TempDir()

	// Reference run: uninterrupted.
	fullPath := filepath.Join(dir, "full.journal")
	full := &countingImportExecutor{failAfter: -1}
	if report, err := runJournaledImport(t, fullPath, full); err != nil || report.Counts.Applied != 3 {
		t.Fatalf("full run report=%#v err=%v", report, err)
	}
	fullBytes, err := os.ReadFile(fullPath)
	if err != nil {
		t.Fatal(err)
	}

	// Interrupted run: one item lands, then the world stops.
	path := filepath.Join(dir, "resumed.journal")
	interrupted := &countingImportExecutor{failAfter: 1}
	if _, err := runJournaledImport(t, path, interrupted); err == nil {
		t.Fatal("interruption must surface")
	}
	if interrupted.applies != 1 {
		t.Fatalf("interrupted applies=%d", interrupted.applies)
	}

	// Resume: exactly the missing remainder is submitted, nothing twice.
	resumed := &countingImportExecutor{failAfter: -1, alreadyDone: map[string]bool{"cmd-t1": true}}
	report, err := runJournaledImport(t, path, resumed)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.applies != 2 || report.Counts.Applied != 2 || report.Counts.Already != 1 {
		t.Fatalf("resume applies=%d report=%#v", resumed.applies, report.Counts)
	}
	if resumed.applied[0] != "cmd-t2" || resumed.applied[1] != "cmd-t3" {
		t.Fatalf("resume applied=%v", resumed.applied)
	}
	resumedBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(resumedBytes) != string(fullBytes) {
		t.Fatalf("interrupted+resumed journal differs from the uninterrupted one:\n%s\n---\n%s", resumedBytes, fullBytes)
	}
}

func TestRerunningACompletedImportProducesZeroNewEvents(t *testing.T) {
	path := filepath.Join(t.TempDir(), "import.journal")
	if _, err := runJournaledImport(t, path, &countingImportExecutor{failAfter: -1}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The inner executor refuses every apply: proof no apply reaches it.
	rerun := &countingImportExecutor{failAlways: true}
	report, err := runJournaledImport(t, path, rerun)
	if err != nil {
		t.Fatal(err)
	}
	if rerun.applies != 0 || report.Counts.Already != 3 || report.Counts.Applied != 0 {
		t.Fatalf("re-run applies=%d report=%#v", rerun.applies, report.Counts)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("a completed re-run must not grow the journal")
	}
}

func TestJournalReopenValidatesIdentityAndTruncatesTornTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "import.journal")
	journal, err := OpenJournal(path, journalTestRepository, "imp-journal")
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.Record(JournalItem{ItemKey: "cmd-t1", Resource: "task", SourceID: "issue/t1", Status: "applied", EventIDs: []string{"ev-cmd-t1"}}); err != nil {
		t.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		t.Fatal(err)
	}
	intact, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	// A journal is pinned to one batch of one repository.
	if _, err := OpenJournal(path, journalTestRepository, "imp-other"); err == nil {
		t.Fatal("a journal must refuse a foreign batch")
	}

	// A torn tail — crash between write and sync — is truncated, and the item
	// whose outcome is unknown is simply not recorded.
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.WriteString(`{"item_key":"cmd-t2","resour`); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenJournal(path, journalTestRepository, "imp-journal")
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if reopened.CompletedCount() != 1 {
		t.Fatalf("completed=%d", reopened.CompletedCount())
	}
	if _, done := reopened.Completed("cmd-t2"); done {
		t.Fatal("a torn record must not count as done")
	}
	restored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(restored) != string(intact) {
		t.Fatalf("torn tail not truncated:\n%q\nwant\n%q", restored, intact)
	}
}
