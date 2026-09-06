package taskfabric

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestCommentRegistryRolesAndLegacyPath(t *testing.T) {
	for _, method := range []string{"task/comment-add", "task/comment-edit", "task/comment-delete", "task/note-add"} {
		wantRoles := commentWriteRoles()
		if method == "task/comment-add" {
			wantRoles = guestCommentRoles()
		}
		// comment:write admits exactly comment-add and note-add, so those two
		// descriptors also carry the derived app ceiling. edit and delete are
		// moderation and stay outside every profile.
		if method == "task/comment-add" || method == "task/note-add" {
			wantRoles = append(append([]Role(nil), wantRoles...), RoleIntegrationBot)
		}
		descriptor, ok := methodDescriptor(method)
		if !ok || descriptor.Mutation != MutationComment || !reflect.DeepEqual(descriptor.AllowedRoles, wantRoles) {
			t.Fatalf("descriptor %s = %#v", method, descriptor)
		}
	}
	for _, role := range []Role{RoleAdmin, RoleOperator, RoleMaintainer, RoleDispatcher, RoleWorker, RoleReviewer, RoleReadOnly} {
		h := &Handler{ACL: map[string]CallerPolicy{"caller": {Roles: []Role{role}}}}
		want := role == RoleAdmin || role == RoleMaintainer
		if got := h.callerCanModerateComments(context.Background(), "caller", "30617:owner:repo", nil, time.Unix(1, 0)); got != want {
			t.Errorf("role %s moderation=%v want=%v", role, got, want)
		}
	}
	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{
		"task-1": {Id: "task-1", Title: "task", Metadata: &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": "30617:owner:repo"}}},
	}, queues: map[string][]string{}}
	request, _ := nip34.BuildContextVMCommand("task/comment-add", "server", map[string]string{
		"task_id": "task-1", "base_event_id": strings.Repeat("a", 64), "body": "hello",
	}, time.Unix(1, 0))
	request.ID, request.PubKey = testID(90), testPubKey(1)
	response, err := testHandler(ledger).HandleIntent(context.Background(), request, time.Unix(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(response.Content, "requires V3 dual-write preparation") {
		t.Fatalf("legacy response=%s", response.Content)
	}
}

func TestPlanCommentMutationProducesOneCausalOperationAndBodyFreeV2(t *testing.T) {
	secret := gonostr.Generate()
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	config := materializer.Config{ProtocolVersion: "3", MaterializerVersion: "comment-test"}
	baseIntent := compilerIntent(compilerTestIssue())
	base, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: baseIntent, Config: config, Signer: signer, Authorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	at := baseIntent.At.Add(time.Second)
	request := CommentMutationPlanRequest{
		Mutation: CommentMutationRequest{
			CommandID: strings.Repeat("c", 64), Repository: base.Repository, TaskID: base.TaskID,
			BaseEventID: base.CompatibilityEvent.ID.Hex(), At: at, Policy: baseIntent.Policy,
			Payload: protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "hello"},
		},
		Config: config, Signer: signer, Authorization: allowA1Mutation(),
		CurrentCheckpointEvent: base.CheckpointEvent, CurrentCheckpointAuthorization: allowA1Mutation(), ReplayBasis: &base.ResultReplayBasis,
	}
	first, err := PlanCommentMutation(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	second, err := PlanCommentMutation(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	firstJSON, _ := json.Marshal(first)
	secondJSON, _ := json.Marshal(second)
	if string(firstJSON) != string(secondJSON) {
		t.Fatal("identical comment planning inputs produced different bundles")
	}
	if len(first.Operations) != 1 || first.ResultIssue.GetCommentCount() != 1 || len(first.ResultIssue.Comments) != 0 {
		t.Fatalf("comment bundle = %#v", first)
	}
	op, err := protocol.ValidateOperationEvent(&first.Operations[0].Event)
	if err != nil {
		t.Fatal(err)
	}
	if op.Domain != protocol.DomainComment || op.Op != protocol.OpCommentAppend || !reflect.DeepEqual(op.Parents, base.ExpectedFrontier) {
		t.Fatalf("operation = %#v, base frontier=%v", op, base.ExpectedFrontier)
	}
	parsed, err := nip34.ParseTaskStateEvent(first.CompatibilityEvent)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.GetCommentCount() != 1 || len(parsed.Comments) != 0 {
		t.Fatalf("compatibility issue embedded comments: %#v", parsed)
	}
}

func TestPlanCommentMutationRequiresCreatorOrModeration(t *testing.T) {
	creatorSecret, moderatorSecret := gonostr.Generate(), gonostr.Generate()
	creator, _ := nip34.NewPrivateKeySigner(creatorSecret.Hex())
	moderator, _ := nip34.NewPrivateKeySigner(moderatorSecret.Hex())
	config := materializer.Config{ProtocolVersion: "3", MaterializerVersion: "comment-auth-test"}
	intent := compilerIntent(compilerTestIssue())
	base, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{Intent: intent, Config: config, Signer: creator, Authorization: allowA1Mutation()})
	if err != nil {
		t.Fatal(err)
	}
	create, err := PlanCommentMutation(context.Background(), CommentMutationPlanRequest{
		Mutation: CommentMutationRequest{CommandID: strings.Repeat("1", 64), Repository: base.Repository, TaskID: base.TaskID, At: intent.At.Add(time.Second), Policy: intent.Policy,
			Payload: protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "owner"}},
		Config: config, Signer: creator, Authorization: allowA1Mutation(), CurrentCheckpointEvent: base.CheckpointEvent,
		CurrentCheckpointAuthorization: allowA1Mutation(), ReplayBasis: &base.ResultReplayBasis,
	})
	if err != nil {
		t.Fatal(err)
	}
	target := create.Operations[0].Event.ID.Hex()
	editRequest := CommentMutationPlanRequest{
		Mutation: CommentMutationRequest{CommandID: strings.Repeat("2", 64), Repository: base.Repository, TaskID: base.TaskID, At: intent.At.Add(2 * time.Second), Policy: intent.Policy,
			Payload: protocol.CommentAppendPayload{Action: protocol.CommentActionEdit, Mode: protocol.CommentModeComment, CommentID: target, Body: "moderated"}},
		Config: config, Signer: moderator, Authorization: allowA1Mutation(), CurrentCheckpointEvent: create.CheckpointEvent,
		CurrentCheckpointAuthorization: allowA1Mutation(), ReplayBasis: &create.ResultReplayBasis,
	}
	if _, err := PlanCommentMutation(context.Background(), editRequest); err == nil || !strings.Contains(err.Error(), "comment-moderation") {
		t.Fatalf("non-owner edit error = %v", err)
	}
	editRequest.Authorization.Capabilities = append(editRequest.Authorization.Capabilities, materializer.CapabilityCommentModeration)
	sortCapabilities := cleanAuthorityCapabilities(editRequest.Authorization.Capabilities)
	editRequest.Authorization.Capabilities = sortCapabilities
	if _, err := PlanCommentMutation(context.Background(), editRequest); err != nil {
		t.Fatalf("moderated edit failed: %v", err)
	}
}
