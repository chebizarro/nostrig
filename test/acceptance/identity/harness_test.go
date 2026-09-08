// Package identity is the enterprise identity lifecycle acceptance journey
// (nostrig-gnpu).
//
// # What this adds that the unit tier does not
//
// cu2 items 2-4 proved the sub-journeys, and item 5 tied them together in
// internal/identitydaemon. That test is real about the daemon and deliberately
// synthetic about everything around it: the binding "materializes" because the
// test writes a pubkey into a map, and the coordinator "admits" the user's
// operation against a TeamPolicySnapshot the test hand-builds with
// indexstore.Canonical*Record.
//
// That is exactly the stubbed-context blindness the team acceptance walk warns
// about -- the same class that hid the member-scan and facts-digest defects. A
// hand-built snapshot cannot fail: it says what the test said.
//
// So this journey replaces every hand-built projection with the real one. Every
// claim below is asserted against state the REAL indexer derived, through the
// REAL reducers, from REAL signed events:
//
//   - the binding is a signed kind-30910 identity-binding entity, ingested, and
//     read back through the same indexstore projection the shipped resolver
//     reads;
//   - the guest grant is a signed security operation, ingested, and folded by
//     the real security reducer into a real RoleGrantRecord;
//   - the coordinator's admission is the real teampolicy resolver over the real
//     projected snapshot;
//   - the epoch recipient set is derived by teampolicy.RecipientsFromSnapshot
//     from that projection, never chosen by this test.
//
// # What is deliberately stubbed, and what it costs
//
//   - THE INDEXER'S AUTHORIZER admits every family this walk publishes. Who may
//     sign an identity binding or a grant is decided in internal/coordination
//     and proven there. Admitting every event keeps "who signed it" separate
//     from the question this journey is about, which is what the resulting
//     projected state then permits.
//
//   - THE RELAY HOP. The adapters are now the shipped ones: they live in
//     internal/identityadapter, which is where cmd/manifest's identity daemon
//     gets them, so the events this journey signs and the gift-wrapped
//     ContextVM envelope they travel in are built by production code. What this
//     harness supplies is the transport underneath -- journeyTransport in
//     adapters_test.go -- because a hermetic journey has no relay and no live
//     coordinator.
//
//     The cost is stated precisely: relay publication itself, the correlated
//     response waiter, and the ambiguity accounting around a timeout after
//     acceptance are not covered here. They are covered in internal/taskfabric
//     and in the live acceptance tier. Everything above that line -- evidence
//     loading, parents, epoch derivation, signing through the authority seam,
//     BuildMutationCommand, NIP-59 wrapping, and the acknowledgement contract --
//     is the shipped path.
//     TestTheAdapterBoundaryIsNoWiderThanDeclared pins that boundary so it
//     cannot grow quietly.
package identity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/identityadapter"
	"github.com/chebizarro/nostrig/internal/identitydaemon"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

const acceptancePolicyEventID = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"

// fixture is the one enterprise this journey is about: an owner who holds the
// repository and signs organization and team state, an identity authority whose
// key signs bindings through a NIP-46 seam, and one employee who arrives via
// SCIM and proves a pubkey via OIDC.
type fixture struct {
	t   *testing.T
	ctx context.Context

	ownerKey gonostr.SecretKey
	ownerPub string
	// authoritySigner is reached ONLY through the NIP-46 seam. The daemon holds
	// no key: it can request a signature and nothing else.
	authoritySigner *nip34.PrivateKeySigner
	authorityPub    string
	authority       *nip46Authority

	// userSigner is the employee's own key. The daemon never sees it; the user
	// proves possession by signing the binding challenge.
	userSigner *nip34.PrivateKeySigner
	userPub    string
	userKey    gonostr.SecretKey

	// retainedKey is a second member who stays, so exclusion is provably a
	// property of the removed member rather than a rotation that failed for all.
	retainedKey gonostr.SecretKey
	retainedPub string

	repository   string
	policy       string
	organization string
	team         string
	project      string
	salt         string
	// coordinator is the ContextVM recipient every prepared command is addressed
	// to. It has to be a real key, because the shipped adapter refuses a
	// recipient that is not one and the NIP-59 wrap encrypts to it.
	coordinator string
	// clock is the instant source the shipped adapters build events at.
	clock *journeyClock

	authorityDoc     protocol.IdentityAuthorityV1
	authorityEventID string
	at               time.Time
	store            indexstore.Store
	indexer          *indexer.Indexer
	resolver         *teampolicy.EffectivePermissionResolver
	handler          *taskfabric.Handler
	// now is the instant every authorization question is asked at, and the
	// instant the resolver's own clock reports. They are one field because a
	// resolver whose clock disagreed with the command instant refuses on skew,
	// which is a real protection and a confusing test failure.
	now            time.Time
	published      []*gonostr.Event
	journalPath    string
	journal        *identitydaemon.Store
	scimService    *identitydaemon.SCIMService
	runtime        *identitydaemon.Runtime
	bindings       *recordingBindingPublisher
	provisioner    *recordingSCIMProvisioner
	idp            *fakeIDP
	scimGroupHash  string
	scimBearer     string
	scimBearerPath string

	// epochs records what each rotation actually PUBLISHED, read off the
	// ContextVM request the shipped adapter prepared. The epoch key itself is
	// deliberately absent: the shipped distributor never returns it, and a
	// harness that held a copy would be asserting against its own bookkeeping
	// rather than against what a recipient can open.
	epochs []epochRecord
}

