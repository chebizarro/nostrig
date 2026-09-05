package notificationworker_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// customerSLAAuthorizer allows every family the customer SLA corpus needs and
// resolves one open intake admission policy, mirroring the coordination
// authorizer's answers without exercising grant resolution here.
type customerSLAAuthorizer struct {
	allowEverythingAuthorizer
	applied protocol.AppliedRepositoryPolicyV1
}

func (a customerSLAAuthorizer) DecideIntakeRequest(context.Context, indexer.AuthorizedEvent, protocol.IntakeRequestV1) (indexer.AuthorizationResult, error) {
	return allow(), nil
}
func (a customerSLAAuthorizer) DecideIntakeConfiguration(context.Context, indexer.AuthorizedEvent, protocol.IntakeConfigurationV1) (indexer.AuthorizationResult, error) {
	return allow(), nil
}
func (a customerSLAAuthorizer) DecideTriageDecision(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.IntakeDecisionV1) (indexer.AuthorizationResult, error) {
	return allow(), nil
}
func (a customerSLAAuthorizer) DecideCustomer(context.Context, indexer.AuthorizedEvent, protocol.CustomerV1) (indexer.AuthorizationResult, error) {
	return allow(), nil
}
func (a customerSLAAuthorizer) DecideSLAPolicy(context.Context, indexer.AuthorizedEvent, protocol.SLAPolicyV1) (indexer.AuthorizationResult, error) {
	return allow(), nil
}
func (a customerSLAAuthorizer) ResolveIntakePolicy(context.Context, string) (protocol.AppliedRepositoryPolicyV1, error) {
	return a.applied, nil
}

type idempotentSubmitter struct {
	submitted []notification.Candidate
	seen      map[string]bool
}

func (s *idempotentSubmitter) SubmitNotificationDelivery(_ context.Context, candidate notification.Candidate) (notificationworker.SubmitResult, error) {
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	if s.seen[candidate.IdempotencyKey] {
		return notificationworker.SubmitResult{Unchanged: true}, nil
	}
	s.seen[candidate.IdempotencyKey] = true
	s.submitted = append(s.submitted, candidate)
	return notificationworker.SubmitResult{}, nil
}

