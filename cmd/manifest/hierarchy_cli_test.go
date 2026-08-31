package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestHierarchyCLIStableJSONTextAndDryRunClose(t *testing.T) {
	path := seedHierarchyCLIIndex(t)
	childrenRaw, err := runHierarchyCLI("task", "children", "bd-a1b2c3d4", "--json", "--index-db", path, "--repo-addr", "repo")
	if err != nil {
		t.Fatal(err)
	}
	var children taskChildrenEnvelope
	if err := json.Unmarshal([]byte(childrenRaw), &children); err != nil {
		t.Fatal(err)
	}
	if children.Schema != "nostrig.task-children.v1" || children.Repository != "repo" || children.ActiveGeneration != "generation" ||
		children.HierarchyDigest == "" || !children.Evidence.Authoritative || children.Root.Key.TaskID != "blocked" ||
		!reflect.DeepEqual(hierarchyCLIIDs(children.Results), []string{"blocked-done", "blocked-open"}) {
		t.Fatalf("children=%#v", children)
	}
	childrenText, err := runHierarchyCLI("task", "children", "blocked", "--index-db", path, "--repo-addr", "repo")
	if err != nil || childrenText != "blocked-done\tblocked\t1\tclosed\tblocked-done\nblocked-open\tblocked\t1\topen\tblocked-open\n" {
		t.Fatalf("children text=%q err=%v", childrenText, err)
	}

	statusRaw, err := runHierarchyCLI("epic", "status", "blocked", "--json", "--index-db", path, "--repo-addr", "repo")
	if err != nil {
		t.Fatal(err)
	}
	var status epicStatusEnvelope
	if err := json.Unmarshal([]byte(statusRaw), &status); err != nil {
		t.Fatal(err)
	}
	if status.Schema != "nostrig.epic-status.v1" || status.HierarchyDigest == "" || status.Result.Rollup.TotalDescendantCount != 2 ||
		status.Result.Rollup.ProgressPPM != 500_000 || !reflect.DeepEqual(status.Result.Rollup.BlockingDescendantIDs, []string{"blocked-open"}) {
		t.Fatalf("status=%#v", status)
	}

	eligibleRaw, err := runHierarchyCLI("epic", "close-eligible", "--json", "--index-db", path, "--repo-addr", "repo")
	if err != nil {
		t.Fatal(err)
	}
	var eligible epicCloseEligibleEnvelope
	if err := json.Unmarshal([]byte(eligibleRaw), &eligible); err != nil {
		t.Fatal(err)
	}
	if eligible.Schema != "nostrig.epic-close-eligible.v1" || eligible.ActiveGeneration != "generation" || eligible.HierarchyDigest == "" ||
		len(eligible.Results) != 2 || eligible.Results[0].Eligibility.Root.Key.TaskID != "blocked" || eligible.Results[0].Eligibility.Eligible ||
		eligible.Results[1].Eligibility.Root.Key.TaskID != "eligible" || !eligible.Results[1].Eligibility.Eligible {
		t.Fatalf("eligibility=%#v", eligible)
	}

	dryRunRaw, err := runHierarchyCLI("epic", "close-eligible", "--close", "--dry-run", "--json", "--index-db", path, "--repo-addr", "repo",
		"--recipient", fmt.Sprintf("%064x", 2))
	if err != nil {
		t.Fatal(err)
	}
	var dryRun epicCloseEligibleEnvelope
	if err := json.Unmarshal([]byte(dryRunRaw), &dryRun); err != nil {
		t.Fatal(err)
	}
	if dryRun.Results[0].Mutation != nil || dryRun.Results[1].Mutation == nil || !dryRun.Results[1].Mutation.DryRun || dryRun.Results[1].Mutation.Event == nil {
		t.Fatalf("dry-run outcomes=%#v", dryRun.Results)
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(dryRun.Results[1].Mutation.Event.Content), &request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "epic/close-eligible" || request.Params["expected_generation"] != "generation" || request.Params["expected_hierarchy_digest"] == "" {
		t.Fatalf("close request=%#v", request)
	}
}

func TestEpicCloseCLIRejectsIncompleteCloseAndMutationFlagsWithoutClose(t *testing.T) {
	path := seedHierarchyCLIIndex(t)
	_, err := runHierarchyCLI("epic", "close-eligible", "--close", "--allow-incomplete", "--index-db", path, "--repo-addr", "repo")
	if commandErrorExitCode(err) != exitUsage {
		t.Fatalf("allow-incomplete close exit=%d err=%v", commandErrorExitCode(err), err)
	}
	_, err = runHierarchyCLI("epic", "close-eligible", "--dry-run", "--index-db", path, "--repo-addr", "repo")
	if commandErrorExitCode(err) != exitUsage || !strings.Contains(err.Error(), "requires --close") {
		t.Fatalf("mutation without close exit=%d err=%v", commandErrorExitCode(err), err)
	}
}

func runHierarchyCLI(args ...string) (string, error) {
	cmd := newRootCmd()
	cmd.SetArgs(args)
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.Execute()
	return output.String(), err
}

func seedHierarchyCLIIndex(t *testing.T) string {
	t.Helper()
	path := t.TempDir() + "/hierarchy.db"
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	states := []protocol.TaskStateV3{
		hierarchyCLIState("blocked", "", "epic", protocol.StatusUnstarted, "open", "bd-a1b2c3d4"),
		hierarchyCLIState("blocked-done", "blocked", "task", protocol.StatusCompleted, "closed", "bd-a1b2c3d4.1"),
		hierarchyCLIState("blocked-open", "blocked", "task", protocol.StatusUnstarted, "open", "bd-a1b2c3d4.2"),
		hierarchyCLIState("eligible", "", "epic", protocol.StatusUnstarted, "open", "bd-e1e2e3e4"),
		hierarchyCLIState("eligible-done", "eligible", "task", protocol.StatusCompleted, "closed", "bd-e1e2e3e4.1"),
	}
	ctx := context.Background()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{Repository: "repo", GenerationID: "generation",
			Status: indexstore.GenerationStaging, Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC()}); err != nil {
			return err
		}
		for i, state := range states {
			if _, err := tx.ReplaceTaskProjection(ctx, hierarchyCLIRecord(t, state, i+1), 0); err != nil {
				return err
			}
		}
		key := indexstore.CursorKey{Repository: "repo", Relay: "wss://relay.example", Stream: indexstore.RelayStreamOperations, FilterDigest: "filter"}
		if err := tx.PutCoverage(ctx, indexstore.Coverage{Key: key, NetworkState: indexstore.CompletenessComplete,
			SemanticState: indexstore.CompletenessComplete, ScanGeneration: "generation", ObservedAt: time.Unix(2, 0).UTC()}); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, "repo", "generation", "")
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func hierarchyCLIState(id, parent, issueType string, category protocol.StatusCategory, status, alias string) protocol.TaskStateV3 {
	return protocol.TaskStateV3{ID: id, Title: id, Repository: "repo", ParentID: parent, Epic: parent,
		IssueType: issueType, StatusCategory: category, Status: status, Aliases: []string{alias},
		Metadata: map[string]string{protocol.DisplayAliasMetadataKey: alias}}
}

func hierarchyCLIRecord(t *testing.T, state protocol.TaskStateV3, revision int) indexstore.TaskRecord {
	t.Helper()
	checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: "repo",
		ProtocolVersion: "3", MaterializerVersion: "test", CompatibilityRevision: fmt.Sprintf("%064x", revision), Task: state})
	if err != nil {
		t.Fatal(err)
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{Key: indexstore.TaskKey{Repository: "repo", TaskID: state.ID},
		ProjectionGeneration: "generation", CheckpointJSON: checkpoint, MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion: "3", MaterializerVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func hierarchyCLIIDs(nodes []indexer.TaskHierarchyNode) []string {
	ids := make([]string, len(nodes))
	for i := range nodes {
		ids[i] = nodes[i].Key.TaskID
	}
	return ids
}