// epochRecord is one materialized epoch: the rotation that committed it and the
// sealed gift wraps that travelled with it.
type epochRecord struct {
	epoch      uint64
	rotationID string
	deliveries []*gonostr.Event
}

func (f *fixture) recordEpoch(rotation *gonostr.Event, deliveries []*gonostr.Event) {
	f.t.Helper()
	f.epochs = append(f.epochs, epochRecord{
		epoch: rotationEpoch(f.t, rotation), rotationID: rotation.ID.Hex(), deliveries: deliveries,
	})
}

// transportStalls reports whether the journey's relay is currently unreachable.
func (f *fixture) transportStalls() bool {
	return f.provisioner != nil && f.provisioner.stall
}

// lastEpoch is the most recent rotation this journey produced.
func (f *fixture) lastEpoch() epochRecord {
	f.t.Helper()
	if len(f.epochs) == 0 {
		f.t.Fatal("no epoch has been rotated")
	}
	return f.epochs[len(f.epochs)-1]
}

// receiver builds a real NIP-44 receiver over one key.
func (f *fixture) receiver(signer *nip34.PrivateKeySigner) *nip34.TeamKeyReceiver {
	f.t.Helper()
	receiver, err := nip34.NewTeamKeyReceiver(signer)
	if err != nil {
		f.t.Fatal(err)
	}
	return receiver
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, ctx: context.Background(), at: time.Unix(1_700_000_000, 0).UTC(), scimBearer: "acceptance-scim-secret"}
	f.now = f.at.Add(90 * time.Minute)
	// The adapters build events after the foundation is in place, so the clock
	// starts past it and advances monotonically.
	f.clock = &journeyClock{at: f.at.Add(20 * time.Second)}
	f.ownerKey[31], f.userKey[31], f.retainedKey[31] = 211, 212, 213
	f.ownerPub = f.ownerKey.Public().Hex()
	f.userPub = f.userKey.Public().Hex()
	f.retainedPub = f.retainedKey.Public().Hex()

	var err error
	if f.userSigner, err = nip34.NewPrivateKeySigner(f.userKey.Hex()); err != nil {
		t.Fatal(err)
	}
	authorityKey := gonostr.SecretKey{}
	authorityKey[31] = 214
	if f.authoritySigner, err = nip34.NewPrivateKeySigner(authorityKey.Hex()); err != nil {
		t.Fatal(err)
	}
	f.authorityPub = authorityKey.Public().Hex()
	f.authority = &nip46Authority{PrivateKeySigner: f.authoritySigner}
	coordinatorKey := gonostr.SecretKey{}
	coordinatorKey[31] = 215
	f.coordinator = coordinatorKey.Public().Hex()

	f.repository = "30617:" + f.ownerPub + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.ownerPub + ":" + policyD
	if f.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, f.ownerPub, f.repository, "acme"); err != nil {
		t.Fatal(err)
	}
	// A PRIVATE team, because epoch rotation on membership change is only
	// meaningful for one -- and claim 6 is about rotation materializing.
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.ownerPub, f.organization, "guests"); err != nil {
		t.Fatal(err)
	}
	// A project coordinate's SCOPE is the repository, never the team: the
	// coordinator parses it back out and compares it with the repository under
	// authorization, so a team-scoped coordinate resolves to no project at all
	// and a guest holding it would be denied for a confusing reason.
	if f.project, err = protocol.EntityCoordinate(protocol.EntityProject, f.ownerPub, f.repository, "welcome"); err != nil {
		t.Fatal(err)
	}
	f.salt = repeatHex(0x04)

	f.idp = newFakeIDP(t)
	if f.scimGroupHash, err = protocol.SCIMGroupExternalIDHash(f.salt, f.idp.server.URL, "guests"); err != nil {
		t.Fatal(err)
	}
	f.openIndex(filepath.Join(t.TempDir(), "index.db"))
	f.scimBearerPath = filepath.Join(t.TempDir(), "scim-bearer")
	if err := os.WriteFile(f.scimBearerPath, []byte(f.scimBearer), 0o600); err != nil {
		t.Fatal(err)
	}
	f.journalPath = filepath.Join(t.TempDir(), "identity-journal.sqlite")
	f.openJournal()
	return f
}

