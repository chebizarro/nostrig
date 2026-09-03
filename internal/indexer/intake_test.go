package indexer

import (
	"context"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// intakeTestAuthorizer allows every intake event and supplies one policy
// revision. Signer authority is exercised in the coordination package; this
// file exercises projection, discovery, and the derived disposition.
type intakeTestAuthorizer struct {
	teamPolicyAuthorizer
	applied protocol.AppliedRepositoryPolicyV1
	resolve bool
}

// decideWithEvidence carries a capability reference and a policy revision, so
// the audit trail a refold must preserve is actually present to be lost.
func (a *intakeTestAuthorizer) decideWithEvidence() (AuthorizationResult, error) {
	result, err := a.decide()
	if err != nil || result.Resolution != indexstore.AuthorizationAllowed {
		return result, err
	}
	result.CapabilityReference = a.applied.Policy
	result.PolicyRevision = a.applied.PolicyEventID
	return result, nil
}

func (a *intakeTestAuthorizer) DecideIntakeRequest(context.Context, AuthorizedEvent, protocol.IntakeRequestV1) (AuthorizationResult, error) {
	return a.decideWithEvidence()
}
func (a *intakeTestAuthorizer) DecideIntakeConfiguration(context.Context, AuthorizedEvent, protocol.IntakeConfigurationV1) (AuthorizationResult, error) {
	return a.decideWithEvidence()
}
func (a *intakeTestAuthorizer) DecideTriageDecision(context.Context, AuthorizedEvent, protocol.Operation, protocol.IntakeDecisionV1) (AuthorizationResult, error) {
	return a.decideWithEvidence()
}
func (a *intakeTestAuthorizer) ResolveIntakePolicy(context.Context, string) (protocol.AppliedRepositoryPolicyV1, error) {
	if !a.resolve {
		return protocol.AppliedRepositoryPolicyV1{}, context.Canceled
	}
	return a.applied, nil
}

type intakeScenario struct {
	owner       gonostr.SecretKey
	ownerPub    string
	outsider    gonostr.SecretKey
	outsiderPub string
	stranger    gonostr.SecretKey
	strangerPub string
	triager     gonostr.SecretKey
	triagerPub  string
	repository  string
	policy      string
	policyEvent string
	at          time.Time
	events      []*gonostr.Event
}

func newIntakeScenario(t *testing.T) *intakeScenario {
	t.Helper()
	var owner, outsider, stranger, triager gonostr.SecretKey
	owner[31], outsider[31], stranger[31], triager[31] = 91, 92, 93, 94
	s := &intakeScenario{
		owner: owner, ownerPub: owner.Public().Hex(),
		outsider: outsider, outsiderPub: outsider.Public().Hex(),
		stranger: stranger, strangerPub: stranger.Public().Hex(),
		triager: triager, triagerPub: triager.Public().Hex(),
		policyEvent: hexKey(0xc4), at: time.Unix(1_700_000_000, 0).UTC(),
	}
	s.repository = "30617:" + s.ownerPub + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, s.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	s.policy = "30910:" + s.ownerPub + ":" + policyD
	return s
}

func (s *intakeScenario) applied(mode protocol.IntakeModeV1, allowlist ...string) protocol.AppliedRepositoryPolicyV1 {
	settings := &protocol.RepositoryIntakeSettingsV1{Mode: mode}
	if mode == protocol.IntakeModeAllowlist {
		sorted := append([]string(nil), allowlist...)
		sort.Strings(sorted)
		settings.Allowlist = sorted
	}
	if mode == protocol.IntakeModeDisabled {
		settings = nil
	}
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

func (s *intakeScenario) request(t *testing.T, submitter, title string) protocol.IntakeRequestV1 {
	t.Helper()
	payload, err := protocol.CanonicalIntakeRequestV1(protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: s.repository,
		Policy: s.policy, PolicyEventID: s.policyEvent,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: submitter},
		Title:     title,
	})
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func (s *intakeScenario) submit(t *testing.T, key gonostr.SecretKey, submitter, title string, at time.Time) (*gonostr.Event, string) {
	t.Helper()
	payload := s.request(t, submitter, title)
	event, err := nostrig.BuildIntakeRequestEntityEvent(payload, submitter, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	s.events = append(s.events, event)
	coordinate, err := protocol.IntakeRequestCoordinate(submitter, s.repository, payload.IntakeID)
	if err != nil {
		t.Fatal(err)
	}
	return event, coordinate
}

func (s *intakeScenario) decide(t *testing.T, op protocol.OperationName, coordinate, intakeEvent string, reason protocol.IntakeDecisionReasonV1, at time.Time, parents ...string) *gonostr.Event {
	t.Helper()
	decision := protocol.IntakeDecisionV1{Intake: coordinate, IntakeEventID: intakeEvent, Reason: reason}
	switch op {
	case protocol.OpTriageAccept:
		decision.LinkedTask = "manifest-1"
	case protocol.OpTriageSnooze:
		decision.SnoozeUntil = at.Unix() + 3600
	case protocol.OpTriageRoute:
		decision.RouteTarget = &protocol.IntakeRouteTargetV1{Type: protocol.IntakeRouteToQueue, Queue: "platform"}
	case protocol.OpTriageAdmissionSet:
		decision.Disposition = protocol.IntakeDispositionQuarantined
	}
	sorted := append([]string(nil), parents...)
	sort.Strings(sorted)
	event, err := nostrig.BuildIntakeDecisionEvent(op, decision, s.policy, s.policyEvent, "", sorted, at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(s.triager); err != nil {
		t.Fatal(err)
	}
	s.events = append(s.events, event)
	return event
}

func newIntakeIndexer(t *testing.T, path string, applied protocol.AppliedRepositoryPolicyV1, resolve bool) (*Indexer, indexstore.Store) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &intakeTestAuthorizer{
		teamPolicyAuthorizer: teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}},
		applied:              applied, resolve: resolve,
	}
	idx, err := New(store, auth, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"},
		Now:          func() time.Time { return time.Unix(1_700_100_000, 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	return idx, store
}

// intakeFingerprint is the deterministic evidence two ingests must agree on.
// Row revisions and generations are excluded: they are operational, and a
// permutation legitimately reaches one answer by a different number of writes.
func intakeFingerprint(t *testing.T, store indexstore.Store, repository string) string {
	t.Helper()
	ctx := context.Background()
	var lines []string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		rows, err := tx.ListIntakeTriage(ctx, generation, indexstore.IntakeRequestQuery{
			Repository: repository, Disposition: indexstore.IntakeDispositionFilterAll,
		})
		if err != nil {
			return err
		}
		for _, record := range rows {
			lines = append(lines, strings.Join([]string{
				"intake", record.Coordinate, record.CurrentEventID, string(record.State),
				string(record.Disposition), string(record.BaselineDisposition), record.LinkedTask,
				record.ProjectionDigest, string(record.Completeness), string(record.Reason),
				strings.Join(record.AppliedEventIDs, ","), strings.Join(record.PendingEventIDs, ","),
				strings.Join(record.RejectedEventIDs, ","), strings.Join(record.AppliedFrontier, ","),
			}, ":"))
		}
		decisions, err := tx.ListIntakeDecisions(ctx, generation, indexstore.IntakeDecisionQuery{Repository: repository})
		if err != nil {
			return err
		}
		for _, record := range decisions {
			lines = append(lines, strings.Join([]string{
				"decision", record.EventID, record.Intake, string(record.Op),
				string(record.Disposition), string(record.Reason), record.ProjectionDigest,
			}, ":"))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// The acceptance criterion: the same signed requests and decisions, ingested in
// any order, produce the same triage projections.
func TestIntakeProjectionIsPermutationIndependent(t *testing.T) {
	s := newIntakeScenario(t)
	request, coordinate := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)
	snooze := s.decide(t, protocol.OpTriageSnooze, coordinate, request.ID.Hex(), protocol.IntakeReasonDeferred, s.at.Add(time.Minute))
	accept := s.decide(t, protocol.OpTriageAccept, coordinate, request.ID.Hex(), protocol.IntakeReasonActionable, s.at.Add(2*time.Minute), snooze.ID.Hex())
	s.decide(t, protocol.OpTriageAdmissionSet, coordinate, request.ID.Hex(), protocol.IntakeReasonAbuse, s.at.Add(3*time.Minute), accept.ID.Hex())
	// A second submitter's request, so the fold has to keep two identities apart.
	other, otherCoordinate := s.submit(t, s.stranger, s.strangerPub, "Login broken", s.at.Add(4*time.Minute))
	s.decide(t, protocol.OpTriageDecline, otherCoordinate, other.ID.Hex(), protocol.IntakeReasonOutOfScope, s.at.Add(5*time.Minute))

	applied := s.applied(protocol.IntakeModeAnyone)
	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "canonical.db"), applied, true)
	ingestAll(t, idx, s.events)
	want := intakeFingerprint(t, store, s.repository)
	if !strings.Contains(want, "accepted") {
		t.Fatalf("canonical fingerprint has no accepted intake:\n%s", want)
	}

	for index, permutation := range permuteEvents(s.events) {
		other, otherStore := newIntakeIndexer(t, filepath.Join(t.TempDir(), "permutation.db"), applied, true)
		ingestAll(t, other, permutation)
		if got := intakeFingerprint(t, otherStore, s.repository); got != want {
			t.Fatalf("permutation %d diverged:\n got %s\nwant %s", index, got, want)
		}
	}
}

// Discovery must work for authors this workspace has never seen. That is the
// entire purpose of the family, and a round that constrained authors would make
// it discoverable only for insiders.
func TestIntakeDiscoveryNamesNoAuthors(t *testing.T) {
	s := newIntakeScenario(t)
	plan, err := EntityQueryPlan(s.repository, EntityScopes{}, QueryBounds{})
	if err != nil {
		t.Fatal(err)
	}
	var intakeRound *FilterSet
	for index := range plan {
		for _, filter := range plan[index].Filters {
			for _, topic := range filter.Tags[protocol.TagTopic] {
				if topic == protocol.EntityIntake.Topic() {
					intakeRound = &plan[index]
				}
			}
		}
	}
	if intakeRound == nil {
		t.Fatal("no discovery round asks for intake requests")
	}
	for _, filter := range intakeRound.Filters {
		if len(filter.Authors) != 0 {
			t.Fatalf("the intake round constrains authors to %v; an outside contributor is by definition not in that list", filter.Authors)
		}
		if addresses := filter.Tags[protocol.TagAddress]; len(addresses) != 1 || addresses[0] != s.repository {
			t.Fatalf("intake round anchors at %v", addresses)
		}
	}
	// Configuration travels in the same round: both are repository-anchored,
	// and splitting them would cost a subscription for no benefit.
	topics := map[string]bool{}
	for _, filter := range intakeRound.Filters {
		for _, topic := range filter.Tags[protocol.TagTopic] {
			topics[topic] = true
		}
	}
	if !topics[protocol.EntityIntakeConfiguration.Topic()] {
		t.Fatalf("intake round topics = %v", topics)
	}

	// And an arbitrary non-writer's submission actually lands.
	request, coordinate := s.submit(t, s.stranger, s.strangerPub, "From a complete stranger", s.at)
	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "index.db"), s.applied(protocol.IntakeModeAnyone), true)
	ingestAll(t, idx, []*gonostr.Event{request})
	record := readIntakeTriage(t, store, s.repository, coordinate)
	if !record.HasRequest || record.Submitter != s.strangerPub {
		t.Fatalf("a stranger's submission projected as %+v", record)
	}
}

