package beads

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	memoryreducer "github.com/chebizarro/nostrig/internal/memory"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestAnalyzeMemoryCompensationRestoresExactPriorState(t *testing.T) {
	beforeID, importedID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	before := protocol.MemoryAppendPayload{Schema: protocol.SchemaMemoryAppendV1, Action: protocol.MemoryActionRemember,
		MemoryID: "mem-" + strings.Repeat("c", 64), Key: "key", Scope: protocol.MemoryScopeRepository, ScopeRef: "repo", Owner: strings.Repeat("d", 64), Body: "before", Sensitivity: protocol.MemorySensitivityInternal}
	imported := before
	imported.Body = "imported"
	basisJSON, _ := json.Marshal(memoryreducer.ReplayBasis{Repository: "repo", MemoryID: before.MemoryID, Operations: []memoryreducer.OperationRecord{
		{EventID: beforeID, CreatedAt: 1, Payload: before},
		{EventID: importedID, CreatedAt: 2, Parents: []string{beforeID}, Payload: imported},
	}})
	record := &indexstore.MemoryRecord{Key: indexstore.MemoryKey{Repository: "repo", MemoryID: before.MemoryID},
		Snapshot: protocol.MemorySnapshotV1{WinnerEventID: importedID}, ReplayBasisJSON: basisJSON, Completeness: indexstore.CompletenessComplete}
	contribution := indexstore.ImportContributionRecord{Repository: "repo", BatchID: "imp-x", EventID: importedID, Domain: protocol.DomainMemory, MemoryID: before.MemoryID}
	analysis, err := analyzeMemoryCompensation(record, contribution, "imp-x")
	if err != nil {
		t.Fatal(err)
	}
	if analysis.Status != materializer.CompensationPlanned || analysis.InversePayload == nil || analysis.InversePayload.Body != "before" {
		t.Fatalf("analysis=%#v", analysis)
	}
	record.Snapshot.WinnerEventID = strings.Repeat("e", 64)
	analysis, err = analyzeMemoryCompensation(record, contribution, "imp-x")
	if err != nil || analysis.Status != materializer.CompensationSkipped || analysis.Reason != materializer.ReasonAlreadySuperseded {
		t.Fatalf("superseded analysis=%#v err=%v", analysis, err)
	}
}

type revertExecutorFixture struct {
	prepareTaskErr error
	applyCalls     int
}

func (f *revertExecutorFixture) PrepareTaskRevert(context.Context, PlannedTaskRevert) (PreparedImportOperation, error) {
	return PreparedImportOperation{}, f.prepareTaskErr
}
func (f *revertExecutorFixture) ApplyTaskRevert(context.Context, PlannedTaskRevert) (AppliedImportOperation, error) {
	f.applyCalls++
	return AppliedImportOperation{}, nil
}
func (f *revertExecutorFixture) PrepareMemoryRevert(context.Context, PlannedMemoryRevert) (PreparedImportOperation, error) {
	return PreparedImportOperation{}, nil
}
func (f *revertExecutorFixture) ApplyMemoryRevert(context.Context, PlannedMemoryRevert) (AppliedImportOperation, error) {
	f.applyCalls++
	return AppliedImportOperation{}, nil
}

func TestExecuteRevertPreparesEverythingBeforeApply(t *testing.T) {
	fixture := &revertExecutorFixture{prepareTaskErr: errors.New("policy rejected")}
	plan := RevertPlan{Repository: "repo", OriginalBatchID: "imp-x", RevertBatchID: "rev-x", GenerationToken: "g", PlanDigest: "digest",
		Executable: true, Evidence: ExportEvidence{Authoritative: true},
		Tasks: []PlannedTaskRevert{{TaskID: "task", OriginalEventIDs: []string{"event", "comment-event"}, At: time.Unix(1, 0)}},
		Records: []RevertRecord{
			{ResourceKind: "task", ResourceID: "task", OriginalEventID: "event", Status: materializer.CompensationPlanned, InverseEventIDs: []string{}},
			{ResourceKind: "comment", ResourceID: "comment-event", OriginalEventID: "comment-event", Status: materializer.CompensationPlanned, InverseEventIDs: []string{}},
		}}
	report, err := ExecuteRevert(context.Background(), plan, fixture, false)
	if err != nil {
		t.Fatal(err)
	}
	if report.Executable || fixture.applyCalls != 0 || report.Counts.Conflicts != 2 {
		t.Fatalf("report=%#v applyCalls=%d", report, fixture.applyCalls)
	}
}

func TestRevertFailureReasonPreservesStableConflictKinds(t *testing.T) {
	cases := map[string]materializer.CompensationReason{
		"task conflict: stale_import_base":                          materializer.ReasonStaleProjection,
		"memory conflict: resource_missing":                         materializer.ReasonResourceMissing,
		"task conflict: missing_exact_basis":                        materializer.ReasonMissingExactBasis,
		"caller is not authorized by the current repository policy": materializer.ReasonPolicyRejected,
	}
	for message, want := range cases {
		if got := revertFailureReason(errors.New(message)); got != want {
			t.Fatalf("message=%q got=%q want=%q", message, got, want)
		}
	}
}

func TestRevertBatchIDIsRepositoryScopedAndDeterministic(t *testing.T) {
	left := revertBatchID("repo-a", "imp-x")
	if left != revertBatchID("repo-a", "imp-x") || left == revertBatchID("repo-b", "imp-x") || !strings.HasPrefix(left, "rev-") || len(left) != 68 {
		t.Fatalf("revert IDs left=%q other=%q", left, revertBatchID("repo-b", "imp-x"))
	}
}
