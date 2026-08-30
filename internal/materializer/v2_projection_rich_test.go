package materializer

import (
	"reflect"
	"testing"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func TestV2ProjectionOmitsRichFieldsAndKeepsRevision(t *testing.T) {
	priority := int32(2)
	created := int64(1_700_000_000)
	base := protocol.TaskStateV3{
		ID: "task-rich", Title: "Rich task", Status: "open", StatusCategory: protocol.StatusUnstarted,
		Priority: &priority, CreatedAt: &created, Repository: "repo",
	}
	wantIssue, err := ProjectV3ToV2(base)
	if err != nil {
		t.Fatal(err)
	}
	wantRevision, err := V2CompatibilityRevision(base)
	if err != nil {
		t.Fatal(err)
	}

	estimate := int32(8)
	dueAt, deferUntil, archivedAt := int64(1_700_000_100), int64(1_700_000_200), int64(1_700_000_300)
	deletedAt, recoverUntil, expiresAt := int64(1_700_000_400), int64(1_700_000_500), int64(1_700_000_600)
	rich := base
	rich.StatusCategory = protocol.StatusBacklog
	rich.WorkflowStateID = "workflow-rich"
	rich.EstimatePoints = &estimate
	rich.DueAt, rich.DeferUntil, rich.ArchivedAt = &dueAt, &deferUntil, &archivedAt
	rich.DeletedAt, rich.RecoverUntil, rich.ExpiresAt = &deletedAt, &recoverUntil, &expiresAt
	rich.Design = "proposal"
	rich.Skills = []string{"go", "nostr"}
	rich.SpecIDs = []string{"spec-1"}
	rich.DuplicateOf = "task-original"
	rich.SupersededBy = "task-next"
	rich.Pinned, rich.Hooked = true, true
	gotIssue, err := ProjectV3ToV2(rich)
	if err != nil {
		t.Fatal(err)
	}
	gotRevision, err := V2CompatibilityRevision(rich)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotIssue, wantIssue) || gotRevision != wantRevision {
		t.Fatalf("rich fields leaked into V2 projection: issue=%#v want=%#v revision=%s want=%s", gotIssue, wantIssue, gotRevision, wantRevision)
	}
}

func TestV2ProjectionMapsProtocolDeferredStatus(t *testing.T) {
	issue, err := ProjectV3ToV2(protocol.TaskStateV3{
		ID: "task-deferred", Title: "Deferred", Status: "deferred", StatusCategory: protocol.StatusBacklog,
	})
	if err != nil {
		t.Fatal(err)
	}
	if issue.Status != beadspb.Status_STATUS_DEFERRED {
		t.Fatalf("deferred V3 status projected as %s", issue.Status)
	}
}

func TestV2ProjectionDefensivelyRedactsPurgedTask(t *testing.T) {
	deletedAt := int64(1_700_000_000)
	issue, err := ProjectV3ToV2(protocol.TaskStateV3{
		ID: "task-purged", Title: "secret title", Description: "secret body", Status: "purged",
		StatusCategory: protocol.StatusCanceled, Repository: "repo", DeletedAt: &deletedAt,
		Design: "secret design", Skills: []string{"secret"}, Metadata: map[string]string{"secret": "value"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if issue.Title != "[purged]" || issue.Description != "" || issue.Status != beadspb.Status_STATUS_CLOSED || issue.CloseReason != "purged" || len(issue.Labels) != 0 || issue.GetMetadata().GetCustom()["secret"] != "" {
		t.Fatalf("purged V2 projection leaked state: %#v", issue)
	}
}
