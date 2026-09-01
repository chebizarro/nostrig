package cliapp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/taskfabric"
)

func TestBuildMutationCommandResolvesThroughTheRegistry(t *testing.T) {
	recipient := "b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac"
	event, err := BuildMutationCommand(OpTaskClaim, recipient, map[string]any{"task_id": "t1"}, time.Unix(0, 0).UTC())
	if err != nil {
		t.Fatalf("BuildMutationCommand: %v", err)
	}
	var request struct {
		Method string `json:"method"`
	}
	if err := json.Unmarshal([]byte(event.Content), &request); err != nil {
		t.Fatalf("decode request: %v", err)
	}
	if request.Method != "task/claim" {
		t.Fatalf("method = %q, want task/claim", request.Method)
	}
}

// A method name the CLI does not expose must not be addressable.
func TestBuildMutationCommandRejectsUnknownOperations(t *testing.T) {
	recipient := "b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac"
	_, err := BuildMutationCommand("task-obliterate", recipient, nil, time.Unix(0, 0).UTC())
	if Classify(err) != ErrorUsage {
		t.Fatalf("Classify = %q, want usage (err %v)", Classify(err), err)
	}
}

func TestBuildMutationCommandRequiresAValidRecipient(t *testing.T) {
	for _, recipient := range []string{"", "  ", "not-hex"} {
		_, err := BuildMutationCommand(OpTaskClaim, recipient, nil, time.Unix(0, 0).UTC())
		if Classify(err) != ErrorUsage {
			t.Errorf("recipient %q: Classify = %q, want usage", recipient, Classify(err))
		}
	}
}

// A dry run never contacts a relay and never needs a signer, so it must succeed
// with neither configured.
func TestDryRunNeitherPublishesNorSigns(t *testing.T) {
	runtime := NewRuntime(Dependencies{})
	result, err := runtime.ExecuteMutation(context.Background(), MutationRequest{
		CLIOperation: OpTaskClose, DryRun: true,
		Recipient: "b376f853477ef86774315e8bb27e960b622f98d30b752a2d6c7db895c3f21cac",
		Params:    map[string]any{"task_id": "t1"},
	})
	if err != nil {
		t.Fatalf("ExecuteMutation: %v", err)
	}
	if result.Event == nil {
		t.Fatal("a dry run must return the request event")
	}
	if result.RequestEventID != "" || result.PublishedEventID != "" {
		t.Fatal("a dry run must not report publication identifiers")
	}
}

func TestRemoteRejectionClassification(t *testing.T) {
	cases := []struct {
		message string
		code    int
		want    ErrorKind
	}{
		{"stale_revision", 0, ErrorConflict},
		{"already_claimed by another worker", 0, ErrorConflict},
		{"edge conflict detected", 0, ErrorConflict},
		{"task not found", 0, ErrorNotFound},
		{"evidence is incomplete", 0, ErrorIncomplete},
		{"policy forbids this transition", 0, ErrorRejected},
		{"lease held", taskfabric.ConflictErrorCode, ErrorConflict},
	}
	for _, testCase := range cases {
		err := RemoteRejection(testCase.message, testCase.code)
		if got := Classify(err); got != testCase.want {
			t.Errorf("%q: Classify = %q, want %q", testCase.message, got, testCase.want)
		}
		if !strings.Contains(err.Error(), "remote command rejected") {
			t.Errorf("%q: message should name the rejection, got %q", testCase.message, err.Error())
		}
	}
}

func TestValidateMutationACK(t *testing.T) {
	valid := strings.Repeat("a", 64)
	// Non-task operations carry their own payload shapes and are not checked.
	if err := ValidateMutationACK("memory-remember", nil); err != nil {
		t.Errorf("non-task ACK must not be checked, got %v", err)
	}
	payload := json.RawMessage(`{"event_id":"` + valid + `","revision":"` + valid + `"}`)
	if err := ValidateMutationACK("task.close", payload); err != nil {
		t.Errorf("a consistent task ACK must pass, got %v", err)
	}
	mismatched := json.RawMessage(`{"event_id":"` + valid + `","revision":"` + strings.Repeat("b", 64) + `"}`)
	if err := ValidateMutationACK("task.close", mismatched); err == nil {
		t.Error("event_id and revision must agree")
	}
	if err := ValidateMutationACK("task.close", nil); err == nil {
		t.Error("a missing task ACK payload must be rejected")
	}
}

