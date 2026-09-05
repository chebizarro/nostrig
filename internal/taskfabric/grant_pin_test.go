package taskfabric

import (
	"strings"
	"testing"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestOperationPreparersRetainGrantReference(t *testing.T) {
	grant := strings.Repeat("a", 64)
	comment, err := CompileCommentMutation(CommentMutationRequest{CommandID: "command", Repository: "repo", TaskID: "task", At: time.Unix(1700000000, 0).UTC(), Policy: PolicyReference{Coordinate: "policy", EventID: strings.Repeat("b", 64)}, GrantReference: grant, Payload: protocol.CommentAppendPayload{Action: protocol.CommentActionCreate, Mode: protocol.CommentModeComment, Body: "body"}})
	if err != nil {
		t.Fatal(err)
	}
	if comment.Grant != grant {
		t.Fatalf("comment grant=%q", comment.Grant)
	}
	operations, err := CompileTaskMutation(TaskMutationIntent{CommandID: "command", Repository: "repo", Desired: &beadspb.Issue{Id: "task", Title: "title", Status: beadspb.Status_STATUS_OPEN}, At: time.Unix(1700000000, 0).UTC(), Policy: PolicyReference{Coordinate: "policy", EventID: strings.Repeat("b", 64)}, GrantReference: grant})
	if err != nil {
		t.Fatal(err)
	}
	if len(operations) == 0 {
		t.Fatal("task mutation prepared no operation")
	}
	for _, operation := range operations {
		if operation.Grant != grant {
			t.Fatalf("task operation %s grant=%q", operation.Op, operation.Grant)
		}
	}
}
