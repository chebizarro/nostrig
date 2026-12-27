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
	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/testsupport/fakerelay"
	"google.golang.org/protobuf/proto"
)

type staticClaimPolicyResolver struct {
	resolved coordination.ResolvedPolicy
	err      error
}

func (r *staticClaimPolicyResolver) ResolveCurrent(context.Context, string) (coordination.ResolvedPolicy, error) {
	return r.resolved, r.err
}

func (r *staticClaimPolicyResolver) ResolveRevision(_ context.Context, _ string, eventID string) (coordination.ResolvedPolicy, error) {
	if r.err != nil {
		return coordination.ResolvedPolicy{}, r.err
	}
	if eventID != r.resolved.EventID {
		return coordination.ResolvedPolicy{}, coordination.ErrPolicyUnresolved
	}
	return r.resolved, nil
}

type claimFixture struct {
	secret      gonostr.SecretKey
	signer      nip34.Signer
	config      materializer.Config
	resolver    *staticClaimPolicyResolver
	state       MaterializerStateRepository
	relay       *RelayLedger
	coordinator *ClaimCoordinator
	now         time.Time
	workers     map[string]string
	task        *TaskRecord
	queue       *QueueRecord
}

func newClaimFixture(t *testing.T, mode protocol.CoordinationMode, secret gonostr.SecretKey) *claimFixture {
	return newTypedClaimFixture(t, mode, secret, "")
}

