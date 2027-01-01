package customerreport

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type reportAuthorizer struct {
	applied protocol.AppliedRepositoryPolicyV1
}

func reportAllow() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		PolicyRevision: "policy-1",
	}, nil
}

func (a reportAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return reportAllow()
}
func (a reportAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return reportAllow()
}
func (a reportAuthorizer) DecideIntakeRequest(context.Context, indexer.AuthorizedEvent, protocol.IntakeRequestV1) (indexer.AuthorizationResult, error) {
	return reportAllow()
}
func (a reportAuthorizer) DecideIntakeConfiguration(context.Context, indexer.AuthorizedEvent, protocol.IntakeConfigurationV1) (indexer.AuthorizationResult, error) {
	return reportAllow()
}
func (a reportAuthorizer) DecideTriageDecision(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.IntakeDecisionV1) (indexer.AuthorizationResult, error) {
	return reportAllow()
}
func (a reportAuthorizer) DecideCustomer(context.Context, indexer.AuthorizedEvent, protocol.CustomerV1) (indexer.AuthorizationResult, error) {
	return reportAllow()
}
func (a reportAuthorizer) DecideSLAPolicy(context.Context, indexer.AuthorizedEvent, protocol.SLAPolicyV1) (indexer.AuthorizationResult, error) {
	return reportAllow()
}
func (a reportAuthorizer) ResolveIntakePolicy(context.Context, string) (protocol.AppliedRepositoryPolicyV1, error) {
	return a.applied, nil
}

type reportCorpus struct {
	owner, requester gonostr.SecretKey
	repository       string
	policy           string
	policyEvent      string
	t0               int64
	events           []*gonostr.Event
	coordinates      map[string]string // label -> intake coordinate
	slaRev1, slaRev2 string
}

