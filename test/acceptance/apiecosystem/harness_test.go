// Package apiecosystem is the Phase 3 API-ecosystem acceptance walk.
//
// It exists to prove ONE criterion end to end:
//
//	"API applications cannot exceed their referenced grant scopes."
//
// and it proves it the only way that means anything: by building the whole
// chain from signed events and then trying to break it. An app registration is
// published as a real signed kind-30910 entity against a real signed origin
// allowlist. An installation is a real signed security/grant carrying a real
// app block, folded by the real security reducer into a real projection. The
// authority is the real taskfabric seam over the real teampolicy resolver. The
// transport is a real NIP-98 signature over a real HTTP request to the real
// GraphQL server. The caller is the published Go SDK.
//
// What is deliberately stubbed, and what that costs:
//
//   - The INDEXER's authorizer admits every family the walk publishes. Who may
//     publish an app registration is decided in internal/coordination and is
//     proven adversarially there (owner-only, admins refused). Admitting every
//     event here keeps "who signed it" separate from the question this walk is
//     about, which is what an installed app may then DO.
//   - The GraphQL server has no projection store, so a successfully authorized
//     read answers with an evidence refusal rather than rows. That is the
//     correct outcome to assert on: this walk is about authorization, and a
//     read that got as far as asking the index for data is a read authorization
//     admitted.
//   - The SDK's signer is a real secp256k1 signer over a real key. Nothing about
//     the transport is faked, because the NIP-98 verifier is real.
package apiecosystem

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	manifestnostr "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

const acceptancePolicyEventID = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"

// ingestAuthorizer admits every family this walk publishes. See the package
// comment for what that is and is not.
type ingestAuthorizer struct{}

func (ingestAuthorizer) decide() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		PolicyRevision: "api-ecosystem-acceptance",
	}, nil
}

func (a ingestAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a ingestAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a ingestAuthorizer) DecideOrganization(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a ingestAuthorizer) DecideTeam(context.Context, indexer.AuthorizedEvent, protocol.OrganizationTeamV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a ingestAuthorizer) DecideRoleGrant(context.Context, indexer.AuthorizedEvent, protocol.RoleGrantSnapshotV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a ingestAuthorizer) DecideSecurityOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.SecurityOperationPayload) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a ingestAuthorizer) DecideAppRegistration(context.Context, indexer.AuthorizedEvent, protocol.AppRegistrationV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a ingestAuthorizer) DecideConversationOrigins(context.Context, indexer.AuthorizedEvent, protocol.ConversationOriginsV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}
func (a ingestAuthorizer) DecideConversationMutation(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.ConversationMutationV1) (indexer.AuthorizationResult, error) {
	return a.decide()
}

// acceptanceLedger answers the one question comment authorization asks of a
// ledger: which repository a task belongs to. Nothing in this walk reads or
// writes task content.
type acceptanceLedger struct{ repository string }

func (l acceptanceLedger) GetTask(_ context.Context, id string) (*beadspb.Issue, error) {
	return &beadspb.Issue{Id: id, Repository: l.repository}, nil
}
func (l acceptanceLedger) MutateTask(context.Context, string, taskfabric.TaskMutation) (*taskfabric.TaskRecord, error) {
	return nil, fmt.Errorf("this walk publishes no task mutations")
}
func (l acceptanceLedger) GetQueue(context.Context, string, string) (*taskfabric.QueueRecord, error) {
	return nil, fmt.Errorf("this walk uses no queues")
}
func (l acceptanceLedger) MutateQueue(context.Context, string, string, taskfabric.QueueMutation) (*taskfabric.QueueRecord, error) {
	return nil, fmt.Errorf("this walk uses no queues")
}

// fixture is the one repository, one app, and one installation this walk is
// about.
type fixture struct {
	t   *testing.T
	ctx context.Context

	ownerKey   gonostr.SecretKey
	owner      string
	serviceKey gonostr.SecretKey
	service    string

	repository   string
	policy       string
	organization string
	team         string

	appCoordinate string
	appEventID    string
	originsEvent  string
	grantEventID  string

	at time.Time
	// now is the instant every authorization question is asked at, and the
	// instant the resolver's own clock reports. They are one field because a
	// resolver whose clock disagreed with the command instant refuses on skew,
	// which is a real protection and a confusing test failure.
	now time.Time

	store     indexstore.Store
	indexer   *indexer.Indexer
	resolver  *teampolicy.EffectivePermissionResolver
	handler   *taskfabric.Handler
	published []*gonostr.Event
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, ctx: context.Background(), at: time.Unix(1_700_000_000, 0).UTC()}
	f.now = f.at.Add(90 * time.Minute)
	f.ownerKey[31], f.serviceKey[31] = 211, 212
	f.owner = strings.ToLower(f.ownerKey.Public().Hex())
	f.service = strings.ToLower(f.serviceKey.Public().Hex())
	f.repository = "30617:" + f.owner + ":manifest"

	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, f.owner, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.owner, f.organization, "platform"); err != nil {
		t.Fatal(err)
	}
	f.openIndex(filepath.Join(t.TempDir(), "index.db"))
	return f
}