func newTypedClaimFixture(t *testing.T, mode protocol.CoordinationMode, secret gonostr.SecretKey, issueType string) *claimFixture {
	t.Helper()
	if secret == (gonostr.SecretKey{}) {
		secret = gonostr.Generate()
	}
	signer, err := nip34.NewPrivateKeySigner(secret.Hex())
	if err != nil {
		t.Fatal(err)
	}
	owner := secret.Public().Hex()
	repository := nip34.RepoAddress(owner, "repo")
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	policyEventID := strings.Repeat("c", 64)
	policy := protocol.RepositoryPolicy{
		Schema:  protocol.SchemaRepositoryPolicyV1,
		Writers: []string{}, CheckpointPublishers: []string{},
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode: mode, Authorities: []string{}, DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
		},
	}
	if mode == protocol.CoordinationCoordinated {
		policy.Coordination.Authorities = []string{owner}
	}
	resolved := coordination.ResolvedPolicy{
		Policy: policy, Repository: repository, RepositoryOwner: owner,
		PolicyCoordinate: fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, owner, policyD),
		EventID:          policyEventID,
	}
	config := materializer.Config{ProtocolVersion: "3", MaterializerVersion: "b2-test"}
	issue := &beadspb.Issue{Id: "task-1", Title: "Claim task", IssueType: issueType, Status: beadspb.Status_STATUS_OPEN, Repository: repository}
	baseAt := time.Unix(1_700_000_000, 0).UTC()
	baseBundle, err := PlanTaskMutation(context.Background(), TaskMutationPlanRequest{
		Intent: TaskMutationIntent{
			CommandID: strings.Repeat("d", 64), Repository: repository, Desired: issue,
			Policy: policyReference(resolved), At: baseAt,
		},
		Config: config, Signer: signer, Authorization: allowA1Mutation(),
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := NewStoredMaterializerState(baseBundle.CheckpointEvent, baseBundle.ResultReplayBasis, allowA1Mutation(), baseBundle.CompatibilityEvent.ID.Hex(), "")
	if err != nil {
		t.Fatal(err)
	}
	state, err := OpenJSONMaterializerStateRepository(filepath.Join(t.TempDir(), "materializer.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Store(context.Background(), "", stored); err != nil {
		t.Fatal(err)
	}
	fixture := &claimFixture{
		secret: secret, signer: signer, config: config,
		resolver: &staticClaimPolicyResolver{resolved: resolved}, state: state,
		now: baseAt.Add(time.Minute), workers: map[string]string{owner: "worker-a"},
		task:  &TaskRecord{Issue: cloneIssue(baseBundle.ResultIssue), EventID: baseBundle.CompatibilityEvent.ID.Hex(), CreatedAt: baseAt, event: cloneBundleEventPointer(baseBundle.CompatibilityEvent)},
		queue: &QueueRecord{TaskIDs: []string{"task-1"}, EventID: "queue-base", CreatedAt: baseAt},
	}
	// The initial queue projection the coordinator reads back through GetQueue,
	// signed by the canonical author so the relay fetch verifies it.
	queueEvent := fakerelay.SignedEvent(t, secret, *nip34.BuildQueueCollectionEventForAuthor(repository, "backlog", []string{"task-1"}, owner, baseAt))
	fixture.relay = &RelayLedger{
		Signer: signer, CanonicalAuthor: owner, MaterializerState: state, MaterializerConfig: config,
		Relays: []string{serveCanonicalRelay(t, baseBundle.CompatibilityEvent, &queueEvent)},
	}
	fixture.coordinator = NewClaimCoordinator(ClaimCoordinatorOptions{
		Ledger: fixture.relay, Policy: fixture.resolver, Signer: signer, Config: config,
		Clock: func() time.Time { return fixture.now },
		ResolveWorker: func(_ context.Context, caller string) (string, error) {
			if worker := fixture.workers[caller]; worker != "" {
				return worker, nil
			}
			return caller, nil
		},
	})
	return fixture
}

func TestClaimCoordinatorRefusesNewEpicClaim(t *testing.T) {
	fixture := newTypedClaimFixture(t, protocol.CoordinationCoordinated, gonostr.Generate(), "epic")
	for _, queue := range []string{"", "backlog"} {
		command := ClaimCommand{
			Repository: fixture.resolver.resolved.Repository, TaskID: fixture.task.Issue.Id,
			CommandEventID: strings.Repeat("1", 64), CallerPubKey: fixture.resolver.resolved.RepositoryOwner,
		}
		if queue != "" {
			command.TaskID, command.Queue = "", queue
		}
		plan, err := fixture.coordinator.PrepareClaim(context.Background(), command)
		if plan != nil || err != errEpicClaim || err.Error() != "epic tasks are structural containers and cannot be claimed" {
			t.Fatalf("queue %q: plan present = %t, error = %v", queue, plan != nil, err)
		}
	}
}

func TestClaimCoordinatorDirectAndClaimNextShareCanonicalGrant(t *testing.T) {
	secret := gonostr.Generate()
	direct := newClaimFixture(t, protocol.CoordinationCoordinated, secret)
	queued := newClaimFixture(t, protocol.CoordinationCoordinated, secret)
	commandID := strings.Repeat("1", 64)
	caller := secret.Public().Hex()
	directPlan, err := direct.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: direct.resolver.resolved.Repository, TaskID: "task-1", CommandEventID: commandID, CallerPubKey: caller,
	})
	if err != nil {
		t.Fatal(err)
	}
	queuePlan, err := queued.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: queued.resolver.resolved.Repository, Queue: "backlog", CommandEventID: commandID, CallerPubKey: caller,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(directPlan.Bundle.Operations) != 2 || len(queuePlan.Bundle.Operations) != 2 {
		t.Fatalf("operation counts direct=%d queue=%d", len(directPlan.Bundle.Operations), len(queuePlan.Bundle.Operations))
	}
	for index := range directPlan.Bundle.Operations {
		if directPlan.Bundle.Operations[index].Event.ID != queuePlan.Bundle.Operations[index].Event.ID {
			t.Fatalf("direct and queue operation %d differ", index)
		}
	}
	request, grant := claimOperations(t, queuePlan.Bundle)
	var payload materializer.ClaimGrantPayload
	if err := json.Unmarshal(grant.Value, &payload); err != nil {
		t.Fatal(err)
	}
	if request.Op != protocol.OpClaimRequest || grant.Op != protocol.OpClaimGrant || grant.TaskID != "task-1" ||
		payload.Worker != "worker-a" || payload.RequestEventID != queuePlan.RequestEventID || payload.LeaseID != queuePlan.LeaseID ||
		payload.ExpiresAt != queuePlan.LeaseExpiresAt.Unix() || !reflect.DeepEqual(payload.Frontier, queuePlan.GrantFrontier) {
		t.Fatalf("grant payload/plan mismatch: request=%#v grant=%#v payload=%#v plan=%#v", request, grant, payload, queuePlan)
	}
	if len(directPlan.Bundle.AuxiliaryEvents) != 0 || len(queuePlan.Bundle.AuxiliaryEvents) != 1 || queuePlan.Bundle.AuxiliaryEvents[0].Stage != BundleStageQueueProjection {
		t.Fatalf("auxiliary events direct=%#v queue=%#v", directPlan.Bundle.AuxiliaryEvents, queuePlan.Bundle.AuxiliaryEvents)
	}
	var leaseTags gonostr.Tags
	for _, tag := range queuePlan.Bundle.AuxiliaryEvents[0].Event.Tags {
		if len(tag) >= 2 && tag[0] == "lease" && tag[1] == "task-1" {
			leaseTags = append(leaseTags, tag)
		}
	}
	if len(leaseTags) != 1 || len(leaseTags[0]) != 5 || leaseTags[0][2] != payload.Worker || leaseTags[0][4] != payload.LeaseID {
		t.Fatalf("queue lease does not derive from grant: %#v", leaseTags)
	}
	if !queuePlan.Confirmed || queuePlan.ClaimStatus != ClaimStatusConfirmed || queuePlan.Bundle.ResultIssue.Assignee != "worker-a" {
		t.Fatalf("confirmed queue plan = %#v issue=%#v", queuePlan, queuePlan.Bundle.ResultIssue)
	}
}

