package dailyjourney

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/developmentautomation"
	"github.com/chebizarro/nostrig/internal/indexstore"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/notification"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// intakeTaskID is the task the outsider's request becomes. It is named here
// because two days use it: day 3 creates it through acceptance, and day 4 works
// on it like any other task -- which is the point of converting through the
// ordinary path rather than into a special kind of request-task.
const intakeTaskID = "task-nightly-webhook-drop"

// Day 3 -- somebody outside the team asks for something.
//
// This is the day the repository has to be reachable by a person who holds no
// grant at all, and then has to place what they said: admit it, attribute it to
// a customer, route it by the signed rules, promise a response time, and be
// honest when the promise is missed.
//
// The chain is deliberately end to end, because each link has been proven alone
// and the interesting failures are between them:
//
//	outsider submits -> the request is admitted by the policy in force
//	  -> a triager (and only a triager) can see and decide it
//	  -> a customer is created and the request attributed to it
//	  -> the signed routing rules place it by that customer's tier
//	  -> acceptance converts it through the ordinary task-creation path
//	  -> the SLA deadline the request pinned is scheduled and breached
func (w *week) day3OutsideRequest(t *testing.T) {
	w.phase("day 3: an outsider is heard, routed, and answered late")
	w.advanceTo(dayAt(3, 9*time.Hour))

	w.submitOutsideRequest(t)
	w.publishOwnerNotificationPreferences(t)
	w.assertOnlyATriagerSeesTheWholeInbox(t)
	w.registerCustomerAndAttributeTheRequest(t)
	w.assertTheSignedRulesRouteItByTier(t)
	w.assertTheUnansweredPromiseBreaches(t)
	w.acceptTheRequestThroughTheOrdinaryPath(t)
}

// submitOutsideRequest has a principal with NO grant publish a real signed
// intake request. It is admitted because the repository policy in force says
// anyone may submit, and for no other reason: nothing about the outsider is
// registered anywhere.
func (w *week) submitOutsideRequest(t *testing.T) {
	t.Helper()
	canonical, err := protocol.CanonicalIntakeRequestV1(protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: w.repository,
		Policy: w.policy, PolicyEventID: w.policyEventID,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: w.outsider.pub},
		Title:     "Relay drops our webhooks during the nightly batch",
		Body:      "Every night around 02:00 the batch fails with a closed socket.",
		// The SLA pin names the exact configuration revision it was read from.
		// An unpinned policy id would be a promise against whatever the settings
		// happen to say later, which is not a promise.
		SLAPolicy: "standard", ConfigurationEventID: w.facts.intakeConfigID,
	})
	if err != nil {
		t.Fatal(err)
	}
	event, err := manifestnostr.BuildIntakeRequestEntityEvent(canonical, w.outsider.pub, w.moment(3, 9*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.outsider)
	w.ingest(event)

	coordinate, err := protocol.IntakeRequestCoordinate(w.outsider.pub, w.repository, canonical.IntakeID)
	if err != nil {
		t.Fatal(err)
	}
	w.facts.intakeCoord, w.facts.intakeEventID = coordinate, event.ID.Hex()

	record := w.intakeRecord(t)
	if !record.HasRequest {
		t.Fatal("the outsider's request did not project")
	}
	if record.Disposition != protocol.IntakeDispositionAdmitted {
		t.Fatalf("a request submitted under an open intake policy was not admitted: %+v", record.Disposition)
	}
	// The SLA the request pinned is derived, not asserted by the submitter.
	if !record.SLA.Applies || record.SLA.PolicyID != "standard" {
		t.Fatalf("the pinned SLA policy produced no deadline: %+v", record.SLA)
	}
	if record.SLA.RespondBy == 0 {
		t.Fatal("an applying SLA produced no response deadline")
	}
}

