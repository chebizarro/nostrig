package beads

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestIndexExportSourceUsesOneQualifiedProjectionAndExistingJoinRules(t *testing.T) {
	store := seedIndexExportStore(t, true)
	defer store.Close()
	snapshot, err := (IndexExportSource{Store: store}).Snapshot(context.Background(), exportTestRepository, time.Unix(100, 0), true)
	if err != nil {
		t.Fatal(err)
	}
	if !snapshot.Evidence.Authoritative || snapshot.GenerationID != "generation-1" || len(snapshot.Issues) != 2 {
		t.Fatalf("snapshot evidence/identity=%#v", snapshot)
	}
	var issueIndex int
	if snapshot.Issues[0].ID == "task-b" {
		issueIndex = 0
	} else {
		issueIndex = 1
	}
	issue := snapshot.Issues[issueIndex]
	if issue.Metadata[AliasMetadataKey] != `["bd-a1b2c3d4","legacy-z"]` ||
		issue.Metadata[protocol.DisplayAliasMetadataKey] != "bd-a1b2c3d4" {
		t.Fatalf("alias metadata=%#v", issue.Metadata)
	}
	if len(issue.Labels) != 2 || issue.Labels[0] != "alpha" || issue.Labels[1] != "zeta" {
		t.Fatalf("labels=%#v", issue.Labels)
	}
	if len(issue.Comments) != 2 || issue.Comments[0].Text != "native wins" || issue.Comments[1].Text != "note body" {
		t.Fatalf("joined comments=%#v", issue.Comments)
	}
	if len(snapshot.Comments) != 2 || snapshot.Comments[0].Mode != "" || snapshot.Comments[1].Mode != "note" {
		t.Fatalf("full comments=%#v", snapshot.Comments)
	}
	if len(snapshot.Memories) != 2 || !strings.HasPrefix(snapshot.Memories[0].Key, "shared~") ||
		!strings.HasPrefix(snapshot.Memories[1].Key, "shared~") || snapshot.Memories[0].Key == snapshot.Memories[1].Key {
		t.Fatalf("memory collisions=%#v", snapshot.Memories)
	}
}

func TestIndexExportSourceAndListBatchesUseImmutableImportContributions(t *testing.T) {
	store := seedIndexExportStore(t, true)
	defer store.Close()
	ctx := context.Background()
	eventID := strings.Repeat("e", 64)
	batchID := "imp-" + strings.Repeat("d", 64)
	raw := []byte(`{"id":"` + eventID + `"}`)
	record := indexstore.ValidEventRecord{EventID: eventID, Kind: protocol.KindOperation, PubKey: strings.Repeat("f", 64), CreatedAt: 10,
		Repository: exportTestRepository, TaskID: "task-a", OperationDomain: protocol.DomainTask, OperationSelector: protocol.OpFieldSet,
		Import: &protocol.ImportMetadata{BatchID: batchID, Source: MemoryImportSource, SourceID: "issue/task-a"}, Raw: raw,
		RawDigest: indexstore.DigestBytes(raw), Encoding: indexstore.RawEncodingCanonicalNostrJSON, InputSequence: 9, FirstSeenAt: time.Unix(10, 0).UTC()}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error { _, err := tx.PutValidEvent(ctx, record); return err }); err != nil {
		t.Fatal(err)
	}
	snapshot, err := (IndexExportSource{Store: store}).Snapshot(ctx, exportTestRepository, time.Unix(100, 0), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Batches) != 1 || snapshot.Batches[0].BatchID != batchID || snapshot.Batches[0].TaskOperationCount != 1 || snapshot.Batches[0].SourceDigest != strings.Repeat("d", 64) {
		t.Fatalf("batches=%#v", snapshot.Batches)
	}
	report, err := ListImportBatches(ctx, store, exportTestRepository)
	if err != nil {
		t.Fatal(err)
	}
	if report.Schema != ImportBatchesReportSchema || len(report.Batches) != 1 || report.Batches[0].OperationIDs[0] != eventID {
		t.Fatalf("report=%#v", report)
	}

	revertEventID := strings.Repeat("a", 64)
	revertBatchID := "rev-" + strings.Repeat("b", 64)
	revertRaw := []byte(`{"id":"` + revertEventID + `"}`)
	revertRecord := indexstore.ValidEventRecord{EventID: revertEventID, Kind: protocol.KindOperation, PubKey: strings.Repeat("f", 64), CreatedAt: 11,
		Repository: exportTestRepository, TaskID: "task-a", OperationDomain: protocol.DomainTask, OperationSelector: protocol.OpFieldSet,
		Import: &protocol.ImportMetadata{BatchID: revertBatchID, Source: materializer.RevertImportSource, SourceID: batchID + "/" + eventID}, Raw: revertRaw,
		RawDigest: indexstore.DigestBytes(revertRaw), Encoding: indexstore.RawEncodingCanonicalNostrJSON, InputSequence: 10, FirstSeenAt: time.Unix(11, 0).UTC()}
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error { _, err := tx.PutValidEvent(ctx, revertRecord); return err }); err != nil {
		t.Fatal(err)
	}
	report, err = ListImportBatches(ctx, store, exportTestRepository)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Batches) != 2 || report.Batches[1].BatchID != revertBatchID || report.Batches[1].TaskOperationCount != 1 || report.Batches[1].RevertOperationCount != 1 {
		t.Fatalf("report with revert=%#v", report)
	}
}

