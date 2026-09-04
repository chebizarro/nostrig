package cycle

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// startScopeFixture builds one repository, one cycle, and the signed task
// operations that move tasks in and out of it, all against a real index.
//
// The replay is the thing under test, so nothing here is stubbed: the tasks are
// materialized from signed operations exactly as they would be in a workspace,
// and the start-instant answer is derived from those retained operations.
type startScopeFixture struct {
	secret     gonostr.SecretKey
	pubkey     string
	repository string
	policy     string
	coordinate string
	cycle      protocol.CycleV1
	// start is the instant the cycle begins, resolved in its own zone.
	start   time.Time
	indexer *indexer.Indexer
	store   indexstore.Store
	config  materializer.Config
}

// startScopeAuthorizer allows every operation. Authority is proven in
// internal/coordination; this file exercises replay.
type startScopeAuthorizer struct{}

func (startScopeAuthorizer) allow() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		PolicyRevision: "policy-1",
	}, nil
}

func (a startScopeAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.allow()
}

func (a startScopeAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.allow()
}

func newStartScopeFixture(t *testing.T) *startScopeFixture {
	t.Helper()
	ctx := context.Background()
	var secret gonostr.SecretKey
	secret[31] = 77
	f := &startScopeFixture{
		secret: secret, pubkey: secret.Public().Hex(),
		config: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"},
	}
	f.repository = "30617:" + f.pubkey + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.pubkey + ":" + policyD
	if f.coordinate, err = protocol.CycleCoordinate(f.pubkey, f.repository, "c-2026-01"); err != nil {
		t.Fatal(err)
	}
	f.cycle = protocol.CycleV1{
		Schema: protocol.SchemaCycleV1, Repository: f.repository, ID: "c-2026-01",
		CycleCoordinate: f.coordinate, Action: protocol.CycleActionCreate, Creator: f.pubkey,
		Policy: f.policy, PolicyEventID: strings.Repeat("c", 64), Sequence: 1,
		Name: "Cycle 1", TimeZone: "UTC", StartDate: "2026-01-05", EndDate: "2026-01-19",
		CooldownDays:   2,
		RolloverPolicy: protocol.CycleRolloverUnfinished,
		AutoAssignment: protocol.CycleAutoAssignmentDisabled,
	}
	if f.start, err = protocol.CycleStartInstant(f.cycle); err != nil {
		t.Fatal(err)
	}

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "start-scope.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	idx, err := indexer.New(store, startScopeAuthorizer{}, nil, indexer.Options{Materializer: f.config})
	if err != nil {
		t.Fatal(err)
	}
	f.indexer, f.store = idx, store
	return f
}