func buildReportCorpus(t *testing.T) *reportCorpus {
	t.Helper()
	c := &reportCorpus{policyEvent: strings.Repeat("c", 64), t0: 1_700_000_000, coordinates: map[string]string{}}
	c.owner[31], c.requester[31] = 61, 62
	owner := c.owner.Public().Hex()
	requester := c.requester.Public().Hex()
	c.repository = "30617:" + owner + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, c.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	c.policy = "30910:" + owner + ":" + policyD
	at := func(offset int64) time.Time { return time.Unix(c.t0+offset, 0).UTC() }

	sign := func(event *gonostr.Event, key gonostr.SecretKey) *gonostr.Event {
		t.Helper()
		if err := event.Sign(key); err != nil {
			t.Fatal(err)
		}
		c.events = append(c.events, event)
		return event
	}
	slaPolicy := func(strategicResponse, strategicResolution int64, offset int64) *gonostr.Event {
		t.Helper()
		payload := protocol.SLAPolicyV1{
			Schema: protocol.SchemaSLAPolicyV1, Repository: c.repository, Policy: c.policy, PolicyEventID: c.policyEvent,
			Tiers: []protocol.SLATierTargetV1{
				{Tier: "standard", ResponseSeconds: 3000, ResolutionSeconds: 5000},
				{Tier: "strategic", ResponseSeconds: strategicResponse, ResolutionSeconds: strategicResolution},
			},
		}
		event, err := nostrig.BuildSLAPolicyEntityEvent(payload, at(offset))
		if err != nil {
			t.Fatal(err)
		}
		return sign(event, c.owner)
	}
	c.slaRev1 = slaPolicy(1000, 2000, -100).ID.Hex()

	customer := func(id, tier, previous string, links []string, offset int64, action protocol.CustomerAction) *gonostr.Event {
		t.Helper()
		coordinate, err := protocol.CustomerCoordinate(owner, c.repository, id)
		if err != nil {
			t.Fatal(err)
		}
		payload := protocol.CustomerV1{
			Schema: protocol.SchemaCustomerV1, ID: id, CustomerCoordinate: coordinate,
			Repository: c.repository, Policy: c.policy, PolicyEventID: c.policyEvent,
			Action: action, PreviousEventID: previous, Name: strings.ToUpper(id[:1]) + id[1:], Tier: tier,
		}
		for _, ref := range links {
			payload.RequestLinks = append(payload.RequestLinks, protocol.CustomerRequestLinkV1{Kind: protocol.CustomerRequestIntake, Ref: ref})
		}
		event, err := nostrig.BuildCustomerEntityEvent(payload, at(offset))
		if err != nil {
			t.Fatal(err)
		}
		return sign(event, c.owner)
	}
	submit := func(label, title string, offset int64) *gonostr.Event {
		t.Helper()
		payload, err := protocol.CanonicalIntakeRequestV1(protocol.IntakeRequestV1{
			Schema: protocol.SchemaIntakeRequestV1, Repository: c.repository, Policy: c.policy, PolicyEventID: c.policyEvent,
			Source:    protocol.IntakeSourceSelfService,
			Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: requester},
			Title:     title,
		})
		if err != nil {
			t.Fatal(err)
		}
		event, err := nostrig.BuildIntakeRequestEntityEvent(payload, requester, at(offset))
		if err != nil {
			t.Fatal(err)
		}
		coordinate, err := protocol.IntakeRequestCoordinate(requester, c.repository, payload.IntakeID)
		if err != nil {
			t.Fatal(err)
		}
		c.coordinates[label] = coordinate
		return sign(event, c.requester)
	}
	decide := func(op protocol.OperationName, label string, request *gonostr.Event, reason protocol.IntakeDecisionReasonV1, offset int64) *gonostr.Event {
		t.Helper()
		decision := protocol.IntakeDecisionV1{Intake: c.coordinates[label], IntakeEventID: request.ID.Hex(), Reason: reason}
		if op == protocol.OpTriageAccept {
			decision.LinkedTask = "manifest-1"
		}
		if op == protocol.OpTriageWithdraw {
			decision.Reason = protocol.IntakeReasonRequesterWithdrawal
		}
		event, err := nostrig.BuildIntakeDecisionEvent(op, decision, c.policy, c.policyEvent, "", nil, at(offset))
		if err != nil {
			t.Fatal(err)
		}
		key := c.owner
		if op == protocol.OpTriageWithdraw {
			key = c.requester
		}
		return sign(event, key)
	}

	r1 := submit("r1", "Acme sync one", 0)
	r2 := submit("r2", "Acme sync two", 100)
	r3 := submit("r3", "Globex import", 200)
	submit("r4", "Globex export", 400)
	r5 := submit("r5", "Acme rollout", 2000)

	acmeCreate := customer("acme", "strategic", "", nil, -90, protocol.CustomerActionCreate)
	acmeLink1 := customer("acme", "strategic", acmeCreate.ID.Hex(), []string{c.coordinates["r1"]}, 10, protocol.CustomerActionLinkRequest)
	acmeLink2 := customer("acme", "strategic", acmeLink1.ID.Hex(), []string{c.coordinates["r1"], c.coordinates["r2"]}, 110, protocol.CustomerActionLinkRequest)
	customer("acme", "strategic", acmeLink2.ID.Hex(), []string{c.coordinates["r1"], c.coordinates["r2"], c.coordinates["r5"]}, 2010, protocol.CustomerActionLinkRequest)
	globexCreate := customer("globex", "standard", "", nil, -80, protocol.CustomerActionCreate)
	globexLink3 := customer("globex", "standard", globexCreate.ID.Hex(), []string{c.coordinates["r3"]}, 210, protocol.CustomerActionLinkRequest)
	globexLink4 := customer("globex", "standard", globexLink3.ID.Hex(), []string{c.coordinates["r3"], c.coordinates["r4"]}, 450, protocol.CustomerActionLinkRequest)
	customer("globex", "strategic", globexLink4.ID.Hex(), []string{c.coordinates["r3"], c.coordinates["r4"]}, 1800, protocol.CustomerActionUpdate)

	c.slaRev2 = slaPolicy(500, 1000, 1500).ID.Hex()

	decide(protocol.OpTriageAccept, "r1", r1, protocol.IntakeReasonActionable, 500)
	decide(protocol.OpTriageWithdraw, "r3", r3, "", 300)
	decide(protocol.OpTriageAccept, "r2", r2, protocol.IntakeReasonActionable, 2000)
	decide(protocol.OpTriageAccept, "r5", r5, protocol.IntakeReasonActionable, 2600)
	return c
}