func TestIndexExportSourceRejectsUnprovenCoverageBeforeOutput(t *testing.T) {
	store := seedIndexExportStore(t, false)
	defer store.Close()
	var output strings.Builder
	_, err := Export(context.Background(), IndexExportSource{Store: store}, &output,
		ExportOptions{Repository: exportTestRepository, EvaluatedAt: exportTestTime})
	if err == nil || output.Len() != 0 {
		t.Fatalf("unproven coverage err=%v output=%q", err, output.String())
	}
}

func seedIndexExportStore(t *testing.T, complete bool) indexstore.Store {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, t.TempDir()+"/export.db", indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	states := []protocol.TaskStateV3{
		{ID: "task-a", Title: "Alpha", Status: "open", StatusCategory: protocol.StatusUnstarted, Repository: exportTestRepository},
		{ID: "task-b", Title: "Beta", Status: "in_progress", StatusCategory: protocol.StatusStarted, Repository: exportTestRepository,
			Labels: []string{"zeta", "alpha"}, Aliases: []string{"legacy-z", "bd-a1b2c3d4", "bd-a1b2c3d4"},
			Metadata:     map[string]string{protocol.DisplayAliasMetadataKey: "bd-a1b2c3d4"},
			Dependencies: []protocol.TaskDependency{{EdgeID: "edge-1", Source: "task-b", Target: "task-a", Type: "blocks"}}},
	}
	taskRecords := make([]indexstore.TaskRecord, 0, len(states))
	for index, state := range states {
		taskRecords = append(taskRecords, exportIndexTaskRecord(t, state, index+1))
	}

	nativeID := strings.Repeat("a", 64)
	importedID := strings.Repeat("b", 64)
	noteID := strings.Repeat("c", 64)
	assertedAt := int64(1)
	importMetadata := &protocol.ImportMetadata{BatchID: "batch", Source: "cascadia.task-state.v2", SourceID: nativeID}
	taskRecords[1].Comments = []indexstore.CommentRecord{
		{Task: taskRecords[1].Key, ID: importedID, Mode: protocol.CommentModeComment, Creator: "migration", CreatedAt: 5,
			CurrentRevisionID: importedID, Body: "imported loses", AssertedAuthor: "legacy", AssertedCreatedAt: &assertedAt, Import: importMetadata},
		{Task: taskRecords[1].Key, ID: noteID, Mode: protocol.CommentModeNote, Creator: "carol", CreatedAt: 2,
			CurrentRevisionID: noteID, Body: "note body"},
		{Task: taskRecords[1].Key, ID: nativeID, Mode: protocol.CommentModeComment, Creator: "bob", CreatedAt: 1,
			CurrentRevisionID: nativeID, Body: "native wins"},
	}
	taskRecords[1].CommentRevisions = []indexstore.CommentRevisionRecord{
		{Task: taskRecords[1].Key, CommentID: importedID, RevisionEventID: importedID, Action: protocol.CommentActionCreate,
			Mode: protocol.CommentModeComment, Signer: "migration", CreatedAt: 5, Body: "imported loses",
			AssertedAuthor: "legacy", AssertedCreatedAt: &assertedAt, Import: importMetadata},
		{Task: taskRecords[1].Key, CommentID: noteID, RevisionEventID: noteID, Action: protocol.CommentActionCreate,
			Mode: protocol.CommentModeNote, Signer: "carol", CreatedAt: 2, Body: "note body"},
		{Task: taskRecords[1].Key, CommentID: nativeID, RevisionEventID: nativeID, Action: protocol.CommentActionCreate,
			Mode: protocol.CommentModeComment, Signer: "bob", CreatedAt: 1, Body: "native wins"},
	}
	taskRecords[1], err = indexstore.CanonicalTaskRecord(taskRecords[1])
	if err != nil {
		store.Close()
		t.Fatal(err)
	}

	memories := []indexstore.MemoryRecord{
		exportIndexMemoryRecord(t, "shared", strings.Repeat("3", 64), strings.Repeat("d", 64), "Second", "body"),
		exportIndexMemoryRecord(t, "shared", strings.Repeat("4", 64), strings.Repeat("e", 64), "", "first"),
	}

	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{Repository: exportTestRepository, GenerationID: "generation-1",
			Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC()}); err != nil {
			return err
		}
		for _, record := range taskRecords {
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		for _, record := range memories {
			if _, err := tx.ReplaceMemoryProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		state := indexstore.CompletenessStale
		if complete {
			state = indexstore.CompletenessComplete
		}
		key := indexstore.CursorKey{Repository: exportTestRepository, Relay: "wss://relay.example", Stream: indexstore.RelayStreamOperations, FilterDigest: "filter"}
		if err := tx.PutCoverage(ctx, indexstore.Coverage{Key: key, NetworkState: state, SemanticState: state,
			ScanGeneration: "generation-1", ObservedAt: time.Unix(2, 0).UTC()}); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, exportTestRepository, "generation-1", "")
	}); err != nil {
		store.Close()
		t.Fatal(err)
	}
	return store
}

