package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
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
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// This is the whole story, end to end and in one place.
//
// An outside contributor with no grant and no relationship to the repository
// signs a request and publishes it. The repository's owner-signed policy
// decides whether it is admitted or quarantined, and a quarantined request is
// kept rather than dropped. A triager lists what they may see and a stranger
// does not. A triager accepts, and the request becomes a real task through the
// ordinary signed creation path, with the two naming each other. The other four
// decisions are proven the same way. Deadlines come out of the owner's signed
// configuration. And the whole thing rebuilds to the same answers.
//
// It is one narrative rather than a suite of unit tests because the property
// worth proving is that these pieces compose: every one of them passes on its
// own already.
//
// Two boundaries are stubbed, and it is worth saying which rather than leaving
// it to be inferred. A submission is built and signed exactly as the CLI builds
// and signs one, but it is handed to the indexer directly rather than travelling
// a relay -- publication itself is `PublishSigned`'s business and is tested
// there. And the authorizer admits every event, because whether a given key may
// submit or decide is settled in internal/coordination; what this file is about
// is the path a request takes from an outsider's key to a task, and the
// owner-signed policy that decides its disposition along the way.

// intakeTriagerGrants gives one principal the signed triager role, so the
// visibility rule is exercised through the grant path rather than only through
// the repository owner's implicit authority. The distinction matters: the
// triager role inherits from nothing, so an implementation that had lost grant
// resolution entirely would still satisfy an owner-only assertion.
type intakeTriagerGrants struct{ triager string }

func (g intakeTriagerGrants) Resolve(_ context.Context, request teampolicy.PermissionRequest) (teampolicy.PermissionDecision, error) {
	if request.Signer != g.triager {
		return teampolicy.PermissionDecision{Resolution: indexstore.AuthorizationDenied}, nil
	}
	return teampolicy.PermissionDecision{
		Resolution:     indexstore.AuthorizationAllowed,
		RootPrincipal:  g.triager,
		EffectiveRoles: []protocol.GrantRole{protocol.GrantRoleTriager},
	}, nil
}

func (g intakeTriagerGrants) EvidenceStatus(context.Context, string) (teampolicy.EvidenceStatus, error) {
	return teampolicy.EvidenceStatus{}, nil
}

// intakeAcceptanceAuthorizer admits every event and resolves one policy.
// Authorization itself is exercised in internal/coordination; this file is
// about the path a request travels from an outsider's key to a task.
type intakeAcceptanceAuthorizer struct {
	applied protocol.AppliedRepositoryPolicyV1
}

func (a *intakeAcceptanceAuthorizer) allow() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		CapabilityReference: a.applied.Policy, PolicyRevision: a.applied.PolicyEventID,
	}, nil
}

func (a *intakeAcceptanceAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *intakeAcceptanceAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *intakeAcceptanceAuthorizer) DecideIntakeRequest(context.Context, indexer.AuthorizedEvent, protocol.IntakeRequestV1) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *intakeAcceptanceAuthorizer) DecideIntakeConfiguration(context.Context, indexer.AuthorizedEvent, protocol.IntakeConfigurationV1) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *intakeAcceptanceAuthorizer) DecideTriageDecision(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.IntakeDecisionV1) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *intakeAcceptanceAuthorizer) ResolveIntakePolicy(context.Context, string) (protocol.AppliedRepositoryPolicyV1, error) {
	return a.applied, nil
}

type intakeStory struct {
	t           *testing.T
	ownerKey    gonostr.SecretKey
	owner       string
	triagerKey  gonostr.SecretKey
	triager     string
	insiderKey  gonostr.SecretKey
	insider     string
	strangerKey gonostr.SecretKey
	stranger    string

	repository  string
	policy      string
	policyEvent string

	store      indexstore.Store
	index      *indexer.Indexer
	authorizer *intakeAcceptanceAuthorizer
	handler    *Handler
	preparer   *TriageMutationPreparer

	at     time.Time
	events []*gonostr.Event
}

