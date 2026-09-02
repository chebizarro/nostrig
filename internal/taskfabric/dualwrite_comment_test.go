package taskfabric

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// A comment appends to the comment stream and compiles no scalars, so anything
// the legacy document gained outside V3 is a permanent shadow mismatch. The
// canonical-state annotation is exactly such a gain: it names the event a
// document was read from, which no projection of task state can reproduce.
func TestCommentUnderDualWriteOnAMutatedTask(t *testing.T) {
	fixture := newDualWriteCreateFixture(t)
	created := fixture.prepareCreate(t, map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "title": "created", "priority": "P2",
	})
	fixture.commit(t, created)

	fixture.now = fixture.now.Add(1500 * time.Millisecond)
	updated := fixture.prepare(t, "task/update", map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "title": "renamed",
		"base_event_id": created.Bundle.CompatibilityEvent.ID.Hex(),
	})
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal([]byte(updated.Bundle.CheckpointEvent.Content), &checkpoint); err != nil {
		t.Fatal(err)
	}
	for key := range checkpoint.Task.Metadata {
		if strings.HasPrefix(key, "nostr.") || strings.HasPrefix(key, "nostrig.") {
			t.Fatalf("V3 carried the reader's canonical-state annotation %q as task state", key)
		}
	}
	fixture.commit(t, updated)

	fixture.now = fixture.now.Add(1500 * time.Millisecond)
	commented := fixture.prepare(t, "task/comment-add", map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "body": "a comment",
		"base_event_id": updated.Bundle.CompatibilityEvent.ID.Hex(),
	})
	if commented.Bundle == nil || commented.Bundle.ResultIssue == nil {
		t.Fatalf("comment prepared no projection: %#v", commented.Bundle)
	}
	if commented.Bundle.ResultIssue.GetCommentCount() != 1 {
		t.Fatalf("comment count = %d, want 1", commented.Bundle.ResultIssue.GetCommentCount())
	}
}

// A task can genuinely reference a NIP-34 issue, and that reference is task
// state: it is authored by a caller, carried in the canonical event's content,
// and republished as the nip34-root tag. The interchange reader overwrites it
// with the state event it just read, so a coordinator that trusted the reader
// destroyed the link on the first mutation after it was set.
func TestNIP34RootReferenceSurvivesMutationAndAdmitsAComment(t *testing.T) {
	fixture := newDualWriteCreateFixture(t)
	root := strings.Repeat("a1", 32)
	created := fixture.prepareCreate(t, map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "title": "linked",
		"nip34_event_id": root, "nip34_kind": nip34.KindIssue,
	})
	if got := created.Bundle.ResultIssue.GetMetadata().GetCustom()["nostr.id"]; got != root {
		t.Fatalf("create did not record the NIP-34 root: %q", got)
	}
	fixture.commit(t, created)

	fixture.now = fixture.now.Add(1500 * time.Millisecond)
	updated := fixture.prepare(t, "task/update", map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "title": "still linked",
		"base_event_id": created.Bundle.CompatibilityEvent.ID.Hex(),
	})
	metadata := updated.Bundle.ResultIssue.GetMetadata().GetCustom()
	if metadata["nostr.id"] != root || metadata["nostr.kind"] != strconv.Itoa(nip34.KindIssue) {
		t.Fatalf("mutation rewrote the NIP-34 root reference: %#v", metadata)
	}
	if !hasMarkedTag(updated.Bundle.CompatibilityEvent, "e", root, "nip34-root") {
		t.Fatalf("published V2 event dropped the nip34-root tag")
	}
	republished, err := nip34.ParseTaskStateEvent(updated.Bundle.CompatibilityEvent)
	if err != nil {
		t.Fatal(err)
	}
	if republished.GetMetadata().GetCustom()["nostr.id"] != root {
		t.Fatalf("a V2-only reader would lose the NIP-34 root reference")
	}
	fixture.commit(t, updated)

	fixture.now = fixture.now.Add(1500 * time.Millisecond)
	commented := fixture.prepare(t, "task/comment-add", map[string]any{
		"repo_addr": fixture.repository, "task_id": "task-1", "body": "a comment",
		"base_event_id": updated.Bundle.CompatibilityEvent.ID.Hex(),
	})
	if got := commented.Bundle.ResultIssue.GetMetadata().GetCustom()["nostr.id"]; got != root {
		t.Fatalf("comment rewrote the NIP-34 root reference: %q", got)
	}
}

// An imported task states the exporting repository's comment stream: a count,
// and the bodies repeated inside the issue record. A task mutation compiles no
// comment operation, so the projection it is measured against can carry neither
// until the comment records of the same batch are applied.
func TestImportedCommentSurfaceIsRestatedFromV3(t *testing.T) {
	count := int32(3)
	issue := &beadspb.Issue{
		Id: "task-1", Title: "imported", CommentCount: &count,
		Comments: []*beadspb.Comment{{Id: "a", IssueId: "task-1", Text: "from elsewhere"}},
	}
	alignCommentCompatibilityProjection(issue, protocol.TaskStateV3{})
	if len(issue.Comments) != 0 || issue.CommentCount != nil {
		t.Fatalf("imported comment surface survived: %#v", issue)
	}

	// Once V3 holds comments, the projection states exactly what it holds.
	held := int32(2)
	issue.CommentCount = &count
	alignCommentCompatibilityProjection(issue, protocol.TaskStateV3{CommentCount: &held})
	if issue.CommentCount == nil || *issue.CommentCount != held {
		t.Fatalf("comment count = %v, want %d", issue.CommentCount, held)
	}
}
