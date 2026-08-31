package indexer

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestHierarchyServicesDirectRecursiveRollupAndEligibility(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, t.TempDir()+"/index.db", sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := int64(10)
	states := []protocol.TaskStateV3{
		hierarchyState("root", "", "epic", protocol.StatusUnstarted, "open", "bd-a1b2c3d4"),
		hierarchyState("nested", "root", "epic", protocol.StatusStarted, "in_progress", "bd-a1b2c3d4.1"),
		hierarchyState("done", "nested", "task", protocol.StatusCompleted, "closed", "bd-a1b2c3d4.1.1"),
		hierarchyState("canceled", "root", "task", protocol.StatusCanceled, "canceled", "bd-a1b2c3d4.2"),
		hierarchyState("deleted", "root", "task", protocol.StatusCompleted, "closed", "bd-a1b2c3d4.3"),
		hierarchyState("archived", "root", "task", protocol.StatusCompleted, "closed", "bd-a1b2c3d4.4"),
		hierarchyState("eligible", "", "epic", protocol.StatusUnstarted, "open", "bd-e1e2e3e4"),
		hierarchyState("eligible-done", "eligible", "task", protocol.StatusCompleted, "closed", "bd-e1e2e3e4.1"),
		hierarchyState("eligible-canceled", "eligible", "task", protocol.StatusCanceled, "canceled", "bd-e1e2e3e4.2"),
	}
	states[4].DeletedAt = &now
	states[5].ArchivedAt = &now
	seedHierarchyStore(t, store, "repo", "generation", states, true)

	direct, err := ReadTaskChildren(ctx, store, indexstore.HierarchyQuery{Repository: "repo", RootTaskID: "bd-a1b2c3d4", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if !direct.Evidence.Authoritative || direct.Root.Key.TaskID != "root" || direct.Proof.TaskCount != 4 {
		t.Fatalf("direct result=%#v", direct)
	}
	gotDirect := hierarchyNodeIDs(direct.Nodes)
	wantDirect := []string{"archived", "canceled", "nested"}
	if !reflect.DeepEqual(gotDirect, wantDirect) {
		t.Fatalf("direct IDs=%v want=%v", gotDirect, wantDirect)
	}

	recursive, err := ReadTaskChildren(ctx, store, indexstore.HierarchyQuery{
		Repository: "repo", RootTaskID: "root", Recursive: true, IncludeDeleted: true, Limit: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := hierarchyNodeIDs(recursive.Nodes); !reflect.DeepEqual(got, []string{"archived", "canceled"}) || recursive.NextCursor == "" {
		t.Fatalf("recursive first page=%v cursor=%q", got, recursive.NextCursor)
	}
	second, err := ReadTaskChildren(ctx, store, indexstore.HierarchyQuery{
		Repository: "repo", RootTaskID: "root", Recursive: true, IncludeDeleted: true, Limit: 2, Cursor: recursive.NextCursor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := hierarchyNodeIDs(second.Nodes); !reflect.DeepEqual(got, []string{"deleted", "nested"}) || second.Proof.HierarchyDigest != recursive.Proof.HierarchyDigest {
		t.Fatalf("recursive second page=%v proof=%#v", got, second.Proof)
	}

	status, err := ReadEpicStatus(ctx, store, EpicStatusQuery{Repository: "repo", RootTaskID: "bd-a1b2c3d4"})
	if err != nil {
		t.Fatal(err)
	}
	rollup := status.Rollup
	if rollup.DirectDescendantCount != 4 || rollup.TotalDescendantCount != 5 || rollup.MaximumDepth != 2 ||
		rollup.StartedCount != 1 || rollup.CompletedCount != 3 || rollup.CanceledCount != 1 ||
		rollup.DeletedCount != 1 || rollup.ArchivedCount != 1 || rollup.CompletedNumerator != 1 ||
		rollup.ActionableDenominator != 2 || rollup.ProgressPPM != 500_000 ||
		!reflect.DeepEqual(rollup.BlockingDescendantIDs, []string{"archived", "deleted", "nested"}) {
		t.Fatalf("rollup=%#v", rollup)
	}
	ineligible, err := ReadEpicCloseEligibility(ctx, store, EpicEligibilityQuery{Repository: "repo", RootTaskID: "root"})
	if err != nil {
		t.Fatal(err)
	}
	if ineligible.Eligible {
		t.Fatalf("root unexpectedly eligible: %#v", ineligible)
	}
	gotReasons := make([]string, 0, len(ineligible.Reasons))
	for _, reason := range ineligible.Reasons {
		gotReasons = append(gotReasons, string(reason.Code)+":"+reason.TaskID)
	}
	wantReasons := []string{"archived_descendant:archived", "deleted_descendant:deleted", "open_descendant:nested"}
	if !reflect.DeepEqual(gotReasons, wantReasons) {
		t.Fatalf("reasons=%v want=%v", gotReasons, wantReasons)
	}
	eligible, err := ReadEpicCloseEligibility(ctx, store, EpicEligibilityQuery{Repository: "repo", RootTaskID: "bd-e1e2e3e4"})
	if err != nil || !eligible.Eligible || len(eligible.Reasons) != 0 {
		t.Fatalf("eligible=%#v err=%v", eligible, err)
	}
}

func TestHierarchyEvidenceRemainsNonauthoritativeWhenCoverageIsIncomplete(t *testing.T) {
	ctx := context.Background()
	store, err := sqlite.Open(ctx, t.TempDir()+"/index.db", sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	seedHierarchyStore(t, store, "repo", "generation", []protocol.TaskStateV3{
		hierarchyState("root", "", "epic", protocol.StatusUnstarted, "open", ""),
		hierarchyState("done", "root", "task", protocol.StatusCompleted, "closed", ""),
	}, false)
	result, err := ReadEpicCloseEligibility(ctx, store, EpicEligibilityQuery{Repository: "repo", RootTaskID: "root", AllowIncomplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if result.Eligible || result.Evidence.Authoritative || len(result.Reasons) != 1 || result.Reasons[0].Code != EligibilityEvidenceIncomplete {
		t.Fatalf("incomplete result=%#v", result)
	}
}

func hierarchyState(id, parent, issueType string, category protocol.StatusCategory, status, alias string) protocol.TaskStateV3 {
	state := protocol.TaskStateV3{ID: id, Title: id, Repository: "repo", ParentID: parent, Epic: parent,
		IssueType: issueType, StatusCategory: category, Status: status}
	if alias != "" {
		state.Aliases = []string{alias}
		state.Metadata = map[string]string{protocol.DisplayAliasMetadataKey: alias}
	}
	return state
}

func seedHierarchyStore(t *testing.T, store indexstore.Store, repository, generation string, states []protocol.TaskStateV3, complete bool) {
	t.Helper()
	ctx := context.Background()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		g := indexstore.GenerationRecord{Repository: repository, GenerationID: generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC()}
		if err := tx.CreateGeneration(ctx, g); err != nil {
			return err
		}
		for i, state := range states {
			record := hierarchyTestRecord(t, generation, state, i+1)
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		if complete {
			key := indexstore.CursorKey{Repository: repository, Relay: "wss://relay.example", Stream: indexstore.RelayStreamOperations, FilterDigest: "filter"}
			if err := tx.PutCoverage(ctx, indexstore.Coverage{Key: key, NetworkState: indexstore.CompletenessComplete,
				SemanticState: indexstore.CompletenessComplete, ScanGeneration: generation, ObservedAt: time.Unix(2, 0).UTC()}); err != nil {
				return err
			}
		}
		return tx.ActivateGeneration(ctx, repository, generation, "")
	}); err != nil {
		t.Fatal(err)
	}
}

func hierarchyTestRecord(t *testing.T, generation string, state protocol.TaskStateV3, ordinal int) indexstore.TaskRecord {
	t.Helper()
	checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: state.Repository,
		ProtocolVersion: "3", MaterializerVersion: "test", CompatibilityRevision: hexRevision(ordinal), Task: state})
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{Key: indexstore.TaskKey{Repository: state.Repository, TaskID: state.ID},
		ProjectionGeneration: generation, CheckpointJSON: checkpoint, MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion: "3", MaterializerVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func hierarchyNodeIDs(nodes []TaskHierarchyNode) []string {
	ids := make([]string, len(nodes))
	for i := range nodes {
		ids[i] = nodes[i].Key.TaskID
	}
	return ids
}

func hexRevision(value int) string { return fmt.Sprintf("%064x", value) }