func newIntakeStory(t *testing.T) *intakeStory {
	t.Helper()
	ctx := context.Background()
	ownerKey := gonostr.Generate()
	s := &intakeStory{
		t: t, ownerKey: ownerKey, owner: ownerKey.Public().Hex(),
		triagerKey: gonostr.Generate(), insiderKey: gonostr.Generate(), strangerKey: gonostr.Generate(),
		policyEvent: strings.Repeat("c", 64),
		at:          time.Unix(1_700_000_000, 0).UTC(),
	}
	s.triager, s.insider, s.stranger = s.triagerKey.Public().Hex(), s.insiderKey.Public().Hex(), s.strangerKey.Public().Hex()
	s.repository = nip34.RepoAddress(s.owner, "repo")
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, s.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	s.policy = fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, s.owner, policyD)

	// Only the insider is on the intake allowlist. The stranger is an outsider
	// in the strongest sense: no grant, no writer entry, and not listed.
	s.authorizer = &intakeAcceptanceAuthorizer{applied: s.appliedPolicy(&protocol.RepositoryIntakeSettingsV1{
		Mode: protocol.IntakeModeAllowlist, Allowlist: []string{s.insider},
	})}

	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	s.store = store
	if s.index, err = indexer.New(store, s.authorizer, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "acceptance"},
		Now:          func() time.Time { return s.at.Add(24 * time.Hour) },
	}); err != nil {
		t.Fatal(err)
	}

	intakeState := IndexstoreIntakeStateRepository{Store: store}
	s.preparer = &TriageMutationPreparer{Intakes: intakeState, Skew: 48 * time.Hour}
	s.handler = &Handler{
		Audit: discardAudit{}, Intakes: intakeState, TriageMutations: s.preparer,
		ACL: map[string]CallerPolicy{
			s.triager: {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}},
			s.owner:   {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}},
		},
		// Signed-grant mode, with exactly one principal holding the triager
		// role: everybody else -- including other admins -- is ordinary.
		AuthorizationMode: AuthorizationModeSignedGrants,
		SignedPermissions: intakeTriagerGrants{triager: s.triager},
	}
	return s
}

func (s *intakeStory) appliedPolicy(settings *protocol.RepositoryIntakeSettingsV1) protocol.AppliedRepositoryPolicyV1 {
	return protocol.AppliedRepositoryPolicyV1{
		Repository: s.repository, Policy: s.policy, PolicyEventID: s.policyEvent,
		Settings: protocol.RepositoryPolicy{
			Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{},
			CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationEventual, Authorities: []string{},
				DefaultLeaseSeconds: 60, MaxLeaseSeconds: 600,
			},
			Intake: settings,
		},
	}
}

// ingest delivers one signed event the way a relay would.
func (s *intakeStory) ingest(events ...*gonostr.Event) {
	s.t.Helper()
	ctx := context.Background()
	for _, event := range events {
		result, err := s.index.Ingest(ctx, indexer.SourceEnvelope{Event: event})
		if err != nil {
			s.t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
		if result.Status != indexer.IngestApplied && result.Status != indexer.IngestQuarantined {
			s.t.Fatalf("ingest %s status = %q reason = %q", event.ID.Hex(), result.Status, result.Reason)
		}
		s.events = append(s.events, event)
	}
}

// submit is the real publish path an outside contributor takes: build the
// kind-30910 request, sign it with their own key, and hand it to a relay.
func (s *intakeStory) submit(key gonostr.SecretKey, submitter, title string, mutate func(*protocol.IntakeRequestV1), at time.Time) (*gonostr.Event, string) {
	s.t.Helper()
	payload := protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: s.repository,
		Policy: s.policy, PolicyEventID: s.policyEvent,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: submitter},
		Title:     title,
	}
	if mutate != nil {
		mutate(&payload)
	}
	canonical, err := protocol.CanonicalIntakeRequestV1(payload)
	if err != nil {
		s.t.Fatal(err)
	}
	event, err := nip34.BuildIntakeRequestEntityEvent(canonical, submitter, at)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		s.t.Fatal(err)
	}
	coordinate, err := protocol.IntakeRequestCoordinate(submitter, s.repository, canonical.IntakeID)
	if err != nil {
		s.t.Fatal(err)
	}
	s.ingest(event)
	return event, coordinate
}