func (f *fixture) openIndex(path string) {
	f.t.Helper()
	store, err := indexsqlite.Open(f.ctx, path, indexsqlite.Options{})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = store.Close() })
	index, err := indexer.New(store, acceptanceAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "identity-acceptance"},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	resolver, err := teampolicy.NewEffectivePermissionResolver(store, teampolicy.ResolverOptions{
		Clock: func() time.Time { return f.now },
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.store, f.indexer, f.resolver = store, index, resolver
	// The REAL coordinator seam. Every authorization assertion that is about
	// what a principal may CALL goes through this, because this is the layer
	// that applies the method registry's role gate. teampolicy answers a
	// different question -- which grant, which roles, which scopes -- and a test
	// that asked it about method admission would be asserting at the wrong
	// layer and would read a scope decision as a capability decision.
	f.handler = &taskfabric.Handler{
		RepoAddrs: []string{f.repository}, Audit: discardAudit{},
		AuthorizationMode: taskfabric.AuthorizationModeSignedGrants,
		SignedPermissions: resolver,
		Apps:              taskfabric.IndexstoreAppRegistrationStateRepository{Store: store},
	}
}

type discardAudit struct{}

func (discardAudit) Record(context.Context, taskfabric.AuthzAuditRecord) error { return nil }

// authorize asks the real coordinator seam whether one principal may call one
// method right now, with the parameters that method actually needs.
func (f *fixture) authorize(principal, method string, params map[string]any) error {
	f.t.Helper()
	full := map[string]any{"repo_addr": f.repository}
	for key, value := range params {
		full[key] = value
	}
	_, err := f.handler.AuthorizeMethod(f.ctx, taskfabric.MethodAuthorizationRequest{
		Method: method, Signer: principal, Repository: f.repository,
		Params: full, CommandAt: f.now,
	})
	return err
}

// openJournal opens the daemon's durable journal. It is reopened rather than
// recreated across a restart, which is what makes the resume assertions mean
// something.
func (f *fixture) openJournal() {
	f.t.Helper()
	store, err := identitydaemon.OpenStore(f.journalPath)
	if err != nil {
		f.t.Fatal(err)
	}
	f.journal = store
}

func (f *fixture) closeJournal() {
	f.t.Helper()
	if err := f.journal.Close(); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) sign(event *gonostr.Event, key gonostr.SecretKey) *gonostr.Event {
	f.t.Helper()
	if err := event.Sign(key); err != nil {
		f.t.Fatal(err)
	}
	return event
}

// ingest puts one signed event through the real indexer and requires it applied.
func (f *fixture) ingest(event *gonostr.Event) indexer.IngestResult {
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

// activeGeneration is the index generation the daemon starts against, exactly
// as the shipped command reads it before wiring its publisher.
func (f *fixture) activeGeneration() string {
	f.t.Helper()
	var generation string
	if err := f.store.View(f.ctx, func(tx indexstore.ReadTx) error {
		value, ok, err := tx.ActiveGeneration(f.ctx, f.repository)
		if err != nil {
			return err
		}
		if !ok {
			f.t.Fatal("the projection has no active generation")
		}
		generation = value
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	return generation
}

// snapshot reads the projected team-policy snapshot the coordinator authorizes
// against. Every authorization assertion in this journey goes through it, so
// none of them can be answered by state this test authored.
func (f *fixture) snapshot() indexstore.TeamPolicySnapshot {
	f.t.Helper()
	var out indexstore.TeamPolicySnapshot
	if err := f.store.View(f.ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(f.ctx, f.repository)
		if err != nil {
			return err
		}
		if !ok {
			f.t.Fatal("the projection has no active generation")
		}
		out, err = tx.TeamPolicySnapshot(f.ctx, f.repository, generation, indexstore.PermissionEvidenceQuery{})
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return out
}

// publishFoundation signs and indexes the organization, the private team, and
// the identity authority the whole journey rests on.
func (f *fixture) publishFoundation() {
	f.t.Helper()
	organization, err := nip34.BuildOrganizationEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "acme", DisplayName: "Acme",
		AuthorityRepository: f.repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{f.repository}, Policy: f.policy, PolicyEventID: acceptancePolicyEventID,
	}, f.at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(organization, f.ownerKey))

	f.publishTeam(protocol.VisibilityPublic, nil, f.at.Add(time.Second))

	authority := protocol.IdentityAuthorityV1{
		Schema: protocol.SchemaIdentityAuthorityV1, Repository: f.repository,
		Policy: f.policy, PolicyEventID: acceptancePolicyEventID,
		AuthorityPubKey: f.authorityPub, Salt: f.salt, OIDCIssuers: []string{f.idp.server.URL},
		SCIM: &protocol.IdentitySCIMProvisioningV1{
			Issuer: f.idp.server.URL,
			Groups: []protocol.IdentitySCIMGroupMappingV1{{
				ExternalIDHash: f.scimGroupHash, Team: f.team,
				Roles:            []protocol.GrantRole{protocol.GrantRoleTeamGuest},
				RepositoryScopes: []string{f.repository}, ProjectScopes: []string{f.project},
			}},
		},
	}
	canonical, err := protocol.CanonicalIdentityAuthorityV1(authority)
	if err != nil {
		f.t.Fatal(err)
	}
	f.authorityDoc = canonical
	event, err := nip34.BuildIdentityAuthorityEntityEvent(canonical, f.at.Add(2*time.Second))
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	f.authorityEventID = event.ID.Hex()
}

// grantForPrincipal reads the projected grant the real reducer folded, or
// reports that there is none. Assertions call this rather than remembering what
// they published, so "the grant materialized" means the projection says so.
func (f *fixture) grantForPrincipal(principal string) (indexstore.RoleGrantRecord, bool) {
	f.t.Helper()
	for _, record := range f.snapshot().RoleGrants {
		if record.Key.Team == f.team && record.Key.Principal == principal {
			return record, true
		}
	}
	return indexstore.RoleGrantRecord{}, false
}

func repeatHex(b byte) string {
	const hexDigits = "0123456789abcdef"
	out := make([]byte, 64)
	for i := 0; i < 64; i += 2 {
		out[i] = hexDigits[b>>4]
		out[i+1] = hexDigits[b&0x0f]
	}
	return string(out)
}

// nip46Authority is the hermetic remote-signing seam. The daemon holds no
// authority key and can only request signatures through it, which is what makes
// "the authority signed this" a checkable fact rather than an arrangement.
//
// The embedded signer supplies the NIP-44 half, because a real identity
// authority bunker has to: the shipped rotation path refuses a signer that
// cannot encrypt rather than falling back to a local key. Only SignEvent is
// overridden, and only to count.
type nip46Authority struct {
	*nip34.PrivateKeySigner
	calls int
}

func (s *nip46Authority) SignEvent(ctx context.Context, event *gonostr.Event) error {
	s.calls++
	return s.PrivateKeySigner.SignEvent(ctx, event)
}

// startDaemon builds the REAL identity daemon over the journal, with this
// harness's adapters wired to the real indexer.
//
// It is called again after a restart, against the SAME journal path, which is
// what makes the resume assertions about durable state rather than about a
// process that never stopped.
func (f *fixture) startDaemon() {
	f.t.Helper()
	// The SHIPPED adapters, wired to this journey's authority seam, index, and
	// transport. The recording wrappers observe; they decide nothing.
	//
	// A restart rebuilds them from scratch, which also clears a stalled relay:
	// the point of the resume assertions is that the journaled bytes survive a
	// process that did not, not that the outage does.
	generation := f.activeGeneration()
	f.bindings = &recordingBindingPublisher{
		inner: identityadapter.NewBindingPublisher(f.adapterConfig(), f.store, generation),
	}
	f.provisioner = &recordingSCIMProvisioner{
		inner: identityadapter.NewSCIMProvisioner(f.adapterConfig(), f.store, f.repository,
			f.policy, acceptancePolicyEventID),
	}

	factory := func(context.Context, string) (identitydaemon.HTTPDoer, error) {
		return f.idp.server.Client(), nil
	}
	runtime, err := identitydaemon.NewRuntime(
		f.journal,
		identitydaemon.AuthoritySnapshot{Authority: f.authorityDoc, EventID: f.authorityEventID},
		map[string]identitydaemon.ResolvedClient{f.idp.server.URL: {
			Issuer: f.idp.server.URL, ClientID: "manifest-acceptance", ClientSecret: "owner-file-secret",
		}},
		"https://bridge.example", factory, f.bindings,
	)
	if err != nil {
		f.t.Fatal(err)
	}
	f.runtime = runtime

	// The bearer is loaded through the real owner-only secret path rather than
	// constructed, so this journey also exercises the file-mode rule that keeps
	// a provisioning credential off a world-readable disk.
	auth, err := identitydaemon.LoadSCIMAuth(f.scimBearerPath)
	if err != nil {
		f.t.Fatal(err)
	}
	service, err := identitydaemon.NewSCIMService(
		f.journal, f.authorityDoc, auth,
		identityadapter.BindingResolver{Store: f.store, Repository: f.repository}, f.provisioner,
	)
	if err != nil {
		f.t.Fatal(err)
	}
	f.scimService = service
	runtime.AttachSCIM(service)
}

// restartDaemon closes the journal and reopens it, then rebuilds the daemon
// over the same durable state. Nothing in memory survives.
func (f *fixture) restartDaemon() {
	f.t.Helper()
	f.closeJournal()
	f.openJournal()
	f.startDaemon()
}

// publishTeam signs and indexes the team entity at one visibility.
//
// A private team must point at an epoch that already exists, so the journey
// follows the production order: create the team public, grant its first member,
// commit a genesis rotation over that member set, then republish the team as
// private naming it. Doing it the other way round is impossible by construction,
// which is the point of the rule.
func (f *fixture) publishTeam(visibility protocol.OrganizationVisibility, epoch *protocol.TeamGroupKeyEpochRef, at time.Time) {
	f.t.Helper()
	payload := protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "guests", DisplayName: "Guests",
		AuthorityRepository: f.repository, Organization: f.organization, Parent: f.organization,
		Visibility: visibility, RepositoryScopes: []string{f.repository},
		Policy: f.policy, PolicyEventID: acceptancePolicyEventID,
	}
	if epoch != nil {
		payload.CurrentGroupKeyEpoch = epoch
	}
	event, err := nip34.BuildTeamEntityEvent(payload, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
}

// sealTeamAsPrivate commits the genesis epoch over the members the projection
// currently holds, then republishes the team as private pointing at it.
func (f *fixture) sealTeamAsPrivate() {
	f.t.Helper()
	snapshot := f.snapshot()
	set := teampolicy.RecipientsFromSnapshot(snapshot, f.team, 1, f.at.Add(24*time.Hour).Unix())
	if len(set.Recipients) == 0 {
		f.t.Fatal("the genesis epoch has no recipients; grant a member before sealing the team")
	}
	rotation, err := nip34.BuildSecurityOperationEvent(nip34.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: acceptancePolicyEventID, Team: f.team,
		Parents: securityParents(snapshot, f.team),
		Payload: protocol.TeamKeyRotationV1{
			Schema: protocol.SchemaTeamKeyRotationV1, Team: f.team, Epoch: 1,
			Reason: protocol.RotationMembershipChange, RecipientDigest: set.Digest, RecipientCount: set.Count,
		},
	}, f.at.Add(6*time.Second))
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(rotation, f.ownerKey))
	f.publishTeam(protocol.VisibilityPrivate,
		&protocol.TeamGroupKeyEpochRef{Epoch: 1, RotationEventID: rotation.ID.Hex()},
		f.at.Add(7*time.Second))
}
