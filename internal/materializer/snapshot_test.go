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

// TestV2CompatibilityRevisionIgnoresV3OnlyState is the rule test for the
// compatibility-revision CAS contract in
// docs/designs/compatibility-revision-cas-contract.md.
//
// The compatibility revision identifies the V2 projection of a task, and a
// coordinator accepts it as a compare-and-set base (taskfabric.checkTaskBase).
// It MUST therefore stay fixed across every V3-only mutation: a V3 client that
// extends the model must not invalidate the base a V2 client is holding. The
// enumeration below is the closed list of V3-only state. Adding a field to
// TaskStateV3 that the V2 projection ignores means adding it here.
//
// The paired guarantee -- that a mutation carrying only V2 vocabulary can never
// write any of these fields -- is pinned by
// TestCompileTaskMutationNeverWritesV3OnlyFields in internal/taskfabric. Both
// halves are required: insensitivity alone would be a lost-update bug.
func TestV2CompatibilityRevisionIgnoresV3OnlyState(t *testing.T) {
	stamp := int64(1_700_000_500)
	count := int32(3)
	base := func() protocol.TaskStateV3 {
		return protocol.TaskStateV3{
			ID: "task-invariant", Title: "invariant", Status: "open",
			StatusCategory: protocol.StatusUnstarted, Repository: testCoordinate(t).Repository,
			Description: "body", Assignee: "agent", Labels: []string{"a"},
			Metadata: map[string]string{"k": "v"},
			Dependencies: []protocol.TaskDependency{
				{EdgeID: "e1", Source: "task-invariant", Target: "task-b", Type: "blocks"},
			},
		}
	}
	before, err := V2CompatibilityRevision(base())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		field string
		apply func(*protocol.TaskStateV3)
	}{
		{"team_id", func(s *protocol.TaskStateV3) { s.TeamID = "team" }},
		{"workflow_state_id", func(s *protocol.TaskStateV3) { s.WorkflowStateID = "workflow-state" }},
		{"estimate_points", func(s *protocol.TaskStateV3) { s.EstimatePoints = &count }},
		{"due_at", func(s *protocol.TaskStateV3) { s.DueAt = &stamp }},
		{"defer_until", func(s *protocol.TaskStateV3) { s.DeferUntil = &stamp }},
		{"archived_at", func(s *protocol.TaskStateV3) { s.ArchivedAt = &stamp }},
		{"deleted_at", func(s *protocol.TaskStateV3) { s.DeletedAt = &stamp }},
		{"recover_until", func(s *protocol.TaskStateV3) { s.RecoverUntil = &stamp }},
		{"expires_at", func(s *protocol.TaskStateV3) { s.ExpiresAt = &stamp }},
		{"design", func(s *protocol.TaskStateV3) { s.Design = "design body" }},
		{"skills", func(s *protocol.TaskStateV3) { s.Skills = []string{"go"} }},
		{"spec_ids", func(s *protocol.TaskStateV3) { s.SpecIDs = []string{"spec-1"} }},
		{"project_ids", func(s *protocol.TaskStateV3) { s.ProjectIDs = []string{"project-1"} }},
		{"cycle_id", func(s *protocol.TaskStateV3) { s.CycleID = "cycle-1" }},
		{"label_ids", func(s *protocol.TaskStateV3) { s.LabelIDs = []string{"label-1"} }},
		{"duplicate_of", func(s *protocol.TaskStateV3) { s.DuplicateOf = "task-x" }},
		{"superseded_by", func(s *protocol.TaskStateV3) { s.SupersededBy = "task-y" }},
		{"pinned", func(s *protocol.TaskStateV3) { s.Pinned = true }},
		{"hooked", func(s *protocol.TaskStateV3) { s.Hooked = true }},
		{"template_id", func(s *protocol.TaskStateV3) { s.TemplateID = "formula@revision/step" }},
		{"recurrence_rule", func(s *protocol.TaskStateV3) { s.RecurrenceRule = "FREQ=DAILY" }},
		{"next_occurrence", func(s *protocol.TaskStateV3) { s.NextOccurrence = &stamp }},
		{"customer_request_refs", func(s *protocol.TaskStateV3) { s.CustomerRequestRefs = []string{"customer-1"} }},
		{"intake_request_refs", func(s *protocol.TaskStateV3) { s.IntakeRequestRefs = []string{"intake-1"} }},
		{"aliases", func(s *protocol.TaskStateV3) { s.Aliases = []string{"bd-a1b2c3d4.1"} }},
		{"dependency/v3-only-relation", func(s *protocol.TaskStateV3) {
			s.Dependencies = append(s.Dependencies, protocol.TaskDependency{
				EdgeID: "e2", Source: s.ID, Target: "task-c", Type: "tracks"})
		}},
		{"dependency/external-target", func(s *protocol.TaskStateV3) {
			s.Dependencies = append(s.Dependencies, protocol.TaskDependency{
				EdgeID: "e3", Source: s.ID, Target: "external:project:capability", Type: "blocks"})
		}},
		{"dependency/addressable-target", func(s *protocol.TaskStateV3) {
			s.Dependencies = append(s.Dependencies, protocol.TaskDependency{
				EdgeID: "e4", Source: s.ID, Target: "task:" + strings.Repeat("b", 64) + ":remote", Type: "blocks"})
		}},
		{"dependency/gate-mode-on-v2-edge", func(s *protocol.TaskStateV3) {
			s.Dependencies[0].GateMode = "soft"
		}},
	} {
		state := base()
		test.apply(&state)
		after, err := V2CompatibilityRevision(state)
		if err != nil {
			t.Errorf("%s: V2CompatibilityRevision failed: %v", test.field, err)
			continue
		}
		if after != before {
			t.Errorf("V3-only field %q moved the V2 compatibility revision: %s != %s", test.field, after, before)
		}
	}
}