func TestClaimCoordinatorIdempotencyAndCompetitorConflict(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	caller := fixture.secret.Public().Hex()
	command := ClaimCommand{Repository: fixture.resolver.resolved.Repository, TaskID: "task-1", CommandEventID: strings.Repeat("2", 64), CallerPubKey: caller}
	first, err := fixture.coordinator.PrepareClaim(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := fixture.coordinator.PrepareClaim(context.Background(), command)
	if err != nil || retry.Bundle.Operations[0].Event.ID != first.Bundle.Operations[0].Event.ID || retry.GrantEventID != first.GrantEventID {
		t.Fatalf("same command changed plan: first=%#v retry=%#v err=%v", first, retry, err)
	}
	sameWorker, err := fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: command.Repository, TaskID: "task-1", CommandEventID: strings.Repeat("3", 64), CallerPubKey: caller,
	})
	if err != nil || sameWorker.ClaimStatus != ClaimStatusExisting || !sameWorker.Bundle.Unchanged || sameWorker.GrantEventID != first.GrantEventID {
		t.Fatalf("same worker plan = %#v, %v", sameWorker, err)
	}
	attacker := gonostr.Generate().Public().Hex()
	_, err = fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: command.Repository, TaskID: "task-1", CommandEventID: strings.Repeat("4", 64), CallerPubKey: attacker,
	})
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != "active_claim" || conflict.GrantEventID != first.GrantEventID || conflict.Worker != "worker-a" || conflict.LeaseID != first.LeaseID {
		t.Fatalf("competitor conflict = %#v, %v", conflict, err)
	}
}

func TestClaimCoordinatorExpirationReleaseAndRegrant(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	caller := fixture.secret.Public().Hex()
	originalCommand := ClaimCommand{Repository: fixture.resolver.resolved.Repository, TaskID: "task-1", CommandEventID: strings.Repeat("5", 64), CallerPubKey: caller}
	first, err := fixture.coordinator.PrepareClaim(context.Background(), originalCommand)
	if err != nil {
		t.Fatal(err)
	}
	fixture.applyBundle(t, first.Bundle)
	fixture.now = first.LeaseExpiresAt.Add(-time.Second)
	existing, err := fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: originalCommand.Repository, TaskID: "task-1", CommandEventID: strings.Repeat("6", 64), CallerPubKey: caller,
	})
	if err != nil || existing.ClaimStatus != ClaimStatusExisting {
		t.Fatalf("expires_at-1 plan = %#v, %v", existing, err)
	}
	fixture.now = first.LeaseExpiresAt
	if _, err := fixture.coordinator.PrepareClaim(context.Background(), originalCommand); err == nil {
		t.Fatal("expired command identity was reused")
	} else {
		var expired *ExpiredClaimRequestError
		if !errors.As(err, &expired) || expired.LeaseID != first.LeaseID {
			t.Fatalf("expired retry = %#v, %v", expired, err)
		}
	}
	regrant, err := fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: originalCommand.Repository, TaskID: "task-1", CommandEventID: strings.Repeat("7", 64), CallerPubKey: caller,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(regrant.Bundle.Operations) != 3 || regrant.LeaseID == first.LeaseID {
		t.Fatalf("expired regrant = %#v", regrant)
	}
	releaseOperation, err := protocol.ValidateOperationEvent(&regrant.Bundle.Operations[0].Event)
	if err != nil || releaseOperation.Op != protocol.OpClaimRelease {
		t.Fatalf("first regrant operation = %#v, %v", releaseOperation, err)
	}
	var release materializer.ClaimReleasePayload
	if json.Unmarshal(releaseOperation.Value, &release) != nil || release.Reason != "expired" || release.LeaseID != first.LeaseID {
		t.Fatalf("expired release payload = %#v", release)
	}
}

