package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	cascadia "git.sharegap.net/cascadia/cascadia-go"
	casnostr "git.sharegap.net/cascadia/cascadia-go/nostr"
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/materializer"
	memorysvc "github.com/chebizarro/nostrig/internal/memory"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type countingClaimCoordinator struct{ calls int }

func (c *countingClaimCoordinator) PrepareClaim(context.Context, ClaimCommand) (*ClaimPlan, error) {
	c.calls++
	return nil, errors.New("coordinator called")
}

func (c *countingClaimCoordinator) PrepareRelease(context.Context, ReleaseCommand) (*ClaimPlan, error) {
	c.calls++
	return nil, errors.New("coordinator called")
}
func (c *countingClaimCoordinator) PrepareAssign(context.Context, AssignCommand) (*ClaimPlan, error) {
	c.calls++
	return nil, errors.New("coordinator called")
}

func b3ClaimHandler(fixture *claimFixture) *Handler {
	repository := fixture.resolver.resolved.Repository
	issue := cloneIssue(fixture.task.Issue)
	if issue.Metadata == nil {
		issue.Metadata = &beadspb.Metadata{}
	}
	if issue.Metadata.Custom == nil {
		issue.Metadata.Custom = map[string]string{}
	}
	issue.Metadata.Custom["nip34.repo_addr"] = repository
	caller := fixture.secret.Public().Hex()
	ledger := &memoryLedger{
		tasks: map[string]*beadspb.Issue{"task-1": issue}, taskEventIDs: map[string]string{"task-1": fixture.task.EventID},
		queues:       map[string][]string{repository + "|backlog": {"task-1"}},
		queueRecords: map[string]*QueueRecord{repository + "|backlog": cloneQueueRecord(fixture.queue)},
	}
	return &Handler{
		Ledger: ledger, RepoAddrs: []string{repository}, Coordinator: fixture.coordinator,
		ACL:   map[string]CallerPolicy{caller: {Roles: []Role{RoleWorker}, Repositories: []string{repository}, WorkerID: "worker-a"}},
		Audit: discardAudit{},
	}
}

func TestMethodRegistryCanonicalClaimNextAliasAndDefensiveCopy(t *testing.T) {
	canonical, canonicalOK := methodDescriptor("queue/claim-next")
	alias, aliasOK := methodDescriptor("queue/dequeue")
	if !canonicalOK || !aliasOK || canonical.Name != "queue/claim-next" || alias.Name != canonical.Name || alias.Handler != handleClaim {
		t.Fatalf("canonical=%#v alias=%#v", canonical, alias)
	}
	copy := MethodDescriptors()
	for index := range copy {
		if copy[index].Name == canonical.Name {
			copy[index].Aliases[0] = "queue/corrupted"
		}
	}
	again, _ := methodDescriptor("queue/dequeue")
	if len(again.Aliases) != 1 || again.Aliases[0] != "queue/dequeue" {
		t.Fatalf("registry aliases were not defensively copied: %#v", again.Aliases)
	}
}

func TestClaimLocalACLDenialPrecedesCoordinatorPolicyLookup(t *testing.T) {
	repository := "30617:owner:repo"
	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{"task-1": {
		Id: "task-1", Status: beadspb.Status_STATUS_OPEN, Metadata: &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": repository}},
	}}, queues: map[string][]string{}}
	coordinator := &countingClaimCoordinator{}
	handler := testHandler(ledger)
	handler.Coordinator = coordinator
	request, _ := nip34.BuildContextVMCommand("task/claim", "server", map[string]string{"task_id": "task-1", "base_event_id": ""}, time.Unix(1, 0))
	request.ID, request.PubKey = testID(1), testPubKey(2)
	response, err := handler.HandleIntent(context.Background(), request, time.Unix(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	if coordinator.calls != 0 || !strings.Contains(response.Content, "unknown_caller") {
		t.Fatalf("ACL denial did not precede coordinator: calls=%d response=%s", coordinator.calls, response.Content)
	}
}

func TestCoordinatedClaimExecutorACKPreservesV2AndAddsGrantProof(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	handler := b3ClaimHandler(fixture)
	command, _ := nip34.BuildContextVMCommand("task/claim", "server", map[string]any{
		"task_id": "task-1", "base_event_id": fixture.task.EventID, "lease_seconds": 90,
	}, fixture.now)
	command.ID, command.PubKey = testID(31), fixture.secret.Public()
	journal, err := OpenCommandJournal(filepath.Join(t.TempDir(), "b3-journal.json"), 100*365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	record, _, err := journal.Begin(command, command, false, fixture.now)
	if err != nil {
		t.Fatal(err)
	}
	publisher := newFakeOrderedPublisher()
	executor := &MutationExecutor{
		Journal: journal, Publisher: publisher, State: fixture.state, Handler: handler,
		Config: fixture.config, Authorization: allowA1Mutation(), Now: func() time.Time { return fixture.now },
	}
	advanced, response, err := executor.Run(context.Background(), record)
	if err != nil {
		t.Fatal(err)
	}
	if advanced.Phase != CommandAuxiliaryQuorum || advanced.MutationReceipt == nil || len(publisher.bundle.Events) != 5 {
		t.Fatalf("coordinated workflow did not publish request/grant/checkpoint/v2: phase=%s receipt=%#v events=%#v", advanced.Phase, advanced.MutationReceipt, publisher.bundle.Events)
	}
	var ack atomicRPCResponse
	if err := json.Unmarshal([]byte(response.Content), &ack); err != nil {
		t.Fatal(err)
	}
	if ack.Error != nil || ack.Result["confirmed"] != true || ack.Result["claim_status"] != ClaimStatusConfirmed ||
		ack.Result["worker"] != "worker-a" || ack.Result["assignee"] != "worker-a" || ack.Result["status"] != "in_progress" ||
		ack.Result["lease_id"] == "" || ack.Result["lease_expires_at"] != fixture.now.Add(90*time.Second).Format(time.RFC3339Nano) || ack.Result["grant_event_id"] == "" || ack.Result["operation_id"] == "" ||
		ack.Result["v3_revision"] == "" || ack.Result["compatibility_revision"] == "" || len(ack.Result["frontier"].([]any)) == 0 || len(ack.Result["grant_frontier"].([]any)) == 0 {
		t.Fatalf("coordinated ACK missing V2 or proof fields: %s", response.Content)
	}
	var legacy map[string]any
	if err := json.Unmarshal(advanced.MutationBundle.LegacyResult, &legacy); err != nil {
		t.Fatal(err)
	}
	for key, value := range legacy {
		if !reflect.DeepEqual(ack.Result[key], value) {
			t.Fatalf("ACK changed legacy V2 field %q: ack=%#v legacy=%#v", key, ack.Result[key], value)
		}
	}
}

func TestDeprecatedDequeueAliasUsesCoordinatedGrantResponse(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	handler := b3ClaimHandler(fixture)
	request, _ := nip34.BuildContextVMCommand("queue/dequeue", "server", map[string]any{
		"repo_addr": fixture.resolver.resolved.Repository, "queue": "backlog", "base_event_id": "queue-base", "lease_seconds": 60,
	}, fixture.now)
	request.ID, request.PubKey = testID(32), fixture.secret.Public()
	prepared, err := handler.PrepareIntent(context.Background(), request, fixture.now)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(prepared.LegacyResult, &result); err != nil {
		t.Fatal(err)
	}
	if result["confirmed"] != true || result["claim_status"] != ClaimStatusConfirmed || result["task_id"] != "task-1" ||
		result["lease_id"] == "" || result["grant_event_id"] == "" || result["queue"] != "backlog" {
		t.Fatalf("deprecated alias did not receive coordinated result: %s", prepared.LegacyResult)
	}
}

func TestClaimPolicyUnresolvedAndDeniedFailAfterLocalACLAllow(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup func(*claimFixture)
		want  string
	}{
		{name: "unresolved", setup: func(f *claimFixture) { f.resolver.err = coordination.ErrPolicyUnresolved }, want: coordination.ErrPolicyUnresolved.Error()},
		{name: "authority denied", setup: func(f *claimFixture) {
			f.resolver.resolved.Policy.Coordination.Authorities = []string{gonostr.Generate().Public().Hex()}
		}, want: "not the coordination authority"},
		// Epoch safety is enforced at the claim seam too: a policy naming two
		// coordinators authorizes neither, so no grant is ever signed.
		{name: "epoch unsafe", setup: func(f *claimFixture) {
			second := gonostr.Generate().Public().Hex()
			authorities := []string{f.secret.Public().Hex(), second}
			sort.Strings(authorities)
			f.resolver.resolved.Policy.Coordination.Authorities = authorities
		}, want: "does not establish an exclusive coordination epoch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
			test.setup(fixture)
			handler := b3ClaimHandler(fixture)
			request, _ := nip34.BuildContextVMCommand("task/claim", "server", map[string]string{"task_id": "task-1", "base_event_id": fixture.task.EventID}, fixture.now)
			request.ID, request.PubKey = testID(35), fixture.secret.Public()
			if _, err := handler.PrepareIntent(context.Background(), request, fixture.now); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("policy failure=%v want %q", err, test.want)
			}
		})
	}
}