// The three outcomes are enforced at ingest and stay distinct: invalid,
// unresolved, and quarantined are different answers with different recoveries.
func TestIntakeAdmissionHasThreeOutcomes(t *testing.T) {
	s := newIntakeScenario(t)
	request, coordinate := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)

	// Quarantined: the repository has not opened intake. The submission is
	// valid, applied, and stored -- it is simply not admitted.
	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "closed.db"), s.applied(protocol.IntakeModeDisabled), true)
	result, err := idx.Ingest(context.Background(), SourceEnvelope{Event: request})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestApplied {
		t.Fatalf("a quarantined submission was not applied: %q %q", result.Status, result.Reason)
	}
	record := readIntakeTriage(t, store, s.repository, coordinate)
	if record.Disposition != protocol.IntakeDispositionQuarantined {
		t.Fatalf("closed repository produced %q", record.Disposition)
	}
	if len(record.BaselineReasons) != 1 || record.BaselineReasons[0] != protocol.IntakeReasonDisabled {
		t.Fatalf("reasons = %v", record.BaselineReasons)
	}
	// Never dropped: it is present, listable, and carries its reason.
	if !record.HasRequest || record.CurrentEventID != request.ID.Hex() {
		t.Fatalf("a quarantined submission lost its request: %+v", record)
	}

	// Unresolved: the policy in force cannot be resolved. That is not a
	// quarantine, and the projection says so by carrying no disposition at all.
	idx, store = newIntakeIndexer(t, filepath.Join(t.TempDir(), "unresolved.db"), protocol.AppliedRepositoryPolicyV1{}, false)
	ingestAll(t, idx, []*gonostr.Event{request})
	record = readIntakeTriage(t, store, s.repository, coordinate)
	if record.Disposition != "" || record.BaselineDisposition != "" {
		t.Fatalf("an unresolved policy produced disposition %q", record.Disposition)
	}
	if record.EvidenceCompleteness.AdmissionResolved || record.Completeness == indexstore.CompletenessComplete {
		t.Fatalf("an unresolved admission was reported complete: %+v", record.EvidenceCompleteness)
	}

	// Admitted, under an allowlist that names the submitter.
	idx, store = newIntakeIndexer(t, filepath.Join(t.TempDir(), "allowlist.db"), s.applied(protocol.IntakeModeAllowlist, s.outsiderPub), true)
	ingestAll(t, idx, []*gonostr.Event{request})
	if record = readIntakeTriage(t, store, s.repository, coordinate); record.Disposition != protocol.IntakeDispositionAdmitted {
		t.Fatalf("an allowlisted submitter produced %q", record.Disposition)
	}
}