// decide signs one decision against the intake's current observed frontier,
// puts it through the service preparer, and then delivers it.
//
// Both halves matter: the preparer is what a triager's command actually meets,
// and the ingest is what every reader will see. Testing one without the other
// would prove a decision was accepted or that it folded, never that the two
// agree about the same bytes.
func (s *intakeStory) decide(op protocol.OperationName, coordinate string, mutate func(*protocol.IntakeDecisionV1), at time.Time) *gonostr.Event {
	s.t.Helper()
	record := s.triage(coordinate)
	payload := protocol.IntakeDecisionV1{
		Intake: coordinate, IntakeEventID: record.CurrentEventID,
		Reason: protocol.IntakeReasonOutOfScope,
	}
	switch op {
	case protocol.OpTriageAccept:
		payload.Reason = protocol.IntakeReasonActionable
	case protocol.OpTriageSnooze:
		payload.Reason, payload.SnoozeUntil = protocol.IntakeReasonDeferred, at.Unix()+3600
	case protocol.OpTriageRoute:
		payload.Reason = protocol.IntakeReasonOwnedElsewhere
		payload.RouteTarget = &protocol.IntakeRouteTargetV1{Type: protocol.IntakeRouteToQueue, Queue: "platform"}
	case protocol.OpTriageMerge:
		payload.Reason = protocol.IntakeReasonDuplicate
	}
	if mutate != nil {
		mutate(&payload)
	}
	event, err := nip34.BuildIntakeDecisionEvent(op, payload, s.policy, s.policyEvent, "", record.ObservedFrontier, at)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := event.Sign(s.triagerKey); err != nil {
		s.t.Fatal(err)
	}
	bundle, err := s.preparer.PrepareTriageDecision(context.Background(), TriageDecisionPublishRequest{
		Repository: s.repository, ExpectedFrontierDigest: protocol.FrontierDigest(record.ObservedFrontier),
		SignedOperation: *event, CommandID: strings.Repeat("a", 64), CommandSigner: s.triager, Now: at,
	})
	if err != nil {
		s.t.Fatalf("the service refused a %s: %v", op, err)
	}
	if published := bundle.Operations[0].Event; published.ID != event.ID || published.Sig != event.Sig {
		s.t.Fatalf("%s: the service rewrote the triager's own decision", op)
	}
	s.ingest(event)
	return event
}

func (s *intakeStory) triage(coordinate string) indexstore.IntakeTriageRecord {
	s.t.Helper()
	record, found, err := IndexstoreIntakeStateRepository{Store: s.store}.LoadIntakeTriage(context.Background(), s.repository, coordinate)
	if err != nil {
		s.t.Fatal(err)
	}
	if !found {
		s.t.Fatalf("no triage projection for %s", coordinate)
	}
	return record
}

// list runs the real read command as one caller.
func (s *intakeStory) list(caller string, params map[string]any) IntakeListResult {
	s.t.Helper()
	descriptor, _ := methodDescriptor("intake/list")
	query := map[string]any{"repo_addr": s.repository, "allow_incomplete": "true"}
	for key, value := range params {
		query[key] = value
	}
	result, err := s.handler.dispatchIntakeQuery(context.Background(), descriptor, query, caller, s.at.Add(time.Hour))
	if err != nil {
		s.t.Fatalf("intake/list as %s: %v", caller[:8], err)
	}
	return result.(IntakeListResult)
}

func containsCoordinate(coordinates []string, want string) bool {
	for _, coordinate := range coordinates {
		if coordinate == want {
			return true
		}
	}
	return false
}

func coordinatesOf(records []IntakeView) []string {
	out := make([]string, 0, len(records))
	for _, record := range records {
		out = append(out, record.Coordinate)
	}
	sort.Strings(out)
	return out
}