func TestEventualClaimIsExplicitlyUnsafeAndDoesNotProjectV2Assignee(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationEventual, gonostr.SecretKey{})
	handler := b3ClaimHandler(fixture)
	request, _ := nip34.BuildContextVMCommand("task/claim", "server", map[string]string{
		"task_id": "task-1", "base_event_id": fixture.task.EventID,
	}, fixture.now)
	request.ID, request.PubKey = testID(33), fixture.secret.Public()
	prepared, err := handler.PrepareIntent(context.Background(), request, fixture.now)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(prepared.LegacyResult, &result); err != nil {
		t.Fatal(err)
	}
	if result["confirmed"] != false || result["claim_status"] != ClaimStatusUnsafeUntilConfirmed || result["candidate_request_id"] == "" ||
		result["candidate_worker"] != "worker-a" || result["assignee"] != "" || result["status"] != "open" || result["grant_event_id"] != nil || result["lease_id"] != nil {
		t.Fatalf("eventual claim was not explicitly unsafe: %s", prepared.LegacyResult)
	}
}

func TestTaskUpdateCannotManufactureConfirmedClaimState(t *testing.T) {
	repository := "30617:owner:repo"
	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{"task-1": {
		Id: "task-1", Status: beadspb.Status_STATUS_OPEN, Metadata: &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": repository}},
	}}, queues: map[string][]string{}}
	request, _ := nip34.BuildContextVMCommand("task/update", "server", map[string]string{
		"task_id": "task-1", "base_event_id": "", "assignee": "worker-a", "status": "in-progress",
	}, time.Unix(1, 0))
	request.ID, request.PubKey = testID(34), testPubKey(1)
	response, err := testHandler(ledger).HandleIntent(context.Background(), request, time.Unix(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(response.Content, "cannot establish a confirmed claim") || ledger.tasks["task-1"].Assignee != "" || ledger.tasks["task-1"].Status != beadspb.Status_STATUS_OPEN {
		t.Fatalf("task/update manufactured claim state: response=%s task=%#v", response.Content, ledger.tasks["task-1"])
	}
}

func TestDualWriteCutoverConfigurationFailsClosed(t *testing.T) {
	repositories := []string{"30617:owner:one", "30617:owner:two"}
	config := DualWriteConfig{
		Mode: ModeDualWrite, MaterializerStatePath: "materializer.json", ProtocolVersion: "3", MaterializerVersion: "a4",
		PolicyReferences: map[string]PolicyReference{
			repositories[0]: {Coordinate: "30910:owner:policy", EventID: strings.Repeat("a", 64)},
		},
		MigrationAuthorization: materializer.AuthorizationDecision{Outcome: materializer.AuthorizationAllow, Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation}},
	}
	if err := config.Validate(repositories, "outbox.json", "commands.json"); err == nil || !strings.Contains(err.Error(), repositories[1]) {
		t.Fatalf("missing repository policy did not fail closed: %v", err)
	}
	config.PolicyReferences[repositories[1]] = PolicyReference{Coordinate: "30910:owner:policy", EventID: strings.Repeat("b", 64)}
	if err := config.Validate(repositories, "outbox.json", "commands.json"); err != nil {
		t.Fatalf("valid cutover configuration rejected: %v", err)
	}
}

func testID(n byte) gonostr.ID {
	var id gonostr.ID
	id[31] = n
	return id
}

func testPubKey(n byte) gonostr.PubKey {
	var pk gonostr.PubKey
	pk[31] = n
	return pk
}

