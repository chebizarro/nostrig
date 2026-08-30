package acceptance

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	beadsrender "github.com/chebizarro/nostrig/internal/beads"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type scenarioContract struct {
	Version string   `json:"version"`
	Actors  []string `json:"actors"`
	Steps   []struct {
		ID        int      `json:"id"`
		Actor     string   `json:"actor"`
		Operation string   `json:"operation"`
		Expected  string   `json:"expected"`
		Evidence  []string `json:"evidence"`
	} `json:"steps"`
}

type commentAcceptanceAuthorizer struct{}

func (commentAcceptanceAuthorizer) decision() indexer.AuthorizationResult {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{
			materializer.CapabilityCommentModeration, materializer.CapabilityMutation,
		}},
		PolicyRevision: "policy-1",
	}
}

func (a commentAcceptanceAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.decision(), nil
}

func (a commentAcceptanceAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.decision(), nil
}

func TestCommentsMigrationExportAndRebuildAcceptance(t *testing.T) {
	ctx := context.Background()
	migrationSecret, authorSecret, moderatorSecret := gonostr.Generate(), gonostr.Generate(), gonostr.Generate()
	migrationSigner, _ := nip34.NewPrivateKeySigner(migrationSecret.Hex())
	authorSigner, _ := nip34.NewPrivateKeySigner(authorSecret.Hex())
	moderatorSigner, _ := nip34.NewPrivateKeySigner(moderatorSecret.Hex())
	repository := nip34.RepoAddress(migrationSecret.Public().Hex(), "comments-acceptance")
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policy := taskfabric.PolicyReference{Coordinate: "30910:" + migrationSecret.Public().Hex() + ":" + policyD, EventID: strings.Repeat("e", 64)}
	config := materializer.Config{ProtocolVersion: "3", MaterializerVersion: "comments-acceptance"}
	allow := materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation}}
	moderate := materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{materializer.CapabilityCommentModeration, materializer.CapabilityMutation}}

	legacy := &beadspb.Export{Issues: []*beadspb.Issue{{
		Id: "task-comments", Title: "comment acceptance", Status: beadspb.Status_STATUS_OPEN, Repository: repository,
		Comments: []*beadspb.Comment{
			{Id: "legacy-imported", IssueId: "task-comments", Author: "Legacy Alice", Text: "legacy imported body", CreatedAt: timestamppb.New(time.Unix(10, 0))},
			{Id: "legacy-retained", IssueId: "task-comments", Author: "Legacy Bob", Text: "legacy retained body", CreatedAt: timestamppb.New(time.Unix(11, 0))},
		},
	}}}
	seedIssue := &beadspb.Issue{Id: "task-comments", Title: "comment acceptance", Status: beadspb.Status_STATUS_OPEN, Repository: repository}
	base, err := taskfabric.PlanTaskMutation(ctx, taskfabric.TaskMutationPlanRequest{
		Intent: taskfabric.TaskMutationIntent{CommandID: "seed", Repository: repository, Desired: seedIssue, Policy: policy, At: time.Unix(100, 0).UTC()},
		Config: config, Signer: migrationSigner, Authorization: allow,
	})
	if err != nil {
		t.Fatal(err)
	}
	imports, err := taskfabric.BuildLegacyCommentImportRequests(legacy, "batch-acceptance", time.Unix(101, 0).UTC(), map[string]taskfabric.PolicyReference{repository: policy})
	if err != nil {
		t.Fatal(err)
	}
	imports = imports[:1]
	imported, err := planAcceptanceComment(ctx, base, imports[0], config, migrationSigner, allow)
	if err != nil {
		t.Fatal(err)
	}
	importedID := imported.Operations[0].Event.ID.Hex()
	nativeRequest := taskfabric.CommentMutationRequest{
		CommandID: "native", Repository: repository, TaskID: "task-comments", At: time.Unix(102, 0).UTC(), Policy: policy,
		Payload: protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, ParentID: importedID, Body: "native original"},
	}
	native, err := planAcceptanceComment(ctx, imported, nativeRequest, config, authorSigner, allow)
	if err != nil {
		t.Fatal(err)
	}
	nativeID := native.Operations[0].Event.ID.Hex()
	noteRequest := taskfabric.CommentMutationRequest{
		CommandID: "note", Repository: repository, TaskID: "task-comments", At: time.Unix(103, 0).UTC(), Policy: policy,
		Payload: protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeNote, Body: "live note"},
	}
	note, err := planAcceptanceComment(ctx, native, noteRequest, config, authorSigner, allow)
	if err != nil {
		t.Fatal(err)
	}
	editRequest := taskfabric.CommentMutationRequest{
		CommandID: "edit", Repository: repository, TaskID: "task-comments", At: time.Unix(104, 0).UTC(), Policy: policy,
		Payload: protocol.CommentAppendPayload{Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment, CommentID: nativeID, Body: "native edited"},
	}
	edit, err := planAcceptanceComment(ctx, note, editRequest, config, authorSigner, allow)
	if err != nil {
		t.Fatal(err)
	}
	deleteRequest := taskfabric.CommentMutationRequest{
		CommandID: "delete", Repository: repository, TaskID: "task-comments", At: time.Unix(104, 0).UTC(), Policy: policy,
		Payload: protocol.CommentAppendPayload{Action: protocol.CommentActionDelete, Mode: protocol.CommentModeComment, CommentID: nativeID},
	}
	deleted, err := planAcceptanceComment(ctx, note, deleteRequest, config, moderatorSigner, moderate)
	if err != nil {
		t.Fatal(err)
	}

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "comments.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	idx, err := indexer.New(store, commentAcceptanceAuthorizer{}, nil, indexer.Options{Materializer: config})
	if err != nil {
		t.Fatal(err)
	}
	var events []*gonostr.Event
	for index := range base.Operations {
		events = append(events, &base.Operations[index].Event)
	}
	// Delete-before-edit exercises the concurrent terminal permutation.
	for _, bundle := range []*taskfabric.MutationBundle{imported, native, note, deleted, edit} {
		events = append(events, &bundle.Operations[0].Event)
	}
	for _, event := range events {
		raw, _ := json.Marshal(event)
		result, err := idx.Ingest(ctx, indexer.SourceEnvelope{
			Relay: "wss://relay.example", Event: event, Raw: raw, Encoding: indexstore.RawEncodingCanonicalNostrJSON,
			Stream: indexstore.RelayStreamOperations, FilterDigest: indexstore.DigestBytes([]byte("comments-acceptance")),
			ScanGeneration: "scan-acceptance", ReceivedAt: time.Unix(200, 0).UTC(),
		})
		if err != nil || (result.Status != indexer.IngestApplied && result.Status != indexer.IngestDuplicate) {
			t.Fatalf("ingest %s status=%s err=%v", event.ID.Hex(), result.Status, err)
		}
	}
	key := indexstore.TaskKey{Repository: repository, TaskID: "task-comments"}
	beforeTask, found, err := idx.Task(ctx, key)
	if err != nil || !found {
		t.Fatalf("task before rebuild found=%v err=%v", found, err)
	}
	beforeComments, found, err := idx.Comments(ctx, key, indexstore.CommentQuery{IncludeDeleted: true})
	if err != nil || !found || len(beforeComments.Comments) != 3 {
		t.Fatalf("comments before rebuild found=%v err=%v result=%#v", found, err, beforeComments)
	}
	var importedProjection, deletedProjection *indexstore.CommentProjection
	for index := range beforeComments.Comments {
		projection := &beforeComments.Comments[index]
		if projection.Current.ID == importedID {
			importedProjection = projection
		}
		if projection.Current.ID == nativeID {
			deletedProjection = projection
		}
	}
	if importedProjection == nil || importedProjection.Current.Creator != migrationSecret.Public().Hex() || importedProjection.Current.AssertedAuthor != "Legacy Alice" || importedProjection.Current.Import == nil || importedProjection.Current.Import.Source != taskfabric.LegacyCommentImportSource {
		t.Fatalf("imported rich projection=%#v", importedProjection)
	}
	if deletedProjection == nil || !deletedProjection.Current.Deleted || len(deletedProjection.Revisions) != 3 {
		t.Fatalf("deleted rich projection=%#v", deletedProjection)
	}
	firstDir := t.TempDir()
	if err := beadsrender.NewRenderer(firstDir).RenderExportWithComments(ctx, legacy, idx, beadsrender.CommentExportOptions{}); err != nil {
		t.Fatal(err)
	}
	firstJSONL, _ := os.ReadFile(filepath.Join(firstDir, ".beads", "issues.jsonl"))

	rebuild, err := idx.RebuildRepository(ctx, repository, indexer.RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !rebuild.Activated {
		t.Fatalf("rebuild=%#v err=%v", rebuild, err)
	}
	afterTask, found, err := idx.Task(ctx, key)
	if err != nil || !found || beforeTask.CommentsDigest != afterTask.CommentsDigest || beforeTask.CommentRevisionsDigest != afterTask.CommentRevisionsDigest {
		t.Fatalf("task after rebuild found=%v err=%v before=%#v after=%#v", found, err, beforeTask, afterTask)
	}
	secondDir := t.TempDir()
	if err := beadsrender.NewRenderer(secondDir).RenderExportWithComments(ctx, legacy, idx, beadsrender.CommentExportOptions{}); err != nil {
		t.Fatal(err)
	}
	secondJSONL, _ := os.ReadFile(filepath.Join(secondDir, ".beads", "issues.jsonl"))
	if !reflect.DeepEqual(firstJSONL, secondJSONL) {
		t.Fatalf("joined JSONL changed across rebuild:\n%s\n%s", firstJSONL, secondJSONL)
	}
	var exported struct {
		Comments []struct{ ID, Author, Text, Created string } `json:"comments"`
	}
	if err := json.Unmarshal(firstJSONL, &exported); err != nil {
		t.Fatal(err)
	}
	if len(exported.Comments) != 3 || exported.Comments[0].ID != "legacy-imported" || exported.Comments[0].Author != "Legacy Alice" || exported.Comments[1].ID != "legacy-retained" || exported.Comments[2].Text != "live note" {
		t.Fatalf("joined comments=%#v JSON=%s", exported.Comments, firstJSONL)
	}
	if err := taskfabric.ValidateLegacyCommentCutover(legacy, nil, true); err != nil {
		t.Fatal(err)
	}
	for _, bundle := range []*taskfabric.MutationBundle{imported, native, note, edit, deleted} {
		for _, body := range []string{"legacy imported body", "legacy retained body", "native original", "native edited", "live note"} {
			if strings.Contains(bundle.CompatibilityEvent.Content, body) || strings.Contains(bundle.CheckpointEvent.Content, body) {
				t.Fatalf("comment body %q leaked into checkpoint or V2 event", body)
			}
		}
	}
	compatibility, err := nip34.ParseTaskStateEvent(deleted.CompatibilityEvent)
	if err != nil || len(compatibility.Comments) != 0 || compatibility.GetCommentCount() != 1 {
		t.Fatalf("compatibility projection=%#v err=%v", compatibility, err)
	}
}

