package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
)

func TestTaskCommentAddDryRunUsesTypedRegistryMethod(t *testing.T) {
	base, parent, evidence := fmt.Sprintf("%064x", 1), fmt.Sprintf("%064x", 2), fmt.Sprintf("%064x", 3)
	cmd := newRootCmd()
	cmd.SetArgs([]string{"task", "comment", "add", "task-1", "--base-event-id", base, "--body", "hello", "--format", "markdown", "--parent-id", parent, "--evidence-id", evidence, "--recipient", fmt.Sprintf("%064x", 4), "--dry-run", "--json"})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var envelope mutationEnvelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatalf("decode envelope: %v\n%s", err, out.String())
	}
	if envelope.Operation != "task.comment.add" || envelope.Event == nil || !reflect.DeepEqual(envelope.SubmittedEvidenceIDs, []string{evidence}) {
		t.Fatalf("envelope=%#v", envelope)
	}
	var request struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	if err := json.Unmarshal([]byte(envelope.Event.Content), &request); err != nil {
		t.Fatal(err)
	}
	if request.Method != "task/comment-add" || request.Params["task_id"] != "task-1" || request.Params["base_event_id"] != base || request.Params["body"] != "hello" || request.Params["parent_id"] != parent {
		t.Fatalf("request=%#v", request)
	}
}

func TestCommentTextIsThreadedAndMarksDeleted(t *testing.T) {
	rootID, childID := fmt.Sprintf("%064x", 10), fmt.Sprintf("%064x", 11)
	cmd := newCommentListCmd("comment")
	var out bytes.Buffer
	cmd.SetOut(&out)
	comments := []indexstore.CommentProjection{
		{Current: indexstore.CommentRecord{ID: rootID, Creator: "alice", Body: "root"}},
		{Current: indexstore.CommentRecord{ID: childID, ParentID: rootID, Creator: "bob", Deleted: true}},
	}
	if err := emitCommentText(cmd, comments); err != nil {
		t.Fatal(err)
	}
	want := rootID + "\talice\troot\n  " + childID + "\tbob\t[deleted]\n"
	if out.String() != want {
		t.Fatalf("text=%q want=%q", out.String(), want)
	}
}

func TestTaskCommentMutationCLIRejectsInvalidIDsAndWhitespace(t *testing.T) {
	cases := [][]string{
		{"task", "comment", "add", "task-1", "--base-event-id", fmt.Sprintf("%064x", 1), "--body", "   ", "--recipient", fmt.Sprintf("%064x", 2), "--dry-run"},
		{"task", "comment", "edit", "task-1", "--base-event-id", fmt.Sprintf("%064x", 1), "--comment-id", "NOT-AN-ID", "--body", "edit", "--recipient", fmt.Sprintf("%064x", 2), "--dry-run"},
		{"task", "note", "add", "task-1", "--base-event-id", "bad", "--body", "note", "--recipient", fmt.Sprintf("%064x", 2), "--dry-run"},
	}
	for _, args := range cases {
		cmd := newRootCmd()
		cmd.SetArgs(args)
		if err := cmd.Execute(); err == nil || commandErrorExitCode(err) != exitUsage {
			t.Fatalf("args=%v err=%v code=%d", args, err, commandErrorExitCode(err))
		}
	}
}