type memoryLedger struct {
	mu                sync.Mutex
	tasks             map[string]*beadspb.Issue
	taskEventIDs      map[string]string
	queues            map[string][]string
	queueRecords      map[string]*QueueRecord
	lastTaskEvent     *gonostr.Event
	lastProtocolDelta *TaskProtocolDelta
	getTaskErr        error
	deleteCalls       int
	nextEvent         byte
}

// DuplicateTaskState mirrors the production ledger, which implements this
// capability unconditionally. The in-memory fake records no V3 duplicate state,
// so it reports genuine absence -- the legacy-only-target path that
// preflightDuplicateTarget legitimately approves.
func (m *memoryLedger) DuplicateTaskState(context.Context, string, string) (protocol.TaskStateV3, bool, error) {
	return protocol.TaskStateV3{}, false, nil
}

type testServeSigner struct{}

func (testServeSigner) SignEvent(_ context.Context, event *gonostr.Event) error {
	if event != nil && event.ID == gonostr.ZeroID {
		event.ID = testID(99)
	}
	return nil
}
func (testServeSigner) Encrypt(context.Context, string, gonostr.PubKey) (string, error) {
	return "", nil
}
func (testServeSigner) Decrypt(context.Context, string, gonostr.PubKey) (string, error) {
	return "", nil
}
func (testServeSigner) Nip04Encrypt(context.Context, string, gonostr.PubKey) (string, error) {
	return "", nil
}
func (testServeSigner) Nip04Decrypt(context.Context, string, gonostr.PubKey) (string, error) {
	return "", nil
}
func (testServeSigner) GetPublicKey(context.Context) (gonostr.PubKey, error) {
	return testPubKey(1), nil
}
func (testServeSigner) PublicKey(context.Context) (string, error) {
	return fmt.Sprintf("%064x", 1), nil
}

type errPublisher struct{ err error }

func (p errPublisher) Publish(ctx context.Context, relays []string, signer nip34.Signer, events []*gonostr.Event) ([]nip34.RelayPublishResult, error) {
	return nil, p.err
}

func (m *memoryLedger) nextIDLocked() gonostr.ID {
	m.nextEvent++
	if m.nextEvent == 0 {
		m.nextEvent++
	}
	return testID(m.nextEvent)
}

func (m *memoryLedger) GetTask(ctx context.Context, id string) (*beadspb.Issue, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getTaskErr != nil {
		return nil, m.getTaskErr
	}
	return cloneIssue(m.tasks[id]), nil
}

func (m *memoryLedger) MutateTask(ctx context.Context, id string, mutate TaskMutation) (*TaskRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.getTaskErr != nil {
		return nil, m.getTaskErr
	}
	if m.taskEventIDs == nil {
		m.taskEventIDs = map[string]string{}
	}
	var current *TaskRecord
	if issue := m.tasks[id]; issue != nil {
		current = &TaskRecord{Issue: cloneIssue(issue), EventID: m.taskEventIDs[id]}
	}
	decision, err := mutate(cloneTaskRecord(current))
	if err != nil {
		return nil, err
	}
	m.lastProtocolDelta = cloneTaskProtocolDelta(decision.ProtocolDelta)
	if decision.Unchanged {
		return cloneTaskRecord(current), nil
	}
	eventID := m.nextIDLocked()
	if decision.Delete {
		m.deleteCalls++
		delete(m.tasks, id)
		delete(m.taskEventIDs, id)
		return &TaskRecord{EventID: eventID.Hex()}, nil
	}
	issue := cloneIssue(decision.Issue)
	m.tasks[id] = issue
	m.taskEventIDs[id] = eventID.Hex()
	ev, err := nip34.BuildTaskStateEvent(issue, testPubKey(1).Hex(), time.Unix(10, 0))
	if err != nil {
		return nil, err
	}
	ev.ID, ev.PubKey = eventID, testPubKey(1)
	m.lastTaskEvent = ev
	return &TaskRecord{Issue: cloneIssue(issue), EventID: eventID.Hex(), event: ev}, nil
}

func (m *memoryLedger) GetQueue(ctx context.Context, repoAddr, queue string) (*QueueRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := repoAddr + "|" + queue
	if record := m.queueRecords[key]; record != nil {
		return cloneQueueRecord(record), nil
	}
	if ids, ok := m.queues[key]; ok {
		return &QueueRecord{TaskIDs: append([]string(nil), ids...)}, nil
	}
	return nil, nil
}

func (m *memoryLedger) taskRevision(id string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.taskEventIDs[id]
}

func (m *memoryLedger) queueRevision(repoAddr, queue string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if record := m.queueRecords[repoAddr+"|"+queue]; record != nil {
		return record.EventID
	}
	return ""
}

func (m *memoryLedger) MutateQueue(ctx context.Context, repoAddr, queue string, mutate QueueMutation) (*QueueRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.queueRecords == nil {
		m.queueRecords = map[string]*QueueRecord{}
	}
	key := repoAddr + "|" + queue
	current := cloneQueueRecord(m.queueRecords[key])
	if current == nil {
		if ids, ok := m.queues[key]; ok {
			current = &QueueRecord{TaskIDs: append([]string(nil), ids...)}
		}
	}
	decision, err := mutate(cloneQueueRecord(current))
	if err != nil {
		return nil, err
	}
	if decision.Unchanged {
		return cloneQueueRecord(current), nil
	}
	out := cloneQueueRecord(decision.Queue)
	out.EventID = m.nextIDLocked().Hex()
	m.queueRecords[key] = cloneQueueRecord(out)
	m.queues[key] = append([]string(nil), out.TaskIDs...)
	return out, nil
}

type discardAudit struct{}

func (discardAudit) Record(context.Context, AuthzAuditRecord) error { return nil }

func testHandler(ledger Ledger) *Handler {
	caller := testPubKey(1).Hex()
	return &Handler{
		Ledger: ledger,
		ACL:    map[string]CallerPolicy{caller: {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}}},
		Audit:  discardAudit{},
	}
}

func testAuthorization() AuthorizationConfig {
	caller := testPubKey(1).Hex()
	return AuthorizationConfig{Callers: map[string]CallerPolicy{
		caller: {Roles: []Role{RoleAdmin}, Repositories: []string{"30617:owner:repo"}},
	}}
}