// Admission is recomputed, not frozen: closing intake re-quarantines an
// existing request, and reopening it re-admits the very same event.
func TestRefreshIntakeAdmissionRecomputesDisposition(t *testing.T) {
	s := newIntakeScenario(t)
	request, coordinate := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)

	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &intakeTestAuthorizer{
		teamPolicyAuthorizer: teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}},
		applied:              s.applied(protocol.IntakeModeAnyone), resolve: true,
	}
	idx, err := New(store, auth, nil, Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"},
		Now:          func() time.Time { return time.Unix(1_700_100_000, 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}
	ingestAll(t, idx, []*gonostr.Event{request})
	if record := readIntakeTriage(t, store, s.repository, coordinate); record.Disposition != protocol.IntakeDispositionAdmitted {
		t.Fatalf("open repository produced %q", record.Disposition)
	}

	// The owner closes intake. Nothing about the submission changed.
	auth.applied = s.applied(protocol.IntakeModeDisabled)
	auth.applied.PolicyEventID = hexKey(0xc5)
	if err := idx.RefreshIntakeAdmission(ctx, s.repository); err != nil {
		t.Fatal(err)
	}
	record := readIntakeTriage(t, store, s.repository, coordinate)
	if record.Disposition != protocol.IntakeDispositionQuarantined {
		t.Fatalf("closing intake did not re-quarantine: %q", record.Disposition)
	}
	if record.AppliedPolicyEventID != auth.applied.PolicyEventID {
		t.Fatalf("the projection does not name the policy revision it was derived against: %q", record.AppliedPolicyEventID)
	}

	// And reopening re-admits it.
	auth.applied = s.applied(protocol.IntakeModeAnyone)
	if err := idx.RefreshIntakeAdmission(ctx, s.repository); err != nil {
		t.Fatal(err)
	}
	if record = readIntakeTriage(t, store, s.repository, coordinate); record.Disposition != protocol.IntakeDispositionAdmitted {
		t.Fatalf("reopening intake did not re-admit: %q", record.Disposition)
	}
}

// A rebuild reaches the same answers as live ingestion, and the comparison is
// activation-blocking rather than advisory.
func TestIntakeRebuildEquivalence(t *testing.T) {
	s := newIntakeScenario(t)
	request, coordinate := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)
	snooze := s.decide(t, protocol.OpTriageSnooze, coordinate, request.ID.Hex(), protocol.IntakeReasonDeferred, s.at.Add(time.Minute))
	s.decide(t, protocol.OpTriageAccept, coordinate, request.ID.Hex(), protocol.IntakeReasonActionable, s.at.Add(2*time.Minute), snooze.ID.Hex())

	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "index.db"), s.applied(protocol.IntakeModeAnyone), true)
	ingestAll(t, idx, s.events)
	before := intakeFingerprint(t, store, s.repository)

	result, err := idx.RebuildRepository(context.Background(), s.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if !result.Activated {
		t.Fatal("rebuild did not activate")
	}
	if len(result.IntakeComparisons) == 0 {
		t.Fatal("rebuild produced no intake comparisons; the family is rebuilt but not compared")
	}
	for _, comparison := range result.IntakeComparisons {
		if !comparison.Equivalent {
			t.Fatalf("rebuild diverged for %s: active=%+v staging=%+v", comparison.Coordinate, comparison.Active, comparison.Staging)
		}
		if comparison.Staging.State == "" || comparison.Staging.Disposition == "" {
			t.Fatalf("comparison carries no answer: %+v", comparison.Staging)
		}
	}
	if after := intakeFingerprint(t, store, s.repository); after != before {
		t.Fatalf("rebuild changed the projection:\n got %s\nwant %s", after, before)
	}
}

