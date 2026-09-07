// Package dailyjourney is the Phase 3 replacement-acceptance walk for the
// criterion the whole plan is finally judged on:
//
//	"A team can operate daily without Linear for issues, projects, cycles,
//	 views, triage, notifications, integrations, analytics, and administration."
//
// It is one team, one repository, and one compressed week. The days are named
// phases rather than wall-clock days, and they run in order against one shared
// corpus, because the claim is not "each subsystem works" -- every workstream
// already proved that -- but "the subsystems compose into a week somebody could
// actually have".
//
//	Day 1  administration: the owner configures the repository entirely through
//	       signed state -- policy, organization, team, grants, workflow, project,
//	       cycle, saved views, dashboard, SLA policy, routing rules, conversation
//	       origins, identity authority, intake settings, and an app registration
//	       with a scoped installation.
//	Day 2  three surfaces at once: a triager through the CLI signer, a member
//	       through a NIP-07 browser signer, and an installed integration through
//	       its app grant. Each is admitted for exactly what it holds, and the
//	       app's out-of-profile call is refused with the coordinator's exact
//	       words.
//	Day 3  an outsider submits an intake request, a triager admits it, links it
//	       to a customer, the routing rules place it, an SLA timer is scheduled
//	       against the versioned timer source, and the breach becomes a delivered
//	       notification.
//	Day 4  work: workflow transitions from two surfaces, comments, a merged
//	       magic word, a CI transition, a parent suggestion, and a dashboard
//	       rendered at that day's frontier.
//	Day 5  the cycle closes with signed velocity source facts, the analytics
//	       velocity trend copies them byte-identically, and rollover creates the
//	       successor.
//	Extra  a Linear fixture is imported as a signed batch and reversed, and the
//	       projections return byte-identically to their pre-import state; the
//	       week is then exported in interchange format at the final frontier.
//
// # What is real
//
// Every event is genuinely signed by the principal it belongs to and genuinely
// verified on the way in. Authorization at ingest is the PRODUCTION policy
// authorizer (localindex's full composition over a real signed repository
// policy), not a permissive stub -- so an operation from a signer the policy
// does not name is refused here exactly as it would be refused by a coordinator.
// Every entity is published through its own production mutation preparer, which
// is the same code path the CLI takes, and the preparer's CAS and lineage checks
// really run. Every read is through the family's own production resolver.
// Method authorization is the real taskfabric.Handler.AuthorizeMethod seam over
// the real teampolicy resolver.
//
// # What is deliberately not real, and what that costs
//
//   - There is no coordinator PROCESS and no relay. A mutation is planned,
//     signed, and ingested in-process rather than travelling as a NIP-59
//     gift-wrapped ContextVM command over a socket. What that costs: this walk
//     does not prove the command transport, which test/acceptance (live tier)
//     and the compat live tier own. What it keeps: the authorization decision,
//     the signature, the operation bytes, and the fold are all the real ones.
//   - There is no BROWSER. The member's surface is modelled by a signer that
//     holds its key privately and hands back only signatures -- which is the
//     property a NIP-07 extension actually provides -- and by requiring the
//     member's operations to name only mutations the exported web mutation
//     contract admits. What that costs: this walk does not prove the browser
//     boots without a backend. That is proven, in a real browser with every
//     non-application origin blocked, by web/e2e/relay-only.spec.ts and the rest
//     of the e54 suite; restating it here in Go would prove nothing new.
//   - The three surfaces are distinguished by SIGNER and by GRANT, which is what
//     actually distinguishes them on the wire. A principal's surface has no
//     representation in a signed event, and inventing one would be a fiction.
package dailyjourney

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/backup"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/project"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/teampolicy"
	"github.com/chebizarro/nostrig/internal/workflow"
)

const (
	protocolVersion     = "3"
	materializerVersion = "daily-journey-acceptance"
)

// weekStart is the Monday the compressed week begins on. Every instant in the
// walk is derived from it, so nothing depends on when the test runs.
var weekStart = time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)

// dayAt returns an instant inside one named day. Day numbers are 1-based so the
// prose and the code agree.
func dayAt(day int, offset time.Duration) time.Time {
	return weekStart.AddDate(0, 0, day-1).Add(offset)
}

// surface names how a principal reaches the repository. It exists for the
// journey's own prose and for its assertions about who did what; it is
// deliberately NOT part of any signed event, because a signature says who
// signed, never through which client.
type surface string