func TestTaskCreateUpdateDeleteIntentRoundTrip(t *testing.T) {
	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}}
	h := testHandler(ledger)
	now := time.Unix(2, 0)

	create, _ := nip34.BuildContextVMCommand("task/create", "server", map[string]any{
		"task_id": "task-1", "title": "created", "description": "body", "priority": "1", "repo_addr": "30617:owner:repo",
		"epic": "epic-1", "issue_type": "epic", "labels": []string{"bug", "backend"}, "depends_on": []string{"task-0"},
	}, time.Unix(1, 0))
	create.ID, create.PubKey = testID(1), testPubKey(1)
	if _, err := h.HandleIntent(context.Background(), create, now); err != nil {
		t.Fatal(err)
	}
	got := ledger.tasks["task-1"]
	if got == nil || got.Title != "created" || got.Priority != beadspb.Priority_PRIORITY_P1 || got.Epic != "epic-1" || len(got.Labels) != 2 || len(got.DependsOn) != 1 || got.GetMetadata().GetCustom()["nip34.repo_addr"] != "30617:owner:repo" {
		t.Fatalf("task not created with full state: %#v", got)
	}
	if ledger.lastTaskEvent == nil || ledger.lastTaskEvent.Kind != gonostr.Kind(nip34.KindCanonicalState) {
		t.Fatalf("create intent did not materialize canonical 30900 state: %#v", ledger.lastTaskEvent)
	}
	roundTrip, err := nip34.ParseTaskStateEvent(ledger.lastTaskEvent)
	if err != nil || roundTrip.GetId() != "task-1" || roundTrip.GetIssueType() != "epic" || roundTrip.GetPriority() != beadspb.Priority_PRIORITY_P1 || roundTrip.GetMetadata().GetCustom()["nip34.repo_addr"] != "30617:owner:repo" {
		t.Fatalf("canonical state round trip failed: issue=%#v err=%v", roundTrip, err)
	}

	update, _ := nip34.BuildContextVMCommand("task/update", "server", map[string]any{
		"task_id": "task-1", "base_event_id": ledger.taskRevision("task-1"), "priority": "P0", "issue_type": "custom-type", "set_labels": []string{"urgent"},
		"add_dependencies": []string{"task-2"}, "remove_dependencies": []string{"task-0"}, "epic": "",
	}, time.Unix(3, 0))
	update.ID, update.PubKey = testID(2), testPubKey(1)
	if _, err := h.HandleIntent(context.Background(), update, time.Unix(4, 0)); err != nil {
		t.Fatal(err)
	}
	got = ledger.tasks["task-1"]
	if got.Priority != beadspb.Priority_PRIORITY_P0 || got.IssueType != "custom-type" || got.Epic != "" || len(got.Labels) != 1 || got.Labels[0] != "urgent" || len(got.DependsOn) != 1 || got.DependsOn[0] != "task-2" {
		t.Fatalf("task not fully updated: %#v", got)
	}

	remove, _ := nip34.BuildContextVMCommand("task/delete", "server", map[string]string{"task_id": "task-1", "base_event_id": ledger.taskRevision("task-1")}, time.Unix(5, 0))
	remove.ID, remove.PubKey = testID(3), testPubKey(1)
	if _, err := h.HandleIntent(context.Background(), remove, time.Unix(6, 0)); err != nil {
		t.Fatal(err)
	}
	if ledger.tasks["task-1"] == nil || ledger.lastProtocolDelta == nil || ledger.lastProtocolDelta.Delete == nil || ledger.lastProtocolDelta.Delete.Action != TaskDeleteSoft {
		t.Fatalf("task was not soft-deleted: issue=%#v delta=%#v", ledger.tasks["task-1"], ledger.lastProtocolDelta)
	}
}

func TestTaskCreateLinksPSTFFeatureAndNIP34Root(t *testing.T) {
	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}}
	h := testHandler(ledger)
	nip34Root := testID(44).Hex()
	create, _ := nip34.BuildContextVMCommand("task/create", "server", map[string]any{
		"task_id": "task-linked", "title": "linked", "repo_addr": "30617:owner:repo",
		"feature_id": "PSTF-WS6", "nip34_event_id": nip34Root, "nip34_kind": nip34.KindPullRequest,
	}, time.Unix(1, 0))
	create.ID, create.PubKey = testID(45), testPubKey(1)
	if _, err := h.HandleIntent(context.Background(), create, time.Unix(2, 0)); err != nil {
		t.Fatal(err)
	}
	got := ledger.tasks["task-linked"]
	if got == nil || got.GetMetadata().GetCustom()["pstf.feature_id"] != "PSTF-WS6" || got.GetMetadata().GetCustom()["nostr.id"] != nip34Root || got.GetMetadata().GetCustom()["nostr.kind"] != fmt.Sprint(nip34.KindPullRequest) {
		t.Fatalf("task links missing: %#v", got)
	}
	if feature, _ := nip34.TagFirst(ledger.lastTaskEvent, "feature"); feature != "PSTF-WS6" {
		t.Fatalf("feature tag=%q", feature)
	}
	if issue, _ := nip34.TagFirst(ledger.lastTaskEvent, "issue"); issue != nip34Root {
		t.Fatalf("issue tag=%q", issue)
	}
	if !hasMarkedTag(ledger.lastTaskEvent, "e", nip34Root, "nip34-root") {
		t.Fatalf("NIP-34 root tag missing: %#v", ledger.lastTaskEvent.Tags)
	}
	if _, err := nip34.ParseTaskStateEvent(ledger.lastTaskEvent); err != nil {
		t.Fatalf("linked task state did not round trip: %v", err)
	}
}

func TestTaskClaimRequiresCoordinatorAndDoesNotMutateLegacyTask(t *testing.T) {
	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{"task-1": {Id: "task-1", Title: "claim me", Status: beadspb.Status_STATUS_OPEN}}, queues: map[string][]string{}}
	req, _ := nip34.BuildContextVMCommand("task/claim", "server", map[string]string{"task_id": "task-1", "base_event_id": ""}, time.Unix(1, 0))
	req.ID, req.PubKey = testID(1), testPubKey(1)
	resp, err := testHandler(ledger).HandleIntent(context.Background(), req, time.Unix(2, 0))
	if err != nil {
		t.Fatal(err)
	}
	var body atomicRPCResponse
	if err := json.Unmarshal([]byte(resp.Content), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error == nil || body.Error.Message != "claim coordinator is not configured" {
		t.Fatalf("claim did not fail closed: %s", resp.Content)
	}
	if got := ledger.tasks["task-1"]; got.Status != beadspb.Status_STATUS_OPEN || got.Assignee != "" {
		t.Fatalf("legacy claim path mutated task: %#v", got)
	}
}