// The store refuses a listing that never said which dispositions it wanted, and
// it keeps quarantined rows rather than filtering them at write time.
//
// Who may SEE a quarantined intake is a service read rule and lives in the
// coordination package, where a caller identity exists; this asserts the half
// that belongs here, which is that the index holds what it holds.
func TestIndexKeepsQuarantinedIntakesAndDemandsAnExplicitFilter(t *testing.T) {
	s := newIntakeScenario(t)
	admitted, _ := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)
	quarantined, quarantinedCoordinate := s.submit(t, s.stranger, s.strangerPub, "Buy cheap watches", s.at.Add(time.Minute))

	// Only the outsider is allowlisted, so the stranger is quarantined.
	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "index.db"), s.applied(protocol.IntakeModeAllowlist, s.outsiderPub), true)
	ingestAll(t, idx, []*gonostr.Event{admitted, quarantined})

	ctx := context.Background()
	var generation string
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var ok bool
		var err error
		generation, ok, err = tx.ActiveGeneration(ctx, s.repository)
		if !ok {
			t.Fatal("no active generation")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// A default would look like safety while silently omitting rows from a
	// rebuild, an audit, or a triager's own queue.
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		if _, err := tx.ListIntakeTriage(ctx, generation, indexstore.IntakeRequestQuery{Repository: s.repository}); err == nil {
			t.Fatal("the store answered a listing that stated no disposition filter")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if all := listIntakeTriage(t, store, generation, s.repository, indexstore.IntakeDispositionFilterAll); len(all) != 2 {
		t.Fatalf("the index dropped a quarantined intake: %d rows", len(all))
	}
	admittedOnly := listIntakeTriage(t, store, generation, s.repository, indexstore.IntakeDispositionFilterAdmitted)
	if len(admittedOnly) != 1 {
		t.Fatalf("admitted-only listing = %d rows", len(admittedOnly))
	}
	quarantinedOnly := listIntakeTriage(t, store, generation, s.repository, indexstore.IntakeDispositionFilterQuarantined)
	if len(quarantinedOnly) != 1 || quarantinedOnly[0].Coordinate != quarantinedCoordinate {
		t.Fatalf("quarantined listing = %+v", quarantinedOnly)
	}
	// It is quarantined, and it is entirely present: reason, request, and all.
	if !quarantinedOnly[0].HasRequest || len(quarantinedOnly[0].BaselineReasons) == 0 {
		t.Fatalf("a quarantined intake lost its evidence: %+v", quarantinedOnly[0])
	}
}

// A decision that arrives before the request it decides waits for it, and a
// decision pinning somebody else's revision never applies.
func TestTriageDecisionPinsResolveThroughTheIndex(t *testing.T) {
	s := newIntakeScenario(t)
	request, coordinate := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)
	decision := s.decide(t, protocol.OpTriageDecline, coordinate, request.ID.Hex(), protocol.IntakeReasonOutOfScope, s.at.Add(time.Minute))

	// Decision first: it is retained and pending, not rejected.
	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "index.db"), s.applied(protocol.IntakeModeAnyone), true)
	result, err := idx.Ingest(context.Background(), SourceEnvelope{Event: decision})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != IngestQuarantined {
		t.Fatalf("a decision whose request is unseen was %q", result.Status)
	}
	record := readIntakeTriage(t, store, s.repository, coordinate)
	if record.State != protocol.IntakeStateNew || len(record.PendingEventIDs) != 1 {
		t.Fatalf("a pending decision took effect: %+v", record)
	}

	// The request arrives and releases it, with no special replay path.
	ingestAll(t, idx, []*gonostr.Event{request})
	record = readIntakeTriage(t, store, s.repository, coordinate)
	if record.State != protocol.IntakeStateDeclined || len(record.PendingEventIDs) != 0 {
		t.Fatalf("the request arrived and the decision stayed pending: %+v", record)
	}
	if len(record.AppliedEventIDs) != 1 || record.AppliedEventIDs[0] != decision.ID.Hex() {
		t.Fatalf("applied = %v", record.AppliedEventIDs)
	}
}

