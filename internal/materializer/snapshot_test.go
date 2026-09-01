package materializer

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskmodel"
)

func TestSnapshotRejectsIncompleteIdentity(t *testing.T) {
	m := newTestMaterializer(t)
	if _, err := m.Snapshot(); err == nil {
		t.Fatal("Snapshot accepted a task without title/status/category")
	}
}

func TestStateReturnsDefensiveEarlyRevision(t *testing.T) {
	m := newTestMaterializer(t)
	title := scalarSetEvent(t, "state-title", 1, "title", `"early"`)
	requireStatus(t, m.Apply(title, allowMutation()), StatusApplied)

	state, err := m.State()
	if err != nil {
		t.Fatal(err)
	}
	if state.ID != testCoordinate(t).TaskID || state.Title != "early" || state.Status != "" {
		t.Fatalf("early state = %#v", state)
	}
	state.Title = "mutated"
	again, err := m.State()
	if err != nil {
		t.Fatal(err)
	}
	if again.Title != "early" {
		t.Fatalf("State aliased materializer state: %#v", again)
	}
	if _, err := (*TaskMaterializer)(nil).State(); err == nil {
		t.Fatal("nil State succeeded")
	}
}

func TestV3ProjectionCoversRepresentableFieldsAndBuildsV2Event(t *testing.T) {
	stamp := int64(1_700_000_000)
	priority := int32(4)
	count := int32(2)
	hash := strings.Repeat("a", 64)
	state := protocol.TaskStateV3{
		ID: "task-1", Title: "Projection", Description: "body", Status: "custom-started",
		StatusCategory: protocol.StatusStarted, Priority: &priority, IssueType: "task",
		Assignee: "agent", Owner: "owner", CreatedAt: &stamp, CreatedBy: "creator", UpdatedAt: &stamp,
		StartedAt: &stamp, ClaimedAt: &stamp, BlockedAt: &stamp, ReviewedAt: &stamp, ClosedAt: &stamp,
		CloseReason: "done", StatusReason: "reason", BlockerDescription: "blocked", AcceptanceCriteria: "tests",
		Notes: "notes", Labels: []string{"b", "a"}, DependencyCount: &count, DependentCount: &count,
		CommentCount: &count, Branch: "main", Commits: []string{"c2", "c1"}, PullRequests: []string{"2", "1"},
		Project: "project", Epic: "epic", Queue: "queue", Repository: testCoordinate(t).Repository,
		Metadata: map[string]string{"z": "last", "a": "first"},
		Dependencies: []protocol.TaskDependency{
			{EdgeID: "local", Source: "task-1", Target: "task-2", Type: "blocks", CreatedAt: &stamp, CreatedBy: "creator"},
			{EdgeID: "unsupported", Source: "task-1", Target: "task-3", Type: "requires-capability"},
			{EdgeID: "external", Source: "task-1", Target: "task:" + strings.Repeat("b", 64) + ":remote", Type: "blocks"},
			{EdgeID: "capability", Source: "task-1", Target: "external:project:capability", Type: "blocks"},
		},
		Checkpoints:       []protocol.TaskCheckpointRecord{{ID: "cp", Actor: "agent", Status: "ok", Summary: "checkpoint", CreatedAt: &stamp}},
		Patches:           []protocol.TaskArtifact{{Kind: "patch", URL: "https://blob.example/" + hash, SHA256: hash}},
		Evidence:          []protocol.TaskArtifact{{Kind: "log", URL: "https://blob.example/" + hash, SHA256: hash}},
		Review:            &protocol.TaskReview{Required: true, Requirements: []string{"review"}, Reviewer: "r", State: "approved"},
		QualityGate:       &protocol.TaskQualityGate{Required: true, State: "passed", Source: "ci", CheckedAt: &stamp},
		ExecutionAttempts: []protocol.TaskExecution{{ID: "exec", Agent: "agent", Status: "done", StartedAt: &stamp, EndedAt: &stamp}},
		AgentSessions:     []protocol.TaskAgentSession{{ID: "session", Agent: "agent", Status: "done", StartedAt: &stamp, EndedAt: &stamp}},
	}
	issue, err := ProjectV3ToV2(state)
	if err != nil {
		t.Fatal(err)
	}
	if issue.Status.String() != "STATUS_IN_PROGRESS" || issue.Priority.String() != "PRIORITY_P4" {
		t.Fatalf("status/priority = %s/%s", issue.Status, issue.Priority)
	}
	if issue.Created == nil || issue.Created.AsTime().Unix() != stamp || len(issue.Dependencies) != 1 || issue.Dependencies[0].DependsOnId != "task-2" {
		t.Fatalf("projection mismatch: %#v", issue)
	}
	if state.Metadata["nip34.repo_addr"] != "" {
		t.Fatal("projection aliased source metadata")
	}
	doc, err := taskmodel.FromProto(issue)
	if err != nil {
		t.Fatal(err)
	}
	roundTrip, err := taskmodel.ToProto(doc)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(issue, roundTrip) {
		t.Fatalf("V2 taskmodel round trip changed projection\nfirst=%#v\nsecond=%#v", issue, roundTrip)
	}
	if _, err := nostr.BuildTaskStateEvent(issue, pubKeyFor("canonical").Hex(), time.Unix(stamp, 0)); err != nil {
		t.Fatalf("existing kind-30900 builder rejected projection: %v", err)
	}
}