func planAcceptanceComment(ctx context.Context, current *taskfabric.MutationBundle, request taskfabric.CommentMutationRequest, config materializer.Config, signer nip34.Signer, authorization materializer.AuthorizationDecision) (*taskfabric.MutationBundle, error) {
	return taskfabric.PlanCommentMutation(ctx, taskfabric.CommentMutationPlanRequest{
		Mutation: request, Config: config, Signer: signer, Authorization: authorization,
		CurrentCheckpointEvent: current.CheckpointEvent,
		CurrentCheckpointAuthorization: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		ReplayBasis: &current.ResultReplayBasis,
	})
}

func TestThreeAgentAcceptanceContract(t *testing.T) {
	data, err := os.ReadFile("contracts/three-agent-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract scenarioContract
	if err := json.Unmarshal(data, &contract); err != nil {
		t.Fatal(err)
	}
	if contract.Version != "nostrig-three-agent/v1" {
		t.Fatalf("unsupported contract version %q", contract.Version)
	}
	declared := map[string]bool{}
	for _, actor := range contract.Actors {
		declared[strings.ToLower(strings.TrimSpace(actor))] = true
	}
	for _, actor := range []string{"stew", "netward", "gus"} {
		if !declared[actor] {
			t.Errorf("contract omits actor %s", actor)
		}
	}
	if len(contract.Steps) != 14 {
		t.Fatalf("steps=%d, want 14", len(contract.Steps))
	}
	required := map[string]bool{
		"create_and_assign":             false,
		"receive_and_ack":               false,
		"atomic_claim":                  false,
		"competing_claim":               false,
		"block_with_evidence":           false,
		"resolve_reassign_or_unblock":   false,
		"complete_and_request_review":   false,
		"record_review_and_quality":     false,
		"unauthorized_close":            false,
		"authorized_close":              false,
		"independent_state_convergence": false,
		"restart_service_and_relay":     false,
		"replay_all_commands":           false,
		"verify_nonduplicated_evidence": false,
	}
	for i, step := range contract.Steps {
		if step.ID != i+1 {
			t.Errorf("step %d has id %d", i+1, step.ID)
		}
		if !declared[strings.ToLower(step.Actor)] {
			t.Errorf("step %d uses undeclared actor %q", step.ID, step.Actor)
		}
		if strings.TrimSpace(step.Expected) == "" || len(step.Evidence) == 0 {
			t.Errorf("step %d lacks expected outcome or evidence", step.ID)
		}
		if _, ok := required[step.Operation]; ok {
			required[step.Operation] = true
		} else {
			t.Errorf("step %d has unknown operation %q", step.ID, step.Operation)
		}
	}
	for operation, present := range required {
		if !present {
			t.Errorf("contract omits milestone %q", operation)
		}
	}
}