// Refolding must update a decision's fold-owned fields and nothing else. The
// policy, grant, and authorization evidence of a signed operation are the audit
// trail this family exists to keep, and a refold that rebuilt the row from the
// fold's reduced view would erase them on every subsequent event.
func TestRefoldPreservesDecisionAuthorizationEvidence(t *testing.T) {
	s := newIntakeScenario(t)
	request, coordinate := s.submit(t, s.outsider, s.outsiderPub, "Docs build fails", s.at)
	decision := s.decide(t, protocol.OpTriageDecline, coordinate, request.ID.Hex(), protocol.IntakeReasonOutOfScope, s.at.Add(time.Minute))

	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "index.db"), s.applied(protocol.IntakeModeAnyone), true)
	ingestAll(t, idx, []*gonostr.Event{request, decision})

	stored := readIntakeDecision(t, store, s.repository, decision.ID.Hex())
	if stored.Policy != s.policy || stored.PolicyEventID != s.policyEvent {
		t.Fatalf("the decision lost its policy evidence: %+v", stored)
	}
	if stored.AuthorizationEvidenceCoordinate == "" {
		t.Fatal("the decision lost its authorization evidence")
	}
	if stored.Disposition != indexstore.DispositionApplied {
		t.Fatalf("disposition = %q", stored.Disposition)
	}

	// Force several more refolds. The evidence must survive all of them.
	if err := idx.RefreshIntakeAdmission(context.Background(), s.repository); err != nil {
		t.Fatal(err)
	}
	again := readIntakeDecision(t, store, s.repository, decision.ID.Hex())
	if again.Policy != stored.Policy || again.PolicyEventID != stored.PolicyEventID ||
		again.AuthorizationEvidenceCoordinate != stored.AuthorizationEvidenceCoordinate {
		t.Fatalf("a refold rewrote the decision's evidence:\n got %+v\nwant %+v", again, stored)
	}
}