const (
	surfaceOwner       surface = "owner (repository administration)"
	surfaceCLI         surface = "CLI (local key signer)"
	surfaceWeb         surface = "web (NIP-07 browser signer)"
	surfaceIntegration surface = "integration app (installation grant)"
	surfaceAutomation  surface = "development automation principal"
	surfaceWorker      surface = "notification worker"
	surfaceOutside     surface = "outside contributor (no grant)"
)

// principal is one identity in the week, with the production signer its surface
// would really use.
type principal struct {
	name    string
	surface surface
	key     gonostr.SecretKey
	pub     string
	signer  manifestnostr.Signer
}

// browserSigner models the one property a NIP-07 extension provides that a
// local key file does not: the application can obtain signatures and can never
// obtain the key.
//
// It wraps the production PrivateKeySigner and exposes nothing else. The test
// holds this type, not the key, for the member -- so a future edit that tried to
// reach for the member's secret to take a shortcut would not compile.
type browserSigner struct {
	inner  manifestnostr.Signer
	signed int
}

func (s *browserSigner) SignEvent(ctx context.Context, event *gonostr.Event) error {
	if err := s.inner.SignEvent(ctx, event); err != nil {
		return err
	}
	s.signed++
	return nil
}

// week is the whole compressed week: one repository, its principals, its index,
// and the facts each day records for the next one.
type week struct {
	t   *testing.T
	ctx context.Context

	owner   *principal
	triager *principal
	member  *principal
	// teammate holds team-member and NOTHING else. It exists to keep one
	// boundary honest: team-member narrows onto the worker service role, which
	// executes work rather than files it, so a teammate may claim, update,
	// close, and comment but may not create. A walk whose every principal could
	// do everything would not have noticed.
	teammate   *principal
	service    *principal
	automation *principal
	worker     *principal
	outsider   *principal
	stranger   *principal

	memberBrowser *browserSigner

	repository    string
	policy        string
	policyEventID string
	policyEvent   *gonostr.Event
	organization  string
	team          string

	// now is the instant every authorization question is asked at, and the
	// instant the production resolver's own clock reports. They are one field
	// because a resolver whose clock disagreed with the command instant refuses
	// on skew -- a real protection, and a confusing test failure. Each day
	// advances it exactly once, which is what makes the week a sequence.
	now time.Time

	directory string
	store     *indexsqlite.Store
	index     *indexer.Indexer
	resolver  *teampolicy.EffectivePermissionResolver
	handler   *taskfabric.Handler

	// published is every signed event the week put into the index, in order.
	// Rebuild and permutation checks replay exactly this.
	published []*gonostr.Event

	// facts recorded as the days pass, so a later day reads the identity the
	// signed event actually got rather than one the test guessed.
	facts weekFacts
}

// weekFacts is the running record of what the week actually produced.
type weekFacts struct {
	workflowEventID  string
	workflowCoord    string
	projectCoord     string
	cycleCoord       string
	cycleEventID     string
	savedViewCoord   string
	dashboardCoord   string
	slaEventID       string
	routingEventID   string
	originsEventID   string
	identityEventID  string
	intakeConfigID   string
	workerGrantID    string
	appCoordinate    string
	appEventID       string
	installGrantID   string
	customerCoord    string
	intakeCoord      string
	intakeEventID    string
	tasks            map[string]*taskState
	notificationKeys []string
}

// taskState is the last planned state of one task, so the next mutation can
// continue from the exact checkpoint and replay basis rather than guessing.
type taskState struct {
	id              string
	checkpointEvent *gonostr.Event
	replayBasis     materializer.ReplayBasis
	authorization   materializer.AuthorizationDecision
	surface         surface
}