func TestAssignedWorkerClaimsExistingDispatchAttempt(t *testing.T) {
	ledger := &memoryLedger{
		tasks: map[string]*beadspb.Issue{
			"task-1": {
				Id: "task-1", Title: "assigned work", Status: beadspb.Status_STATUS_OPEN,
				Metadata: &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": "30617:owner:repo"}},
			},
		},
		queues: map[string][]string{},
	}
	h := testHandler(ledger)
	h.ACL[testPubKey(1).Hex()] = CallerPolicy{Roles: []Role{RoleAdmin, RoleDispatcher}, Repositories: []string{"*"}}

	assign, _ := nip34.BuildContextVMCommand("task/assign", "server", map[string]any{
		"task_id": "task-1", "assignee": "agent-a", "base_event_id": "",
		"execution_attempt_id": "attempt-1", "agent_session_id": "session-1", "branch": "work/task-1",
	}, time.Unix(1, 0))
	assign.ID, assign.PubKey = testID(1), testPubKey(1)
	if _, err := h.HandleIntent(context.Background(), assign, time.Unix(2, 0)); err != nil {
		t.Fatal(err)
	}
	assignedRevision := ledger.taskRevision("task-1")
	assigned := ledger.tasks["task-1"]
	if assigned.Assignee != "agent-a" || assigned.Status != beadspb.Status_STATUS_OPEN ||
		len(assigned.ExecutionAttempts) != 1 || assigned.ExecutionAttempts[0].Status != "dispatched" {
		t.Fatalf("unexpected assigned state: %#v", assigned)
	}

	claim, _ := nip34.BuildContextVMCommand("task/claim", "server", map[string]any{
		"task_id": "task-1", "claimer": "agent-a", "base_event_id": assignedRevision,
		"execution_attempt_id": "attempt-1", "agent_session_id": "session-1", "branch": "work/task-1",
	}, time.Unix(3, 0))
	claim.ID, claim.PubKey = testID(2), testPubKey(1)
	resp, err := h.HandleIntent(context.Background(), claim, time.Unix(4, 0))
	if err != nil {
		t.Fatal(err)
	}
	var claimBody atomicRPCResponse
	if err := json.Unmarshal([]byte(resp.Content), &claimBody); err != nil {
		t.Fatal(err)
	}
	claimed := ledger.tasks["task-1"]
	if claimBody.Error == nil || claimBody.Error.Message != "claim coordinator is not configured" ||
		claimed.Assignee != "agent-a" || claimed.Status != beadspb.Status_STATUS_OPEN ||
		len(claimed.ExecutionAttempts) != 1 || claimed.ExecutionAttempts[0].Status != "dispatched" {
		t.Fatalf("uncoordinated claim changed dispatch state: task=%#v response=%s", claimed, resp.Content)
	}
}

func TestCoordinatedAssignRecordsSoftGrantAndDispatch(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	handler := b3ClaimHandler(fixture)
	repository := fixture.resolver.resolved.Repository
	caller := fixture.secret.Public().Hex()
	// The caller must hold assign authority; the b3 fixture is worker-only.
	handler.ACL[caller] = CallerPolicy{Roles: []Role{RoleWorker, RoleDispatcher}, Repositories: []string{repository}, WorkerID: "worker-a"}

	assign, _ := nip34.BuildContextVMCommand("task/assign", "server", map[string]any{
		"task_id": "task-1", "assignee": "agent-b", "repo_addr": repository, "base_event_id": fixture.task.EventID,
		"execution_attempt_id": "attempt-xyz", "agent_session_id": "session-xyz", "branch": "work/task-1",
	}, fixture.now)
	assign.ID, assign.PubKey = testID(41), fixture.secret.Public()
	prepared, err := handler.PrepareIntent(context.Background(), assign, fixture.now)
	if err != nil {
		t.Fatal(err)
	}

	// The single bundle carries the soft grant AND the dispatch operations.
	ops := map[protocol.OperationName]*protocol.Operation{}
	for index := range prepared.Bundle.Operations {
		op, err := protocol.ValidateOperationEvent(&prepared.Bundle.Operations[index].Event)
		if err != nil {
			t.Fatal(err)
		}
		ops[op.Op] = op
	}
	if ops[protocol.OpClaimRequest] == nil || ops[protocol.OpClaimGrant] == nil ||
		ops[protocol.OpExecutionStart] == nil || ops[protocol.OpSessionStart] == nil {
		t.Fatalf("coordinated assign bundle is missing operations: %v", opNames(ops))
	}
	var grantPayload materializer.ClaimGrantPayload
	if err := json.Unmarshal(ops[protocol.OpClaimGrant].Value, &grantPayload); err != nil {
		t.Fatal(err)
	}
	if !grantPayload.Soft || grantPayload.Worker != "agent-b" {
		t.Fatalf("assign grant soft=%v worker=%s", grantPayload.Soft, grantPayload.Worker)
	}
	var exec materializer.ExecutionPayload
	if err := json.Unmarshal(ops[protocol.OpExecutionStart].Value, &exec); err != nil {
		t.Fatal(err)
	}
	if exec.ID != "attempt-xyz" || exec.Agent != "agent-b" || exec.AgentSession != "session-xyz" ||
		exec.Status != "dispatched" || exec.Branch != "work/task-1" {
		t.Fatalf("execution start did not preserve the dispatch contract: %#v", exec)
	}

	// The projected V2 issue holds the soft assignment and the recorded attempt.
	issue := prepared.Bundle.ResultIssue
	if issue.Assignee != "agent-b" || len(issue.ExecutionAttempts) != 1 ||
		issue.ExecutionAttempts[0].Status != "dispatched" || issue.ExecutionAttempts[0].Id != "attempt-xyz" {
		t.Fatalf("assign result issue = %#v", issue)
	}

	// The legacy ACK gains the additive claim fields.
	var legacy map[string]any
	if err := json.Unmarshal(prepared.LegacyResult, &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy["claim_status"] != ClaimStatusConfirmed || legacy["worker"] != "agent-b" || legacy["lease_id"] == "" {
		t.Fatalf("assign legacy result missing claim fields: %#v", legacy)
	}
}

func opNames(ops map[protocol.OperationName]*protocol.Operation) []string {
	names := make([]string, 0, len(ops))
	for name := range ops {
		names = append(names, string(name))
	}
	sort.Strings(names)
	return names
}

func TestTaskCloseIntentClosesTask(t *testing.T) {
	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{"task-1": {Id: "task-1", Title: "close me", Status: beadspb.Status_STATUS_IN_PROGRESS}}, queues: map[string][]string{}}
	h := testHandler(ledger)
	req, _ := nip34.BuildContextVMCommand("task/close", "server", map[string]string{"task_id": "task-1", "base_event_id": ""}, time.Unix(1, 0))
	req.ID, req.PubKey = testID(1), testPubKey(1)
	if _, err := h.HandleIntent(context.Background(), req, time.Unix(2, 0)); err != nil {
		t.Fatal(err)
	}
	if got := ledger.tasks["task-1"]; got.Status != beadspb.Status_STATUS_CLOSED {
		t.Fatalf("task not closed: %#v", got)
	}
}