// Evidence can arrive at a coordinate other than the one waiting for it. A
// merge survivor is the clearest case: the decision is about intake A and waits
// on a revision of intake B, so refolding only B would leave A pending forever.
func TestArrivingRevisionReleasesDecisionsAtOtherCoordinates(t *testing.T) {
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

	idx, store := newIntakeIndexer(t, filepath.Join(t.TempDir(), "index.db"), s.applied(protocol.IntakeModeAnyone), true)
	// The duplicate and its merge arrive first; the survivor has not been seen.
	ingestAll(t, idx, []*gonostr.Event{duplicate, mergeEvent})
	record := readIntakeTriage(t, store, s.repository, duplicateCoordinate)
	if record.State != protocol.IntakeStateNew || len(record.PendingEventIDs) != 1 {
		t.Fatalf("a merge with an unseen survivor took effect: %+v", record)
	}

	// The survivor arrives at its own coordinate. Nothing about the duplicate
	// changed, so only a dependent refold can release it.
	ingestAll(t, idx, []*gonostr.Event{survivor})
	record = readIntakeTriage(t, store, s.repository, duplicateCoordinate)
	if record.State != protocol.IntakeStateMerged {
		t.Fatalf("the survivor arrived and the merge stayed pending: %+v", record)
	}
	if len(record.PendingEventIDs) != 0 || len(record.AppliedEventIDs) != 1 {
		t.Fatalf("applied=%v pending=%v", record.AppliedEventIDs, record.PendingEventIDs)
	}
	if record.MergeTarget == nil || record.MergeTarget.Intake != survivorCoordinate {
		t.Fatalf("merge target = %+v", record.MergeTarget)
	}
}