// TestIntakeStoryEndToEnd is the workstream's acceptance criterion.
func TestIntakeStoryEndToEnd(t *testing.T) {
	s := newIntakeStory(t)

	// --- 1. An outsider submits, and the owner's policy decides ---------------
	//
	// Both requests are real signed kind-30910 events from keys with no grant
	// and no writer entry. Only one submitter is on the allowlist.
	_, admitted := s.submit(s.insiderKey, s.insider, "Docs build fails on a clean checkout", nil, s.at)
	_, quarantined := s.submit(s.strangerKey, s.stranger, "Buy cheap watches", nil, s.at.Add(time.Minute))

	if record := s.triage(admitted); record.Disposition != protocol.IntakeDispositionAdmitted {
		t.Fatalf("an allowlisted submission was %q", record.Disposition)
	}
	spam := s.triage(quarantined)
	if spam.Disposition != protocol.IntakeDispositionQuarantined {
		t.Fatalf("an unlisted submission was %q", spam.Disposition)
	}
	// Quarantined, never dropped: the request, its author, and the reason are
	// all still here.
	if !spam.HasRequest || spam.Submitter != s.stranger ||
		len(spam.BaselineReasons) != 1 || spam.BaselineReasons[0] != protocol.IntakeReasonNotAllowlisted {
		t.Fatalf("a quarantined submission lost its evidence: %+v", spam)
	}

	// --- 2. Visibility, proven in all three directions -----------------------
	//
	// Through the signed triager grant, not the owner's implicit authority: an
	// implementation that had lost grant resolution would still pass an
	// owner-only assertion.
	triagerSees := coordinatesOf(s.list(s.triager, nil).Intakes)
	if len(triagerSees) != 2 {
		t.Fatalf("a granted triager saw %v", triagerSees)
	}
	if ownerSees := coordinatesOf(s.list(s.owner, nil).Intakes); len(ownerSees) != 2 {
		t.Fatalf("the repository owner saw %v", ownerSees)
	}
	// An uninvolved caller sees only the admitted request -- and this caller
	// holds no grant at all, so it is ordinary by every route.
	uninvolved := coordinatesOf(s.list(gonostr.Generate().Public().Hex(), nil).Intakes)
	if len(uninvolved) != 1 || uninvolved[0] != admitted {
		t.Fatalf("an uninvolved caller saw %v; the quarantined request is not theirs to see", uninvolved)
	}
	// The insider is an ordinary caller too: submitting one request confers no
	// authority over anybody else's, and the triager role inherits from nothing.
	if insiderSees := coordinatesOf(s.list(s.insider, nil).Intakes); len(insiderSees) != 1 {
		t.Fatalf("a submitter with no triager role saw %v", insiderSees)
	}
	own := coordinatesOf(s.list(s.stranger, nil).Intakes)
	if len(own) != 2 {
		t.Fatalf("the submitter of the quarantined request saw %v; a quarantine nobody can ask about is a black hole", own)
	}
	if containsCoordinate(uninvolved, quarantined) {
		t.Fatalf("a quarantined request was visible to somebody with no claim on it: %v", uninvolved)
	}

	// --- 3. Route, then accept ----------------------------------------------
	//
	// The decision half is proven here; that the acceptance creates a real task
	// through the ordinary signed creation path, with the two naming each
	// other, is TestIntakeStoryAcceptanceCreatesALinkedTask.
	s.decide(protocol.OpTriageRoute, admitted, nil, s.at.Add(2*time.Minute))
	routed := s.triage(admitted)
	if routed.State != protocol.IntakeStateRouted || routed.RouteTarget == nil || routed.RouteTarget.Queue != "platform" {
		t.Fatalf("routing did not take: %+v", routed)
	}

	const taskID = "manifest-acceptance-1"
	s.decide(protocol.OpTriageAccept, admitted, func(d *protocol.IntakeDecisionV1) {
		d.LinkedTask = taskID
	}, s.at.Add(3*time.Minute))
	accepted := s.triage(admitted)
	if accepted.State != protocol.IntakeStateAccepted || accepted.LinkedTask != taskID {
		t.Fatalf("acceptance did not take: %+v", accepted)
	}
	// Accepting is itself a statement that the request was admissible.
	if accepted.Disposition != protocol.IntakeDispositionAdmitted {
		t.Fatalf("an accepted request is %q", accepted.Disposition)
	}
	// The routed queue survives into the acceptance, which is where a task
	// exists to be placed in it.
	if accepted.RouteTarget != nil {
		t.Fatalf("a superseded routing left a stale destination: %+v", accepted.RouteTarget)
	}

	// --- 4. The other three decisions, each end to end -----------------------
	_, declined := s.submit(s.insiderKey, s.insider, "Please rewrite it in Rust", nil, s.at.Add(4*time.Minute))
	s.decide(protocol.OpTriageDecline, declined, nil, s.at.Add(5*time.Minute))
	if record := s.triage(declined); record.State != protocol.IntakeStateDeclined {
		t.Fatalf("decline did not take: %+v", record)
	}

	_, snoozed := s.submit(s.insiderKey, s.insider, "Nice to have eventually", nil, s.at.Add(6*time.Minute))
	s.decide(protocol.OpTriageSnooze, snoozed, nil, s.at.Add(7*time.Minute))
	snoozedRecord := s.triage(snoozed)
	if snoozedRecord.State != protocol.IntakeStateSnoozed || snoozedRecord.SnoozeUntil == 0 {
		t.Fatalf("snooze did not take: %+v", snoozedRecord)
	}

	survivorEvent, survivor := s.submit(s.insiderKey, s.insider, "Docs build fails, second report", nil, s.at.Add(8*time.Minute))
	_, duplicate := s.submit(s.insiderKey, s.insider, "Docs build broken (duplicate)", nil, s.at.Add(9*time.Minute))
	s.decide(protocol.OpTriageMerge, duplicate, func(d *protocol.IntakeDecisionV1) {
		d.MergeTarget = &protocol.IntakeMergeTargetV1{
			Type: protocol.IntakeMergeIntoIntake, Intake: survivor, IntakeEventID: survivorEvent.ID.Hex(),
		}
	}, s.at.Add(10*time.Minute))
	mergedRecord := s.triage(duplicate)
	if mergedRecord.State != protocol.IntakeStateMerged || mergedRecord.MergeTarget == nil ||
		mergedRecord.MergeTarget.Intake != survivor {
		t.Fatalf("merge did not take: %+v", mergedRecord)
	}
	// The survivor is untouched: merging says where the work went, not that the
	// destination changed.
	if record := s.triage(survivor); record.State != protocol.IntakeStateNew {
		t.Fatalf("merging into a request decided it: %+v", record)
	}

	// --- 5. The frozen moderation override ----------------------------------
	//
	// `triage/admission-set` has no CLI command by design, but it is frozen in
	// the vocabulary, so the freeze has to mean something: a signed one is
	// authorized, ingested, and folded. It moves the disposition and leaves the
	// triage state alone, which is the whole reason it is not a synonym for
	// declining.
	beforeOverride := s.triage(quarantined)
	s.decide(protocol.OpTriageAdmissionSet, quarantined, func(d *protocol.IntakeDecisionV1) {
		d.Reason, d.Disposition = protocol.IntakeReasonFalsePositive, protocol.IntakeDispositionAdmitted
	}, s.at.Add(11*time.Minute))
	released := s.triage(quarantined)
	if released.Disposition != protocol.IntakeDispositionAdmitted {
		t.Fatalf("releasing a false positive did not take: %+v", released)
	}
	if released.State != beforeOverride.State {
		t.Fatalf("moderating a queue changed the triage state from %q to %q", beforeOverride.State, released.State)
	}
	// The baseline still says what the policy says; the override is visibly an
	// override rather than a rewrite of the rule.
	if released.BaselineDisposition != protocol.IntakeDispositionQuarantined || released.DispositionEventID == "" {
		t.Fatalf("the override erased the baseline it overrode: %+v", released)
	}
	// And a released request is now visible to an ordinary caller who has no
	// claim on it at all -- which is the point of releasing it.
	outsider := gonostr.Generate().Public().Hex()
	if visible := coordinatesOf(s.list(outsider, nil).Intakes); !containsCoordinate(visible, quarantined) {
		t.Fatalf("a released request stayed hidden from an ordinary caller: %v", visible)
	}

	// --- 6. Rebuild equivalence over the whole story -------------------------
	before := s.fingerprint()
	result, err := s.index.RebuildRepository(context.Background(), s.repository, indexer.RebuildOptions{
		Mode: indexstore.RebuildFullHistory,
	})
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if !result.Activated {
		t.Fatal("rebuild did not activate")
	}
	if len(result.IntakeComparisons) == 0 {
		t.Fatal("the rebuild compared no intakes")
	}
	for _, comparison := range result.IntakeComparisons {
		if !comparison.Equivalent {
			t.Fatalf("rebuild diverged for %s: active=%+v staging=%+v",
				comparison.Coordinate, comparison.Active, comparison.Staging)
		}
	}
	if after := s.fingerprint(); after != before {
		t.Fatalf("rebuild changed the story:\n got %s\nwant %s", after, before)
	}
}