func TestQueueEnqueueDequeueRoundTrip(t *testing.T) {
	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{"task-1": {Id: "task-1", Title: "queued", Metadata: &beadspb.Metadata{Custom: map[string]string{"nip34.repo_addr": "30617:owner:repo"}}}}, queues: map[string][]string{}}
	h := testHandler(ledger)
	enq, _ := nip34.BuildContextVMCommand("queue/enqueue", "server", map[string]string{"repo_addr": "30617:owner:repo", "queue": "backlog", "task_id": "task-1", "base_event_id": ""}, time.Unix(1, 0))
	enq.ID, enq.PubKey = testID(2), testPubKey(1)
	if _, err := h.HandleIntent(context.Background(), enq, time.Unix(2, 0)); err != nil {
		t.Fatal(err)
	}
	deq, _ := nip34.BuildContextVMCommand("queue/dequeue", "server", map[string]string{"repo_addr": "30617:owner:repo", "queue": "backlog", "base_event_id": ledger.queueRevision("30617:owner:repo", "backlog")}, time.Unix(3, 0))
	deq.ID, deq.PubKey = testID(3), testPubKey(1)
	resp, err := h.HandleIntent(context.Background(), deq, time.Unix(4, 0))
	if err != nil {
		t.Fatal(err)
	}
	var body atomicRPCResponse
	if err := json.Unmarshal([]byte(resp.Content), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error == nil || body.Error.Message != "claim coordinator is not configured" || len(ledger.queueRecords["30617:owner:repo|backlog"].Leases) != 0 {
		t.Fatalf("uncoordinated dequeue reached legacy reservation path: result=%s queue=%#v", resp.Content, ledger.queueRecords["30617:owner:repo|backlog"])
	}
}

func TestTaskDeleteRequiresSuccessfulRepoLookupWhenScoped(t *testing.T) {
	lookupErr := errors.New("relay lookup failed")
	ledger := &memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}, getTaskErr: lookupErr}
	h := testHandler(ledger)
	h.RepoAddrs = []string{"30617:owner:repo"}
	req, _ := nip34.BuildContextVMCommand("task/delete", "server", map[string]string{"task_id": "task-1"}, time.Unix(1, 0))
	req.ID, req.PubKey = testID(4), testPubKey(1)
	resp, err := h.HandleIntent(context.Background(), req, time.Unix(2, 0))
	if err != nil {
		t.Fatalf("expected JSON-RPC error response, got transport error %v", err)
	}
	if ledger.deleteCalls != 0 {
		t.Fatalf("delete should not reach ledger when scoped lookup fails; deleteCalls=%d", ledger.deleteCalls)
	}
	var body struct {
		Error any `json:"error"`
	}
	if err := json.Unmarshal([]byte(resp.Content), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error == nil {
		t.Fatalf("expected JSON-RPC error response, got %s", resp.Content)
	}
}

