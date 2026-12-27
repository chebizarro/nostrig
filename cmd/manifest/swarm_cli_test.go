package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/dependency"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestSwarmValidateCLIStableJSONAndText(t *testing.T) {
	path := seedSwarmCLIIndex(t, false)
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	output, err := runSwarmCLI("swarm", "validate", "bd-a1b2c3d4", "--json", "--repo-addr", cliDependencyRepository, "--index-db", path,
		"--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	var envelope swarmValidationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Schema != "nostrig.swarm-validation.v1" || envelope.Repository != cliDependencyRepository || envelope.GenerationID != "generation" ||
		envelope.RootTaskID != "blocked" || envelope.HierarchyDigest == "" || !envelope.Valid || !envelope.Connected ||
		!reflect.DeepEqual(swarmCLINodeIDs(envelope.Nodes), []string{"blocked", "blocked-done", "blocked-open"}) {
		t.Fatalf("envelope=%#v", envelope)
	}
	if len(envelope.Waves) != 2 || !reflect.DeepEqual(envelope.Waves[0].TaskIDs, []string{"blocked-done", "blocked-open"}) ||
		!reflect.DeepEqual(envelope.Waves[1].TaskIDs, []string{"blocked"}) {
		t.Fatalf("waves=%#v", envelope.Waves)
	}
	text, err := runSwarmCLI("swarm", "validate", "blocked", "--repo-addr", cliDependencyRepository, "--index-db", path,
		"--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(text, "proof\t"+cliDependencyRepository+"\tgeneration\t") || !strings.Contains(text, "node\tblocked-open\tblocked\t1\ttask") ||
		!strings.Contains(text, "wave\t1\tblocked\t\n") || !strings.Contains(text, "readiness\tblocked\texcluded\tstructural_container") ||
		!strings.Contains(text, "readiness\tblocked-done\texcluded\tstatus_not_ready") {
		t.Fatalf("text=%s", text)
	}
}

func TestSwarmValidateCLIInvalidGraphEmitsReportAndConflict(t *testing.T) {
	path := seedSwarmCLIIndex(t, true)
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	output, err := runSwarmCLI("swarm", "validate", "root", "--json", "--repo-addr", cliDependencyRepository, "--index-db", path,
		"--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z")
	if commandErrorExitCode(err) != exitConflict {
		t.Fatalf("exit=%d err=%v", commandErrorExitCode(err), err)
	}
	var envelope swarmValidationEnvelope
	if decodeErr := json.Unmarshal([]byte(output), &envelope); decodeErr != nil {
		t.Fatalf("decode invalid report: %v\n%s", decodeErr, output)
	}
	if envelope.Valid || len(envelope.Cycles) != 1 || len(envelope.Waves) != 0 ||
		!reflect.DeepEqual(envelope.Cycles[0].Path, []string{"child", "root", "child"}) {
		t.Fatalf("invalid envelope=%#v", envelope)
	}
}

func TestSwarmValidateCLIIncompleteRequiresAllowance(t *testing.T) {
	path := seedSwarmCLIIndex(t, false)
	policy := writeSwarmPolicy(t, cliDependencyRepository)
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	key := indexstore.CursorKey{Repository: cliDependencyRepository, Relay: "wss://relay.example", Stream: indexstore.RelayStreamOperations, FilterDigest: "filter"}
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(context.Background(), indexstore.Coverage{Key: key, NetworkState: indexstore.CompletenessComplete,
			SemanticState: indexstore.CompletenessPendingParents, ScanGeneration: "generation", ObservedAt: time.Unix(3, 0).UTC()})
	}); err != nil {
		t.Fatal(err)
	}
	store.Close()

	output, err := runSwarmCLI("swarm", "validate", "blocked", "--json", "--repo-addr", cliDependencyRepository, "--index-db", path,
		"--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z")
	if commandErrorExitCode(err) != exitIncomplete || output != "" {
		t.Fatalf("unqualified output=%q exit=%d err=%v", output, commandErrorExitCode(err), err)
	}
	output, err = runSwarmCLI("swarm", "validate", "blocked", "--json", "--allow-incomplete", "--repo-addr", cliDependencyRepository, "--index-db", path,
		"--dependency-policy", policy, "--at", "2026-08-30T12:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	var envelope swarmValidationEnvelope
	if err := json.Unmarshal([]byte(output), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Valid || envelope.Completeness != indexstore.CompletenessPendingParents || len(envelope.Findings) == 0 || envelope.Findings[0].Code != "dependency_incomplete" {
		t.Fatalf("qualified incomplete=%#v", envelope)
	}
}

func runSwarmCLI(args ...string) (string, error) {
	cmd := newRootCmd()
	cmd.SetArgs(args)
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	err := cmd.Execute()
	return output.String(), err
}

func writeSwarmPolicy(t testing.TB, repository string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "swarm-policy.json")
	body := `{
  "schema":"manifest.dependency-policy.v1",
  "repository":"` + repository + `",
  "relations":[
    {"relation":"blocks","acyclic":true,"affects_readiness":true,"missing_target_behavior":"blocking","allowed_gate_modes":["none"]},
    {"relation":"parent-child","acyclic":true,"affects_readiness":false,"missing_target_behavior":"advisory","allowed_gate_modes":["none"]}
  ],
  "ready_status_categories":["backlog","started","triage","unstarted"],
  "canceled_target_satisfies":true,
  "require_review_gate":false,
  "require_quality_gate":false,
  "require_claim_resolver":false
}`
	if _, err := dependency.DecodePolicy([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func seedSwarmCLIIndex(t *testing.T, cycle bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "swarm.db")
	store, err := indexsqlite.Open(context.Background(), path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var records []indexstore.TaskRecord
	if cycle {
		edge := protocol.TaskDependency{EdgeID: "child-blocks-root", Source: "child", Target: "root", Type: "blocks"}
		records = []indexstore.TaskRecord{
			swarmCLIRecord(t, "root", "", "epic", protocol.StatusUnstarted, "open", "bd-root", nil, 1),
			swarmCLIRecord(t, "child", "root", "task", protocol.StatusUnstarted, "open", "bd-root.1", []protocol.TaskDependency{edge}, 2),
		}
	} else {
		records = []indexstore.TaskRecord{
			swarmCLIRecord(t, "blocked", "", "epic", protocol.StatusUnstarted, "open", "bd-a1b2c3d4", nil, 1),
			swarmCLIRecord(t, "blocked-done", "blocked", "task", protocol.StatusCompleted, "closed", "bd-a1b2c3d4.1", nil, 2),
			swarmCLIRecord(t, "blocked-open", "blocked", "task", protocol.StatusUnstarted, "open", "bd-a1b2c3d4.2", nil, 3),
		}
	}
	ctx := context.Background()
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{Repository: cliDependencyRepository, GenerationID: "generation", Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, StartedAt: time.Unix(1, 0).UTC()}); err != nil {
			return err
		}
		for _, record := range records {
			if _, err := tx.ReplaceTaskProjection(ctx, record, 0); err != nil {
				return err
			}
		}
		key := indexstore.CursorKey{Repository: cliDependencyRepository, Relay: "wss://relay.example", Stream: indexstore.RelayStreamOperations, FilterDigest: "filter"}
		if err := tx.PutCoverage(ctx, indexstore.Coverage{Key: key, NetworkState: indexstore.CompletenessComplete,
			SemanticState: indexstore.CompletenessComplete, ScanGeneration: "generation", ObservedAt: time.Unix(2, 0).UTC()}); err != nil {
			return err
		}
		return tx.ActivateGeneration(ctx, cliDependencyRepository, "generation", "")
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func swarmCLIRecord(t *testing.T, id, parent, issueType string, category protocol.StatusCategory, status, alias string, edges []protocol.TaskDependency, revision int) indexstore.TaskRecord {
	t.Helper()
	frontier := []string{}
	state := protocol.TaskStateV3{ID: id, Title: id, Repository: cliDependencyRepository, ParentID: parent, Epic: parent,
		IssueType: issueType, StatusCategory: category, Status: status, Aliases: []string{alias}, Dependencies: edges,
		Metadata: map[string]string{protocol.DisplayAliasMetadataKey: alias}}
	checkpoint, err := json.Marshal(protocol.TaskCheckpointV3{Schema: protocol.SchemaTaskCheckpointV3, Repository: cliDependencyRepository,
		ProtocolVersion: "3", MaterializerVersion: "test", CompatibilityRevision: fmt.Sprintf("%064x", revision),
		Frontier: frontier, FrontierDigest: protocol.FrontierDigest(frontier), Task: state})
	if err != nil {
		t.Fatal(err)
	}
	key := indexstore.TaskKey{Repository: cliDependencyRepository, TaskID: id}
	dependencies := make([]indexstore.DependencyRecord, 0, len(edges))
	for _, edge := range edges {
		body, err := json.Marshal(edge)
		if err != nil {
			t.Fatal(err)
		}
		dependencies = append(dependencies, indexstore.DependencyRecord{Source: key, EdgeID: edge.EdgeID, TargetTaskID: edge.Target, Type: edge.Type, CanonicalJSON: body})
	}
	record, err := indexstore.CanonicalTaskRecord(indexstore.TaskRecord{Key: key, ProjectionGeneration: "generation", CheckpointJSON: checkpoint,
		Frontier: frontier, Dependencies: dependencies, MaterializerCompleteness: indexstore.CompletenessComplete,
		ProtocolVersion: "3", MaterializerVersion: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func swarmCLINodeIDs(nodes []dependency.SwarmNode) []string {
	ids := make([]string, len(nodes))
	for i := range nodes {
		ids[i] = nodes[i].TaskID
	}
	return ids
}
