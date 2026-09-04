package indexer

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/intake"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// These cover the intake edges that were documented as accepted limitations
// rather than fixed: a triage stream whose parent this workspace refused, a
// window between retaining an input and folding it, a policy epoch that a
// stopped process left half applied, and an event an older binary could not
// interpret and a newer one never got a second chance at.

// intakeEdgeAuthorizer decides one named event differently from the rest, which
// is what makes "the parent was refused" expressible at all: a refused parent
// is never retained, so it can only be produced by refusing it at ingest.
type intakeEdgeAuthorizer struct {
	*intakeTestAuthorizer
	mu        sync.Mutex
	overrides map[string]AuthorizationResult
}

func (a *intakeEdgeAuthorizer) override(eventID string, result AuthorizationResult) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.overrides[eventID] = result
}

func (a *intakeEdgeAuthorizer) DecideTriageDecision(ctx context.Context, event AuthorizedEvent, operation protocol.Operation, payload protocol.IntakeDecisionV1) (AuthorizationResult, error) {
	a.mu.Lock()
	result, overridden := a.overrides[event.EventID]
	a.mu.Unlock()
	if overridden {
		return result, nil
	}
	return a.intakeTestAuthorizer.DecideTriageDecision(ctx, event, operation, payload)
}

func newIntakeEdgeIndexer(t *testing.T, path string, applied protocol.AppliedRepositoryPolicyV1) (*Indexer, indexstore.Store, *intakeEdgeAuthorizer) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &intakeEdgeAuthorizer{
		intakeTestAuthorizer: &intakeTestAuthorizer{
			teamPolicyAuthorizer: teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}},
			applied:              applied, resolve: true,
		},
		overrides: map[string]AuthorizationResult{},
	}
	idx, err := New(store, auth, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"},
		Now:          func() time.Time { return time.Unix(1_700_100_000, 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	return idx, store, auth
}

// A decision whose parent this workspace refused is not waiting for anything.
// Reporting it as missing_parent sends a triager looking for an event that was
// in hand and turned away, and leaves the projection permanently unsettled on
// evidence that can never arrive.
func TestDecisionWithARefusedParentIsRefusedForItsAncestry(t *testing.T) {
	ctx := context.Background()
	s := newIntakeScenario(t)
	request, coordinate := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)
	parent := s.decide(t, protocol.OpTriageSnooze, coordinate, request.ID.Hex(),
		protocol.IntakeReasonNeedsInformation, s.at.Add(time.Minute))
	child := s.decide(t, protocol.OpTriageDecline, coordinate, request.ID.Hex(),
		protocol.IntakeReasonOutOfScope, s.at.Add(2*time.Minute), parent.ID.Hex())

	idx, store, auth := newIntakeEdgeIndexer(t, filepath.Join(t.TempDir(), "denied.db"), s.applied(protocol.IntakeModeAnyone))
	auth.override(parent.ID.Hex(), denyAuthorization())
	// The parent is deliberately refused, so this cannot go through the
	// all-must-apply helper: the refusal is the fixture.
	for _, event := range []*gonostr.Event{request, parent, child} {
		if _, err := idx.Ingest(ctx, SourceEnvelope{Event: event}); err != nil {
			t.Fatal(err)
		}
	}

	stored := readIntakeDecision(t, store, s.repository, child.ID.Hex())
	if stored.Disposition != indexstore.DispositionRejectedMaterializer {
		t.Fatalf("child disposition = %q/%q, want rejected for its ancestry", stored.Disposition, stored.Reason)
	}
	if stored.Reason != indexstore.ReasonCode(intake.ReasonIntakeInvalidAncestry) {
		t.Fatalf("child reason = %q, want %q", stored.Reason, intake.ReasonIntakeInvalidAncestry)
	}
	if persisted := persistedDisposition(t, store, s.repository, child.ID.Hex()); persisted.Disposition != indexstore.DispositionRejectedMaterializer {
		t.Fatalf("persisted disposition = %q, want the row's verdict", persisted.Disposition)
	}

	record := readIntakeTriage(t, store, s.repository, coordinate)
	for _, eventID := range record.PendingEventIDs {
		if eventID == child.ID.Hex() {
			t.Fatalf("a decision refused for its ancestry is still listed pending: %+v", record)
		}
	}
	if !containsString(record.RejectedEventIDs, child.ID.Hex()) {
		t.Fatalf("rejected = %v, want the child", record.RejectedEventIDs)
	}
	if !record.EvidenceCompleteness.DecisionsSettled {
		t.Fatalf("the stream is settled once nothing can still arrive: %+v", record.EvidenceCompleteness)
	}
}

// A parent whose authorization this workspace could not settle is still a wait,
// but a wait on policy rather than on discovery. Saying missing_parent would
// send the same triager after an event nobody is withholding.
func TestDecisionWithAnUnsettledParentWaitsOnAuthorization(t *testing.T) {
	s := newIntakeScenario(t)
	request, coordinate := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)
	parent := s.decide(t, protocol.OpTriageSnooze, coordinate, request.ID.Hex(),
		protocol.IntakeReasonNeedsInformation, s.at.Add(time.Minute))
	child := s.decide(t, protocol.OpTriageDecline, coordinate, request.ID.Hex(),
		protocol.IntakeReasonOutOfScope, s.at.Add(2*time.Minute), parent.ID.Hex())

	idx, store, auth := newIntakeEdgeIndexer(t, filepath.Join(t.TempDir(), "unresolved.db"), s.applied(protocol.IntakeModeAnyone))
	auth.override(parent.ID.Hex(), unresolvedAuthorization("policy relay unreachable"))
	ingestAll(t, idx, []*gonostr.Event{request, parent, child})

	stored := readIntakeDecision(t, store, s.repository, child.ID.Hex())
	if stored.Disposition != indexstore.DispositionPendingParent {
		t.Fatalf("child disposition = %q, want pending", stored.Disposition)
	}
	if stored.Reason != indexstore.ReasonAuthorizationUnresolved {
		t.Fatalf("child reason = %q, want authorization_unresolved", stored.Reason)
	}
}