func (c *reportCorpus) open(t *testing.T, path string, events []*gonostr.Event) indexstore.Store {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	applied := protocol.AppliedRepositoryPolicyV1{
		Repository: c.repository, Policy: c.policy, PolicyEventID: c.policyEvent,
		Settings: protocol.RepositoryPolicy{
			Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationEventual, Authorities: []string{},
				DefaultLeaseSeconds: 60, MaxLeaseSeconds: 600,
			},
			Intake: &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone},
		},
	}
	index, err := indexer.New(store, reportAuthorizer{applied: applied}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "report"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		result, err := index.Ingest(ctx, indexer.SourceEnvelope{Event: event, Raw: raw})
		if err != nil {
			t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
		if result.Status != indexer.IngestApplied && result.Status != indexer.IngestQuarantined {
			t.Fatalf("ingest %s status=%v reason=%v", event.ID.Hex(), result.Status, result.Reason)
		}
	}
	// A report consults per-relay coverage; the hermetic corpus records one
	// healthy relay so the baseline is provably complete rather than unproven.
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.PutCoverage(ctx, indexstore.Coverage{
			Key:          indexstore.CursorKey{Relay: "wss://relay.sharegap.net", Repository: c.repository, Stream: indexstore.RelayStreamOperations, FilterDigest: strings.Repeat("a", 64)},
			NetworkState: indexstore.CompletenessComplete, SemanticState: indexstore.CompletenessComplete,
			ObservedAt: time.Unix(c.t0+5000, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func (c *reportCorpus) request() Request {
	return Request{Repository: c.repository, WindowFrom: c.t0 - 50, WindowTo: c.t0 + 4000}
}

func factByIntake(t *testing.T, report ReportFacts, coordinate string) RequestFactV1 {
	t.Helper()
	for _, fact := range report.RequestFacts {
		if fact.Intake == coordinate {
			return fact
		}
	}
	t.Fatalf("no fact for %s in %+v", coordinate, report.RequestFacts)
	return RequestFactV1{}
}

func TestCustomerReportDerivesRevisionPinnedAttainment(t *testing.T) {
	ctx := context.Background()
	c := buildReportCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)
	report, err := Derive(ctx, store, c.request())
	if err != nil {
		t.Fatal(err)
	}
	if report.Completeness != indexstore.CompletenessComplete || len(report.CompletenessReasons) != 0 {
		t.Fatalf("completeness=%s reasons=%v", report.Completeness, report.CompletenessReasons)
	}
	if len(report.RequestFacts) != 5 {
		t.Fatalf("facts=%d", len(report.RequestFacts))
	}
	totals := report.Totals
	if totals.Submitted != 5 || totals.Admitted != 5 || totals.Decided != 3 || totals.Withdrawn != 1 {
		t.Fatalf("volume totals=%+v", totals)
	}
	if totals.ResponseAttained != 1 || totals.ResponseBreached != 3 || totals.ResponseOpen != 0 || totals.ResponseWithdrawn != 1 {
		t.Fatalf("response totals=%+v", totals)
	}
	if totals.ResolutionAttained != 3 || totals.ResolutionBreached != 0 || totals.ResolutionOpen != 1 || totals.ResolutionWithdrawn != 1 {
		t.Fatalf("resolution totals=%+v", totals)
	}

	// Revision pinning: r2's clock started under revision one and is judged by
	// it; r5 started after the mid-window revision and is judged by that one —
	// under revision one its 600-second answer would have been attained.
	r2 := factByIntake(t, report, c.coordinates["r2"])
	if r2.SLAPolicyEventID != c.slaRev1 || r2.ResponseOutcome != OutcomeBreached || r2.ResolutionOutcome != OutcomeAttained {
		t.Fatalf("r2=%+v", r2)
	}
	r5 := factByIntake(t, report, c.coordinates["r5"])
	if r5.SLAPolicyEventID != c.slaRev2 || r5.ResponseOutcome != OutcomeBreached || r5.ResolutionOutcome != OutcomeAttained {
		t.Fatalf("r5=%+v", r5)
	}
	// Tier attribution follows the admission cut: globex became strategic
	// mid-window, but r4 was submitted while it was standard.
	r4 := factByIntake(t, report, c.coordinates["r4"])
	if r4.Tier != "standard" || r4.Customer != "globex" || r4.ResponseOutcome != OutcomeBreached || r4.ResolutionOutcome != OutcomeOpen {
		t.Fatalf("r4=%+v", r4)
	}
	r3 := factByIntake(t, report, c.coordinates["r3"])
	if r3.State != protocol.IntakeStateWithdrawn || r3.ResponseOutcome != OutcomeWithdrawn || r3.ResolutionOutcome != OutcomeWithdrawn {
		t.Fatalf("r3=%+v", r3)
	}
	if len(report.Customers) != 2 || report.Customers[0].Customer != "acme" || report.Customers[1].Customer != "globex" {
		t.Fatalf("customers=%+v", report.Customers)
	}
	if report.Customers[0].Aggregate.ResponseBreached != 2 || report.Customers[0].Aggregate.ResponseAttained != 1 {
		t.Fatalf("acme aggregate=%+v", report.Customers[0].Aggregate)
	}
	if len(report.Tiers) != 2 || report.Tiers[0].Tier != "standard" || report.Tiers[1].Tier != "strategic" {
		t.Fatalf("tiers=%+v", report.Tiers)
	}

	// Two derivations from the same corpus at the same frontier are
	// byte-identical.
	again, err := Derive(ctx, store, c.request())
	if err != nil {
		t.Fatal(err)
	}
	first, _ := json.Marshal(report)
	second, _ := json.Marshal(again)
	if string(first) != string(second) {
		t.Fatalf("re-derivation changed bytes:\n%s\n%s", first, second)
	}

	// Filters are smaller questions with their own facts.
	acmeOnly, err := Derive(ctx, store, Request{Repository: c.repository, WindowFrom: c.t0 - 50, WindowTo: c.t0 + 4000, Filter: Filter{Customer: "acme"}})
	if err != nil || len(acmeOnly.RequestFacts) != 3 || len(acmeOnly.Customers) != 1 {
		t.Fatalf("acme filter=%+v err=%v", acmeOnly.Totals, err)
	}
	standardOnly, err := Derive(ctx, store, Request{Repository: c.repository, WindowFrom: c.t0 - 50, WindowTo: c.t0 + 4000, Filter: Filter{Tier: "standard"}})
	if err != nil || len(standardOnly.RequestFacts) != 2 {
		t.Fatalf("standard filter=%v err=%v", len(standardOnly.RequestFacts), err)
	}
}

func TestCustomerReportIsPermutationIndependent(t *testing.T) {
	ctx := context.Background()
	c := buildReportCorpus(t)
	canonicalStore := c.open(t, filepath.Join(t.TempDir(), "canonical.db"), c.events)
	want, err := Derive(ctx, canonicalStore, c.request())
	if err != nil {
		t.Fatal(err)
	}
	permutations := [][]*gonostr.Event{}
	reversed := make([]*gonostr.Event, 0, len(c.events))
	for index := len(c.events) - 1; index >= 0; index-- {
		reversed = append(reversed, c.events[index])
	}
	permutations = append(permutations, reversed)
	for shift := 1; shift < len(c.events); shift += 5 {
		permutations = append(permutations, append(append([]*gonostr.Event(nil), c.events[shift:]...), c.events[:shift]...))
	}
	wantBytes := marshalWithoutGeneration(t, want)
	for index, permutation := range permutations {
		store := c.open(t, filepath.Join(t.TempDir(), "permutation.db"), permutation)
		got, err := Derive(ctx, store, c.request())
		if err != nil {
			t.Fatalf("permutation %d: %v", index, err)
		}
		if got.FactsDigest != want.FactsDigest || got.EvidenceFrontierDigest != want.EvidenceFrontierDigest {
			t.Fatalf("permutation %d diverged: %s vs %s", index, got.FactsDigest, want.FactsDigest)
		}
		if string(marshalWithoutGeneration(t, got)) != string(wantBytes) {
			t.Fatalf("permutation %d changed report bytes", index)
		}
	}
}

func marshalWithoutGeneration(t *testing.T, report ReportFacts) []byte {
	t.Helper()
	report.EvidenceGeneration = ""
	encoded, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func TestCustomerReportCoverageGapIsBoundedIncompleteAndNamed(t *testing.T) {
	ctx := context.Background()
	c := buildReportCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "gapped.db"), c.events)
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		return tx.OpenGap(ctx, indexstore.CoverageGap{
			ID:     "gap-1",
			Key:    indexstore.CursorKey{Relay: "wss://relay.sharegap.net", Repository: c.repository, Stream: indexstore.RelayStreamOperations, FilterDigest: strings.Repeat("a", 64)},
			Reason: indexstore.ReasonSubscriptionLost, OpenedAt: time.Unix(c.t0, 0).UTC(),
		})
	}); err != nil {
		t.Fatal(err)
	}
	report, err := Derive(ctx, store, c.request())
	if err != nil {
		t.Fatal(err)
	}
	if report.Completeness != indexstore.CompletenessBoundedIncomplete {
		t.Fatalf("completeness=%s", report.Completeness)
	}
	named := false
	for _, reason := range report.CompletenessReasons {
		if strings.Contains(reason, "gap-1") && strings.Contains(reason, "wss://relay.sharegap.net") {
			named = true
		}
	}
	if !named {
		t.Fatalf("gap not named: %v", report.CompletenessReasons)
	}
	// Coverage is workspace-local: the facts digest is unchanged by the gap.
	clean := c.open(t, filepath.Join(t.TempDir(), "clean.db"), c.events)
	cleanReport, err := Derive(ctx, clean, c.request())
	if err != nil || cleanReport.FactsDigest != report.FactsDigest {
		t.Fatalf("coverage state leaked into the facts digest: %s vs %s err=%v", cleanReport.FactsDigest, report.FactsDigest, err)
	}
}