func newWeek(t *testing.T) *week {
	t.Helper()
	w := &week{t: t, ctx: context.Background()}
	w.facts.tasks = map[string]*taskState{}

	w.owner = w.newPrincipal("owner", surfaceOwner, 101)
	w.triager = w.newPrincipal("triager", surfaceCLI, 102)
	w.member = w.newPrincipal("member", surfaceWeb, 103)
	w.teammate = w.newPrincipal("teammate", surfaceWeb, 109)
	w.service = w.newPrincipal("integration", surfaceIntegration, 104)
	w.automation = w.newPrincipal("automation", surfaceAutomation, 105)
	w.worker = w.newPrincipal("worker", surfaceWorker, 106)
	w.outsider = w.newPrincipal("outsider", surfaceOutside, 107)
	w.stranger = w.newPrincipal("stranger", surfaceOutside, 108)

	// The member reaches the repository through a browser extension, so the
	// journey holds a signer rather than a key for it.
	w.memberBrowser = &browserSigner{inner: w.member.signer}
	w.member.signer = w.memberBrowser

	w.repository = manifestnostr.RepoAddress(w.owner.pub, "manifest")
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, w.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	w.policy = fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, w.owner.pub, policyD)
	if w.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, w.owner.pub, w.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if w.team, err = protocol.EntityCoordinate(protocol.EntityTeam, w.owner.pub, w.organization, "fleet"); err != nil {
		t.Fatal(err)
	}

	w.now = dayAt(1, 2*time.Hour)
	w.directory = t.TempDir()
	w.buildPolicyEvent()
	w.open(filepath.Join(w.directory, "index.db"))
	return w
}

func (w *week) newPrincipal(name string, kind surface, seed byte) *principal {
	w.t.Helper()
	var key gonostr.SecretKey
	key[31] = seed
	signer, err := manifestnostr.NewPrivateKeySigner(key.Hex())
	if err != nil {
		w.t.Fatal(err)
	}
	return &principal{name: name, surface: kind, key: key, pub: key.Public().Hex(), signer: signer}
}