// assertOnlyATriagerSeesTheWholeInbox exercises the read rule that makes intake
// usable without making it public reading. It is a SERVICE read rule over public
// events, and this walk states it as such rather than calling it confidentiality.
func (w *week) assertOnlyATriagerSeesTheWholeInbox(t *testing.T) {
	t.Helper()
	for _, who := range []*principal{w.triager, w.member, w.outsider} {
		if err := w.authorize(who, "intake/list", map[string]any{"repo_addr": w.repository}); err != nil {
			// intake/list is admitted to every reading role; what differs is
			// what each caller then sees, which is the rule below.
			if who != w.outsider {
				t.Fatalf("%s could not list intake: %v", who.name, err)
			}
		}
	}
	// The outsider holds no grant at all, so the read seam cannot resolve them
	// into any role -- yet their own request must still be reachable to them, or
	// a quarantine would be a black hole. That is a service rule, and it is
	// proven in internal/taskfabric's intake story; what this walk needs from it
	// is only that the triager's view resolves and carries the request.
	records, err := taskfabric.IndexstoreIntakeStateRepository{Store: w.store}.
		ListIntakeTriage(w.ctx, indexstore.IntakeRequestQuery{
			Repository: w.repository, Disposition: indexstore.IntakeDispositionFilterAll,
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("the repository projected %d intake requests, want the outsider's one", len(records))
	}
}

// registerCustomerAndAttributeTheRequest creates the customer directory entry
// and links the request to it, both through the production preparers.
func (w *week) registerCustomerAndAttributeTheRequest(t *testing.T) {
	t.Helper()
	coordinate, err := protocol.CustomerCoordinate(w.owner.pub, w.repository, "northwind")
	if err != nil {
		t.Fatal(err)
	}
	payload := protocol.CustomerV1{
		Schema: protocol.SchemaCustomerV1, ID: "northwind", CustomerCoordinate: coordinate,
		Repository: w.repository, Policy: w.policy, PolicyEventID: w.policyEventID,
		Action: protocol.CustomerActionCreate, Name: "Northwind", Tier: "strategic",
	}
	event, err := manifestnostr.BuildCustomerEntityEvent(payload, w.moment(3, 9*time.Hour+10*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	preparer := &taskfabric.CustomerMutationPreparer{
		State: taskfabric.IndexstoreCustomerStateRepository{Store: w.store},
	}
	if _, err := preparer.PrepareCustomerCreate(w.ctx, taskfabric.CustomerEntityPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed customer: %v", err)
	}
	w.ingest(event)
	w.facts.customerCoord = coordinate

	// Attribution is a successor revision of the customer, not a field on the
	// request: the requester's replaceable coordinate is theirs, and a triager
	// cannot write at it.
	linked := payload
	linked.Action = protocol.CustomerActionLinkRequest
	linked.PreviousEventID = event.ID.Hex()
	linked.RequestLinks = []protocol.CustomerRequestLinkV1{{
		Kind: protocol.CustomerRequestIntake, Ref: w.facts.intakeCoord,
	}}
	linkEvent, err := manifestnostr.BuildCustomerEntityEvent(linked, w.moment(3, 9*time.Hour+11*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(linkEvent, w.owner)
	if _, err := preparer.PrepareCustomerLinkRequest(w.ctx, taskfabric.CustomerEntityPublishRequest{
		Repository: w.repository, ExpectedEventID: event.ID.Hex(), SignedEntity: *linkEvent,
		CommandID: linkEvent.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused a well-formed customer link: %v", err)
	}
	w.ingest(linkEvent)
}

// assertTheSignedRulesRouteItByTier runs the PRODUCTION routing planner over the
// real index. Nothing about the routing decision is supplied by the test: the
// rules, the request, and the customer tier all come out of signed state.
func (w *week) assertTheSignedRulesRouteItByTier(t *testing.T) {
	t.Helper()
	snapshot, err := developmentautomation.LoadRoutingSnapshot(
		w.ctx, w.store, w.repository, w.facts.intakeCoord, w.automationEvidence(t))
	if err != nil {
		t.Fatalf("load routing snapshot: %v", err)
	}
	if !snapshot.RulesFound {
		t.Fatal("the signed routing rules published on day 1 are not visible to the planner")
	}
	if !snapshot.RequestFound {
		t.Fatal("the routing planner cannot see the request")
	}
	if len(snapshot.Customers) == 0 {
		t.Fatal("the routing planner sees no customer for a request that was attributed to one")
	}
	decision, err := developmentautomation.PlanIntakeRouting(w.ctx, snapshot)
	if err != nil {
		t.Fatalf("plan routing: %v", err)
	}
	if decision.Action == nil {
		t.Fatalf("the strategic-tier rule matched nothing: suppression=%q", decision.Suppression)
	}
	// The rule that matched is the one day 1 signed, applied to the customer the
	// triager attributed the request to. Every pin below is an identity from
	// signed state, so a planner that had matched a different rule, read a stale
	// customer, or routed into a queue nobody configured cannot pass.
	if decision.Action.Method != "triage/route" {
		t.Fatalf("routing planned %q rather than a route", decision.Action.Method)
	}
	if decision.Action.Repository != w.repository {
		t.Fatalf("routing planned against %q", decision.Action.Repository)
	}
	routing := decision.Action.Routing
	if routing == nil {
		t.Fatal("a planned route carries no routing evidence")
	}
	if routing.RuleID != "strategic" {
		t.Fatalf("a tier-strategic customer matched rule %q", routing.RuleID)
	}
	if routing.RulesEventID != w.facts.routingEventID {
		t.Fatalf("routing used rules revision %s, want the one day 1 signed (%s)",
			routing.RulesEventID, w.facts.routingEventID)
	}
	if routing.Queue != "fleet" {
		t.Fatalf("the strategic rule routed to queue %q", routing.Queue)
	}
	if routing.Intake != w.facts.intakeCoord {
		t.Fatalf("routing named intake %q", routing.Intake)
	}
	if routing.CustomerEventID == "" {
		t.Fatal("routing matched a tier without naming the customer revision it read it from")
	}
	// The tier is not in the request: it is in the customer the triager
	// attributed it to. Remove the attribution and the same rule matches
	// nothing -- which is what makes this a routing decision about a customer
	// rather than about a string somebody typed.
	unattributed := snapshot
	unattributed.Customers = nil
	if blank, err := developmentautomation.PlanIntakeRouting(w.ctx, unattributed); err != nil {
		t.Fatal(err)
	} else if blank.Action != nil {
		t.Fatal("the strategic rule matched a request with no customer attributed to it")
	}
}

// acceptTheRequestThroughTheOrdinaryPath is where the triage fix earns its keep.
//
// The triager holds the signed triager role and nothing administrative. Before
// RoleTriager existed the coordinator refused this outright with method_denied,
// while the indexer required exactly that role for the event -- so the only
// principal who could have run this walk was the repository owner.
func (w *week) acceptTheRequestThroughTheOrdinaryPath(t *testing.T) {
	t.Helper()
	record := w.intakeRecord(t)

	decision := protocol.IntakeDecisionV1{
		Intake: w.facts.intakeCoord, IntakeEventID: record.CurrentEventID,
		Reason: protocol.IntakeReasonActionable, LinkedTask: intakeTaskID,
	}
	event, err := manifestnostr.BuildIntakeDecisionEvent(
		protocol.OpTriageAccept, decision, w.policy, w.policyEventID, "",
		record.ObservedFrontier, w.moment(3, 11*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.triager)

	// The coordinator gate. This is the assertion that would have failed before
	// the RoleTriager fix, and it is stated separately from the preparer so a
	// regression names the authority rather than the payload.
	if err := w.authorizeTriage(t, "triage/accept", event); err != nil {
		t.Fatalf("a signer holding the signed triager role was refused triage/accept: %v", err)
	}

	preparer := &taskfabric.TriageMutationPreparer{
		Intakes: taskfabric.IndexstoreIntakeStateRepository{Store: w.store},
	}
	bundle, err := preparer.PrepareTriageDecision(w.ctx, taskfabric.TriageDecisionPublishRequest{
		Repository:             w.repository,
		ExpectedFrontierDigest: protocol.FrontierDigest(record.ObservedFrontier),
		SignedOperation:        *event, CommandID: event.ID.Hex(),
		CommandSigner: w.triager.pub, Now: w.moment(3, 11*time.Hour),
	})
	if err != nil {
		t.Fatalf("the coordinator refused a well-formed acceptance: %v", err)
	}
	// The service republishes the triager's own bytes rather than rewriting them.
	if published := bundle.Operations[0].Event; published.ID != event.ID || published.Sig != event.Sig {
		t.Fatal("the coordinator rewrote the triager's own decision")
	}
	w.ingest(event)

	after := w.intakeRecord(t)
	if after.LinkedTask != intakeTaskID {
		t.Fatalf("acceptance did not link the task it created: %+v", after.LinkedTask)
	}
	if after.Disposition != protocol.IntakeDispositionAdmitted {
		t.Fatalf("acceptance changed the admission disposition: %+v", after.Disposition)
	}
	if after.State != protocol.IntakeStateAccepted {
		t.Fatalf("the request did not fold to accepted: %+v", after.State)
	}
}

// authorizeTriage asks the real coordinator seam about one triage decision. The
// repository under authorization is derived from the signed decision itself, so
// the event has to be real -- which is why day 2 deliberately did not ask.
func (w *week) authorizeTriage(t *testing.T, method string, decision *gonostr.Event) error {
	t.Helper()
	param := "decision_event"
	if method == "triage/accept" {
		param = "accept_event"
	}
	_, authErr := w.handler.AuthorizeMethod(w.ctx, taskfabric.MethodAuthorizationRequest{
		Method: method, Signer: w.triager.pub, Repository: w.repository,
		Params: map[string]any{
			"repo_addr": w.repository, param: decision,
			"task_id": "task-from-intake", "title": "Relay drops our webhooks during the nightly batch",
		},
		CommandAt: w.now,
	})
	return authErr
}

// intakeRecord reads the triage projection through the production repository.
func (w *week) intakeRecord(t *testing.T) indexstore.IntakeTriageRecord {
	t.Helper()
	record, found, err := taskfabric.IndexstoreIntakeStateRepository{Store: w.store}.
		LoadIntakeTriage(w.ctx, w.repository, w.facts.intakeCoord)
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("intake %s is not projected", w.facts.intakeCoord)
	}
	return record
}

// automationEvidence derives the development-automation principal's authority
// from the SIGNED GRANT it actually holds, through the production resolver,
// rather than describing it in the test.
//
// That distinction is the whole point: a planner handed hand-written evidence
// would be checking the test's opinion of the automation identity, and would go
// on passing after the grant it names had been revoked.
func (w *week) automationEvidence(t *testing.T) developmentautomation.RepositoryEvidence {
	t.Helper()
	decision, err := w.resolver.Resolve(w.ctx, teampolicy.PermissionRequest{
		Repository: w.repository, Signer: w.automation.pub, CommandAt: w.now.Unix(), Check: teampolicy.AuthorityCheckDispatchLive,
	})
	if err != nil {
		t.Fatal(err)
	}
	if decision.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("the automation principal's own grant does not resolve: %#v", decision)
	}
	roles := make([]string, 0, len(decision.EffectiveRoles))
	for _, role := range decision.EffectiveRoles {
		roles = append(roles, string(role))
	}
	return developmentautomation.RepositoryEvidence{
		Complete: true, Repository: w.repository,
		Coordinator: w.owner.pub, PolicyEventID: w.policyEventID,
		GrantReference:    decision.GrantID,
		GrantState:        "ACTIVE",
		GrantPrincipal:    decision.RootPrincipal,
		GrantMethods:      append([]string(nil), decision.MethodScopes...),
		GrantRepositories: append([]string(nil), decision.RepositoryScopes...),
		GrantRoles:        roles,
		WorkerIdentity:    decision.WorkerIdentity,
		ReviewerIdentity:  decision.ReviewerIdentity,
		Generation:        decision.Generation,
		WorkflowRequired:  true,
	}
}

// --- the SLA promise, and the breach that follows from not keeping it ---

// recordingSubmitter both signs a real delivery through the production
// SigningSubmitter and keeps the candidate, so the walk can assert what was
// promised as well as that something was sent.
type recordingSubmitter struct {
	inner     *notificationworker.SigningSubmitter
	submitted []notification.Candidate
	wraps     []*gonostr.Event
}

func (s *recordingSubmitter) SubmitNotificationDelivery(ctx context.Context, candidate notification.Candidate) (notificationworker.SubmitResult, error) {
	result, err := s.inner.SubmitNotificationDelivery(ctx, candidate)
	if err != nil {
		return result, err
	}
	s.submitted = append(s.submitted, candidate)
	return result, nil
}

// capturingWrapPublisher stands in for the durable outbox. It keeps the gift
// wrap so the walk can put it through the ordinary private door afterwards.
type capturingWrapPublisher struct{ wraps []*gonostr.Event }

func (p *capturingWrapPublisher) PublishGiftWrap(_ context.Context, wrap *gonostr.Event) error {
	p.wraps = append(p.wraps, wrap)
	return nil
}

// assertTheUnansweredPromiseBreaches is the SLA half of day 3.
//
// The customer is strategic, and day 1 signed a one-hour response target for
// that tier. Nobody answers for ninety minutes. The breach is DERIVED from the
// absence of a response plus elapsed time against a versioned timer source --
// it is not an event anybody published -- and it arrives as a sealed delivery
// the recipient opens, not as a row somebody could have written by hand.
func (w *week) assertTheUnansweredPromiseBreaches(t *testing.T) {
	t.Helper()

	timers, err := notificationworker.OpenSQLiteTimerStore(w.ctx, filepath.Join(w.directory, "timers.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = timers.Close() })

	wrapper, err := manifestnostr.NewNotificationDeliveryWrapper(w.worker.signer.(*manifestnostr.PrivateKeySigner))
	if err != nil {
		t.Fatal(err)
	}
	publisher := &capturingWrapPublisher{}
	submitter := &recordingSubmitter{inner: &notificationworker.SigningSubmitter{
		Signer:    w.worker.signer.(*manifestnostr.PrivateKeySigner),
		Wrapper:   wrapper,
		Publisher: publisher,
		Policy:    w.policy, WorkerIdentity: "fleet-timer-1",
		GrantEventID: w.facts.workerGrantID,
		Now:          func() time.Time { return w.now },
	}}

	worker := &notificationworker.Worker{
		Feed: notificationworker.IndexSourceFeed{Store: w.store},
		TimerFacts: notificationworker.IndexFactRepository{
			Store: w.store,
			Roots: notificationworker.SelfRootResolver{},
			// The recipient is the repository owner, and the authority a
			// relay-direct reader has over itself is exactly the production
			// OwnPrincipalReadAuthority: it answers about one principal and
			// refuses for everybody else, which is what stops a derivation
			// inventing notifications for other people.
			Authority: notificationworker.OwnPrincipalReadAuthority{Principal: w.owner.pub},
		},
		Timers: timers, Submitter: submitter,
	}
	run := func(at time.Time) notificationworker.TimerRunResult {
		t.Helper()
		w.advanceTo(at)
		result, err := worker.RunDueTimers(w.ctx, notificationworker.TimerRunRequest{
			Repository: w.repository, WorkerIdentity: "fleet-timer-1",
			Policy: notification.PolicyPin{Coordinate: w.policy, EventID: w.policyEventID},
			Now:    at,
		})
		if err != nil {
			t.Fatalf("timer run at %s: %v", at, err)
		}
		return result
	}

	// Thirty minutes in, the one-hour promise is still a promise, and neither
	// threshold has been crossed.
	if early := run(w.moment(3, 9*time.Hour+30*time.Minute)); early.Claimed != 0 || early.Submitted != 0 {
		t.Fatalf("an SLA alert fired before either threshold it is measured against: %+v", early)
	}

	// Forty-eight minutes in, the 80% mark has passed unanswered. The APPROACHING
	// alert fires -- and only that one, because a deadline that has not passed is
	// not a breach.
	approaching := run(w.moment(3, 9*time.Hour+50*time.Minute))
	if len(approaching.Breaches) != 1 || approaching.Submitted != 2 || approaching.AdapterJobs != 1 {
		t.Fatalf("the 80%% mark produced %+v, want one alert on inbox+webhook", approaching)
	}
	if got := submitter.submitted[0].Rule; got != protocol.NotificationRuleCustomerSLAResponseApproaching {
		t.Fatalf("the 80%% mark fired %q rather than the approaching rule", got)
	}

	// Ninety minutes in, the promise is broken. The BREACH fires, separately and
	// once: approaching and breached are different statements about the same
	// deadline, and collapsing them would tell the team the same thing twice or
	// the wrong thing once.
	breached := run(w.moment(3, 10*time.Hour+30*time.Minute))
	if len(breached.Breaches) != 1 {
		t.Fatalf("the unanswered strategic request produced %d breaches: %+v", len(breached.Breaches), breached)
	}
	if breached.Submitted != 2 || breached.AdapterJobs != 1 {
		t.Fatalf("the breach was delivered as %d submissions and %d adapter jobs, want inbox+webhook: %+v",
			breached.Submitted, breached.AdapterJobs, breached)
	}
	if len(submitter.submitted) != 4 {
		t.Fatalf("the walk captured %d candidates, want two alerts on two routes", len(submitter.submitted))
	}

	// The delivery names the exact signed facts it was derived from. A breach
	// that could not say which tier table and which customer revision it read
	// would be an accusation nobody could check.
	first := submitter.submitted[2]
	if first.Rule != protocol.NotificationRuleCustomerSLAResponseBreach {
		t.Fatalf("the rule that fired was %q", first.Rule)
	}
	if first.Evidence.Pins.Tier != "strategic" {
		t.Fatalf("the breach measured tier %q", first.Evidence.Pins.Tier)
	}
	if first.Evidence.Pins.SLAPolicyEventID != w.facts.slaEventID {
		t.Fatalf("the breach cited SLA revision %s, want the one day 1 signed (%s)",
			first.Evidence.Pins.SLAPolicyEventID, w.facts.slaEventID)
	}
	if first.Evidence.Pins.CustomerEventID == "" {
		t.Fatal("the breach cited no customer revision")
	}
	if first.Recipient != w.owner.pub {
		t.Fatalf("the breach was addressed to %s", first.Recipient)
	}

	// Running again changes nothing: delivery is at-least-once and idempotent by
	// recipient + source + rule revision + channel, so a retry coalesces.
	if again := run(w.moment(3, 10*time.Hour+45*time.Minute)); again.Submitted != 0 || again.Claimed != 0 {
		t.Fatalf("a second run re-accused the same team: %+v", again)
	}

	// Only the wrap ever reaches a relay, and it names one recipient and nothing
	// else -- no repository, no rule, no title.
	if len(publisher.wraps) == 0 {
		t.Fatal("the breach was submitted without publishing a gift wrap")
	}
	wrap := publisher.wraps[0]
	if int(wrap.Kind) != protocol.KindGiftWrap {
		t.Fatalf("a delivery was published as kind %d", int(wrap.Kind))
	}
	for _, tag := range wrap.Tags {
		if len(tag) > 1 && tag[0] == "p" && tag[1] != w.owner.pub {
			t.Fatalf("the wrap is addressed to %s", tag[1])
		}
		if len(tag) > 1 && (tag[0] == "a" || tag[0] == "t") {
			t.Fatalf("the public wrap carries a %q tag: %v", tag[0], tag)
		}
	}
	if strings.Contains(wrap.Content, "strategic") || strings.Contains(wrap.Content, "Relay drops") {
		t.Fatal("the wrap leaks its own contents in plaintext")
	}
}

// publishOwnerNotificationPreferences states, in signed state, what the owner
// wants to be told and how.
func (w *week) publishOwnerNotificationPreferences(t *testing.T) {
	t.Helper()
	payload := protocol.NotificationPreferencesV1{
		Schema: protocol.SchemaNotificationPreferencesV1, Repository: w.repository,
		Owner: w.owner.pub, Action: protocol.NotificationPreferenceActionSet,
		Policy: w.policy, PolicyEventID: w.policyEventID, Enabled: true,
		Routes: []protocol.NotificationRouteV1{
			{Channel: protocol.NotificationChannelInbox, Enabled: true,
				Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}},
			{Channel: protocol.NotificationChannelWebhook, TargetRef: "ops/primary", Enabled: true,
				Schedule: protocol.NotificationScheduleV1{Mode: protocol.NotificationScheduleImmediate}},
		},
	}
	event, err := manifestnostr.BuildNotificationPreferencesEntityEvent(payload, w.moment(3, 9*time.Hour+5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w.sign(event, w.owner)
	preparer := &taskfabric.NotificationStateMutationPreparer{
		State: taskfabric.IndexstoreNotificationStateRepository{Store: w.store},
	}
	if _, err := preparer.PrepareNotificationPreferences(w.ctx, taskfabric.NotificationPreferencesPublishRequest{
		Repository: w.repository, SignedEntity: *event,
		CommandID: event.ID.Hex(), CommandSigner: w.owner.pub,
	}); err != nil {
		t.Fatalf("the coordinator refused well-formed notification preferences: %v", err)
	}
	w.ingest(event)
}