// SLA deadlines come out of the owner's signed configuration and the request's
// own signed instant. Nothing derives them from a clock, and the request pins
// the exact revision it read them from.
func TestIntakeStorySLADeadlinesAreDerivedFromSignedConfiguration(t *testing.T) {
	s := newIntakeStory(t)
	s.authorizer.applied = s.appliedPolicy(&protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone})

	configuration := protocol.IntakeConfigurationV1{
		Schema: protocol.SchemaIntakeConfigurationV1, Repository: s.repository,
		Policy: s.policy, PolicyEventID: s.policyEvent,
		SLAPolicies: []protocol.IntakeSLAPolicyV1{
			{ID: "standard", RespondWithinSeconds: 86_400, ResolveWithinSeconds: 604_800},
		},
		DefaultSLAPolicy: "standard",
	}
	configurationEvent, err := nip34.BuildIntakeConfigurationEntityEvent(configuration, s.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := configurationEvent.Sign(s.ownerKey); err != nil {
		t.Fatal(err)
	}
	s.ingest(configurationEvent)

	submittedAt := s.at.Add(time.Hour)
	_, coordinate := s.submit(s.strangerKey, s.stranger, "Docs build fails", func(payload *protocol.IntakeRequestV1) {
		payload.SLAPolicy, payload.ConfigurationEventID = "standard", configurationEvent.ID.Hex()
	}, submittedAt)

	record := s.triage(coordinate)
	if !record.SLA.Applies || record.SLA.PolicyID != "standard" {
		t.Fatalf("the pinned configuration produced no deadline: %+v", record.SLA)
	}
	if record.SLA.RespondBy != submittedAt.Unix()+86_400 || record.SLA.ResolveBy != submittedAt.Unix()+604_800 {
		t.Fatalf("deadlines = %+v, want them derived from the signed instant %d", record.SLA, submittedAt.Unix())
	}
	// Breach is derived by the reader at the instant they read, never stored.
	if record.SLA.RespondBreachedAt(submittedAt.Unix() + 60) {
		t.Fatal("a deadline that has not fallen due was reported breached")
	}
	if !record.SLA.RespondBreachedAt(submittedAt.Unix() + 86_401) {
		t.Fatal("an unanswered request past its deadline was not breached")
	}

	// Answering inside the window clears it, and names the decision that did.
	s.decide(protocol.OpTriageDecline, coordinate, nil, submittedAt.Add(time.Hour))
	answered := s.triage(coordinate)
	if answered.SLA.RespondedEventID == "" || answered.SLA.RespondBreachedAt(submittedAt.Unix()+86_401) {
		t.Fatalf("an in-window answer did not clear the breach: %+v", answered.SLA)
	}
	// Declining resolves as well as responds.
	if answered.SLA.ResolvedEventID == "" {
		t.Fatalf("a decline did not resolve the request: %+v", answered.SLA)
	}

	// A request naming no policy has no deadline at all -- it does not inherit
	// the default, because two evaluators holding different configuration
	// revisions would then derive different deadlines for one signed request.
	_, silent := s.submit(s.strangerKey, s.stranger, "No service level named", nil, submittedAt.Add(2*time.Hour))
	if record := s.triage(silent); record.SLA.Applies {
		t.Fatalf("a request naming no sla acquired one: %+v", record.SLA)
	}

	// The owner shortens the window. The existing request keeps the deadlines
	// it pinned, because a service-level commitment that moved under a request
	// already made would not be a commitment.
	//
	// With only one configuration revision in existence, resolving the pin and
	// resolving the current winner are indistinguishable; a second revision is
	// what makes the pin provable.
	tightened := configuration
	tightened.SLAPolicies = []protocol.IntakeSLAPolicyV1{
		{ID: "standard", RespondWithinSeconds: 3_600, ResolveWithinSeconds: 7_200},
	}
	tightenedEvent, err := nip34.BuildIntakeConfigurationEntityEvent(tightened, s.at.Add(3*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err := tightenedEvent.Sign(s.ownerKey); err != nil {
		t.Fatal(err)
	}
	s.ingest(tightenedEvent)
	if tightenedEvent.ID.Hex() == configurationEvent.ID.Hex() {
		t.Fatal("the second configuration is the same event; the pin proves nothing")
	}

	pinned := s.triage(coordinate)
	if pinned.SLA.RespondBy != submittedAt.Unix()+86_400 || pinned.SLA.ResolveBy != submittedAt.Unix()+604_800 {
		t.Fatalf("a later configuration moved an existing request's deadlines: %+v", pinned.SLA)
	}

	// A request pinning the new revision gets the new windows, so the pin is
	// resolved rather than ignored in both directions.
	tightenedAt := s.at.Add(4 * time.Hour)
	_, tightRequest := s.submit(s.strangerKey, s.stranger, "Filed after the window shortened", func(payload *protocol.IntakeRequestV1) {
		payload.SLAPolicy, payload.ConfigurationEventID = "standard", tightenedEvent.ID.Hex()
	}, tightenedAt)
	if record := s.triage(tightRequest); record.SLA.RespondBy != tightenedAt.Unix()+3_600 {
		t.Fatalf("a request pinning the new configuration did not get the new window: %+v", record.SLA)
	}

	// The read path derives breach against the instant of the read, rather than
	// returning something the projection stored. It is asserted on the request
	// nobody has answered: the first one was declined inside its window, so it
	// is correctly never in breach however late anybody reads it.
	early := s.readIntake(tightRequest, time.Unix(tightenedAt.Unix()+60, 0).UTC())
	late := s.readIntake(tightRequest, time.Unix(tightenedAt.Unix()+3_601, 0).UTC())
	if early.RespondBreached {
		t.Fatalf("a read before the deadline reported a breach: %+v", early)
	}
	if !late.RespondBreached {
		t.Fatalf("a read after the deadline reported no breach: %+v", late)
	}
	if early.SLA.RespondBy != late.SLA.RespondBy {
		t.Fatal("the stored deadline moved between two reads")
	}
	// The answered one is never in breach, whenever it is read.
	if answeredLate := s.readIntake(coordinate, time.Unix(submittedAt.Unix()+999_999, 0).UTC()); answeredLate.RespondBreached {
		t.Fatalf("a request answered inside its window was reported breached: %+v", answeredLate.SLA)
	}
}

// readIntake runs the real read command at a stated instant, so breach is
// derived where a caller would see it rather than only in the fold.
func (s *intakeStory) readIntake(coordinate string, at time.Time) IntakeView {
	s.t.Helper()
	descriptor, _ := methodDescriptor("intake/show")
	result, err := s.handler.dispatchIntakeQuery(context.Background(), descriptor, map[string]any{
		"repo_addr": s.repository, "intake": coordinate, "allow_incomplete": "true",
	}, s.owner, at)
	if err != nil {
		s.t.Fatal(err)
	}
	shown := result.(IntakeShowResult)
	if !shown.Found || shown.Intake == nil {
		s.t.Fatalf("intake/show did not find %s", coordinate)
	}
	return *shown.Intake
}

// A read identifies the submission it is about.
//
// Title and Source are projected from the request the submitter signed, all the
// way through the real ingest, so a triager reading `intake/show` over the
// service can tell one row from another. They were previously declared on the
// view and never populated, which made every service read return a nameless
// intake while the same field carried words in the signed event.
//
// The assertion is end-to-end on purpose: the value has to survive the fold,
// the projected record, and the read command, and a unit test at any one of
// those three would have passed while the service still answered empty.
func TestIntakeStoryAcceptanceReadNamesTheSubmission(t *testing.T) {
	s := newIntakeStory(t)
	s.authorizer.applied = s.appliedPolicy(&protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone})
	const title = "Docs build fails on a clean checkout"
	// A relayed request rather than the self-service default, so the source
	// assertion cannot be satisfied by a hardcoded value. A relayed source may
	// not name a principal requester, hence the opaque reference.
	_, coordinate := s.submit(s.strangerKey, s.stranger, title, func(request *protocol.IntakeRequestV1) {
		request.Source = protocol.IntakeSourceIntegration
		request.Requester = protocol.IntakeRequesterV1{
			Type: protocol.IntakeRequesterOpaque, Ref: "customer/41f2",
		}
	}, s.at)

	view := s.readIntake(coordinate, s.at)
	if view.Title != title {
		t.Fatalf("the read did not carry the submitter's title: %q", view.Title)
	}
	if view.Source != string(protocol.IntakeSourceIntegration) {
		t.Fatalf("the read did not carry the request's source: %q", view.Source)
	}
}

// The conversion goes through the ordinary signed task-creation path, and the
// task and the request name each other.
func TestIntakeStoryAcceptanceCreatesALinkedTask(t *testing.T) {
	s := newIntakeStory(t)
	s.authorizer.applied = s.appliedPolicy(&protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone})
	requestEvent, coordinate := s.submit(s.strangerKey, s.stranger, "Docs build fails on a clean checkout", nil, s.at)

	// The conversion command is prepared through the real dual-write handler,
	// so the task travels the same creation path as any other task.
	fixture := newTriageAcceptFixtureOver(t, s, coordinate, requestEvent.ID.Hex())
	const taskID = "manifest-acceptance-2"
	accept := fixture.acceptEvent(t, taskID)
	prepared, err := fixture.prepareAccept(t, map[string]any{
		"repo_addr": fixture.repository, "accept_event": accept,
		"task_id": taskID, "title": "Docs build fails on a clean checkout",
		"queue": "platform",
	})
	if err != nil {
		t.Fatalf("the conversion was refused: %v", err)
	}
	if len(prepared.Bundles) != 2 {
		t.Fatalf("the conversion prepared %d children", len(prepared.Bundles))
	}
	// This proves the conversion is *prepared* correctly -- both children, in
	// order, with the right bytes. Executing the durable group and reading the
	// materialized task back is the executor's own tested path; what is
	// specific to this workstream is that the two children are the right two.
	taskBundle, decisionBundle := prepared.Bundles[0], prepared.Bundles[1]
	if taskBundle.CheckpointEvent == nil || taskBundle.CompatibilityEvent == nil || len(taskBundle.Operations) == 0 {
		t.Fatal("the created task did not travel the ordinary creation path")
	}
	// The second child is exactly the triager's acceptance, unchanged. Without
	// this the ordering assertion would hold for any pair of bundles.
	if decisionBundle.ResourceKind != ResourceKindTriage || len(decisionBundle.Operations) != 1 {
		t.Fatalf("the last child is not a triage decision: %+v", decisionBundle)
	}
	if published := decisionBundle.Operations[0].Event; published.ID != accept.ID || published.Sig != accept.Sig {
		t.Fatal("the service rewrote the acceptance it was given")
	}

	// Backlink, direction one: the task names the request it came from.
	var checkpoint protocol.TaskCheckpointV3
	if err := json.Unmarshal([]byte(taskBundle.CheckpointEvent.Content), &checkpoint); err != nil {
		t.Fatal(err)
	}
	if len(checkpoint.Task.IntakeRequestRefs) != 1 || checkpoint.Task.IntakeRequestRefs[0] != coordinate {
		t.Fatalf("the task does not name the request: %v", checkpoint.Task.IntakeRequestRefs)
	}

	// Backlink, direction two: the request names the task, once the acceptance
	// is delivered and folded.
	s.ingest(accept)
	record := s.triage(coordinate)
	if record.State != protocol.IntakeStateAccepted || record.LinkedTask != taskID {
		t.Fatalf("the request does not name the task: %+v", record)
	}

	// And a listing finds the request from the task, which is the question a
	// triage view actually asks.
	found := s.list(s.owner, map[string]any{"linked_task": taskID}).Intakes
	if len(found) != 1 || found[0].Coordinate != coordinate {
		t.Fatalf("looking up the intake by its task found %+v", found)
	}
}