// operation signs one task operation at an exact instant, which is what makes
// "before the cycle started" and "after it started" expressible at all.
func (f *startScopeFixture) operation(t *testing.T, at time.Time, taskID string, op protocol.OperationName, field string, value any, targets []string, parents ...string) *gonostr.Event {
	t.Helper()
	operation := protocol.Operation{
		Schema: protocol.SchemaOperationV1, Domain: protocol.DomainTask, Op: op,
		Repository: f.repository, TaskID: taskID, Targets: targets,
		Policy: f.policy, PolicyEventID: strings.Repeat("c", 64),
		Parents: append([]string(nil), parents...), Field: field,
	}
	sort.Strings(operation.Parents)
	if value != nil {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		operation.Value = raw
	}
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	event := &gonostr.Event{
		CreatedAt: gonostr.Timestamp(at.Unix()), Kind: gonostr.Kind(protocol.KindOperation),
		Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaOperationV1},
			{protocol.TagTopic, protocol.DomainTask.Topic()},
			{protocol.TagOp, string(op)},
			{protocol.TagAddress, f.repository},
			{protocol.TagAddress, f.policy},
		},
	}
	for _, target := range targets {
		event.Tags = append(event.Tags, gonostr.Tag{protocol.TagAddress, target})
	}
	if err := event.Sign(f.secret); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *startScopeFixture) ingest(t *testing.T, events ...*gonostr.Event) {
	t.Helper()
	ctx := context.Background()
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		result, err := f.indexer.Ingest(ctx, indexer.SourceEnvelope{
			Event: event, Raw: raw, Encoding: indexstore.RawEncodingCanonicalNostrJSON,
			Stream: indexstore.RelayStreamOperations, ReceivedAt: time.Unix(1_000, 0).UTC(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if result.Status != indexer.IngestApplied {
			t.Fatalf("ingest %s = %q (%s)", event.ID.Hex(), result.Status, result.Reason)
		}
	}
}

// task creates one materialized task with an estimate, then optionally joins it
// to the cycle. Every operation is signed at an explicit instant so the replay
// has something to stop before.
func (f *startScopeFixture) task(t *testing.T, taskID string, createdAt time.Time, estimate int32) string {
	t.Helper()
	title := f.operation(t, createdAt, taskID, protocol.OpFieldSet, "title", taskID, nil)
	lifecycle := f.operation(t, createdAt.Add(time.Second), taskID, protocol.OpLifecycleTransition, "",
		materializer.LifecycleTransitionPayload{Status: "open", StatusCategory: protocol.StatusUnstarted}, nil, title.ID.Hex())
	points := f.operation(t, createdAt.Add(2*time.Second), taskID, protocol.OpFieldSet, "estimate_points", estimate, nil, lifecycle.ID.Hex())
	f.ingest(t, title, lifecycle, points)
	return points.ID.Hex()
}

func (f *startScopeFixture) join(t *testing.T, taskID string, at time.Time, parent string) string {
	t.Helper()
	event := f.operation(t, at, taskID, protocol.OpFieldSet, protocol.CycleMembershipField,
		f.coordinate, []string{f.coordinate}, parent)
	f.ingest(t, event)
	return event.ID.Hex()
}

func (f *startScopeFixture) depart(t *testing.T, taskID string, at time.Time, parent string) string {
	t.Helper()
	event := f.operation(t, at, taskID, protocol.OpFieldClear, protocol.CycleMembershipField,
		nil, []string{f.coordinate}, parent)
	f.ingest(t, event)
	return event.ID.Hex()
}

func (f *startScopeFixture) source() IndexstoreStartScopeSource {
	return IndexstoreStartScopeSource{Store: f.store, Config: f.config}
}

func (f *startScopeFixture) closeMembers(t *testing.T) []MemberTask {
	t.Helper()
	members, _, complete, err := IndexstoreTaskSnapshotSource{Store: f.store}.CycleMembers(
		context.Background(), f.repository, f.coordinate)
	if err != nil || !complete {
		t.Fatalf("close members complete=%t err=%v", complete, err)
	}
	return members
}

// This is the narrowing the extension exists to close. A task committed to the
// cycle on day one and moved out mid-cycle is simply not there at the close
// cutoff, so the close snapshot's denominator silently shrinks by exactly the
// work that was descoped -- which is the one number a team measuring itself
// most needs to see.
func TestStartScopeKeepsWorkThatWasDescopedMidCycle(t *testing.T) {
	ctx := context.Background()
	f := newStartScopeFixture(t)
	before := f.start.Add(-48 * time.Hour)

	// Committed before the cycle began and still there at the close.
	kept := f.task(t, "task-kept", before, 3)
	f.join(t, "task-kept", before.Add(time.Hour), kept)

	// Committed before the cycle began and moved out on day three.
	descoped := f.task(t, "task-descoped", before, 5)
	joined := f.join(t, "task-descoped", before.Add(time.Hour), descoped)
	departed := f.depart(t, "task-descoped", f.start.Add(72*time.Hour), joined)

	// Added after the cycle started: real work, but not what was committed to.
	added := f.task(t, "task-added", f.start.Add(24*time.Hour), 8)
	f.join(t, "task-added", f.start.Add(25*time.Hour), added)

	members := f.closeMembers(t)
	closeIDs := taskIDsOf(members)
	if len(closeIDs) != 2 || closeIDs[0] != "task-added" || closeIDs[1] != "task-kept" {
		t.Fatalf("close membership = %v, want the descoped task to be absent", closeIDs)
	}

	scope, err := ReadStartScope(ctx, f.source(), f.cycle, members)
	if err != nil {
		t.Fatal(err)
	}
	startIDs := replayedIDsOf(scope.Members)
	if len(startIDs) != 2 || startIDs[0] != "task-descoped" || startIDs[1] != "task-kept" {
		t.Fatalf("start membership = %v, want exactly what was committed on day one", startIDs)
	}

	record, err := StartScopeRecord(scope, strings.Repeat("a", 64), members)
	if err != nil {
		t.Fatal(err)
	}
	if record.Schema != protocol.SchemaCycleStartScopeV1 {
		t.Fatalf("schema = %q", record.Schema)
	}
	if record.StartScope.Tasks != 2 || record.StartScope.Points != 8 {
		t.Fatalf("start scope = %d tasks / %d points, want the day-one commitment", record.StartScope.Tasks, record.StartScope.Points)
	}
	if record.DepartedScope.Tasks != 1 || record.DepartedScope.Points != 5 {
		t.Fatalf("departed scope = %d tasks / %d points", record.DepartedScope.Tasks, record.DepartedScope.Points)
	}
	fact := factFor(t, record, "task-descoped")
	if !fact.MemberAtStart || fact.MemberAtClose {
		t.Fatalf("descoped fact = %+v", fact)
	}
	if fact.DepartedEventID != departed {
		t.Fatalf("departed event = %q, want the signed operation that removed it", fact.DepartedEventID)
	}
	if fact.StartEstimate == nil || *fact.StartEstimate != 5 {
		t.Fatalf("start estimate = %v", fact.StartEstimate)
	}
}

// The close snapshot is deliberately not changed by any of this. A workspace
// reading manifest.cycle.v1 gets the cutoff measurement it was promised, and the
// start-instant reading travels beside it under its own schema.
func TestStartScopeLeavesTheCloseSnapshotUntouched(t *testing.T) {
	ctx := context.Background()
	f := newStartScopeFixture(t)
	before := f.start.Add(-48 * time.Hour)
	kept := f.task(t, "task-kept", before, 3)
	f.join(t, "task-kept", before.Add(time.Hour), kept)
	descoped := f.task(t, "task-descoped", before, 5)
	joined := f.join(t, "task-descoped", before.Add(time.Hour), descoped)
	f.depart(t, "task-descoped", f.start.Add(72*time.Hour), joined)

	closedAt := f.start.Add(14 * 24 * time.Hour)
	withoutReplay, err := PlanClose(ctx, IndexstoreTaskSnapshotSource{Store: f.store}, f.cycle,
		strings.Repeat("a", 64), closedAt, closedAt)
	if err != nil {
		t.Fatal(err)
	}
	if withoutReplay.StartScope != nil {
		t.Fatal("a source that cannot replay must not produce a start scope")
	}

	withReplay, err := PlanClose(ctx, combinedSource{
		IndexstoreTaskSnapshotSource{Store: f.store}, f.source(),
	}, f.cycle, strings.Repeat("a", 64), closedAt, closedAt)
	if err != nil {
		t.Fatal(err)
	}
	if withReplay.StartScope == nil {
		t.Fatal("a source that can replay must produce a start scope")
	}
	if withReplay.Revision.CloseSnapshot.FactsDigest != withoutReplay.Revision.CloseSnapshot.FactsDigest {
		t.Fatal("deriving a start scope changed the signed close snapshot")
	}
	// The two readings disagree, and that disagreement is the whole point: the
	// close counts one task, the start counts the two that were committed.
	if withReplay.Revision.CloseSnapshot.InitialScope.Tasks != 1 {
		t.Fatalf("close initial scope = %d", withReplay.Revision.CloseSnapshot.InitialScope.Tasks)
	}
	if withReplay.StartScope.StartScope.Tasks != 2 {
		t.Fatalf("start scope = %d", withReplay.StartScope.StartScope.Tasks)
	}
}

// A start-scope record is verified the way a close is: the digest is recomputed
// over the numbers it travels with before it is compared, so an inflated
// denominator carrying an honest digest copied from elsewhere is refused.
func TestStartScopeFactsAreVerifiedAgainstTheirOwnNumbers(t *testing.T) {
	ctx := context.Background()
	f := newStartScopeFixture(t)
	before := f.start.Add(-48 * time.Hour)
	kept := f.task(t, "task-kept", before, 3)
	f.join(t, "task-kept", before.Add(time.Hour), kept)

	members := f.closeMembers(t)
	scope, err := ReadStartScope(ctx, f.source(), f.cycle, members)
	if err != nil {
		t.Fatal(err)
	}
	derived, err := StartScopeRecord(scope, strings.Repeat("a", 64), members)
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyStartScopeFacts(derived, derived); err != nil {
		t.Fatalf("a record must verify against itself: %v", err)
	}

	inflated := derived
	inflated.StartScope.Points += 100
	if err := VerifyStartScopeFacts(derived, inflated); err == nil {
		t.Fatal("an inflated denominator carrying an honest digest was accepted")
	}

	restated := derived
	restated.TaskFacts = nil
	recomputed, err := protocol.CycleStartScopeFactsDigest(restated)
	if err != nil {
		t.Fatal(err)
	}
	restated.FactsDigest = recomputed
	if err := VerifyStartScopeFacts(derived, restated); err == nil {
		t.Fatal("a record whose facts were removed and re-digested was accepted")
	}
}

// The replay is a measurement of the past, so it must not move when the present
// does. Re-reading after further mutation returns the same figures.
func TestStartScopeIsStableAgainstLaterMutation(t *testing.T) {
	ctx := context.Background()
	f := newStartScopeFixture(t)
	before := f.start.Add(-48 * time.Hour)
	kept := f.task(t, "task-kept", before, 3)
	joined := f.join(t, "task-kept", before.Add(time.Hour), kept)

	first, err := ReadStartScope(ctx, f.source(), f.cycle, f.closeMembers(t))
	if err != nil {
		t.Fatal(err)
	}
	firstRecord, err := StartScopeRecord(first, strings.Repeat("a", 64), f.closeMembers(t))
	if err != nil {
		t.Fatal(err)
	}

	// The task is re-estimated and finished long after the cycle began.
	resized := f.operation(t, f.start.Add(96*time.Hour), "task-kept", protocol.OpFieldSet, "estimate_points", int32(13), nil, joined)
	f.ingest(t, resized)
	done := f.operation(t, f.start.Add(120*time.Hour), "task-kept", protocol.OpLifecycleTransition, "",
		materializer.LifecycleTransitionPayload{Status: "done", StatusCategory: protocol.StatusCompleted}, nil, resized.ID.Hex())
	f.ingest(t, done)

	second, err := ReadStartScope(ctx, f.source(), f.cycle, f.closeMembers(t))
	if err != nil {
		t.Fatal(err)
	}
	secondRecord, err := StartScopeRecord(second, strings.Repeat("a", 64), f.closeMembers(t))
	if err != nil {
		t.Fatal(err)
	}
	if secondRecord.FactsDigest != firstRecord.FactsDigest {
		t.Fatalf("the past moved: %+v then %+v", firstRecord.StartScope, secondRecord.StartScope)
	}
	if secondRecord.StartScope.Points != 3 {
		t.Fatalf("start points = %d, want the estimate that stood on day one", secondRecord.StartScope.Points)
	}
}

// combinedSource is one object answering both evidence questions, which is how
// a deployment that supports the extension wires it.
type combinedSource struct {
	TaskSnapshotSource
	StartScopeSource
}

func taskIDsOf(members []MemberTask) []string {
	out := make([]string, 0, len(members))
	for _, member := range members {
		out = append(out, member.TaskID)
	}
	sort.Strings(out)
	return out
}

func replayedIDsOf(members []ReplayedTask) []string {
	out := make([]string, 0, len(members))
	for _, member := range members {
		out = append(out, member.TaskID)
	}
	sort.Strings(out)
	return out
}

func factFor(t *testing.T, record protocol.CycleStartScopeV1, taskID string) protocol.CycleStartTaskFactV1 {
	t.Helper()
	for _, fact := range record.TaskFacts {
		if fact.TaskID == taskID {
			return fact
		}
	}
	t.Fatalf("no start fact for %s", taskID)
	return protocol.CycleStartTaskFactV1{}
}
