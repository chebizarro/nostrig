// Package team is the Phase 2 team-collaboration acceptance walk.
//
// It is one suite per epic criterion, and each file states in its own words
// what its criterion means, what it proves, and — where the machinery does not
// yet reach — what it deliberately does not prove. The acceptance discipline is
// the one Phase 1 established in docs/acceptance/phase1-beads-parity.md: a
// criterion either names the executable evidence that proves it, or it is
// reported as PARTIAL with the boundary named. Nothing here passes by design.
//
// The default tier is in-process and hermetic: real signed events, the real
// indexer, the real preparers, and the real resolvers over a real SQLite index.
// It runs in `go test ./...` and in CI with no Docker and no relay. The live
// tier (live_test.go, build tag manifest_acceptance) carries the same team
// configuration through `taskfabric.Serve` and real relays, and honestly skips
// when that infrastructure is absent.
package team

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/cycle"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// acceptanceAuthorizer admits every family the walk publishes.
//
// This is a deliberate and bounded stub, and it is worth being exact about what
// it costs. Who may write what is decided in internal/coordination and
// internal/taskfabric, and criterion (c) proves the authorization ceiling
// adversarially through the real seam rather than through this one. What the
// rest of the walk is about is whether a team's configuration, membership,
// cycles, rollups, notifications, and exports actually compose from signed
// events into authoritative reads. Admitting every event keeps that question
// separate from the question of who signed it.
type acceptanceAuthorizer struct{}

func (acceptanceAuthorizer) decide() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		PolicyRevision: "acceptance-policy-1",
	}, nil
}