// buildPolicyEvent signs the repository policy the whole week is authorized
// under. It names its writers explicitly, which is what makes the stranger's
// refusal on day 2 a real policy decision rather than a missing fixture.
func (w *week) buildPolicyEvent() {
	w.t.Helper()
	writers := []string{
		w.triager.pub, w.member.pub, w.teammate.pub,
		w.service.pub, w.automation.pub, w.worker.pub,
	}
	sort.Strings(writers)
	settings := protocol.RepositoryPolicy{
		Schema:               protocol.SchemaRepositoryPolicyV1,
		Writers:              writers,
		CheckpointPublishers: append([]string(nil), writers...),
		Coordination: protocol.RepositoryCoordinationPolicy{
			Mode: protocol.CoordinationCoordinated, Authorities: []string{w.owner.pub},
			DefaultLeaseSeconds: 300, MaxLeaseSeconds: 3600,
		},
		Intake: &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone},
	}
	data, err := json.Marshal(settings)
	if err != nil {
		w.t.Fatal(err)
	}
	d, err := protocol.EntityDValue(protocol.EntityPolicy, w.repository, "current")
	if err != nil {
		w.t.Fatal(err)
	}
	content, err := json.Marshal(protocol.CollaborationEntity{
		Schema: protocol.SchemaCollaborationEntityV1, Type: protocol.EntityPolicy,
		Scope: w.repository, ID: "current", Data: data,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	event := &gonostr.Event{
		Kind: gonostr.Kind(protocol.KindCollaborationEntity), CreatedAt: gonostr.Timestamp(dayAt(1, 0).Unix()),
		Content: string(content),
		Tags: gonostr.Tags{
			{protocol.TagSchema, protocol.SchemaCollaborationEntityV1},
			{protocol.TagD, d},
			{protocol.TagAddress, w.repository},
			{protocol.TagTopic, protocol.EntityPolicy.Topic()},
		},
	}
	if err := event.Sign(w.owner.key); err != nil {
		w.t.Fatal(err)
	}
	w.policyEvent = event
	w.policyEventID = event.ID.Hex()
}

// policyFetcher serves the owner-signed policy with no network. The loader still
// verifies owner authorship, coordinate, and signature on what it is handed.
type policyFetcher struct{ events []*gonostr.Event }

func (f *policyFetcher) Fetch(context.Context, []string, gonostr.Filter) ([]*gonostr.Event, error) {
	return append([]*gonostr.Event(nil), f.events...), nil
}

var _ coordination.PolicyEventFetcher = (*policyFetcher)(nil)

// policyRelay is the relay identity the policy loader is configured with. The
// loader refuses to resolve anything with no relay configured -- a policy that
// came from nowhere is a policy nobody can check -- so the walk names one and
// answers it from the signed event directly, which is exactly what a restore
// from a backup archive does.
const policyRelay = "wss://relay.invalid/daily-journey"

// productionAuthorizer is the production authorizer composition -- the verified
// policy loader plus the project, cycle, view, intake, notification, and
// identity resolvers over this index -- with ONE dependency injected: the clock.
//
// It mirrors localindex.NewIndexedPolicyAuthorizerWithFetcher exactly, and the
// only reason it is written out here rather than called is that the localindex
// constructor builds its permission resolver with teampolicy.ResolverOptions{},
// which takes the wall clock, while this walk needs the clock pinned to the
// compressed week for the LIVE questions it asks -- the dispatch-side
// `grant check` style assertions in day 1 and day 3, and the coordinator's
// AuthorizeMethod seam, all of which are about what a principal may do "now".
//
// Ingest no longer needs it. Since nostrig-sx5v the coordination authorizer
// asks teampolicy.AuthorityCheckIngestHistorical, which judges a signed event
// at its own instant and never consults the clock, so the fold of this dated
// corpus is the same under any wall clock -- which is exactly what
// independentReader now proves by running one.
//
// So the clock is supplied, and nothing else is. Authority still comes from the
// signed policy and the signed grants; a rebuild is unaffected either way,
// because rebuild replays the decision recorded at ingest rather than asking
// again.
func (w *week) productionAuthorizer(store indexstore.Store) indexer.Authorizer {
	return w.productionAuthorizerWithClock(store, func() time.Time { return w.now })
}

// productionAuthorizerWithClock is productionAuthorizer with the one injected
// dependency named explicitly, so a caller can build the same production wiring
// over a different clock and mean it.
func (w *week) productionAuthorizerWithClock(store indexstore.Store, clock func() time.Time) indexer.Authorizer {
	loader := coordination.NewPolicyLoader(coordination.PolicyLoaderOptions{
		Fetcher: &policyFetcher{events: []*gonostr.Event{w.policyEvent}},
		Relays:  []string{policyRelay},
	})
	authorizer := coordination.NewIndexerAuthorizer(loader)
	authorizer = authorizer.WithIdentityAuthorityResolver(
		coordination.IndexstoreIdentityAuthorityResolver{Store: store})
	if resolver, err := project.NewResolver(store); err == nil {
		authorizer = authorizer.WithProjectStateResolver(resolver)
	}
	resolver, err := teampolicy.NewEffectivePermissionResolver(store, teampolicy.ResolverOptions{
		Clock: clock,
	})
	if err != nil {
		w.t.Fatal(err)
	}
	authorizer = authorizer.WithCyclePermissionResolver(resolver)
	authorizer = authorizer.WithViewPermissionResolver(resolver)
	authorizer = authorizer.WithIntakePermissionResolver(resolver)
	authorizer = authorizer.WithNotificationPermissionResolver(resolver)
	authorizer = authorizer.WithWorkflowPermissionResolver(resolver)
	authorizer = authorizer.WithTemplatePermissionResolver(resolver)
	authorizer = authorizer.WithProjectPermissionResolver(resolver)
	authorizer = authorizer.WithDelegationResolver(resolver)
	if revisions, err := workflow.NewResolver(store); err == nil {
		authorizer = authorizer.WithWorkflowRevisionResolver(revisions)
	}
	// The composition above must stay the production one. If localindex grows or
	// loses a resolver, this walk has to move with it rather than quietly
	// certify a wiring nobody ships.
	for name, attached := range authorizer.AttachedResolvers() {
		if !attached {
			w.t.Fatalf("the walk's authorizer attaches no %s", name)
		}
	}
	return authorizer
}

// open builds the index, the production authorizer over it, the production
// permission resolver, and the coordinator handler whose AuthorizeMethod seam
// every per-principal scope question in this walk goes through.
func (w *week) open(path string) {
	w.t.Helper()
	store, err := indexsqlite.Open(w.ctx, path, indexsqlite.Options{})
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = store.Close() })
	index, err := indexer.New(store, w.productionAuthorizer(store), nil, indexer.Options{
		Materializer: materializer.Config{
			ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion,
		},
	})
	if err != nil {
		w.t.Fatal(err)
	}
	resolver, err := teampolicy.NewEffectivePermissionResolver(store, teampolicy.ResolverOptions{
		Clock: func() time.Time { return w.now },
	})
	if err != nil {
		w.t.Fatal(err)
	}
	w.store, w.index, w.resolver = store, index, resolver
	w.handler = &taskfabric.Handler{
		RepoAddrs: []string{w.repository}, Audit: discardAudit{},
		AuthorizationMode: taskfabric.AuthorizationModeSignedGrants,
		SignedPermissions: resolver,
		Apps:              taskfabric.IndexstoreAppRegistrationStateRepository{Store: store},
		Ledger:            journeyLedger{repository: w.repository},
	}
}