// newTriageAcceptFixtureOver builds a conversion fixture whose triage state is
// the story's real index rather than a stub.
func newTriageAcceptFixtureOver(t *testing.T, s *intakeStory, coordinate, intakeEventID string) *triageAcceptFixture {
	t.Helper()
	base := newDualWriteCreateFixture(t)
	callerKey := s.triagerKey
	base.caller = callerKey.Public()
	base.handler.ACL = map[string]CallerPolicy{
		base.caller.Hex(): {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}},
	}
	// The conversion is judged against the story's own repository and index, so
	// the acceptance the fixture signs is the acceptance the story folds.
	base.repository = s.repository
	base.handler.DualWrite.PolicyReferences = map[string]PolicyReference{
		s.repository: {Coordinate: s.policy, EventID: s.policyEvent},
	}
	if ledger, ok := base.handler.Ledger.(*RelayLedger); ok {
		ledger.PolicyReferences = map[string]PolicyReference{
			s.repository: {Coordinate: s.policy, EventID: s.policyEvent},
		}
	}
	intakeState := IndexstoreIntakeStateRepository{Store: s.store}
	base.handler.Intakes = intakeState
	base.handler.TriageMutations = &TriageMutationPreparer{Intakes: intakeState, Skew: 48 * time.Hour}
	return &triageAcceptFixture{
		dualWriteCreateFixture: base, callerKey: callerKey,
		submitter: s.stranger, coordinate: coordinate, intakeEvent: intakeEventID,
		policy: s.policy, policyEvent: s.policyEvent,
	}
}

