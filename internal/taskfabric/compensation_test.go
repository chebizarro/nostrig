package taskfabric

import (
	"context"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"google.golang.org/protobuf/proto"
)

func TestSignedCompensationPreservesUnrelatedPostImportEdit(t *testing.T) {
	signer, err := nip34.NewPrivateKeySigner(gonostr.Generate().Hex())
	if err != nil {
		t.Fatal(err)
	}
	config := materializer.Config{ProtocolVersion: "3", MaterializerVersion: "revert-acceptance"}
	baseIntent := compilerIntent(compilerTestIssue())
	base, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{Intent: baseIntent, Config: config, Signer: signer, Authorization: allowA1Mutation()})
	if err != nil {
		t.Fatal(err)
	}

	const originalBatch = "imp-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	importedIssue := proto.Clone(base.ResultIssue).(*beadspb.Issue)
	importedIssue.Description = "batch description"
	importedIssue.Labels = []string{"batch-label"}
	importIntent := TaskMutationIntent{CommandID: strings.Repeat("1", 64), Repository: base.Repository, Desired: importedIssue,
		Policy: baseIntent.Policy, At: baseIntent.At.Add(time.Second), ReplayBasis: &base.ResultReplayBasis,
		Import: &protocol.ImportMetadata{BatchID: originalBatch, Source: "beads.v1.0.3", SourceID: "issue/task-1"}}
	imported, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{Intent: importIntent, Config: config, Signer: signer,
		Authorization: allowA1Mutation(), CurrentCheckpointEvent: base.CheckpointEvent, CurrentCheckpointAuthorization: allowA1Mutation()})
	if err != nil {
		t.Fatal(err)
	}

	editedIssue := proto.Clone(imported.ResultIssue).(*beadspb.Issue)
	editedIssue.Title = "unrelated post-import edit"
	editIntent := TaskMutationIntent{CommandID: strings.Repeat("2", 64), Repository: base.Repository, Desired: editedIssue,
		Policy: baseIntent.Policy, At: baseIntent.At.Add(2 * time.Second), ReplayBasis: &imported.ResultReplayBasis}
	edited, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{Intent: editIntent, Config: config, Signer: signer,
		Authorization: allowA1Mutation(), CurrentCheckpointEvent: imported.CheckpointEvent, CurrentCheckpointAuthorization: allowA1Mutation()})
	if err != nil {
		t.Fatal(err)
	}

	revertBatch := RevertBatchID(base.Repository, originalBatch)
	analysis, err := AnalyzeTaskCompensation(edited.ResultReplayBasis, originalBatch, revertBatch)
	if err != nil {
		t.Fatal(err)
	}
	planned := 0
	for _, outcome := range analysis.Outcomes {
		if outcome.Status == CompensationPlanned {
			planned++
		}
	}
	if planned != 2 {
		t.Fatalf("planned inverses=%d outcomes=%#v", planned, analysis.Outcomes)
	}
	compensated, _, err := PlanTaskCompensation(context.Background(), TaskCompensationPlanRequest{
		CommandID: strings.Repeat("3", 64), Repository: base.Repository, TaskID: base.TaskID,
		OriginalBatchID: originalBatch, RevertBatchID: revertBatch, ExpectedPlanDigest: analysis.PlanDigest,
		At: baseIntent.At.Add(3 * time.Second), Policy: baseIntent.Policy, Config: config, Signer: signer, Authorization: allowA1Mutation(),
		CurrentCheckpointEvent: edited.CheckpointEvent, CurrentCheckpointAuthorization: allowA1Mutation(), ReplayBasis: edited.ResultReplayBasis,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := compensated.ResultCheckpoint.Task.Title; got != "unrelated post-import edit" {
		t.Fatalf("post-import title edit lost: %q", got)
	}
	if got := compensated.ResultCheckpoint.Task.Description; got != "body" {
		t.Fatalf("description=%q want prior body", got)
	}
	if len(compensated.ResultCheckpoint.Task.Labels) != 0 {
		t.Fatalf("batch label survived: %v", compensated.ResultCheckpoint.Task.Labels)
	}
	for _, prepared := range compensated.Operations {
		operation, err := protocol.ValidateOperationEvent(&prepared.Event)
		if err != nil {
			t.Fatal(err)
		}
		if operation.Import == nil || operation.Import.BatchID != revertBatch || operation.Import.Source != RevertImportSource || !strings.HasPrefix(operation.Import.SourceID, originalBatch+"/") {
			t.Fatalf("inverse provenance=%#v", operation.Import)
		}
	}
}

func TestCreatedTaskWithPostBatchEditIsNotDeleted(t *testing.T) {
	batch, revert := "imp-created", "rev-created"
	titleID, editID := strings.Repeat("a", 64), strings.Repeat("b", 64)
	basis := materializer.ReplayBasis{Version: materializer.ReplayBasisVersion, Nodes: []materializer.ReplayNode{
		{Context: materializer.OperationContext{EventID: titleID, CreatedAt: 1, Operation: protocol.Operation{Domain: protocol.DomainTask, Op: protocol.OpFieldSet, Field: "title", Value: []byte(`"created"`), Import: &protocol.ImportMetadata{BatchID: batch, Source: "beads.v1.0.3", SourceID: "issue/x"}}}},
		{Context: materializer.OperationContext{EventID: editID, CreatedAt: 2, Operation: protocol.Operation{Domain: protocol.DomainTask, Op: protocol.OpFieldSet, Field: "description", Value: []byte(`"later"`), Parents: []string{titleID}}}},
	}}
	analysis, err := AnalyzeTaskCompensation(basis, batch, revert)
	if err != nil {
		t.Fatal(err)
	}
	if len(analysis.Outcomes) != 1 || analysis.Outcomes[0].Status != CompensationConflict || analysis.Outcomes[0].Reason != ReasonTaskCreateHasPostBatchEdits {
		t.Fatalf("outcomes=%#v", analysis.Outcomes)
	}
}