func TestClaimCoordinatorExplicitReleaseAndAuthorization(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	workerCaller := gonostr.Generate().Public().Hex()
	fixture.workers[workerCaller] = "worker-a"
	claim, err := fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: fixture.resolver.resolved.Repository, TaskID: "task-1", CommandEventID: strings.Repeat("8", 64), CallerPubKey: workerCaller,
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.applyBundle(t, claim.Bundle)
	attacker := gonostr.Generate().Public().Hex()
	if _, err := fixture.coordinator.PrepareRelease(context.Background(), ReleaseCommand{
		Repository: claim.Bundle.Repository, TaskID: "task-1", LeaseID: claim.LeaseID,
		CommandEventID: strings.Repeat("9", 64), CallerPubKey: attacker,
	}); err == nil {
		t.Fatal("unrelated caller released claim")
	}
	release, err := fixture.coordinator.PrepareRelease(context.Background(), ReleaseCommand{
		Repository: claim.Bundle.Repository, TaskID: "task-1", LeaseID: claim.LeaseID,
		CommandEventID: strings.Repeat("a", 64), CallerPubKey: workerCaller,
	})
	if err != nil {
		t.Fatal(err)
	}
	if release.ClaimStatus != ClaimStatusReleased || len(release.Bundle.Operations) != 1 || release.Bundle.ResultIssue.Assignee != "" {
		t.Fatalf("worker release plan = %#v issue=%#v", release, release.Bundle.ResultIssue)
	}

	coordinatorFixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	otherWorkerCaller := gonostr.Generate().Public().Hex()
	coordinatorFixture.workers[otherWorkerCaller] = "worker-a"
	coordinatorClaim, err := coordinatorFixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: coordinatorFixture.resolver.resolved.Repository, TaskID: "task-1",
		CommandEventID: strings.Repeat("f", 64), CallerPubKey: otherWorkerCaller,
	})
	if err != nil {
		t.Fatal(err)
	}
	coordinatorFixture.applyBundle(t, coordinatorClaim.Bundle)
	authorityCaller := coordinatorFixture.secret.Public().Hex()
	coordinatorFixture.workers[authorityCaller] = "coordinator-worker"
	if _, err := coordinatorFixture.coordinator.PrepareRelease(context.Background(), ReleaseCommand{
		Repository: coordinatorClaim.Bundle.Repository, TaskID: "task-1", LeaseID: coordinatorClaim.LeaseID,
		CommandEventID: strings.Repeat("0", 63) + "1", CallerPubKey: authorityCaller,
	}); err != nil {
		t.Fatalf("policy coordinator release failed: %v", err)
	}
}

func TestClaimCoordinatorEventualIsUnsafeAndDoesNotReserveQueue(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationEventual, gonostr.SecretKey{})
	caller := fixture.secret.Public().Hex()
	plan, err := fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: fixture.resolver.resolved.Repository, Queue: "backlog", CommandEventID: strings.Repeat("b", 64), CallerPubKey: caller,
	})
	if err != nil {
		t.Fatal(err)
	}
	if plan.Confirmed || plan.ClaimStatus != ClaimStatusUnsafeUntilConfirmed || plan.CandidateRequestID != plan.RequestEventID ||
		plan.CandidateWorker != "worker-a" || plan.GrantEventID != "" || plan.LeaseID != "" {
		t.Fatalf("eventual plan = %#v", plan)
	}
	if len(plan.Bundle.Operations) != 1 || len(plan.Bundle.AuxiliaryEvents) != 0 || plan.Bundle.ResultIssue.Assignee != "" {
		t.Fatalf("unsafe plan mutated confirmed resources: %#v issue=%#v", plan.Bundle, plan.Bundle.ResultIssue)
	}
	operation, err := protocol.ValidateOperationEvent(&plan.Bundle.Operations[0].Event)
	if err != nil || operation.Op != protocol.OpClaimRequest {
		t.Fatalf("eventual operation = %#v, %v", operation, err)
	}
}

type staleFrontierClaimLedger struct{ base ClaimPreparingLedger }

func (l staleFrontierClaimLedger) PrepareClaimMutation(ctx context.Context, request ClaimMutationRequest, mutate ClaimMutation) (*MutationBundle, error) {
	return l.base.PrepareClaimMutation(ctx, request, func(resources ClaimResources) (ClaimMutationResult, error) {
		resources.Frontier = []string{strings.Repeat("f", 64)}
		return mutate(resources)
	})
}