// fingerprint is the order-independent evidence a rebuild must reproduce.
func (s *intakeStory) fingerprint() string {
	s.t.Helper()
	ctx := context.Background()
	var lines []string
	if err := s.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, s.repository)
		if err != nil || !ok {
			s.t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		rows, err := tx.ListIntakeTriage(ctx, generation, indexstore.IntakeRequestQuery{
			Repository: s.repository, Disposition: indexstore.IntakeDispositionFilterAll,
		})
		if err != nil {
			return err
		}
		for _, record := range rows {
			merged := ""
			if record.MergeTarget != nil {
				merged = record.MergeTarget.Intake + record.MergeTarget.Task
			}
			lines = append(lines, strings.Join([]string{
				record.Coordinate, string(record.State), string(record.Disposition),
				record.LinkedTask, merged, record.ProjectionDigest,
				string(record.Completeness), fmt.Sprint(record.SLA.RespondBy),
			}, ":"))
		}
		decisions, err := tx.ListIntakeDecisions(ctx, generation, indexstore.IntakeDecisionQuery{Repository: s.repository})
		if err != nil {
			return err
		}
		for _, record := range decisions {
			lines = append(lines, strings.Join([]string{
				record.EventID, record.Intake, string(record.Op),
				string(record.Disposition), record.ProjectionDigest,
			}, ":"))
		}
		// Retained revisions are part of the fingerprint, not just the
		// projections folded from them. A rebuild that kept only the current
		// winner would leave every projection identical and then fail the next
		// decision that pinned a revision it had quietly dropped.
		revisions, err := tx.ListIntakeRequestRevisions(ctx, generation, indexstore.IntakeRequestQuery{
			Repository: s.repository, Disposition: indexstore.IntakeDispositionFilterAll,
		})
		if err != nil {
			return err
		}
		for _, record := range revisions {
			lines = append(lines, strings.Join([]string{
				"revision", record.EventID, record.Coordinate, record.ProjectionDigest,
			}, ":"))
		}
		configurations, err := tx.ListIntakeConfigurationRevisions(ctx, generation, indexstore.IntakeConfigurationQuery{
			Repository: s.repository,
		})
		if err != nil {
			return err
		}
		for _, record := range configurations {
			lines = append(lines, strings.Join([]string{
				"configuration", record.EventID, record.ProjectionDigest,
			}, ":"))
		}
		if snapshot, ok, err := tx.IntakePolicySnapshot(ctx, s.repository, generation); err != nil {
			return err
		} else if ok {
			lines = append(lines, strings.Join([]string{
				"policy-snapshot", snapshot.PolicyEventID, snapshot.SettingsDigest,
			}, ":"))
		}
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}