func TestVerifyCustomerReportFactsRefusesTampering(t *testing.T) {
	ctx := context.Background()
	c := buildReportCorpus(t)
	store := c.open(t, filepath.Join(t.TempDir(), "verify.db"), c.events)
	derived, err := Derive(ctx, store, c.request())
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyCustomerReportFacts(derived, derived); err != nil {
		t.Fatalf("honest report refused: %v", err)
	}
	inflated := derived
	inflated.Totals.ResponseAttained += 2
	if err := VerifyCustomerReportFacts(derived, inflated); err == nil {
		t.Fatal("an inflated aggregate under the honest digest was accepted")
	}
	recomputed := inflated
	digest, err := factsDigest(recomputed)
	if err != nil {
		t.Fatal(err)
	}
	recomputed.FactsDigest = digest
	if err := VerifyCustomerReportFacts(derived, recomputed); err == nil {
		t.Fatal("an inflated aggregate with a recomputed digest was accepted")
	}
	stripped := derived
	stripped.RequestFacts = stripped.RequestFacts[:len(stripped.RequestFacts)-1]
	if err := VerifyCustomerReportFacts(derived, stripped); err == nil {
		t.Fatal("a stripped fact list was accepted")
	}
	foreign := derived
	foreign.EvidenceFrontierDigest = strings.Repeat("f", 64)
	if err := VerifyCustomerReportFacts(derived, foreign); err == nil {
		t.Fatal("a foreign evidence frontier was accepted")
	}
}