func (a acceptanceAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideOrganization(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideTeam(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideRoleGrant(context.Context, indexer.AuthorizedEvent, protocol.RoleGrantSnapshotV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideSecurityOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.SecurityOperationPayload) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideWorkflowConfiguration(context.Context, indexer.AuthorizedEvent, protocol.WorkflowConfigurationV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideTemplate(context.Context, indexer.AuthorizedEvent, protocol.TemplateV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideProject(context.Context, indexer.AuthorizedEvent, protocol.ProjectV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideProjectHealth(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.ProjectHealthAppendV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideCycle(context.Context, indexer.AuthorizedEvent, protocol.CycleV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideSavedView(context.Context, indexer.AuthorizedEvent, protocol.SavedViewV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideViewUserIntent(context.Context, indexer.AuthorizedEvent, protocol.ViewUserIntentV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideNotificationPreferences(context.Context, indexer.AuthorizedEvent, protocol.NotificationPreferencesV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideInboxState(context.Context, indexer.AuthorizedEvent, protocol.InboxStateV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideNotificationDelivery(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.NotificationDeliveryV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideIntakeRequest(context.Context, indexer.AuthorizedEvent, protocol.IntakeRequestV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideIntakeConfiguration(context.Context, indexer.AuthorizedEvent, protocol.IntakeConfigurationV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideTriageDecision(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.IntakeDecisionV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}

// ResolveIntakePolicy supplies the exact repository policy revision intake
// admission is derived against.
//
// It is here because an authorizer that did not implement it left admission
// permanently unresolved: the triage walk still folded its five decisions, but
// every request's disposition stayed empty, so a rebuild-equality check over
// dispositions was comparing nothing to nothing. That is the same
// stubbed-context blindness that hid the member-scan and facts-digest defects,
// and it is not worth reproducing in the suite that exists to catch it.
//
// The policy admits anyone, which is a deliberate choice rather than a
// shortcut: who may submit is proven in internal/taskfabric's intake story,
// and what this walk is about is that a decision taken about an admitted
// request is observable and re-derivable.
func (a acceptanceAuthorizer) ResolveIntakePolicy(_ context.Context, repository string) (protocol.AppliedRepositoryPolicyV1, error) {
	// The coordinate is derived from the repository rather than captured from
	// the fixture, so the resolver stays a pure function of what it is asked
	// about and cannot answer about one repository with another's policy.
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, repository, "current")
	if err != nil {
		return protocol.AppliedRepositoryPolicyV1{}, err
	}
	owner := repository[strings.Index(repository, ":")+1:]
	owner = owner[:strings.Index(owner, ":")]
	return protocol.AppliedRepositoryPolicyV1{
		Repository: repository, Policy: "30910:" + owner + ":" + policyD,
		PolicyEventID: acceptancePolicyEventID,
		Settings: protocol.RepositoryPolicy{
			Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationEventual, Authorities: []string{},
				DefaultLeaseSeconds: 60, MaxLeaseSeconds: 600,
			},
			Intake: &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone},
		},
	}, nil
}

func (a acceptanceAuthorizer) DecideMemoryOperation(context.Context, indexer.AuthorizedEvent, protocol.MemoryAppendPayload) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideMemorySnapshot(context.Context, indexer.AuthorizedEvent, protocol.MemorySnapshotV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideFormula(context.Context, indexer.AuthorizedEvent, protocol.FormulaV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a acceptanceAuthorizer) DecideMoleculeRun(context.Context, indexer.AuthorizedEvent, protocol.MoleculeRunV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}

// teamFixture is the one team every criterion in this suite is about: an owner
// who holds the repository, an organization, a team inside it, and two members.
type teamFixture struct {
	t   *testing.T
	ctx context.Context

	ownerKey    gonostr.SecretKey
	ownerPub    string
	memberAKey  gonostr.SecretKey
	memberA     string
	memberBKey  gonostr.SecretKey
	memberB     string
	strangerKey gonostr.SecretKey
	stranger    string

	repository   string
	policy       string
	policyEvent  string
	organization string
	team         string

	at time.Time

	store   indexstore.Store
	indexer *indexer.Indexer

	// Facts the walk records as it publishes, so a later assertion reads the
	// identity the signed event actually got rather than one the test guessed.
	grants                 []string
	workflowEvent          string
	projectCoordinate      string
	childProjectCoordinate string
	cycleCoordinate        string
	cycleEvent             string
	cyclePayloadV1         protocol.CycleV1
	templateEvent          string
	savedViews             []savedViewFact

	// Last computed rollover/rollup, so an assertion can look at the answer the
	// comparison string was rendered from.
	lastPlan   cycle.RolloverPlan
	lastRollup project.RollupResult

	// published records every signed event the fixture put into the index, in
	// publication order. Rebuild and permutation checks replay exactly this.
	published []*gonostr.Event
}

func newTeamFixture(t *testing.T) *teamFixture {
	t.Helper()
	f := &teamFixture{t: t, ctx: context.Background(), at: time.Unix(1_700_000_000, 0).UTC()}
	f.ownerKey[31], f.memberAKey[31], f.memberBKey[31], f.strangerKey[31] = 201, 202, 203, 204
	f.ownerPub = f.ownerKey.Public().Hex()
	f.memberA = f.memberAKey.Public().Hex()
	f.memberB = f.memberBKey.Public().Hex()
	f.stranger = f.strangerKey.Public().Hex()
	f.policyEvent = repeatHex(0xc7)
	f.repository = "30617:" + f.ownerPub + ":manifest"

	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.ownerPub + ":" + policyD
	if f.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, f.ownerPub, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.ownerPub, f.organization, "fleet"); err != nil {
		t.Fatal(err)
	}

	f.store, f.indexer = f.openIndex(filepath.Join(t.TempDir(), "index.db"))
	return f
}

// openIndex builds one real store and one real indexer over it.
func (f *teamFixture) openIndex(path string) (indexstore.Store, *indexer.Indexer) {
	f.t.Helper()
	store, err := indexsqlite.Open(f.ctx, path, indexsqlite.Options{})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = store.Close() })
	index, err := indexer.New(store, acceptanceAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "phase2-acceptance"},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return store, index
}

// sign signs one built event as the named key and records it.
func (f *teamFixture) sign(event *gonostr.Event, key gonostr.SecretKey) *gonostr.Event {
	f.t.Helper()
	if err := event.Sign(key); err != nil {
		f.t.Fatal(err)
	}
	return event
}

// ingest puts one signed event through the real indexer and requires it to be
// applied. A quarantine is a failure here: every event this suite publishes is
// published in causal order on purpose.
func (f *teamFixture) ingest(event *gonostr.Event) indexer.IngestResult {
	f.t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		f.t.Fatal(err)
	}
	result, err := f.indexer.Ingest(f.ctx, indexer.SourceEnvelope{Event: event, Raw: raw})
	if err != nil {
		f.t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
	}
	if result.Status != indexer.IngestApplied {
		f.t.Fatalf("ingest %s status=%q reason=%q", event.ID.Hex(), result.Status, result.Reason)
	}
	f.published = append(f.published, event)
	return result
}

// ingestInto replays the fixture's whole publication history into another
// indexer, which is how a second reader is proved to reach the same answers
// from the same signed events and nothing else.
func (f *teamFixture) ingestInto(index *indexer.Indexer, events []*gonostr.Event) {
	f.t.Helper()
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			f.t.Fatal(err)
		}
		result, err := index.Ingest(f.ctx, indexer.SourceEnvelope{Event: event, Raw: raw})
		if err != nil {
			f.t.Fatalf("replay ingest %s: %v", event.ID.Hex(), err)
		}
		// A replay in a permuted order may legitimately hold an event until its
		// causal parent arrives, or quarantine it; only a rejection is a
		// failure, and the rebuild afterwards is what releases the rest.
		if result.Status != indexer.IngestApplied &&
			result.Status != indexer.IngestQuarantined &&
			result.Status != indexer.IngestPendingParent {
			f.t.Fatalf("replay ingest %s status=%q reason=%q", event.ID.Hex(), result.Status, result.Reason)
		}
	}
}

// rebuild re-derives the whole repository from retained events and requires the
// rebuilt generation to activate.
func (f *teamFixture) rebuild() indexer.RebuildResult {
	f.t.Helper()
	result, err := f.indexer.RebuildRepository(f.ctx, f.repository, indexer.RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		f.t.Fatalf("rebuild: %v", err)
	}
	if !result.Activated {
		f.t.Fatalf("rebuild did not activate: %#v", result)
	}
	return result
}

// permutations returns replay orders that differ from the publication order.
// Convergence under permutation is what makes "reproducible from indexed state"
// a property of the events rather than of the order a relay happened to serve.
func permutations(events []*gonostr.Event) [][]*gonostr.Event {
	out := [][]*gonostr.Event{}
	reversed := make([]*gonostr.Event, 0, len(events))
	for i := len(events) - 1; i >= 0; i-- {
		reversed = append(reversed, events[i])
	}
	out = append(out, reversed)
	for shift := 1; shift < len(events) && shift < 4; shift++ {
		out = append(out, append(append([]*gonostr.Event(nil), events[shift:]...), events[:shift]...))
	}
	return out
}

// savedViewFact is one published view's identity.
type savedViewFact struct {
	Coordinate string
	Scope      protocol.ViewScope
	ScopeToken string
	ID         string
	Owner      string
	EventID    string
}

// indexReader adapts one indexer to the template and saved-view read APIs,
// which are indexer methods rather than standalone resolver types.
type indexReader struct {
	f     *teamFixture
	index *indexer.Indexer
}

func (r indexReader) template(scope, id string) (indexstore.TemplateRecord, bool) {
	r.f.t.Helper()
	record, found, err := r.index.Template(r.f.ctx, indexstore.TemplateKey{
		Repository: r.f.repository, Scope: scope, TemplateID: id,
	})
	if err != nil {
		r.f.t.Fatal(err)
	}
	return record, found
}

func (r indexReader) savedView(fact savedViewFact) (indexstore.SavedViewRecord, bool) {
	r.f.t.Helper()
	key, err := indexstore.SavedViewKeyForCoordinate(fact.Coordinate)
	if err != nil {
		r.f.t.Fatal(err)
	}
	record, found, err := r.index.SavedView(r.f.ctx, key)
	if err != nil {
		r.f.t.Fatal(err)
	}
	return record, found
}

// indexerStore returns the reader over the fixture's own indexer.
func (f *teamFixture) indexerStore() indexReader { return indexReader{f, f.indexer} }

// secondIndexReader is the same adapter over an independent reader's indexer.
func secondIndexReader(f *teamFixture, index *indexer.Indexer) indexReader {
	return indexReader{f, index}
}

// resolvePermissions asks the production team-policy resolver what a store says
// about one signer, together with the evidence status behind the answer.
func (f *teamFixture) resolvePermissions(store indexstore.Store, signer string, at int64) (teampolicy.EvidenceStatus, teampolicy.PermissionDecision, teampolicy.PermissionDecision) {
	f.t.Helper()
	resolver, err := teampolicy.NewEffectivePermissionResolver(store, teampolicy.ResolverOptions{
		Clock: func() time.Time { return time.Unix(at, 0).UTC() },
	})
	if err != nil {
		f.t.Fatal(err)
	}
	status, err := resolver.EvidenceStatus(f.ctx, f.repository)
	if err != nil {
		f.t.Fatal(err)
	}
	allowed, err := resolver.Resolve(f.ctx, teampolicy.PermissionRequest{
		Repository: f.repository, Signer: signer, CommandAt: at, Check: teampolicy.AuthorityCheckDispatchLive,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	stranger, err := resolver.Resolve(f.ctx, teampolicy.PermissionRequest{
		Repository: f.repository, Signer: f.stranger, CommandAt: at, Check: teampolicy.AuthorityCheckDispatchLive,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return status, allowed, stranger
}

// acceptancePolicyEventID is the single policy revision this walk derives
// admission against. It matches the fixture's own policy pin, so a decision the
// authorizer resolves and a payload the fixture signs name the same revision.
var acceptancePolicyEventID = repeatHex(0xc7)

func repeatHex(b byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = b
	}
	const digits = "0123456789abcdef"
	out := make([]byte, 0, 64)
	for _, v := range raw {
		out = append(out, digits[v>>4], digits[v&0x0f])
	}
	return string(out)
}