// The refold that explains a retained input runs in a second transaction,
// because it has to read the corpus that input is now part of. The window is
// declared while it is open and answered when the fold lands.
func TestASettledIntakeLeavesNoOpenRefoldGap(t *testing.T) {
	ctx := context.Background()
	s := newIntakeScenario(t)
	request, coordinate := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)
	decision := s.decide(t, protocol.OpTriageDecline, coordinate, request.ID.Hex(),
		protocol.IntakeReasonOutOfScope, s.at.Add(time.Minute))

	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "gaps.db"), s.applied(protocol.IntakeModeAnyone), true)
	ingestAll(t, idx, []*gonostr.Event{request, decision})
	if open := openIntakeGaps(t, store, s.repository); len(open) != 0 {
		t.Fatalf("a settled intake left gaps open: %v", open)
	}

	// A process that stopped between retaining an input and folding it leaves
	// exactly this: the input is stored and the question is open.
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.OpenGap(ctx, intakeGap(coordinate, "refold", s.repository, SourceEnvelope{},
			indexstore.ReasonProjectionUnavailable, "interrupted before the fold"))
	}); err != nil {
		t.Fatal(err)
	}
	if open := openIntakeGaps(t, store, s.repository); len(open) != 1 {
		t.Fatalf("the crash window was not declared: %v", open)
	}

	// The refresh is the repair, and it is idempotent: it re-derives from the
	// retained corpus rather than patching the rows it thinks it missed.
	if err := idx.RefreshIntakeAdmission(ctx, s.repository); err != nil {
		t.Fatal(err)
	}
	if open := openIntakeGaps(t, store, s.repository); len(open) != 0 {
		t.Fatalf("the refresh did not answer the open question: %v", open)
	}
}

// A refresh moves the snapshot in one transaction and the rows derived against
// it in many. Until every row has moved, the repository is holding two policy
// epochs, and that is reported rather than left to be inferred from a column.
func TestInterruptedPolicyEpochIsDeclaredAndRepaired(t *testing.T) {
	ctx := context.Background()
	s := newIntakeScenario(t)
	request, _ := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)

	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "epoch.db"), s.applied(protocol.IntakeModeAnyone), true)
	ingestAll(t, idx, []*gonostr.Event{request})

	if err := idx.openIntakeEpochGap(ctx, s.repository); err != nil {
		t.Fatal(err)
	}
	gaps := openIntakeGaps(t, store, s.repository)
	if len(gaps) != 1 || gaps[0].Reason != indexstore.ReasonProjectionUnavailable {
		t.Fatalf("a half-applied epoch is not visible: %v", gaps)
	}
	state, reason := coverageStateFor(t, idx, s.repository)
	if state == indexstore.CompletenessComplete {
		t.Fatalf("coverage claims complete while an epoch is half applied: %s/%s", state, reason)
	}

	if err := idx.RefreshIntakeAdmission(ctx, s.repository); err != nil {
		t.Fatal(err)
	}
	if gaps := openIntakeGaps(t, store, s.repository); len(gaps) != 0 {
		t.Fatalf("the repair left the epoch declared open: %v", gaps)
	}
}