type discardAudit struct{}

func (discardAudit) Record(context.Context, taskfabric.AuthzAuditRecord) error { return nil }

// journeyLedger answers the one question method authorization asks of a ledger:
// which repository a task belongs to. The mutation seams are deliberately
// unimplemented: this walk plans and signs its own bundles through
// taskfabric.PlanTaskMutation, which is the same planner the coordinator uses,
// so a ledger mutation here would be a second, quieter write path.
type journeyLedger struct{ repository string }

func (l journeyLedger) GetTask(_ context.Context, id string) (*beadspb.Issue, error) {
	return &beadspb.Issue{Id: id, Repository: l.repository}, nil
}

func (l journeyLedger) MutateTask(context.Context, string, taskfabric.TaskMutation) (*taskfabric.TaskRecord, error) {
	return nil, fmt.Errorf("this walk signs its own mutation bundles")
}

func (l journeyLedger) GetQueue(context.Context, string, string) (*taskfabric.QueueRecord, error) {
	return nil, fmt.Errorf("this walk uses no queues")
}

func (l journeyLedger) MutateQueue(context.Context, string, string, taskfabric.QueueMutation) (*taskfabric.QueueRecord, error) {
	return nil, fmt.Errorf("this walk uses no queues")
}

// sign signs an event as one principal, through that principal's own signer, so
// the surface distinction is real at the point where it exists.
func (w *week) sign(event *gonostr.Event, by *principal) *gonostr.Event {
	w.t.Helper()
	if err := by.signer.SignEvent(w.ctx, event); err != nil {
		w.t.Fatalf("%s could not sign: %v", by.name, err)
	}
	if event.PubKey.Hex() != by.pub {
		w.t.Fatalf("%s signed as %s", by.name, event.PubKey.Hex())
	}
	return event
}

// ingest puts one signed event through the real indexer and requires it to be
// applied. The authorizer behind this call is the production one, so an applied
// status here is a real authorization decision.
func (w *week) ingest(event *gonostr.Event) indexer.IngestResult {
	w.t.Helper()
	result := w.offer(event)
	// A kind-30911 checkpoint is retained as evidence rather than folded: the
	// operations it summarises already produced the state, so "retained" is the
	// success status for one, exactly as "applied" is for an operation. Treating
	// only "applied" as success would have made every checkpoint look refused.
	accepted := result.Status == indexer.IngestApplied ||
		(int(event.Kind) == protocol.KindTaskCheckpoint && result.Status == indexer.IngestCheckpointRetained)
	if !accepted {
		w.t.Fatalf("ingest %s (kind %d) status=%q reason=%q",
			event.ID.Hex(), int(event.Kind), result.Status, result.Reason)
	}
	w.published = append(w.published, event)
	return result
}

// offer ingests without requiring success, for the assertions that are about a
// refusal.
func (w *week) offer(event *gonostr.Event) indexer.IngestResult {
	w.t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		w.t.Fatal(err)
	}
	result, err := w.index.Ingest(w.ctx, indexer.SourceEnvelope{Event: event, Raw: raw})
	if err != nil {
		w.t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
	}
	return result
}

// rebuild re-derives the repository from its own retained events.
func (w *week) rebuild() indexer.RebuildResult {
	w.t.Helper()
	result, err := w.index.RebuildRepository(w.ctx, w.repository, indexer.RebuildOptions{
		Mode: indexstore.RebuildFullHistory,
	})
	if err != nil {
		w.t.Fatalf("rebuild: %v", err)
	}
	if !result.Activated {
		w.t.Fatalf("rebuild did not activate: %#v", result)
	}
	return result
}

// fingerprint is the byte-identity of the repository's projections with
// generation-scoped metadata removed. Every "byte-identical" claim in this walk
// compares this artifact and nothing softer.
func (w *week) fingerprint() backup.ProjectionFingerprint {
	w.t.Helper()
	print, err := backup.Fingerprint(w.ctx, w.store, w.repository)
	if err != nil {
		w.t.Fatalf("fingerprint: %v", err)
	}
	if !print.Present {
		w.t.Fatal("the repository has no active projection to fingerprint")
	}
	return print
}