// TestClaimCoordinatorRefusesGrantWhenPolicyNamesTwoCoordinators proves the
// grant-issuance half of coordinator epoch safety. The control case is a
// single-authority policy under which this coordinator legitimately grants. The
// only change in the failing cases is a second coordinator named for the same
// epoch: coordination then belongs to nobody, so this coordinator -- which was
// authorized a moment earlier -- signs no grant at all. Two configured
// coordinators therefore cannot both issue grants for one epoch; they issue
// none, rather than one each.
func TestClaimCoordinatorRefusesGrantWhenPolicyNamesTwoCoordinators(t *testing.T) {
	secret := gonostr.Generate()
	caller := secret.Public().Hex()
	second := gonostr.Generate().Public().Hex()

	// Control: exactly one coordination authority issues exactly one grant.
	control := newClaimFixture(t, protocol.CoordinationCoordinated, secret)
	controlPlan, err := control.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: control.resolver.resolved.Repository, TaskID: "task-1",
		CommandEventID: strings.Repeat("7", 64), CallerPubKey: caller,
	})
	if err != nil {
		t.Fatalf("single-authority policy did not grant: %v", err)
	}
	if !controlPlan.Confirmed || controlPlan.GrantEventID == "" {
		t.Fatalf("control plan is not a confirmed grant: %#v", controlPlan)
	}

	epochUnsafe := map[string]func(*protocol.RepositoryCoordinationPolicy){
		"second coordinator added": func(c *protocol.RepositoryCoordinationPolicy) {
			authorities := []string{caller, second}
			sort.Strings(authorities)
			c.Authorities = authorities
		},
		"second coordinator claiming single": func(c *protocol.RepositoryCoordinationPolicy) {
			authorities := []string{caller, second}
			sort.Strings(authorities)
			c.Authorities = authorities
			c.EpochPolicy = protocol.EpochPolicySingle
		},
		"reserved threshold declaration": func(c *protocol.RepositoryCoordinationPolicy) {
			authorities := []string{caller, second}
			sort.Strings(authorities)
			c.Authorities = authorities
			c.EpochPolicy = protocol.EpochPolicyThreshold
		},
		"reserved election declaration": func(c *protocol.RepositoryCoordinationPolicy) {
			authorities := []string{caller, second}
			sort.Strings(authorities)
			c.Authorities = authorities
			c.EpochPolicy = protocol.EpochPolicyElection
		},
	}
	for name, mutate := range epochUnsafe {
		t.Run(name, func(t *testing.T) {
			fixture := newClaimFixture(t, protocol.CoordinationCoordinated, secret)
			mutate(&fixture.resolver.resolved.Policy.Coordination)

			plan, err := fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
				Repository: fixture.resolver.resolved.Repository, TaskID: "task-1",
				CommandEventID: strings.Repeat("8", 64), CallerPubKey: caller,
			})
			if err == nil {
				t.Fatalf("two configured coordinators produced a grant: %#v", plan)
			}
			if plan != nil {
				t.Fatalf("refused claim still returned a plan: %#v", plan)
			}
			if !strings.Contains(err.Error(), "does not establish an exclusive coordination epoch") {
				t.Fatalf("unexpected refusal: %v", err)
			}

			// A coordinator that cannot grant also cannot seize someone else's
			// lease by way of the coordinator release path.
			releasePlan, releaseErr := fixture.coordinator.PrepareRelease(context.Background(), ReleaseCommand{
				Repository: fixture.resolver.resolved.Repository, TaskID: "task-1",
				LeaseID: controlPlan.LeaseID, CommandEventID: strings.Repeat("9", 64), CallerPubKey: caller,
			})
			if releaseErr == nil {
				t.Fatalf("epoch-unsafe policy authorized a coordinator release: %#v", releasePlan)
			}
		})
	}
}

func TestClaimCoordinatorRejectsStaleFrontier(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	fixture.coordinator.options.Ledger = staleFrontierClaimLedger{base: fixture.relay}
	_, err := fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: fixture.resolver.resolved.Repository, TaskID: "task-1",
		CommandEventID: strings.Repeat("e", 64), CallerPubKey: fixture.secret.Public().Hex(),
	})
	if err == nil || !strings.Contains(err.Error(), "frontier changed") {
		t.Fatalf("stale frontier error = %v", err)
	}
}

func TestClaimCoordinatorSerializesConcurrentGrantIssuanceWithoutDeadlock(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	const competitors = 32
	callers := make([]string, competitors)
	for index := range callers {
		callers[index] = gonostr.Generate().Public().Hex()
	}
	results := make(chan error, competitors)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for index, caller := range callers {
		index, caller := index, caller
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
				Repository: fixture.resolver.resolved.Repository, Queue: "backlog",
				CommandEventID: fmt.Sprintf("%064x", index+1), CallerPubKey: caller,
			})
			results <- err
		}()
	}
	close(start)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent claim planning deadlocked")
	}
	close(results)
	successes, conflicts := 0, 0
	for err := range results {
		if err == nil {
			successes++
			continue
		}
		var conflict *ConflictError
		if errors.As(err, &conflict) && conflict.Reason == "active_claim" {
			conflicts++
			continue
		}
		t.Fatalf("unexpected concurrent error: %v", err)
	}
	if successes != 1 || conflicts != competitors-1 {
		t.Fatalf("concurrent results successes=%d conflicts=%d", successes, conflicts)
	}
}

