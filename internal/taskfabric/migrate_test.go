package taskfabric

import (
	"reflect"
	"strings"
	"testing"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/protocol"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestBuildLegacyCommentImportRequestsPreservesAssertionsAndOrder(t *testing.T) {
	repository := "30617:owner:repo"
	policy := PolicyReference{Coordinate: "30910:" + strings.Repeat("a", 64) + ":policy", EventID: strings.Repeat("b", 64)}
	export := &beadspb.Export{Issues: []*beadspb.Issue{
		{Id: "task-b", Title: "b", Status: beadspb.Status_STATUS_OPEN, Repository: repository, Comments: []*beadspb.Comment{
			{Id: "legacy-b", IssueId: "task-b", Author: "Bob", Text: "later", CreatedAt: timestamppb.New(time.Unix(30, 0))},
		}},
		{Id: "task-a", Title: "a", Status: beadspb.Status_STATUS_OPEN, Metadata: &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": repository}}, Comments: []*beadspb.Comment{
			{Id: "legacy-z", IssueId: "task-a", Author: "Zed", Text: "same time z", CreatedAt: timestamppb.New(time.Unix(20, 0))},
			{Id: "legacy-a", IssueId: "task-a", Author: "Alice", Text: "same time a", CreatedAt: timestamppb.New(time.Unix(20, 0))},
		}},
	}}
	at := time.Unix(100, 0).UTC()
	first, err := BuildLegacyCommentImportRequests(export, "batch-1", at, map[string]PolicyReference{repository: policy})
	if err != nil {
		t.Fatal(err)
	}
	second, err := BuildLegacyCommentImportRequests(export, "batch-1", at, map[string]PolicyReference{repository: policy})
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatalf("deterministic imports err=%v first=%#v second=%#v", err, first, second)
	}
	if len(first) != 3 || first[0].Import.SourceID != "legacy-a" || first[1].Import.SourceID != "legacy-z" || first[2].Import.SourceID != "legacy-b" {
		t.Fatalf("import order=%#v", first)
	}
	request := first[0]
	if request.Payload.Action != protocol.CommentActionCreate || request.Payload.Mode != protocol.CommentModeComment || request.Payload.AssertedAuthor != "Alice" || request.Payload.AssertedCreatedAt == nil || *request.Payload.AssertedCreatedAt != 20 {
		t.Fatalf("payload=%#v", request.Payload)
	}
	if request.Import.BatchID != "batch-1" || request.Import.Source != LegacyCommentImportSource || request.Import.SourceID != "legacy-a" || request.BaseEventID != "" {
		t.Fatalf("import request=%#v", request)
	}
	operation, err := CompileCommentMutation(request)
	if err != nil {
		t.Fatal(err)
	}
	if operation.Import == nil || operation.Import.SourceID != "legacy-a" {
		t.Fatalf("compiled import=%#v", operation)
	}
}

func TestValidateLegacyCommentCutoverRequiresEveryImportOrRetainedSource(t *testing.T) {
	export := &beadspb.Export{Issues: []*beadspb.Issue{{Id: "task-1", Comments: []*beadspb.Comment{
		{Id: "one", IssueId: "task-1", Text: "one"}, {Id: "two", IssueId: "task-1", Text: "two"},
	}}}}
	accepted := []AcceptedLegacyCommentImport{{TaskID: "task-1", Source: LegacyCommentImportSource, SourceID: "one"}}
	if err := ValidateLegacyCommentCutover(export, accepted, false); err == nil {
		t.Fatal("partial import coverage was accepted")
	}
	accepted = append(accepted, AcceptedLegacyCommentImport{TaskID: "task-1", Source: LegacyCommentImportSource, SourceID: "two"})
	if err := ValidateLegacyCommentCutover(export, accepted, false); err != nil {
		t.Fatalf("complete cutover rejected: %v", err)
	}
	if err := ValidateLegacyCommentCutover(export, nil, true); err != nil {
		t.Fatalf("retained legacy source rejected: %v", err)
	}
}