// independentReader replays the week's signed events into a brand new index and
// returns it. It is how "a second reader holding only the events reaches the
// same answers" is proved rather than asserted.
//
// The reader is a genuine LATE reader, not a subscriber that was there at the
// time: its clock is the real wall clock, months after the compressed week the
// corpus is dated to. That is the point. This walk used to have to pretend --
// stepping the resolver's clock to each event's created_at as it replayed --
// because ingest re-authorized every grant-resolved family against the wall
// clock and a 300-second skew window, so a fresh reader refused all of them and
// a repository's history could not be reproduced by anybody who was not already
// running. That was nostrig-sx5v, and it is fixed: ingest asks
// teampolicy.AuthorityCheckIngestHistorical, which judges a signed event at its
// own signed instant, while live dispatch keeps the skew bound unchanged.
//
// So the pretence is gone, and this function is now the regression test for it:
// if the ingest-historical distinction were reverted, this reader would refuse
// the week's triage decisions, non-owner cycles, shared views and notification
// deliveries, and the fingerprint comparison downstream would fail.
func (w *week) independentReader(name string, events []*gonostr.Event) (*indexsqlite.Store, *indexer.Indexer) {
	w.t.Helper()
	return w.independentReaderAt(name, events, func() time.Time { return time.Now().UTC() })
}

// independentReaderAt is independentReader with the reader's clock named, so a
// caller can prove that two readers whose clocks differ derive the same week.
func (w *week) independentReaderAt(name string, events []*gonostr.Event, clock func() time.Time) (*indexsqlite.Store, *indexer.Indexer) {
	w.t.Helper()
	store, err := indexsqlite.Open(w.ctx, filepath.Join(w.t.TempDir(), name+".db"), indexsqlite.Options{})
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = store.Close() })
	authorizer := w.productionAuthorizerWithClock(store, clock)
	index, err := indexer.New(store, authorizer, nil, indexer.Options{
		Materializer: materializer.Config{
			ProtocolVersion: protocolVersion, MaterializerVersion: materializerVersion,
		},
	})
	if err != nil {
		w.t.Fatal(err)
	}
	for _, event := range events {
		raw, err := json.Marshal(event)
		if err != nil {
			w.t.Fatal(err)
		}
		result, err := index.Ingest(w.ctx, indexer.SourceEnvelope{Event: event, Raw: raw})
		if err != nil {
			w.t.Fatalf("replay ingest %s: %v", event.ID.Hex(), err)
		}
		// A permuted replay may hold an event until its causal parent arrives or
		// quarantine it; only a rejection would be a failure, and the rebuild
		// afterwards is what releases the rest.
		switch result.Status {
		case indexer.IngestApplied, indexer.IngestQuarantined,
			indexer.IngestPendingParent, indexer.IngestCheckpointRetained,
			indexer.IngestDuplicate:
		default:
			w.t.Fatalf("replay ingest %s status=%q reason=%q", event.ID.Hex(), result.Status, result.Reason)
		}
	}
	if _, err := index.RebuildRepository(w.ctx, w.repository, indexer.RebuildOptions{
		Mode: indexstore.RebuildFullHistory,
	}); err != nil {
		w.t.Fatalf("independent reader rebuild: %v", err)
	}
	return store, index
}

// projection reads the whole active projection generation. Every assertion
// about state in this walk goes through it rather than through the payload the
// test just built.
func (w *week) projection(t *testing.T) indexstore.RepositoryProjectionSnapshot {
	t.Helper()
	var snapshot indexstore.RepositoryProjectionSnapshot
	if err := w.store.View(w.ctx, func(tx indexstore.ReadTx) error {
		generation, found, err := tx.ActiveGeneration(w.ctx, w.repository)
		if err != nil {
			return err
		}
		if !found {
			t.Fatal("the repository has no active projection generation")
		}
		snapshot, err = tx.RepositoryProjectionSnapshot(w.ctx, w.repository, generation)
		return err
	}); err != nil {
		t.Fatalf("read projection: %v", err)
	}
	return snapshot
}

// task decodes one projected task's materialized state. The checkpoint JSON is
// the authoritative record the index keeps, so reading it is reading what the
// materializer actually decided rather than a convenience column.
func (w *week) task(t *testing.T, id string) (protocol.TaskStateV3, bool) {
	t.Helper()
	for _, record := range w.projection(t).Tasks {
		if record.Key.TaskID != id {
			continue
		}
		var checkpoint protocol.TaskCheckpointV3
		if err := json.Unmarshal(record.CheckpointJSON, &checkpoint); err != nil {
			t.Fatalf("decode checkpoint for %s: %v", id, err)
		}
		return checkpoint.Task, true
	}
	return protocol.TaskStateV3{}, false
}