// The whole item, end to end: an intake request linked to a tier-A customer
// schedules response and resolution breach plus approaching timers from the
// signed sla-policy table; a mid-clock tier change cancels the old timers by
// key -- including one already due -- and produces exactly one corrected alert
// stream; satisfaction at a signed instant settles the remaining clocks with
// no delivery; every firing is exactly-once and survives a worker restart.
func TestCustomerSLABreachSchedulingEndToEnd(t *testing.T) {
	ctx := context.Background()
	f := newAcceptanceFixture(t)
	requester := f.recipient
	requesterID := requester.Public().Hex()
	owner := f.actorKey.Public().Hex()

	applied := protocol.AppliedRepositoryPolicyV1{
		Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent,
		Settings: protocol.RepositoryPolicy{
			Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationEventual, Authorities: []string{},
				DefaultLeaseSeconds: 60, MaxLeaseSeconds: 600,
			},
			Intake: &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone},
		},
	}
	store, index := openCustomerSLAIndex(t, applied)

	// The corpus: an admitted request, a strategic customer linked to it, the
	// signed tier table, and the owner's inbox+webhook routes.
	request, err := protocol.CanonicalIntakeRequestV1(protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: f.repository,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: requesterID},
		Title:     "Sync is slow for Acme",
	})
	if err != nil {
		t.Fatal(err)
	}
	intakeEvent, err := nostrig.BuildIntakeRequestEntityEvent(request, requesterID, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := intakeEvent.Sign(requester); err != nil {
		t.Fatal(err)
	}
	coordinate, err := protocol.IntakeRequestCoordinate(requesterID, f.repository, request.IntakeID)
	if err != nil {
		t.Fatal(err)
	}
	customerCoordinate, err := protocol.CustomerCoordinate(owner, f.repository, "acme")
	if err != nil {
		t.Fatal(err)
	}
	customer := protocol.CustomerV1{
		Schema: protocol.SchemaCustomerV1, ID: "acme", CustomerCoordinate: customerCoordinate,
		Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent,
		Action: protocol.CustomerActionCreate, Name: "Acme", Tier: "strategic",
	}
	signCustomer := func(payload protocol.CustomerV1, at time.Time) string {
		event, err := nostrig.BuildCustomerEntityEvent(payload, at)
		if err != nil {
			t.Fatal(err)
		}
		if err := event.Sign(f.actorKey); err != nil {
			t.Fatal(err)
		}
		if result := ingest(t, index, event); result.Status != indexer.IngestApplied {
			t.Fatalf("customer %s = %+v", payload.Action, result)
		}
		return event.ID.Hex()
	}
	if result := ingest(t, index, intakeEvent); result.Status != indexer.IngestApplied {
		t.Fatalf("intake = %+v", result)
	}
	createID := signCustomer(customer, f.at.Add(time.Second))
	linked := customer
	linked.Action = protocol.CustomerActionLinkRequest
	linked.PreviousEventID = createID
	linked.RequestLinks = []protocol.CustomerRequestLinkV1{{Kind: protocol.CustomerRequestIntake, Ref: coordinate}}
	linkID := signCustomer(linked, f.at.Add(2*time.Second))

	slaPolicy := protocol.SLAPolicyV1{
		Schema: protocol.SchemaSLAPolicyV1, Repository: f.repository, Policy: f.policy, PolicyEventID: f.policyEvent,
		Tiers: []protocol.SLATierTargetV1{
			{Tier: "standard", ResponseSeconds: 3000, ResolutionSeconds: 5000},
			{Tier: "strategic", ResponseSeconds: 1000, ResolutionSeconds: 2000},
		},
	}
	slaEvent, err := nostrig.BuildSLAPolicyEntityEvent(slaPolicy, f.at.Add(3*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := slaEvent.Sign(f.actorKey); err != nil {
		t.Fatal(err)
	}
	if result := ingest(t, index, slaEvent); result.Status != indexer.IngestApplied {
		t.Fatalf("sla policy = %+v", result)
	}
	preferences := protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: f.repository, Owner: owner,
		Action: protocol.NotificationPreferenceActionSet, Policy: f.policy, PolicyEventID: f.policyEvent, Enabled: true,
		Routes: []protocol.NotificationRouteV1{
			{Channel: protocol.NotificationChannelInbox, Enabled: true, Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}},
			{Channel: protocol.NotificationChannelWebhook, TargetRef: "ops/primary", Enabled: true, Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}},
		},
	}
	preferenceEvent, err := nostrig.BuildNotificationPreferencesEntityEvent(preferences, f.at.Add(4*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := preferenceEvent.Sign(f.actorKey); err != nil {
		t.Fatal(err)
	}
	ingest(t, index, preferenceEvent)

	timerPath := filepath.Join(t.TempDir(), "timers.sqlite")
	timers, err := notificationworker.OpenSQLiteTimerStore(ctx, timerPath)
	if err != nil {
		t.Fatal(err)
	}
	submitter := &idempotentSubmitter{}
	newWorker := func() *notificationworker.Worker {
		return &notificationworker.Worker{
			Feed:      notificationworker.IndexSourceFeed{Store: store},
			TimerFacts: notificationworker.IndexFactRepository{
				Store: store, Roots: notificationworker.SelfRootResolver{},
				Authority: everyoneReadsAuthority{revision: strings.Repeat("1", 64)},
			},
			Timers: timers, Submitter: submitter,
		}
	}
	policy := notification.PolicyPin{Coordinate: f.policy, EventID: f.policyEvent}
	run := func(worker *notificationworker.Worker, offset int64) notificationworker.TimerRunResult {
		t.Helper()
		result, err := worker.RunDueTimers(ctx, notificationworker.TimerRunRequest{
			Repository: f.repository, WorkerIdentity: "fleet-timer-1", Policy: policy,
			Now: f.at.Add(time.Duration(offset) * time.Second),
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	worker := newWorker()

	// t0+801: the strategic response 80% mark (t0+800) has passed unanswered.
	// Four tier timers exist; exactly the approaching one fires, once, to the
	// inbox and to the webhook adapter queue.
	r1 := run(worker, 801)
	if r1.Scheduled != 4 || r1.Claimed != 1 || r1.Submitted != 2 || r1.AdapterJobs != 1 || len(r1.Breaches) != 1 {
		t.Fatalf("r1 = %+v", r1)
	}
	if len(submitter.submitted) != 2 ||
		submitter.submitted[0].Rule != protocol.NotificationRuleCustomerSLAResponseApproaching ||
		submitter.submitted[0].Evidence.Pins.Tier != "strategic" ||
		submitter.submitted[0].Evidence.Pins.SLAPolicyEventID != slaEvent.ID.Hex() ||
		submitter.submitted[0].Evidence.Pins.CustomerEventID != linkID ||
		submitter.submitted[0].Evidence.Pins.Threshold != protocol.NotificationTimerThresholdApproaching {
		t.Fatalf("strategic approaching pins = %+v", submitter.submitted)
	}
	if again := run(worker, 801); again.Claimed != 0 || again.Submitted != 0 {
		t.Fatalf("re-run resubmitted: %+v", again)
	}

	// Mid-clock tier change at t0+900. The strategic response breach is due at
	// t0+1001, but reconciliation cancels it by key before any claim: an alert
	// under a superseded revision never fires, even when it is already due.
	retiered := linked
	retiered.Action = protocol.CustomerActionUpdate
	retiered.PreviousEventID = linkID
	retiered.Tier = "standard"
	retierID := signCustomer(retiered, f.at.Add(900*time.Second))

	// Restart the worker on the same durable timer sidecar.
	if err := timers.Close(); err != nil {
		t.Fatal(err)
	}
	if timers, err = notificationworker.OpenSQLiteTimerStore(ctx, timerPath); err != nil {
		t.Fatal(err)
	}
	defer timers.Close()
	worker = newWorker()

	r2 := run(worker, 1001)
	if r2.Scheduled != 4 || r2.Cancelled != 3 || r2.Claimed != 0 || r2.Submitted != 0 {
		t.Fatalf("r2 = %+v", r2)
	}

	// t0+2401: the standard response 80% mark (t0+2400) passes unanswered. The
	// corrected stream carries the new tier and customer revision in its pins,
	// so its idempotency keys can never collide with the strategic stream's.
	r3 := run(worker, 2401)
	if r3.Claimed != 1 || r3.Submitted != 2 {
		t.Fatalf("r3 = %+v", r3)
	}
	if len(submitter.submitted) != 4 ||
		submitter.submitted[2].Rule != protocol.NotificationRuleCustomerSLAResponseApproaching ||
		submitter.submitted[2].Evidence.Pins.Tier != "standard" ||
		submitter.submitted[2].Evidence.Pins.CustomerEventID != retierID {
		t.Fatalf("standard approaching pins = %+v", submitter.submitted)
	}
	if submitter.submitted[0].IdempotencyKey == submitter.submitted[2].IdempotencyKey ||
		submitter.submitted[0].RuleRevision == submitter.submitted[2].RuleRevision {
		t.Fatal("tier change did not separate the alert streams")
	}

	// A signed triage acceptance at t0+2500 answers both clocks before the
	// standard deadlines. Every remaining timer settles with no delivery.
	decision := protocol.IntakeDecisionV1{Intake: coordinate, IntakeEventID: intakeEvent.ID.Hex(), Reason: protocol.IntakeReasonActionable, LinkedTask: "manifest-1"}
	decisionEvent, err := nostrig.BuildIntakeDecisionEvent(protocol.OpTriageAccept, decision, f.policy, f.policyEvent, "", nil, f.at.Add(2500*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := decisionEvent.Sign(f.actorKey); err != nil {
		t.Fatal(err)
	}
	if result := ingest(t, index, decisionEvent); result.Status != indexer.IngestApplied {
		t.Fatalf("decision = %+v", result)
	}

	r4 := run(worker, 3001)
	if r4.Claimed != 1 || r4.Submitted != 0 || r4.Settled != 1 || len(r4.Breaches) != 0 {
		t.Fatalf("r4 = %+v", r4)
	}
	r5 := run(worker, 5001)
	if r5.Claimed != 2 || r5.Submitted != 0 || r5.Settled != 2 || len(r5.Breaches) != 0 {
		t.Fatalf("r5 = %+v", r5)
	}
	if len(submitter.submitted) != 4 {
		t.Fatalf("final stream = %+v", submitter.submitted)
	}
}

func openCustomerSLAIndex(t *testing.T, applied protocol.AppliedRepositoryPolicyV1) (indexstore.Store, *indexer.Indexer) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	index, err := indexer.New(store, customerSLAAuthorizer{applied: applied}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "acceptance"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return store, index
}