func TestValidateIntentRejectsSignatureRecipientAndMethodMismatch(t *testing.T) {
	recipient := testPubKey(1).Hex()
	ev, err := nip34.BuildContextVMCommand("task/create", recipient, map[string]any{"repo_addr": "30617:owner:repo", "task_id": "task-1", "title": "new"}, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := validateIntentEvent(ev, recipient, func(*gonostr.Event) bool { return false }, false); err == nil {
		t.Fatal("expected invalid signature rejection")
	}
	if err := validateIntentEvent(ev, testPubKey(8).Hex(), func(*gonostr.Event) bool { return true }, false); err == nil {
		t.Fatal("expected recipient mismatch rejection")
	}
	for _, tag := range ev.Tags {
		if len(tag) >= 2 && tag[0] == "method" {
			tag[1] = "task/delete"
		}
	}
	if err := validateIntentEvent(ev, recipient, func(*gonostr.Event) bool { return true }, false); err == nil {
		t.Fatal("expected method tag mismatch rejection")
	}
}

func TestServeQualityClosePolicyRequiresTrustedAuthor(t *testing.T) {
	authorization := testAuthorization()
	authorization.ClosePolicy.RequireQuality = true
	err := Serve(context.Background(), ServeOptions{
		Relays: []string{"wss://relay.example"}, Signer: testServeSigner{}, PubKey: testPubKey(1).Hex(),
		Authorization: authorization,
	})
	if err == nil || err.Error() != "close policy requires at least one trusted quality author" {
		t.Fatalf("expected trusted quality author startup guard, got %v", err)
	}
}

func TestServeTrustedQualityAuthorRequiresProjectScope(t *testing.T) {
	err := Serve(context.Background(), ServeOptions{
		Relays: []string{"wss://relay.example"}, Signer: testServeSigner{}, PubKey: testPubKey(1).Hex(),
		Authorization: testAuthorization(), QualityAuthors: []string{testPubKey(2).Hex()},
	})
	if err == nil || err.Error() != "trusted quality authors require a quality project" {
		t.Fatalf("expected quality project startup guard, got %v", err)
	}
}

func TestServeRequiresRepoAddrInProduction(t *testing.T) {
	t.Setenv("MANIFEST_ENV", "production")
	err := Serve(context.Background(), ServeOptions{Relays: []string{"wss://relay.example"}})
	if err == nil || err.Error() != "at least one repo addr is required in production serve mode" {
		t.Fatalf("expected production repo-addr guard, got %v", err)
	}
}

func TestServeBackfillsStoredGiftWrapsBeforeStartingLiveSubscription(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pubkey := fmt.Sprintf("%064x", 1)
	journalPath := filepath.Join(t.TempDir(), "commands.json")
	journal, err := OpenCommandJournal(journalPath, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := journal.AdvanceCursor(&gonostr.Event{
		ID: testID(30), Kind: gonostr.Kind(cascadia.NIP59_GIFT_WRAP), CreatedAt: 50,
	}); err != nil {
		t.Fatal(err)
	}
	if err := journal.AdvanceCursor(&gonostr.Event{
		ID: testID(31), Kind: gonostr.Kind(nip34.KindContextVMIntent), CreatedAt: 99,
	}); err != nil {
		t.Fatal(err)
	}

	backfilled := false
	subscriptions := 0
	err = Serve(ctx, ServeOptions{
		Relays:             []string{"wss://relay.example"},
		Signer:             testServeSigner{},
		PubKey:             pubkey,
		Authorization:      testAuthorization(),
		CommandJournalPath: journalPath,
		backfill: func(_ context.Context, _ []string, filter gonostr.Filter) ([]*gonostr.Event, error) {
			if len(filter.Kinds) != 1 || filter.Kinds[0] != gonostr.Kind(cascadia.NIP59_GIFT_WRAP) {
				t.Fatalf("backfill kinds = %v, want stored gift-wrap kind 1059 only", filter.Kinds)
			}
			// The gift-wrap cursor, not the global one -- and backed off by
			// the NIP-59 randomization window, because a wrap published after
			// the cursor is routinely stamped before it.
			if filter.Since != giftWrapSince(50) {
				t.Fatalf("backfill since = %d, want the backed-off gift-wrap cursor %d instead of global cursor 99",
					filter.Since, giftWrapSince(50))
			}
			if recipients := filter.Tags["p"]; len(recipients) != 1 || recipients[0] != pubkey {
				t.Fatalf("backfill recipients = %v, want %s", recipients, pubkey)
			}
			backfilled = true
			return nil, nil
		},
		subscribe: func(_ context.Context, _ []string, filter gonostr.Filter) <-chan gonostr.RelayEvent {
			if !backfilled {
				t.Fatal("live subscription started before stored gift-wrap backfill completed")
			}
			if len(filter.Kinds) != 1 {
				t.Fatalf("live subscription kinds = %v, want one transport per subscription", filter.Kinds)
			}
			switch filter.Kinds[0] {
			case gonostr.Kind(cascadia.NIP59_GIFT_WRAP):
				if filter.Since != giftWrapSince(50) {
					t.Fatalf("stored live since = %d, want the backed-off gift-wrap cursor %d", filter.Since, giftWrapSince(50))
				}
			case gonostr.Kind(nip34.KindContextVMIntent):
				if filter.Since != 0 {
					t.Fatalf("ephemeral live since = %d, want no cursor so old signed commands can be republished", filter.Since)
				}
			case gonostr.Kind(cascadia.NIP59_EPHEMERAL_GIFT_WRAP):
				if filter.Since != 0 {
					t.Fatalf("ephemeral gift-wrap live since = %d, want no cursor", filter.Since)
				}
			default:
				t.Fatalf("unexpected live subscription kind %d", filter.Kinds[0])
			}
			subscriptions++
			ch := make(chan gonostr.RelayEvent)
			close(ch)
			return ch
		},
		verify: func(*gonostr.Event) bool { return true },
	})
	if subscriptions != 3 {
		t.Fatalf("live subscriptions = %d, want stored, plaintext ephemeral, and gift-wrap ephemeral transports", subscriptions)
	}
	if err == nil || (err.Error() != "subscription closed" && !errors.Is(err, context.Canceled)) {
		t.Fatalf("unexpected serve result: %v", err)
	}
}

func TestServeReportsUnwrapFailureAndContinuesUntilCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan gonostr.RelayEvent, 1)
	ch <- gonostr.RelayEvent{Event: gonostr.Event{ID: testID(20), Kind: gonostr.Kind(cascadia.NIP59_GIFT_WRAP)}}
	var stages []string
	err := Serve(ctx, ServeOptions{
		Relays:        []string{"wss://relay.example"},
		Signer:        testServeSigner{},
		PubKey:        fmt.Sprintf("%064x", 1),
		Authorization: testAuthorization(),
		verify:        func(*gonostr.Event) bool { return true },
		subscribe:     func(ctx context.Context, relays []string, filter gonostr.Filter) <-chan gonostr.RelayEvent { return ch },
		unwrap: func(ctx context.Context, signer casnostr.Signer, outer *gonostr.Event) (*gonostr.Event, error) {
			cancel()
			return nil, errors.New("boom")
		},
		reportError: func(stage string, err error, event *gonostr.Event) { stages = append(stages, stage) },
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation after unwrap failure, got %v", err)
	}
	if len(stages) != 1 || stages[0] != "unwrap" {
		t.Fatalf("expected unwrap error report, got %#v", stages)
	}
}

func TestServeReturnsPlainPublishError(t *testing.T) {
	ch := make(chan gonostr.RelayEvent, 1)
	req, _ := nip34.BuildContextVMCommand("task/create", fmt.Sprintf("%064x", 1), map[string]any{"task_id": "task-1", "title": "created", "repo_addr": "30617:owner:repo"}, time.Unix(1, 0))
	req.ID, req.PubKey = testID(21), testPubKey(1)
	ch <- gonostr.RelayEvent{Event: *req}
	publishErr := errors.New("publish failed")
	var stages []string
	err := Serve(context.Background(), ServeOptions{
		Relays:            []string{"wss://relay.example"},
		RepoAddrs:         []string{"30617:owner:repo"},
		Signer:            testServeSigner{},
		PubKey:            fmt.Sprintf("%064x", 1),
		Authorization:     testAuthorization(),
		verify:            func(*gonostr.Event) bool { return true },
		subscribe:         func(ctx context.Context, relays []string, filter gonostr.Filter) <-chan gonostr.RelayEvent { return ch },
		responsePublisher: errPublisher{err: publishErr},
		reportError:       func(stage string, err error, event *gonostr.Event) { stages = append(stages, stage) },
	})
	if !errors.Is(err, publishErr) {
		t.Fatalf("expected publish error, got %v", err)
	}
	if len(stages) != 1 || stages[0] != "publish_response" {
		t.Fatalf("expected publish_response report, got %#v", stages)
	}
}

func TestServeReturnsWrappedPublishError(t *testing.T) {
	ch := make(chan gonostr.RelayEvent, 1)
	ch <- gonostr.RelayEvent{Event: gonostr.Event{ID: testID(22), Kind: gonostr.Kind(cascadia.NIP59_GIFT_WRAP)}}
	inner, _ := nip34.BuildContextVMCommand("task/create", fmt.Sprintf("%064x", 1), map[string]any{"task_id": "task-1", "title": "created", "repo_addr": "30617:owner:repo"}, time.Unix(1, 0))
	inner.PubKey = testPubKey(1)
	inner.ID = inner.GetID()
	publishErr := errors.New("wrapped publish failed")
	var stages []string
	err := Serve(context.Background(), ServeOptions{
		Relays:        []string{"wss://relay.example"},
		RepoAddrs:     []string{"30617:owner:repo"},
		Signer:        testServeSigner{},
		PubKey:        fmt.Sprintf("%064x", 1),
		Authorization: testAuthorization(),
		verify:        func(*gonostr.Event) bool { return true },
		subscribe:     func(ctx context.Context, relays []string, filter gonostr.Filter) <-chan gonostr.RelayEvent { return ch },
		unwrap: func(ctx context.Context, signer casnostr.Signer, outer *gonostr.Event) (*gonostr.Event, error) {
			return inner, nil
		},
		wrap: func(ctx context.Context, signer casnostr.Signer, recipientPubkey string, rumor *gonostr.Event) (*gonostr.Event, error) {
			return &gonostr.Event{ID: testID(23), Kind: gonostr.Kind(cascadia.NIP59_GIFT_WRAP)}, nil
		},
		publishWrapped: func(ctx context.Context, relays []string, outer *gonostr.Event) error { return publishErr },
		reportError:    func(stage string, err error, event *gonostr.Event) { stages = append(stages, stage) },
	})
	if !errors.Is(err, publishErr) {
		t.Fatalf("expected wrapped publish error, got %v", err)
	}
	if len(stages) != 1 || stages[0] != "publish_wrapped_response" {
		t.Fatalf("expected publish_wrapped_response report, got %#v", stages)
	}
}

// The refusal a caller matches on must stay byte-stable, while an operator who
// reads the whole message learns which setting to change.
//
// The two properties are in tension, which is why the reason is appended and
// never substituted: existing callers compare the bare sentence exactly, and a
// handler built without a recorded reason must keep producing it unchanged.
func TestClaimRefusalCarriesTheRecordedCoordinationReason(t *testing.T) {
	newLedger := func() *memoryLedger {
		return &memoryLedger{
			tasks:  map[string]*beadspb.Issue{"task-1": {Id: "task-1", Title: "claim me", Status: beadspb.Status_STATUS_OPEN}},
			queues: map[string][]string{},
		}
	}
	claim := func(t *testing.T, handler *Handler) string {
		t.Helper()
		req, _ := nip34.BuildContextVMCommand("task/claim", "server",
			map[string]string{"task_id": "task-1", "base_event_id": ""}, time.Unix(1, 0))
		req.ID, req.PubKey = testID(1), testPubKey(1)
		resp, err := handler.HandleIntent(context.Background(), req, time.Unix(2, 0))
		if err != nil {
			t.Fatal(err)
		}
		var body atomicRPCResponse
		if err := json.Unmarshal([]byte(resp.Content), &body); err != nil {
			t.Fatal(err)
		}
		if body.Error == nil {
			t.Fatalf("claim did not fail closed: %s", resp.Content)
		}
		return body.Error.Message
	}

	// No recorded reason: the historical message, exactly.
	bare := testHandler(newLedger())
	if got := claim(t, bare); got != "claim coordinator is not configured" {
		t.Errorf("bare refusal = %q, want the unchanged message", got)
	}

	// A recorded reason is appended, so the bare sentence is still a prefix.
	for name, reason := range map[string]string{
		"dual-write required": "coordinated claiming requires a publishing dual-write mode; set --mode=dual-write (or v3-authoritative) with a materializer-state path",
		"different authority": "policy names 02ab as the single epoch authority",
		"no policy evidence":  "no owner-signed coordination policy was resolved",
	} {
		t.Run(name, func(t *testing.T) {
			handler := testHandler(newLedger())
			handler.CoordinationUnavailable = reason
			message := claim(t, handler)
			if !strings.HasPrefix(message, "claim coordinator is not configured") {
				t.Errorf("message = %q, want the stable refusal as its prefix", message)
			}
			if !strings.Contains(message, reason) {
				t.Errorf("message = %q, want it to explain %q", message, reason)
			}
		})
	}

	// Whitespace is not a reason, and must not produce a dangling colon.
	blank := testHandler(newLedger())
	blank.CoordinationUnavailable = "   "
	if got := claim(t, blank); got != "claim coordinator is not configured" {
		t.Errorf("blank reason = %q, want the unchanged message", got)
	}

	// A refused claim never mutates the task, whatever the message says.
	ledger := newLedger()
	explained := testHandler(ledger)
	explained.CoordinationUnavailable = "coordinated claiming requires dual-write materializer state"
	claim(t, explained)
	if got := ledger.tasks["task-1"]; got.Status != beadspb.Status_STATUS_OPEN || got.Assignee != "" {
		t.Fatalf("an explained refusal still mutated the task: %#v", got)
	}
}

func TestBuildListResponseIncludesOmittedSealed(t *testing.T) {
	result := memorysvc.MemoryQueryResult{
		Repository: "repo", GenerationID: "gen", OmittedSealed: 7,
		Memories: []indexstore.MemoryRecord{},
	}
	response := buildListResponse(result, time.Unix(1_701_000_000, 0))
	omitted, ok := response["omitted_sealed"]
	if !ok {
		t.Fatal("list response missing omitted_sealed field")
	}
	if omitted != 7 {
		t.Fatalf("omitted_sealed = %v, want 7", omitted)
	}
}

func TestBuildPrimeResponseIncludesOmittedSealed(t *testing.T) {
	result := &memorysvc.PrimeResult{
		Repository: "repo", GenerationID: "gen", OmittedSealed: 7,
		BudgetKind: "bytes", Budget: 1000, Used: 200,
		Entries: []memorysvc.PrimeEntry{},
	}
	response := buildPrimeResponse(result)
	omitted, ok := response["omitted_sealed"]
	if !ok {
		t.Fatal("prime response missing omitted_sealed field")
	}
	if omitted != 7 {
		t.Fatalf("omitted_sealed = %v, want 7", omitted)
	}
}