func (f *fixture) openIndex(path string) {
	f.t.Helper()
	store, err := indexsqlite.Open(f.ctx, path, indexsqlite.Options{})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = store.Close() })
	index, err := indexer.New(store, ingestAuthorizer{}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "phase3-api-acceptance"},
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
	f.handler = &taskfabric.Handler{
		RepoAddrs: []string{f.repository}, Audit: discardAudit{},
		AuthorizationMode: taskfabric.AuthorizationModeSignedGrants,
		SignedPermissions: resolver,
		Apps:              taskfabric.IndexstoreAppRegistrationStateRepository{Store: store},
		Ledger:            acceptanceLedger{repository: f.repository},
	}
}

type discardAudit struct{}

func (discardAudit) Record(context.Context, taskfabric.AuthzAuditRecord) error { return nil }

func (f *fixture) sign(event *gonostr.Event, key gonostr.SecretKey) *gonostr.Event {
	f.t.Helper()
	if err := event.Sign(key); err != nil {
		f.t.Fatal(err)
	}
	return event
}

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

// publishOrigins puts the signed HTTPS-origin allowlist an app registration is
// measured against into the index.
func (f *fixture) publishOrigins() {
	f.t.Helper()
	event, err := manifestnostr.BuildConversationOriginsEntityEvent(protocol.ConversationOriginsV1{
		Schema: protocol.SchemaConversationOriginsV1, Repository: f.repository,
		Policy: f.policy, PolicyEventID: acceptancePolicyEventID,
		Origins: []string{"https://apps.example.com"},
	}, f.at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	f.originsEvent = event.ID.Hex()
}

// registerApp publishes the owner-signed app registration.
func (f *fixture) registerApp(profiles ...protocol.AppScopeProfile) {
	f.t.Helper()
	coordinate, err := protocol.AppRegistrationCoordinate(f.owner, f.repository, "helpdesk")
	if err != nil {
		f.t.Fatal(err)
	}
	payload, err := protocol.CanonicalAppRegistrationV1(protocol.AppRegistrationV1{
		Schema: protocol.SchemaAppRegistrationV1, ID: "helpdesk", AppCoordinate: coordinate,
		Repository: f.repository, Policy: f.policy, PolicyEventID: acceptancePolicyEventID,
		OriginsEventID: f.originsEvent, Action: protocol.AppRegistrationRegister,
		Name: "Helpdesk Bridge", HomepageURL: "https://apps.example.com/helpdesk",
		RedirectURIPatterns: []string{"https://apps.example.com/oauth/callback"},
		ContactPubKey:       strings.Repeat("d", 64), ScopeProfiles: profiles,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	event, err := manifestnostr.BuildAppRegistrationEntityEvent(payload, f.at.Add(time.Minute))
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
	f.appCoordinate, f.appEventID = coordinate, event.ID.Hex()
}

// revokeApp publishes the app's signed tombstone.
func (f *fixture) revokeApp() {
	f.t.Helper()
	key, err := indexstore.AppRegistrationKeyForCoordinate(f.appCoordinate)
	if err != nil {
		f.t.Fatal(err)
	}
	var current indexstore.AppRegistrationRecord
	var found bool
	if err := f.store.View(f.ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(f.ctx, f.repository)
		if e != nil || !ok {
			return e
		}
		current, found, e = tx.AppRegistration(f.ctx, key, generation)
		return e
	}); err != nil || !found {
		f.t.Fatalf("app is not projected: found=%v err=%v", found, err)
	}
	payload := current.Clone().App
	payload.Action = protocol.AppRegistrationRevoke
	payload.PreviousEventID = current.EventID
	at := f.at.Add(2 * time.Hour).Unix()
	payload.RevokedAt = &at
	canonical, err := protocol.CanonicalAppRegistrationV1(payload)
	if err != nil {
		f.t.Fatal(err)
	}
	event, err := manifestnostr.BuildAppRegistrationEntityEvent(canonical, f.at.Add(2*time.Hour))
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
}

// publishTeam puts the organization and team the installation grant is scoped
// to into the index, so the resolver has a real chain to walk.
func (f *fixture) publishTeam() {
	f.t.Helper()
	organization, err := manifestnostr.BuildOrganizationEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
		AuthorityRepository: f.repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{f.repository}, Policy: f.policy, PolicyEventID: acceptancePolicyEventID,
	}, f.at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(organization, f.ownerKey))
	team, err := manifestnostr.BuildTeamEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "platform", DisplayName: "Platform",
		AuthorityRepository: f.repository, Organization: f.organization, Parent: f.organization,
		Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{f.repository},
		Policy: f.policy, PolicyEventID: acceptancePolicyEventID,
	}, f.at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(team, f.ownerKey))
}