func exportIndexMemoryRecord(t *testing.T, key, owner, winner, title, body string) indexstore.MemoryRecord {
	t.Helper()
	memoryID, err := protocol.MemoryID(exportTestRepository, protocol.MemoryAppendPayload{
		Key: key, Scope: protocol.MemoryScopeRepository, ScopeRef: exportTestRepository, Owner: owner,
	})
	if err != nil {
		t.Fatal(err)
	}
	frontier := []string{winner}
	policyD, err := protocol.BuildDValue("policy", exportTestRepository, "current")
	if err != nil {
		t.Fatal(err)
	}
	snapshot := protocol.MemorySnapshotV1{
		Schema: protocol.SchemaMemorySnapshotV1, Repository: exportTestRepository,
		Policy:        "30910:" + strings.Repeat("2", 64) + ":" + policyD,
		PolicyEventID: strings.Repeat("f", 64), MemoryID: memoryID, Key: key,
		Scope: protocol.MemoryScopeRepository, ScopeRef: exportTestRepository, Owner: owner,
		Title: title, Body: body, Sensitivity: protocol.MemorySensitivityInternal,
		CreatedAt: 1, UpdatedAt: 1, WinnerEventID: winner, Frontier: frontier,
		FrontierDigest: protocol.FrontierDigest(frontier), Completeness: protocol.MemoryCompletenessComplete,
	}
	record, err := indexstore.CanonicalMemoryRecord(indexstore.MemoryRecord{
		Key: indexstore.MemoryKey{Repository: exportTestRepository, MemoryID: memoryID}, ProjectionGeneration: "generation-1",
		Snapshot: snapshot, Frontier: frontier, Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func exportIndexTaskRecord(t *testing.T, state protocol.TaskStateV3, revision int) indexstore.TaskRecord {
	t.Helper()
	checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: exportTestRepository,
		ProtocolVersion: "3", MaterializerVersion: "test", CompatibilityRevision: fmt.Sprintf("%064x", revision), Task: state})
	if err != nil {
		t.Fatal(err)
	}
	key := indexstore.TaskKey{Repository: exportTestRepository, TaskID: state.ID}
	dependencies := make([]indexstore.DependencyRecord, 0, len(state.Dependencies))
	for _, dependency := range state.Dependencies {
		raw, err := json.Marshal(dependency)
		if err != nil {
			t.Fatal(err)
		}
		dependencies = append(dependencies, indexstore.DependencyRecord{Source: key, EdgeID: dependency.EdgeID,
			TargetTaskID: dependency.Target, Type: dependency.Type, CanonicalJSON: raw})
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{Key: key, ProjectionGeneration: "generation-1",
		CheckpointJSON: checkpoint, Dependencies: dependencies, MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion: "3", MaterializerVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return record
}
