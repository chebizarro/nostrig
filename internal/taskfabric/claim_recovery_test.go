package taskfabric

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type claimPublicationState struct {
	mu             sync.Mutex
	bundle         nip34.SignedPublicationBundle
	receipts       map[string]bool
	attempts       map[string]int
	published      []string
	crashOrdinal   int
	crashTriggered bool
	released       bool
}

type claimCrashPublisher struct{ state *claimPublicationState }

func newClaimPublicationState(crashOrdinal int) *claimPublicationState {
	return &claimPublicationState{receipts: make(map[string]bool), attempts: make(map[string]int), crashOrdinal: crashOrdinal}
}

func (p *claimCrashPublisher) EnqueueSignedBundle(_ context.Context, bundle nip34.SignedPublicationBundle) (*nip34.BundleReport, error) {
	p.state.mu.Lock()
	defer p.state.mu.Unlock()
	if p.state.bundle.BundleID == "" {
		p.state.bundle = bundle
	} else if p.state.bundle.BundleID != bundle.BundleID {
		return nil, fmt.Errorf("unexpected claim bundle %s", bundle.BundleID)
	}
	p.publishStageLocked(nip34.PublicationStageOperation)
	return p.reportLocked(), nil
}

func (p *claimCrashPublisher) AdvanceBundle(_ context.Context, bundleID string) (*nip34.BundleReport, error) {
	p.state.mu.Lock()
	defer p.state.mu.Unlock()
	if p.state.bundle.BundleID != bundleID {
		return nil, errors.New("claim bundle not found")
	}
	for _, stage := range claimPublicationStages() {
		if !p.stageCompleteLocked(stage) {
			p.publishStageLocked(stage)
			break
		}
	}
	return p.reportLocked(), nil
}

func (p *claimCrashPublisher) BundleStatus(bundleID string) (*nip34.BundleReport, error) {
	p.state.mu.Lock()
	defer p.state.mu.Unlock()
	if p.state.bundle.BundleID != bundleID {
		return nil, errors.New("claim bundle not found")
	}
	return p.reportLocked(), nil
}

func (p *claimCrashPublisher) ReleaseBundle(bundleID string) error {
	p.state.mu.Lock()
	defer p.state.mu.Unlock()
	if p.state.bundle.BundleID != bundleID {
		return errors.New("claim bundle not found")
	}
	p.state.released = true
	return nil
}

func (p *claimCrashPublisher) publishStageLocked(stage nip34.PublicationStage) {
	for _, publication := range p.state.bundle.Events {
		if publication.Stage != stage {
			continue
		}
		id := publication.Event.ID.Hex()
		if p.state.receipts[id] {
			continue
		}
		p.state.attempts[id]++
		p.state.receipts[id] = true
		p.state.published = append(p.state.published, id)
		if stage == nip34.PublicationStageOperation && publication.Ordinal == p.state.crashOrdinal && !p.state.crashTriggered {
			p.state.crashTriggered = true
			panic(crashSignal{boundary: fmt.Sprintf("operation_%d", publication.Ordinal)})
		}
	}
}

func (p *claimCrashPublisher) stageCompleteLocked(stage nip34.PublicationStage) bool {
	for _, publication := range p.state.bundle.Events {
		if publication.Stage != stage {
			continue
		}
		if !p.state.receipts[publication.Event.ID.Hex()] {
			return false
		}
	}
	return true
}

func (p *claimCrashPublisher) reportLocked() *nip34.BundleReport {
	report := &nip34.BundleReport{BundleID: p.state.bundle.BundleID}
	for _, publication := range p.state.bundle.Events {
		reached := p.state.receipts[publication.Event.ID.Hex()]
		report.Slots = append(report.Slots, nip34.BundleSlotReceipt{
			Stage: publication.Stage, Ordinal: publication.Ordinal, EventID: publication.Event.ID.Hex(), QuorumReached: reached,
		})
	}
	report.OperationsQuorum = p.stageCompleteLocked(nip34.PublicationStageOperation)
	report.CheckpointQuorum = p.stageCompleteLocked(nip34.PublicationStageCheckpoint)
	report.CompatibilityQuorum = p.stageCompleteLocked(nip34.PublicationStageCompatibility)
	report.AuxiliaryQuorum = p.stageCompleteLocked(nip34.PublicationStageAuxiliary)
	report.RequiredStagesQuorum = report.OperationsQuorum && report.CheckpointQuorum && report.CompatibilityQuorum && report.AuxiliaryQuorum
	for _, stage := range claimPublicationStages() {
		if !p.stageCompleteLocked(stage) {
			report.EnabledStage = stage
			break
		}
	}
	return report
}