// installApp publishes a real signed installation: a security/grant v3 carrying
// the app block, consented to by a real signed challenge the coordinator
// verifies before the grant is prepared.
func (f *fixture) installApp(at time.Time, profiles ...protocol.AppScopeProfile) string {
	f.t.Helper()
	challengePayload := protocol.AppInstallChallengeV1{
		Schema: protocol.SchemaAppInstallChallengeV1, Repository: f.repository, Team: f.team,
		AppCoordinate: f.appCoordinate, AppEventID: f.appEventID,
		ScopeProfiles: profiles, InstallerPubKey: f.owner, TargetPubKey: f.service,
		Nonce: strings.Repeat("7", 64), IssuedAt: at.Unix(), ExpiresAt: at.Unix() + 300,
	}
	challenge, err := manifestnostr.BuildAppInstallChallengeEvent(challengePayload, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.sign(challenge, f.ownerKey)

	installation := protocol.GrantAppInstallationV1{
		AppCoordinate: f.appCoordinate, AppEventID: f.appEventID,
		ScopeProfiles:    append([]protocol.AppScopeProfile(nil), profiles...),
		ChallengeEventID: challenge.ID.Hex(), InstallerPubKey: f.owner,
	}
	grant, err := manifestnostr.BuildSecurityOperationEvent(manifestnostr.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: acceptancePolicyEventID, Team: f.team,
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV3, Team: f.team, Principal: f.service,
			Roles:            []protocol.GrantRole{protocol.GrantRoleIntegrationBot},
			RepositoryScopes: []string{f.repository}, App: &installation,
		},
	}, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.sign(grant, f.ownerKey)

	// The coordinator runs two gates BEFORE the grant is prepared, and this walk
	// runs both. Skipping them would make this a hand-published grant that
	// happens to carry an app block, which proves nothing about installation.
	request := taskfabric.GrantMutationRequest{
		Repository: f.repository, Team: f.team, CommandID: grant.ID.Hex(),
		CommandSigner: f.owner, SecurityEvent: *grant, ChallengeEvent: challenge,
	}
	// Gate one: the consent challenge is fresh, correctly signed, and bound to
	// this exact installation in every field.
	verified, _, err := taskfabric.VerifyAppInstallConsent(request, at)
	if err != nil {
		f.t.Fatalf("the coordinator refused a well-formed consent challenge: %v", err)
	}
	// Gate two: the installing principal holds every method the referenced
	// profiles admit. The owner is the repository's implicit root authority, so
	// this is the owner-installs case; the narrowed-admin case is proven
	// adversarially in internal/taskfabric.
	authority := taskfabric.GrantingAuthority{
		Principal: f.owner, Repository: f.repository, RepositoryOwner: true,
	}
	if _, err := taskfabric.AdmitScopeProfiles(verified.ScopeProfiles, authority); err != nil {
		f.t.Fatalf("the owner could not install the profiles it holds: %v", err)
	}
	preparer := &taskfabric.TeamPolicyMutationPreparer{
		State: taskfabric.IndexstoreTeamPolicyStateRepository{Store: f.store},
	}
	if _, err := preparer.PrepareAppInstall(f.ctx, request); err != nil {
		f.t.Fatalf("the coordinator refused a well-formed installation: %v", err)
	}
	f.ingest(grant)
	f.grantEventID = grant.ID.Hex()
	return grant.ID.Hex()
}

// revokeInstallation publishes the ordinary signed grant revocation. There is
// no app-specific uninstall surface, and this walk uses the same path an
// operator would.
func (f *fixture) revokeInstallation(grantID string, at time.Time) {
	f.t.Helper()
	revoke, err := manifestnostr.BuildSecurityOperationEvent(manifestnostr.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: acceptancePolicyEventID, Team: f.team,
		Parents: []string{grantID},
		Payload: protocol.SecurityRevokeOperationV1{
			Schema: protocol.SchemaSecurityRevokeV1, Team: f.team,
			GrantID: grantID, Reason: "rotating the installation",
		},
	}, at)
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(revoke, f.ownerKey))
}

// authorize asks the real coordinator seam whether the installed service may
// call one method right now.
func (f *fixture) authorize(method string) error {
	f.t.Helper()
	_, err := f.handler.AuthorizeMethod(f.ctx, taskfabric.MethodAuthorizationRequest{
		Method: method, Signer: f.service, Repository: f.repository,
		Params:    map[string]any{"repo_addr": f.repository, "task_id": "task-1"},
		CommandAt: f.now,
	})
	return err
}

// rebuildFullHistory names the rebuild mode this walk uses, so the criterion
// file reads as prose rather than as an options literal.
func rebuildFullHistory() indexer.RebuildOptions {
	return indexer.RebuildOptions{Mode: indexstore.RebuildFullHistory}
}