// TestV2CompatibilityRevisionTracksV2State is the anti-vacuity guard for
// TestV2CompatibilityRevisionIgnoresV3OnlyState. Insensitivity would be
// trivially satisfiable by a constant digest; every V2-visible field must still
// move the revision, because that is what makes a V2 client's CAS base a real
// compare-and-set rather than a rubber stamp.
func TestV2CompatibilityRevisionTracksV2State(t *testing.T) {
	stamp := int64(1_700_000_500)
	priority := int32(1)
	base := func() protocol.TaskStateV3 {
		return protocol.TaskStateV3{
			ID: "task-invariant", Title: "invariant", Status: "open",
			StatusCategory: protocol.StatusUnstarted, Repository: testCoordinate(t).Repository,
			Description: "body", Assignee: "agent", Labels: []string{"a"},
			Metadata: map[string]string{"k": "v"},
			Dependencies: []protocol.TaskDependency{
				{EdgeID: "e1", Source: "task-invariant", Target: "task-b", Type: "blocks"},
			},
		}
	}
	before, err := V2CompatibilityRevision(base())
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		field string
		apply func(*protocol.TaskStateV3)
	}{
		{"title", func(s *protocol.TaskStateV3) { s.Title = "changed" }},
		{"description", func(s *protocol.TaskStateV3) { s.Description = "changed" }},
		{"status", func(s *protocol.TaskStateV3) { s.Status = "in_progress" }},
		{"assignee", func(s *protocol.TaskStateV3) { s.Assignee = "other" }},
		{"priority", func(s *protocol.TaskStateV3) { s.Priority = &priority }},
		{"labels", func(s *protocol.TaskStateV3) { s.Labels = []string{"a", "b"} }},
		{"metadata", func(s *protocol.TaskStateV3) { s.Metadata = map[string]string{"k": "changed"} }},
		{"updated_at", func(s *protocol.TaskStateV3) { s.UpdatedAt = &stamp }},
		{"parent_id", func(s *protocol.TaskStateV3) { s.ParentID = "epic-1" }},
		{"dependency/v2-representable", func(s *protocol.TaskStateV3) {
			s.Dependencies = append(s.Dependencies, protocol.TaskDependency{
				EdgeID: "e9", Source: s.ID, Target: "task-z", Type: "blocks"})
		}},
	} {
		state := base()
		test.apply(&state)
		after, err := V2CompatibilityRevision(state)
		if err != nil {
			t.Errorf("%s: V2CompatibilityRevision failed: %v", test.field, err)
			continue
		}
		if after == before {
			t.Errorf("V2-visible field %q did not move the compatibility revision", test.field)
		}
	}
}