func (f *claimFixture) applyBundle(t *testing.T, bundle *MutationBundle) {
	t.Helper()
	previous, err := f.state.Load(context.Background(), bundle.Repository, bundle.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	next, err := NewStoredMaterializerState(bundle.CheckpointEvent, bundle.ResultReplayBasis, allowA1Mutation(), bundle.CompatibilityEvent.ID.Hex(), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.state.Store(context.Background(), previous.CheckpointID, next); err != nil {
		t.Fatal(err)
	}
	f.task = &TaskRecord{
		Issue: proto.Clone(bundle.ResultIssue).(*beadspb.Issue), EventID: bundle.CompatibilityEvent.ID.Hex(),
		CreatedAt: time.Unix(int64(bundle.CompatibilityEvent.CreatedAt), 0).UTC(), event: cloneBundleEventPointer(bundle.CompatibilityEvent),
	}
}

func claimOperations(t *testing.T, bundle *MutationBundle) (*protocol.Operation, *protocol.Operation) {
	t.Helper()
	if bundle == nil || len(bundle.Operations) != 2 {
		t.Fatalf("claim bundle operations = %#v", bundle)
	}
	request, err := protocol.ValidateOperationEvent(&bundle.Operations[0].Event)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := protocol.ValidateOperationEvent(&bundle.Operations[1].Event)
	if err != nil {
		t.Fatal(err)
	}
	return request, grant
}

func TestSoftGrantExpiryReclaim(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	caller := fixture.secret.Public().Hex()
	repo := fixture.resolver.resolved.Repository

	// 1) Assign a soft grant to worker-a.
	assignA, err := fixture.coordinator.PrepareAssign(context.Background(), AssignCommand{
		Repository: repo, TaskID: "task-1", Assignee: "worker-a",
		CommandEventID: strings.Repeat("a1", 32), CallerPubKey: caller,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !assignA.Confirmed || assignA.ClaimStatus != ClaimStatusConfirmed || assignA.Worker != "worker-a" {
		t.Fatalf("soft assign plan = %#v", assignA)
	}
	_, grant := claimOperations(t, assignA.Bundle)
	var grantPayload materializer.ClaimGrantPayload
	if err := json.Unmarshal(grant.Value, &grantPayload); err != nil {
		t.Fatal(err)
	}
	if !grantPayload.Soft {
		t.Fatalf("soft grant payload has Soft=false: %#v", grantPayload)
	}

	// 2) Advance past lease expiry and verify release-then-regrant to worker-b.
	fixture.now = fixture.now.Add(10 * time.Minute)
	fixture.applyBundle(t, assignA.Bundle)
	assignB, err := fixture.coordinator.PrepareAssign(context.Background(), AssignCommand{
		Repository: repo, TaskID: "task-1", Assignee: "worker-b",
		CommandEventID: strings.Repeat("b1", 32), CallerPubKey: caller,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !assignB.Confirmed || assignB.Worker != "worker-b" {
		t.Fatalf("reclaim assign plan = %#v, err=%v", assignB, err)
	}

	// 3) The reclaim bundle must contain a release before the new grant.
	ops := assignB.Bundle.Operations
	if len(ops) < 3 {
		t.Fatalf("expected >=3 operations (release+request+grant), got %d", len(ops))
	}
	releaseOp, err := protocol.ValidateOperationEvent(&ops[0].Event)
	if err != nil || releaseOp.Op != protocol.OpClaimRelease {
		t.Fatalf("first operation is not a release: %v, %v", releaseOp, err)
	}
	requestOp, err := protocol.ValidateOperationEvent(&ops[1].Event)
	if err != nil || requestOp.Op != protocol.OpClaimRequest {
		t.Fatalf("second operation is not a request: %v, %v", requestOp, err)
	}
	grantOp, err := protocol.ValidateOperationEvent(&ops[2].Event)
	if err != nil || grantOp.Op != protocol.OpClaimGrant {
		t.Fatalf("third operation is not a grant: %v, %v", grantOp, err)
	}
	var newPayload materializer.ClaimGrantPayload
	if err := json.Unmarshal(grantOp.Value, &newPayload); err != nil {
		t.Fatal(err)
	}
	if !newPayload.Soft || newPayload.Worker != "worker-b" {
		t.Fatalf("reclaim grant soft=%v worker=%s", newPayload.Soft, newPayload.Worker)
	}

	// 4) A competitor cannot claim or assign while the soft grant is live.
	attacker := gonostr.Generate().Public().Hex()
	fixture.workers[attacker] = ""
	_, err = fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: repo, TaskID: "task-1",
		CommandEventID: strings.Repeat("c1", 32), CallerPubKey: attacker, Worker: "",
	})
	var conflict *ConflictError
	if !errors.As(err, &conflict) || conflict.Reason != "active_claim" {
		t.Fatalf("competitor conflict = %#v, err=%v", conflict, err)
	}
}

// TestReleaseClearsAssignSetSoftGrant verifies task/release plumbing for a grant
// established by task/assign: the soft-lease worker releasing it clears both the
// assignment and the assignee_soft marker end to end through the coordinator.
func TestReleaseClearsAssignSetSoftGrant(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	repo := fixture.resolver.resolved.Repository
	caller := fixture.secret.Public().Hex() // resolves to worker-a via the fixture ACL

	assign, err := fixture.coordinator.PrepareAssign(context.Background(), AssignCommand{
		Repository: repo, TaskID: "task-1", Assignee: "worker-a",
		CommandEventID: strings.Repeat("d1", 32), CallerPubKey: caller,
		Dispatch: &AssignDispatch{AttemptID: "attempt-1", SessionID: "session-1", Branch: "work/1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !assign.Bundle.ResultCheckpoint.Task.AssigneeSoft {
		t.Fatalf("assign did not set a soft grant: %#v", assign.Bundle.ResultCheckpoint.Task)
	}
	fixture.applyBundle(t, assign.Bundle)

	release, err := fixture.coordinator.PrepareRelease(context.Background(), ReleaseCommand{
		Repository: repo, TaskID: "task-1", LeaseID: assign.LeaseID,
		CommandEventID: strings.Repeat("d2", 32), CallerPubKey: caller,
	})
	if err != nil {
		t.Fatal(err)
	}
	if release.ClaimStatus != ClaimStatusReleased || len(release.Bundle.Operations) != 1 {
		t.Fatalf("release plan = %#v", release)
	}
	releaseOp, err := protocol.ValidateOperationEvent(&release.Bundle.Operations[0].Event)
	if err != nil || releaseOp.Op != protocol.OpClaimRelease {
		t.Fatalf("release operation = %v, %v", releaseOp, err)
	}
	task := release.Bundle.ResultCheckpoint.Task
	if task.Assignee != "" || task.AssigneeSoft {
		t.Fatalf("release left a soft assignment: assignee=%q soft=%v", task.Assignee, task.AssigneeSoft)
	}
}

// TestAssignDispatchSupersedesPriorAttemptOnReclaim proves the dual-write path:
// a soft-grant reassignment (after the prior lease expires) records the new
// execution attempt AND supersedes the prior non-terminal attempt and cancels
// its session as durable operations -- recordDispatch's contract, in one bundle.
func TestAssignDispatchSupersedesPriorAttemptOnReclaim(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	caller := fixture.secret.Public().Hex()
	repo := fixture.resolver.resolved.Repository

	first, err := fixture.coordinator.PrepareAssign(context.Background(), AssignCommand{
		Repository: repo, TaskID: "task-1", Assignee: "agent-b",
		CommandEventID: strings.Repeat("a1", 32), CallerPubKey: caller,
		Dispatch: &AssignDispatch{AttemptID: "attempt-1", SessionID: "session-1", Branch: "work/1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The first assign opens the attempt and its session alongside the soft grant.
	firstOps := map[protocol.OperationName]bool{}
	for index := range first.Bundle.Operations {
		op, err := protocol.ValidateOperationEvent(&first.Bundle.Operations[index].Event)
		if err != nil {
			t.Fatal(err)
		}
		firstOps[op.Op] = true
	}
	if !firstOps[protocol.OpExecutionStart] || !firstOps[protocol.OpSessionStart] {
		t.Fatalf("first assign did not open attempt/session: %v", firstOps)
	}
	if attempts := first.Bundle.ResultIssue.ExecutionAttempts; len(attempts) != 1 || attempts[0].Status != "dispatched" {
		t.Fatalf("first assign attempts = %#v", attempts)
	}

	// Advance past the lease so the reassignment is admitted, then reassign.
	fixture.now = fixture.now.Add(10 * time.Minute)
	fixture.applyBundle(t, first.Bundle)
	second, err := fixture.coordinator.PrepareAssign(context.Background(), AssignCommand{
		Repository: repo, TaskID: "task-1", Assignee: "agent-c",
		CommandEventID: strings.Repeat("a2", 32), CallerPubKey: caller,
		Dispatch: &AssignDispatch{AttemptID: "attempt-2", SessionID: "session-2", Branch: "work/2"},
	})
	if err != nil {
		t.Fatal(err)
	}

	var supersededEnd, cancelledSession, newStart, newSession bool
	for index := range second.Bundle.Operations {
		op, err := protocol.ValidateOperationEvent(&second.Bundle.Operations[index].Event)
		if err != nil {
			t.Fatal(err)
		}
		switch op.Op {
		case protocol.OpExecutionEnd:
			var payload materializer.ExecutionPayload
			if err := json.Unmarshal(op.Value, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ID == "attempt-1" && payload.Status == "superseded" && payload.StatusReason == "superseded by attempt-2" {
				supersededEnd = true
			}
		case protocol.OpSessionEnd:
			var payload materializer.AgentSessionPayload
			if err := json.Unmarshal(op.Value, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ID == "session-1" && payload.Status == "cancelled" {
				cancelledSession = true
			}
		case protocol.OpExecutionStart:
			var payload materializer.ExecutionPayload
			if err := json.Unmarshal(op.Value, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ID == "attempt-2" && payload.Agent == "agent-c" && payload.Status == "dispatched" {
				newStart = true
			}
		case protocol.OpSessionStart:
			var payload materializer.AgentSessionPayload
			if err := json.Unmarshal(op.Value, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ID == "session-2" {
				newSession = true
			}
		}
	}
	if !supersededEnd || !cancelledSession || !newStart || !newSession {
		t.Fatalf("reassign dispatch ops: supersededEnd=%v cancelledSession=%v newStart=%v newSession=%v",
			supersededEnd, cancelledSession, newStart, newSession)
	}

	// The projected V2 issue retires the old attempt and records the new one,
	// in the same order the legacy recordDispatch path emits them (prior attempts
	// updated in place, the new attempt appended last).
	projected := second.Bundle.ResultIssue.ExecutionAttempts
	if len(projected) != 2 || projected[0].Id != "attempt-1" || projected[0].Status != "superseded" ||
		projected[1].Id != "attempt-2" || projected[1].Status != "dispatched" {
		t.Fatalf("reassign result attempts = %#v", projected)
	}
}

// TestSoftGrantPromotesToHardClaim proves the soft-lease holder's task/claim is
// promoted to a hard grant in place: planClaimOperations detects the active soft
// grant and, because the claim-grant register is last-writer-wins and only a
// release clears assignee_soft, emits release+request+grant so the resulting
// checkpoint carries a hard (assignee_soft=false) claim for the same worker.
func TestSoftGrantPromotesToHardClaim(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	caller := fixture.secret.Public().Hex()
	repo := fixture.resolver.resolved.Repository

	// 1) Assign a soft grant to worker-a (the identity the caller resolves to).
	assign, err := fixture.coordinator.PrepareAssign(context.Background(), AssignCommand{
		Repository: repo, TaskID: "task-1", Assignee: "worker-a",
		CommandEventID: strings.Repeat("e1", 32), CallerPubKey: caller,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !assign.Bundle.ResultCheckpoint.Task.AssigneeSoft {
		t.Fatalf("assign did not record a soft grant: %#v", assign.Bundle.ResultCheckpoint.Task)
	}
	fixture.applyBundle(t, assign.Bundle)

	// 2) The soft holder claims the task while the soft grant is still live.
	promo, err := fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: repo, TaskID: "task-1",
		CommandEventID: strings.Repeat("e2", 32), CallerPubKey: caller,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !promo.Confirmed || promo.ClaimStatus != ClaimStatusConfirmed || promo.Worker != "worker-a" {
		t.Fatalf("promotion plan = %#v", promo)
	}

	// 3) The bundle releases the soft grant before re-granting a hard one.
	ops := promo.Bundle.Operations
	if len(ops) < 3 {
		t.Fatalf("expected >=3 operations (release+request+grant), got %d", len(ops))
	}
	releaseOp, err := protocol.ValidateOperationEvent(&ops[0].Event)
	if err != nil || releaseOp.Op != protocol.OpClaimRelease {
		t.Fatalf("first operation is not a release: %v, %v", releaseOp, err)
	}
	requestOp, err := protocol.ValidateOperationEvent(&ops[1].Event)
	if err != nil || requestOp.Op != protocol.OpClaimRequest {
		t.Fatalf("second operation is not a request: %v, %v", requestOp, err)
	}
	grantOp, err := protocol.ValidateOperationEvent(&ops[2].Event)
	if err != nil || grantOp.Op != protocol.OpClaimGrant {
		t.Fatalf("third operation is not a grant: %v, %v", grantOp, err)
	}
	var grantPayload materializer.ClaimGrantPayload
	if err := json.Unmarshal(grantOp.Value, &grantPayload); err != nil {
		t.Fatal(err)
	}
	if grantPayload.Soft || grantPayload.Worker != "worker-a" {
		t.Fatalf("promotion grant soft=%v worker=%s", grantPayload.Soft, grantPayload.Worker)
	}

	// 4) The materialized checkpoint holds a hard claim: assignee_soft cleared.
	task := promo.Bundle.ResultCheckpoint.Task
	if task.Assignee != "worker-a" || task.AssigneeSoft {
		t.Fatalf("promoted checkpoint assignee=%q soft=%v", task.Assignee, task.AssigneeSoft)
	}
}