// An event an older binary could not interpret is retained quarantined. Seeing
// it again is the only cheap occasion to reconsider it, and short-circuiting on
// "already known" is what made an upgrade need a whole generation rebuild.
func TestRediscoveryRedrivesAQuarantinedEvent(t *testing.T) {
	ctx := context.Background()
	s := newIntakeScenario(t)
	request, coordinate := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)

	idx, store, auth := newIntakeEdgeIndexer(t, filepath.Join(t.TempDir(), "upgrade.db"), s.applied(protocol.IntakeModeAnyone))
	auth.set(unresolvedAuthorization("this binary does not understand the entity"), nil)

	result, err := idx.Ingest(ctx, SourceEnvelope{Event: request})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestQuarantined {
		t.Fatalf("unsupported input status = %q, want quarantined", result.Status)
	}
	if triageExists(t, store, s.repository, coordinate) {
		t.Fatal("a quarantined request was projected")
	}

	// The binary is upgraded: what it could not interpret before, it can now.
	auth.set(allowAuthorization(), nil)
	result, err = idx.Ingest(ctx, SourceEnvelope{Event: request})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestApplied {
		t.Fatalf("rediscovery status = %q, want the event re-driven and applied", result.Status)
	}
	if !triageExists(t, store, s.repository, coordinate) {
		t.Fatal("rediscovery short-circuited: the upgraded binary never re-drove the retained event")
	}
	record := readIntakeTriage(t, store, s.repository, coordinate)
	if record.CurrentEventID != request.ID.Hex() {
		t.Fatalf("projected current = %q", record.CurrentEventID)
	}
}

// A refold triggered by evidence arriving at another coordinate has to keep the
// released decision's recorded disposition in step with the row it rewrote.
func TestDependentRefoldReclassifiesTheReleasedDecision(t *testing.T) {
	s := newIntakeScenario(t)
	duplicate, duplicateCoordinate := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)
	survivor, survivorCoordinate := s.submit(t, s.stranger, s.strangerPub, "Docs build fails on macOS", s.at.Add(time.Minute))

	merge := protocol.IntakeDecisionV1{
		Intake: duplicateCoordinate, IntakeEventID: duplicate.ID.Hex(),
		Reason: protocol.IntakeReasonDuplicate,
		MergeTarget: &protocol.IntakeMergeTargetV1{
			Type:   protocol.IntakeMergeIntoIntake,
			Intake: survivorCoordinate, IntakeEventID: survivor.ID.Hex(),
		},
	}
	mergeEvent, err := nostrig.BuildIntakeDecisionEvent(protocol.OpTriageMerge, merge, s.policy, s.policyEvent, "", nil, s.at.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := mergeEvent.Sign(s.triager); err != nil {
		t.Fatal(err)
	}

	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "dependents.db"), s.applied(protocol.IntakeModeAnyone), true)
	ingestAll(t, idx, []*gonostr.Event{duplicate, mergeEvent})
	pending := persistedDisposition(t, store, s.repository, mergeEvent.ID.Hex())
	if pending.Disposition != indexstore.DispositionPendingParent {
		t.Fatalf("a merge waiting on an unseen survivor is recorded as %q", pending.Disposition)
	}

	// The survivor arrives at its own coordinate; only a dependent refold can
	// release the merge, and it must record the release too.
	ingestAll(t, idx, []*gonostr.Event{survivor})
	released := persistedDisposition(t, store, s.repository, mergeEvent.ID.Hex())
	if released.Disposition != indexstore.DispositionApplied {
		t.Fatalf("the dependent refold updated the row but recorded %q", released.Disposition)
	}
	if released.Reason != "" {
		t.Fatalf("released merge still carries reason %q", released.Reason)
	}
}

func openIntakeGaps(t *testing.T, store indexstore.Store, repository string) []indexstore.CoverageGap {
	t.Helper()
	ctx := context.Background()
	var out []indexstore.CoverageGap
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		gaps, err := tx.OpenGaps(ctx, repository)
		if err != nil {
			return err
		}
		for _, gap := range gaps {
			if strings.HasPrefix(gap.ID, "intake-gap:") {
				out = append(out, gap)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func coverageStateFor(t *testing.T, idx *Indexer, repository string) (indexstore.Completeness, indexstore.ReasonCode) {
	t.Helper()
	report, err := idx.Coverage(context.Background(), repository)
	if err != nil {
		t.Fatal(err)
	}
	return report.State, report.Reason
}

func triageExists(t *testing.T, store indexstore.Store, repository, coordinate string) bool {
	t.Helper()
	ctx := context.Background()
	key, err := indexstore.IntakeRequestKeyForCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			return err
		}
		_, found, err = tx.IntakeTriage(ctx, key, generation)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return found
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