// recordRelayCoverage writes the per-relay coverage evidence a real scan would
// have left.
//
// The walk ingests events directly rather than scanning a relay, so until this
// runs the workspace has never PROVEN it saw everything -- and several reads
// refuse on exactly that ground. Writing the evidence a sync would have written
// is what turns this into a workspace that has synced, rather than one that
// merely happens to hold the right events.
func (w *week) recordRelayCoverage(t *testing.T) {
	t.Helper()
	observed := w.now
	if err := w.store.Write(w.ctx, func(tx indexstore.WriteTx) error {
		for _, stream := range []indexstore.RelayStream{
			indexstore.RelayStreamOperations, indexstore.RelayStreamEntities,
		} {
			key := indexstore.CursorKey{
				Repository: w.repository, Relay: policyRelay, Stream: stream,
				FilterDigest: indexstore.DigestBytes([]byte(stream)),
			}
			cursor := indexstore.RelayCursor{
				Key: key, BoundarySecond: observed.Unix(), ScanGeneration: "daily-journey",
				UpperBound: observed.Unix() + 1, LastSuccessAt: observed,
			}
			if err := tx.PutCursor(w.ctx, cursor); err != nil {
				return err
			}
			if err := tx.PutCoverage(w.ctx, indexstore.Coverage{
				Key: key, NetworkState: indexstore.CompletenessComplete,
				SemanticState:  indexstore.CompletenessComplete,
				ScanGeneration: "daily-journey", UpperBound: observed.Unix() + 1,
				Cursor: cursor, ObservedAt: observed,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record coverage: %v", err)
	}
}

// permutedEntityOrder reverses the collaboration-entity stream while leaving the
// operation and checkpoint stream in publication order.
//
// The permutation is deliberately scoped, and the scope is the protocol's own.
// Replaceable entities are a per-identity fold with terminal tombstones: they
// converge whatever order they arrive in, and reversing them genuinely tests
// that -- a grant arriving after the operations that need it, a workflow after
// the tasks pinned to it. Operations are a CAUSAL stream: a checkpoint names the
// exact replay basis it continues, so handing a reader a task's later operation
// first is not an arrival order any relay can produce and not one the format
// claims to survive.
//
// Exhaustive arrival-order independence for the operation stream is proven where
// it belongs, over 285 frozen orders in internal/materializer. What this walk
// adds is that the composed WEEK -- every family at once -- still converges.
func permutedEntityOrder(events []*gonostr.Event) []*gonostr.Event {
	entities := []int{}
	for index, event := range events {
		if int(event.Kind) == protocol.KindCollaborationEntity {
			entities = append(entities, index)
		}
	}
	out := append([]*gonostr.Event(nil), events...)
	for i, j := 0, len(entities)-1; i < j; i, j = i+1, j-1 {
		out[entities[i]], out[entities[j]] = out[entities[j]], out[entities[i]]
	}
	return out
}

// phase logs a heading so a passing run states what it proved rather than only
// that it passed.
func (w *week) phase(name string) {
	w.t.Helper()
	w.t.Logf("--- %s", name)
}

// moment advances the week's clock to an instant and returns it, so an event is
// signed at the same instant the authority behind it is asked about.
//
// They have to agree. Authorization is time-sensitive by design -- a grant
// expires, a consent challenge goes stale, a skew window closes -- and the
// families resolved through signed grants compare the event's own instant
// against the resolver's clock. Signing an event two hours after the clock says
// it is would be refused for skew, which is the protection working, and a
// confusing way to discover it.
func (w *week) moment(day int, offset time.Duration) time.Time {
	w.t.Helper()
	at := dayAt(day, offset)
	w.advanceTo(at)
	return at
}

// advanceTo moves the week's clock. Authorization is time-sensitive by design --
// a grant expires, a challenge goes stale, a skew window closes -- so the walk
// moves one clock rather than passing instants around and hoping they agree.
func (w *week) advanceTo(at time.Time) {
	w.t.Helper()
	if at.Before(w.now) {
		w.t.Fatalf("the week cannot run backwards: %s is before %s", at, w.now)
	}
	w.now = at
}
