//go:build manifest_acceptance || nostrig_acceptance

package acceptance

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/localindex"
	"github.com/chebizarro/nostrig/internal/materializer"
	manifestNostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/testsupport/liveacceptance"
)

// coordinationRepoID names the repository the coordinated-claim proof owns. It
// is separate from the ceremony's repository because the two are served by
// different coordinators, and a repository has exactly one coordination epoch
// authority.
const coordinationRepoID = "three-agent-coordination"

// proveCoordinatedClaim stands up a real coordinator and proves claim
// arbitration against it, end to end, over the same live relays.
//
// Everything a coordinated claim requires is established here rather than
// assumed: a repository whose owner is the serving identity, an owner-signed
// policy naming that identity as the single coordination epoch authority, and
// the dual-write materializer state every grant is derived from. Before this,
// the three-agent suite configured none of them, so its claim step was refused
// as unconfigured and coordination had no live proof at all (nostrig-uh7).
//
// The handler is the one Serve builds. A hand-assembled Handler would prove
// that the coordinator type works, not that a deployment of it does.
func proveCoordinatedClaim(t *testing.T, relays []string, stew, netward, gus acceptanceActor) {
	t.Helper()
	coordinator := newAcceptanceActor(t, "Coordinator")
	repository := manifestNostr.RepoAddress(coordinator.PubKey, coordinationRepoID)

	policy, err := liveacceptance.PublishCoordinationPolicy(context.Background(), relays, coordinator, repository,
		liveacceptance.CoordinationPolicySpec{
			Writers:              []string{stew.PubKey, netward.PubKey, gus.PubKey},
			CheckpointPublishers: []string{stew.PubKey, netward.PubKey, gus.PubKey},
			Authorities:          []string{coordinator.PubKey},
		})
	if err != nil {
		t.Fatalf("publish coordination policy: %v", err)
	}

	tempDir := t.TempDir()
	journalPath := filepath.Join(tempDir, "commands.json")
	outboxPath := filepath.Join(tempDir, "outbox.json")
	readyAddr := freeAcceptanceAddr(t)
	audit := &acceptanceAudit{}
	options := taskfabric.ServeOptions{
		Relays:            relays,
		RepoAddrs:         []string{repository},
		Signer:            coordinator.Signer,
		PubKey:            coordinator.PubKey,
		ObservabilityAddr: readyAddr,
		// All three racers are unconditionally entitled to claim, because the
		// property under test is arbitration, not role gating. A worker's
		// entitlement depends on the assignment, and the race mutates exactly
		// that: whichever claim the coordinator happens to authorize second
		// would be refused for not being the assignee -- true, but a statement
		// about the worker rule rather than about the grant. Role gating on
		// claims is proved by the ceremony, where Netward claims as the
		// assigned worker.
		Authorization: taskfabric.AuthorizationConfig{
			Callers: map[string]taskfabric.CallerPolicy{
				stew.PubKey:    {Roles: []taskfabric.Role{taskfabric.RoleMaintainer}, Repositories: []string{repository}, WorkerID: stew.PubKey},
				netward.PubKey: {Roles: []taskfabric.Role{taskfabric.RoleOperator}, Repositories: []string{repository}, WorkerID: netward.PubKey},
				gus.PubKey:     {Roles: []taskfabric.Role{taskfabric.RoleAdmin}, Repositories: []string{repository}, WorkerID: gus.PubKey},
			},
		},
		Audit: audit,
		// Coordinated claiming derives every grant from V3 materializer state,
		// and only dual-write opens it. The capability set is the other half:
		// a claim grant is authorized under coordination, not under plain
		// mutation, and this service is the epoch authority its own published
		// policy names. Both are sorted, as the service requires.
		DualWrite: taskfabric.DualWriteConfig{
			Enabled:                 true,
			StrictShadowEquivalence: true,
			MaterializerStatePath:   filepath.Join(tempDir, "materializer.json"),
			ProtocolVersion:         localindex.DefaultProtocolVersion,
			MaterializerVersion:     localindex.DefaultMaterializerVersion,
			MigrationAuthorization: materializer.AuthorizationDecision{
				Outcome: materializer.AuthorizationAllow,
				Capabilities: []materializer.AuthorityCapability{
					materializer.CapabilityCoordination, materializer.CapabilityMutation,
				},
			},
			PolicyReferences: map[string]taskfabric.PolicyReference{
				repository: {Coordinate: policy.Coordinate, EventID: policy.EventID},
			},
		},
		Publication: manifestNostr.ReliablePublisherOptions{
			RequiredRelays:      relays,
			AckQuorum:           2,
			OutboxPath:          outboxPath,
			PublishTimeout:      5 * time.Second,
			BaseBackoff:         200 * time.Millisecond,
			MaxBackoff:          time.Second,
			MaxAttempts:         3,
			CircuitFailureLimit: 1,
		},
		CommandJournalPath: journalPath,
		CommandRetention:   24 * time.Hour,
		HierarchyIndexPath: filepath.Join(tempDir, "coordinator-index.db"),
	}
	// Starting at all is itself part of the proof: Serve refuses to coordinate a
	// repository whose policy does not name it as the single epoch authority, so
	// a service that came up did so against real published policy evidence.
	service := startAcceptanceService(t, options, readyAddr)
	defer stopAcceptanceService(t, service)
	t.Logf("coordination repository=%s policy_event=%s epoch_authority=%s", repository, policy.EventID, coordinator.PubKey)

	runner := &acceptanceCommandRunner{
		t: t, serverPubkey: coordinator.PubKey, allRelays: relays,
		publisher: manifestNostr.NewPublisher(), journalPath: journalPath,
	}
	taskID := fmt.Sprintf("coordination-%d", time.Now().UnixNano())

	// The contended task is unassigned, so no agent holds a prior claim on it
	// and all three are equally entitled to ask.
	create := runner.run("claim-1-create", stew, "task/create", map[string]any{
		"task_id": taskID, "title": "Contended dispatch", "repo_addr": repository,
		"description": "One task, three agents, one grant",
	}, nil)
	createRevision := resultString(t, commandResult(t, create), "revision")

	// The arbitration itself: three signed claims released together.
	raced := runner.runConcurrent([]acceptanceRequest{
		{step: "claim-2-race-stew", actor: stew, method: "task/claim", params: map[string]any{
			"task_id": taskID, "base_event_id": createRevision}},
		{step: "claim-2-race-netward", actor: netward, method: "task/claim", params: map[string]any{
			"task_id": taskID, "base_event_id": createRevision}},
		{step: "claim-2-race-gus", actor: gus, method: "task/claim", params: map[string]any{
			"task_id": taskID, "base_event_id": createRevision}},
	})

	var winner acceptanceCommand
	var winnerResult map[string]any
	losers := make([]acceptanceCommand, 0, 2)
	for _, command := range raced {
		if command.response.Error == "" {
			if winnerResult != nil {
				t.Fatalf("two agents were granted the same task: %s and %s", winner.step, command.step)
			}
			winner, winnerResult = command, commandResult(t, command)
			continue
		}
		losers = append(losers, command)
	}
	if winnerResult == nil || len(losers) != 2 {
		t.Fatalf("claim race produced %d winners and %d losers, want exactly one of three",
			len(raced)-len(losers), len(losers))
	}
	if winnerResult["confirmed"] != true || winnerResult["claim_status"] != taskfabric.ClaimStatusConfirmed {
		t.Fatalf("%s won without a confirmed grant: %#v", winner.step, winnerResult)
	}
	grantEventID := resultString(t, winnerResult, "grant_event_id")
	leaseID := resultString(t, winnerResult, "lease_id")
	winningWorker := resultString(t, winnerResult, "worker")
	claimRevision := resultString(t, winnerResult, "revision")
	if winnerResult["status"] != "in_progress" || winnerResult["assignee"] != winningWorker {
		t.Fatalf("the granted claim did not take the task: %#v", winnerResult)
	}

	// A refusal that did not name the grant it lost to would leave an agent
	// unable to tell a lost race from a broken coordinator.
	for _, loser := range losers {
		conflict := acceptanceConflict(t, loser)
		if conflict.Reason != "active_claim" || conflict.GrantEventID != grantEventID ||
			conflict.LeaseID != leaseID || conflict.Worker != winningWorker || conflict.ExpiresAt == "" {
			t.Fatalf("%s did not identify the exact winner: %#v winner=%#v", loser.step, conflict, winnerResult)
		}
	}
	t.Logf("claim-2 arbitration task=%s winner=%s grant=%s lease=%s losers=%d",
		taskID, winningWorker, grantEventID, leaseID, len(losers))

	// A fourth party reading the canonical state must agree with all three
	// answers: the grant is not merely reported, it is the repository's state.
	granted := waitAgentTaskRevision(t, "claim-observer", relays, coordinator.PubKey, taskID, claimRevision, 20*time.Second)
	if granted.issue.Assignee != winningWorker || granted.issue.Status != beadspb.Status_STATUS_IN_PROGRESS {
		t.Fatalf("canonical state disagrees with the granted claim: %#v", granted.issue)
	}

	// A later claim by an agent that already lost is refused against the same
	// grant, so arbitration is a durable state and not a race artifact.
	loserActor := stew
	if winningWorker == stew.PubKey {
		loserActor = gus
	}
	late := runner.run("claim-3-late-claim", loserActor, "task/claim", map[string]any{
		"task_id": taskID, "base_event_id": claimRevision,
	}, nil)
	lateConflict := acceptanceConflict(t, late)
	if lateConflict.Reason != "active_claim" || lateConflict.GrantEventID != grantEventID || lateConflict.Worker != winningWorker {
		t.Fatalf("a late claim did not lose to the active grant: %#v", lateConflict)
	}

	// Release returns the task, and the next claim is granted a new lease. A
	// release that left the old grant active would make a lease permanent.
	winnerActor := stew
	switch winningWorker {
	case netward.PubKey:
		winnerActor = netward
	case gus.PubKey:
		winnerActor = gus
	}
	release := runner.run("claim-4-release", winnerActor, "task/release", map[string]any{
		"task_id": taskID, "lease_id": leaseID, "base_event_id": claimRevision,
	}, nil)
	releaseResult := commandResult(t, release)
	if releaseResult["released"] != true || releaseResult["claim_status"] != taskfabric.ClaimStatusReleased {
		t.Fatalf("release did not free the claim: %#v", releaseResult)
	}
	releaseRevision := resultString(t, releaseResult, "revision")

	reclaim := runner.run("claim-5-reclaim", loserActor, "task/claim", map[string]any{
		"task_id": taskID, "base_event_id": releaseRevision,
	}, nil)
	reclaimResult := commandResult(t, reclaim)
	if reclaimResult["confirmed"] != true || reclaimResult["claim_status"] != taskfabric.ClaimStatusConfirmed {
		t.Fatalf("a released task was not claimable: %#v", reclaimResult)
	}
	if resultString(t, reclaimResult, "worker") != loserActor.PubKey {
		t.Fatalf("the reclaim was granted to the wrong worker: %#v", reclaimResult)
	}
	if resultString(t, reclaimResult, "grant_event_id") == grantEventID ||
		resultString(t, reclaimResult, "lease_id") == leaseID {
		t.Fatalf("the reclaim reused the released grant: %#v", reclaimResult)
	}
	t.Logf("claim-5 reclaim task=%s worker=%s grant=%s", taskID, loserActor.PubKey,
		resultString(t, reclaimResult, "grant_event_id"))

	// Every command this coordinator served is authorized exactly once. A losing
	// claim is a conflict, not a denial: an agent that lost a race was entitled
	// to ask.
	records := audit.snapshot()
	if len(records) != len(runner.commands) {
		t.Fatalf("coordinated audit records=%d, want %d", len(records), len(runner.commands))
	}
	seen := map[string]int{}
	for _, record := range records {
		seen[record.EventID]++
		if record.Decision == "deny" {
			t.Fatalf("a coordinated claim was denied rather than arbitrated: %#v", record)
		}
	}
	for _, command := range runner.commands {
		if seen[command.event.ID.Hex()] != 1 {
			t.Fatalf("%s audit count=%d, want 1", command.step, seen[command.event.ID.Hex()])
		}
	}
}