func TestDisplayAliasConsistencyAndParentV2Projection(t *testing.T) {
	state := protocol.TaskStateV3{
		ID: "child", Title: "child", Status: "open", StatusCategory: protocol.StatusUnstarted,
		ParentID: "epic-authority", Epic: "legacy-conflict", Aliases: []string{"bd-a1b2c3d4.1"},
		Metadata: map[string]string{protocol.DisplayAliasMetadataKey: "bd-a1b2c3d4.1"},
	}
	canonical, err := canonicalTaskState(state)
	if err != nil {
		t.Fatal(err)
	}
	issue, err := ProjectV3ToV2(canonical)
	if err != nil || issue.Epic != "epic-authority" {
		t.Fatalf("V2 parent projection issue=%#v err=%v", issue, err)
	}
	state.Metadata[protocol.DisplayAliasMetadataKey] = "bd-a1b2c3d4.2"
	if _, err := canonicalTaskState(state); err == nil {
		t.Fatal("display marker absent from aliases was accepted")
	}
}

func TestV3OnlyDependenciesDoNotChangeV2CompatibilityRevision(t *testing.T) {
	state := protocol.TaskStateV3{
		ID: "task-v3-only", Title: "compatibility stable", Status: "open",
		StatusCategory: protocol.StatusUnstarted, Repository: testCoordinate(t).Repository,
	}
	before, err := V2CompatibilityRevision(state)
	if err != nil {
		t.Fatal(err)
	}
	state.TemplateID = "formula@revision/step"
	state.Dependencies = []protocol.TaskDependency{
		{EdgeID: "tracks", Source: state.ID, Target: "task-b", Type: "tracks"},
		{EdgeID: "external", Source: state.ID, Target: "external:project:capability", Type: "blocks"},
	}
	after, err := V2CompatibilityRevision(state)
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatalf("V3-only dependencies changed V2 revision: %s != %s", before, after)
	}
	issue, err := ProjectV3ToV2(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(issue.Dependencies) != 0 {
		t.Fatalf("V3-only dependencies leaked into V2: %#v", issue.Dependencies)
	}
}

func TestProjectV3ToV2AcceptedByBuildTaskStateEvent(t *testing.T) {
	priority := int32(2)
	state := protocol.TaskStateV3{
		ID: "task-e2e", Title: "compatibility event", Status: "started",
		StatusCategory: protocol.StatusStarted, Priority: &priority,
		Labels: []string{"manifest", "compatibility"}, Repository: testCoordinate(t).Repository,
		Metadata: map[string]string{"source": "materializer"},
	}
	issue, err := ProjectV3ToV2(state)
	if err != nil {
		t.Fatal(err)
	}
	event, err := nostr.BuildTaskStateEvent(issue, pubKeyFor("v2-e2e-author").Hex(), time.Unix(1_700_000_001, 0))
	if err != nil {
		t.Fatalf("BuildTaskStateEvent rejected ProjectV3ToV2 output: %v", err)
	}
	if event.Kind != nostr.KindCanonicalState {
		t.Fatalf("event kind = %d, want %d", event.Kind, nostr.KindCanonicalState)
	}
	if _, err := nostr.ParseTaskStateEvent(event); err != nil {
		t.Fatalf("generated kind-30900 event did not parse as cascadia.task-state.v2: %v", err)
	}
}

func TestV2ProjectionStatusCategoriesAndPriorities(t *testing.T) {
	for _, test := range []struct {
		category protocol.StatusCategory
		want     string
	}{
		{protocol.StatusTriage, "STATUS_OPEN"}, {protocol.StatusBacklog, "STATUS_OPEN"},
		{protocol.StatusUnstarted, "STATUS_OPEN"}, {protocol.StatusStarted, "STATUS_IN_PROGRESS"},
		{protocol.StatusCompleted, "STATUS_CLOSED"}, {protocol.StatusCanceled, "STATUS_CLOSED"},
	} {
		state := protocol.TaskStateV3{ID: "task-1", Title: "task", Status: "custom", StatusCategory: test.category}
		issue, err := ProjectV3ToV2(state)
		if err != nil || issue.Status.String() != test.want {
			t.Fatalf("category %q projected to %v/%v, want %s", test.category, issue, err, test.want)
		}
	}
	for _, value := range []int32{0, 1, 2, 3, 4, 9} {
		state := protocol.TaskStateV3{ID: "task-1", Title: "task", Status: "open", StatusCategory: protocol.StatusUnstarted, Priority: &value}
		issue, err := ProjectV3ToV2(state)
		if err != nil || issue.Priority.String() != "PRIORITY_P"+fmt.Sprint(value) {
			t.Fatalf("priority %d projected to %v/%v", value, issue, err)
		}
	}
}

func TestV2CompatibilityRevisionStableAcrossMetadataOrderAndPriorityValidation(t *testing.T) {
	left := protocol.TaskStateV3{ID: "task-1", Title: "task", Status: "open", StatusCategory: protocol.StatusUnstarted,
		Metadata: map[string]string{"a": "1", "b": "2"}}
	right := left
	right.Metadata = map[string]string{"b": "2", "a": "1"}
	leftRevision, err := V2CompatibilityRevision(left)
	if err != nil {
		t.Fatal(err)
	}
	rightRevision, err := V2CompatibilityRevision(right)
	if err != nil {
		t.Fatal(err)
	}
	if leftRevision == "" || leftRevision != rightRevision {
		t.Fatalf("revisions = %q/%q", leftRevision, rightRevision)
	}
	unsupported := int32(5)
	left.Priority = &unsupported
	if _, err := ProjectV3ToV2(left); err == nil {
		t.Fatal("unsupported V2 priority was accepted")
	}
}