func claimPublicationStages() []nip34.PublicationStage {
	return []nip34.PublicationStage{
		nip34.PublicationStageOperation,
		nip34.PublicationStageCheckpoint,
		nip34.PublicationStageCompatibility,
		nip34.PublicationStageAuxiliary,
	}
}

func TestClaimCoordinatorRestartAtRequestAndGrantQuorumDoesNotDoubleGrant(t *testing.T) {
	for _, boundary := range []struct {
		name    string
		ordinal int
	}{{name: "after_request_quorum", ordinal: 0}, {name: "after_grant_quorum", ordinal: 1}} {
		t.Run(boundary.name, func(t *testing.T) {
			fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
			caller := gonostr.Generate()
			handler := claimAcceptanceHandler(fixture, []gonostr.SecretKey{caller})
			command := buildAcceptanceClaimCommand(t, "task/claim", byte(120+boundary.ordinal), caller.Public(), fixture, "claim-recovery-"+boundary.name)
			journalPath := filepath.Join(t.TempDir(), "commands.json")
			journal, err := OpenCommandJournal(journalPath, 100*365*24*time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			publication := newClaimPublicationState(boundary.ordinal)
			capture := &responseCapture{}
			processor := claimAcceptanceProcessor(journal, handler, fixture, &claimCrashPublisher{state: publication}, capture)
			err, crashed := catchCrash(func() error {
				return processor.processCommand(context.Background(), command, command, false)
			})
			if err != nil || !crashed {
				t.Fatalf("claim boundary err=%v crashed=%v", err, crashed)
			}
			pending, err := journal.Pending()
			if err != nil || len(pending) != 1 || pending[0].Phase != CommandBundlePrepared || pending[0].MutationBundle == nil {
				t.Fatalf("claim recovery record=%#v err=%v", pending, err)
			}
			oldPolicyRevision := pending[0].MutationBundle.Operations[0].Event.ID.Hex()
			operation, err := protocol.ValidateOperationEvent(&pending[0].MutationBundle.Operations[0].Event)
			if err != nil {
				t.Fatal(err)
			}
			oldPolicyRevision = operation.PolicyEventID

			// Current policy evidence can change or disappear after preparation.
			// Recovery must consume only the signed bundle and pinned decisions.
			fixture.resolver.resolved.EventID = fmt.Sprintf("%064x", 900+boundary.ordinal)
			fixture.resolver.resolved.Policy.Coordination.Mode = protocol.CoordinationEventual
			fixture.resolver.resolved.Policy.Coordination.Authorities = []string{}
			fixture.resolver.err = coordination.ErrPolicyUnresolved
			fixture.coordinator = restartedClaimCoordinator(fixture)
			handler = claimAcceptanceHandler(fixture, []gonostr.SecretKey{caller})
			reopened, err := OpenCommandJournal(journalPath, 100*365*24*time.Hour)
			if err != nil {
				t.Fatal(err)
			}
			pending, err = reopened.Pending()
			if err != nil || len(pending) != 1 {
				t.Fatalf("reopened pending=%#v err=%v", pending, err)
			}
			restarted := claimAcceptanceProcessor(reopened, handler, fixture, &claimCrashPublisher{state: publication}, capture)
			if err := restarted.Resume(context.Background(), pending[0]); err != nil {
				t.Fatal(err)
			}

			record, created, err := reopened.Begin(command, command, false, fixture.now)
			if err != nil || created || record.Phase != CommandComplete || !record.BundleReleased {
				t.Fatalf("recovered claim record=%#v created=%v err=%v", record, created, err)
			}
			var grantID, requestID string
			for _, prepared := range record.MutationBundle.Operations {
				op, err := protocol.ValidateOperationEvent(&prepared.Event)
				if err != nil {
					t.Fatal(err)
				}
				if op.PolicyEventID != oldPolicyRevision {
					t.Fatalf("recovery changed pinned policy %s to %s", oldPolicyRevision, op.PolicyEventID)
				}
				switch op.Op {
				case protocol.OpClaimRequest:
					requestID = prepared.Event.ID.Hex()
				case protocol.OpClaimGrant:
					grantID = prepared.Event.ID.Hex()
				}
			}
			publication.mu.Lock()
			requestAttempts, grantAttempts := publication.attempts[requestID], publication.attempts[grantID]
			publishedCount, released := len(publication.published), publication.released
			publication.mu.Unlock()
			if requestAttempts != 1 || grantAttempts != 1 || !released || publishedCount != len(record.MutationBundle.Operations)+2 {
				t.Fatalf("recovery attempts request=%d grant=%d published=%d released=%v", requestAttempts, grantAttempts, publishedCount, released)
			}
			responses := capturedResponsesByCommand(capture)
			body := decodeAtomicResponse(t, responses[command.ID.Hex()])
			if body.Error != nil || body.Result["grant_event_id"] != grantID || body.Result["confirmed"] != true {
				t.Fatalf("recovered claim ACK=%#v", body)
			}
			assertClaimV2ProjectionEquivalent(t, record.MutationBundle, body.Result)
		})
	}
}

func TestExpiredLeaseRegrantsAfterCoordinatorRestart(t *testing.T) {
	fixture := newClaimFixture(t, protocol.CoordinationCoordinated, gonostr.SecretKey{})
	firstCaller := gonostr.Generate()
	fixture.workers[firstCaller.Public().Hex()] = "worker-first"
	first, err := fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: fixture.resolver.resolved.Repository, TaskID: "task-1", CommandEventID: fmt.Sprintf("%064x", 130),
		CallerPubKey: firstCaller.Public().Hex(), ProjectV2Lifecycle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.applyBundle(t, first.Bundle)
	fixture.now = first.LeaseExpiresAt
	secondCaller := gonostr.Generate()
	fixture.workers[secondCaller.Public().Hex()] = "worker-second"
	fixture.coordinator = restartedClaimCoordinator(fixture)
	second, err := fixture.coordinator.PrepareClaim(context.Background(), ClaimCommand{
		Repository: fixture.resolver.resolved.Repository, Queue: "backlog", CommandEventID: fmt.Sprintf("%064x", 131),
		CallerPubKey: secondCaller.Public().Hex(), ProjectV2Lifecycle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	counts := map[protocol.OperationName]int{}
	for _, prepared := range second.Bundle.Operations {
		operation, err := protocol.ValidateOperationEvent(&prepared.Event)
		if err != nil {
			t.Fatal(err)
		}
		counts[operation.Op]++
	}
	if second.LeaseID == first.LeaseID || second.Worker != "worker-second" || !second.Confirmed ||
		counts[protocol.OpClaimRelease] != 1 || counts[protocol.OpClaimRequest] != 1 || counts[protocol.OpClaimGrant] != 1 {
		t.Fatalf("expired regrant plan=%#v operations=%#v", second, counts)
	}
	fixture.applyBundle(t, second.Bundle)
	stored, err := fixture.state.Load(context.Background(), second.Bundle.Repository, second.Bundle.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	fold, err := stored.Restore()
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := fold.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	var basis materializer.ReplayBasis
	if err := json.Unmarshal(stored.ReplayBasisJSON, &basis); err != nil {
		t.Fatal(err)
	}
	grant, found, err := coordination.CurrentClaimGrant(basis, snapshot.Task)
	if err != nil || !found || grant.LeaseID != second.LeaseID || grant.Worker != "worker-second" {
		t.Fatalf("regranted state=%#v found=%v err=%v", grant, found, err)
	}
}

func restartedClaimCoordinator(fixture *claimFixture) *ClaimCoordinator {
	return NewClaimCoordinator(ClaimCoordinatorOptions{
		Ledger: fixture.relay, Policy: fixture.resolver, Signer: fixture.signer, Config: fixture.config,
		Clock: func() time.Time { return fixture.now },
		ResolveWorker: func(_ context.Context, caller string) (string, error) {
			if worker := fixture.workers[caller]; worker != "" {
				return worker, nil
			}
			return caller, nil
		},
	})
}