func readIntakeDecision(t *testing.T, store indexstore.Store, repository, eventID string) indexstore.IntakeDecisionRecord {
	t.Helper()
	ctx := context.Background()
	var records []indexstore.IntakeDecisionRecord
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		records, err = tx.ListIntakeDecisions(ctx, generation, indexstore.IntakeDecisionQuery{
			Repository: repository, EventID: eventID,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(records) != 1 {
		t.Fatalf("expected one decision for %s, got %d", eventID, len(records))
	}
	return records[0]
}

func readIntakeTriage(t *testing.T, store indexstore.Store, repository, coordinate string) indexstore.IntakeTriageRecord {
	t.Helper()
	ctx := context.Background()
	key, err := indexstore.IntakeRequestKeyForCoordinate(coordinate)
	if err != nil {
		t.Fatal(err)
	}
	var record indexstore.IntakeTriageRecord
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		found := false
		record, found, err = tx.IntakeTriage(ctx, key, generation)
		if err != nil {
			return err
		}
		if !found {
			t.Fatalf("no triage projection for %s", coordinate)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return record
}

func listIntakeTriage(t *testing.T, store indexstore.Store, generation, repository string, filter indexstore.IntakeDispositionFilter) []indexstore.IntakeTriageRecord {
	t.Helper()
	ctx := context.Background()
	var records []indexstore.IntakeTriageRecord
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		var err error
		records, err = tx.ListIntakeTriage(ctx, generation, indexstore.IntakeRequestQuery{
			Repository: repository, Disposition: filter,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return records
}