func TestEvidenceIDsFromResult(t *testing.T) {
	raw := json.RawMessage(`{"evidence_id":"a","evidence_ids":["b","c"],"acceptance_evidence_ids":["c","d"]}`)
	got := EvidenceIDsFromResult(raw)
	if strings.Join(got, ",") != "a,b,c,d" {
		t.Fatalf("evidence = %v, want a,b,c,d deduplicated in order", got)
	}
	if EvidenceIDsFromResult(json.RawMessage(`not json`)) != nil {
		t.Error("an undecodable payload must yield no evidence")
	}
}

func TestNormalizeEdgeDefaultsToBlocks(t *testing.T) {
	edge, err := NormalizeEdge(EdgeSpec{Target: "task-two"})
	if err != nil {
		t.Fatalf("NormalizeEdge: %v", err)
	}
	if edge["type"] != "blocks" {
		t.Fatalf("default type = %v, want blocks", edge["type"])
	}
	if _, present := edge["gate_mode"]; present {
		t.Error("the default gate mode must be omitted rather than serialized")
	}
}

func TestNormalizeEdgeRejectsInvalidVocabulary(t *testing.T) {
	if _, err := NormalizeEdge(EdgeSpec{Target: "task-two", Type: "wat"}); Classify(err) != ErrorUsage {
		t.Errorf("unknown relation must be a usage error, got %v", err)
	}
	if _, err := NormalizeEdge(EdgeSpec{Target: ""}); Classify(err) != ErrorUsage {
		t.Errorf("empty target must be a usage error, got %v", err)
	}
}

func TestDecodeEdgeJSONRejectsUnknownFields(t *testing.T) {
	if _, err := DecodeEdgeJSON(`{"target":"t","type":"blocks","bogus":1}`); err == nil {
		t.Fatal("an unknown edge field must be rejected rather than ignored")
	}
	if _, err := DecodeEdgeJSON(`not json`); err == nil {
		t.Fatal("a non-object edge must be rejected")
	}
	spec, err := DecodeEdgeJSON(`{"target":"t","type":"blocks","metadata":{"k":"v"}}`)
	if err != nil {
		t.Fatalf("DecodeEdgeJSON: %v", err)
	}
	if spec.Metadata["k"] != "v" {
		t.Errorf("metadata = %v", spec.Metadata)
	}
}

func TestTaskParamsRequiresAnIdentifier(t *testing.T) {
	if _, err := TaskParams(TaskMutationRequest{}); Classify(err) != ErrorUsage {
		t.Fatalf("Classify = %q, want usage", Classify(err))
	}
	params, err := TaskParams(TaskMutationRequest{TaskID: "task:t1", BaseEventID: "rev"})
	if err != nil {
		t.Fatalf("TaskParams: %v", err)
	}
	if params["task_id"] != "t1" {
		t.Errorf("the task: prefix must be stripped, got %v", params["task_id"])
	}
	if params["base_event_id"] != "rev" {
		t.Errorf("base_event_id = %v", params["base_event_id"])
	}
}

func TestCommentParamsRequiresABody(t *testing.T) {
	if _, err := CommentParams(CommentMutationRequest{TaskID: "t1"}); Classify(err) != ErrorUsage {
		t.Fatalf("an empty comment must be refused, got %v", err)
	}
}

func TestForgetParamsRequiresAResolvedMemory(t *testing.T) {
	if _, err := ForgetParams(MemoryMutationRequest{Key: "k"}); Classify(err) != ErrorUsage {
		t.Fatalf("forget must not proceed without a resolved memory ID, got %v", err)
	}
}

func TestRelaysWithEnvPrefersExplicitRelays(t *testing.T) {
	t.Setenv("NOSTR_RELAYS", "wss://env.example")
	if got := RelaysWithEnv([]string{"wss://flag.example"}); strings.Join(got, ",") != "wss://flag.example" {
		t.Fatalf("relays = %v, want the explicit flag only", got)
	}
	if got := RelaysWithEnv(nil); strings.Join(got, ",") != "wss://env.example" {
		t.Fatalf("relays = %v, want the environment fallback", got)
	}
}

func TestMergeStringsDeduplicates(t *testing.T) {
	if got := MergeStrings([]string{"a", "b"}, []string{"b", "c", " "}); strings.Join(got, ",") != "a,b,c" {
		t.Fatalf("merged = %v", got)
	}
}
