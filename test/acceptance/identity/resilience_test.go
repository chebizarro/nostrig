package identity

import (
	"bytes"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/identitydaemon"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/taskfabric"
)

// A restart mid-provision resumes the EXACT signed bytes.
//
// The property is byte identity, not equivalence. A daemon that rebuilt an
// equivalent operation after a crash would be signing a second authorization
// for work that may already have landed, and the coordinator would have no way
// to tell the retry from a fresh request. So the journal stores the artifact and
// the resume republishes it unchanged.
func TestRestartMidProvisionResumesByteIdentically(t *testing.T) {
	f := newFixture(t)
	f.publishFoundation()
	f.grantRetainedMember()
	f.sealTeamAsPrivate()
	f.startDaemon()

	userID := f.provisionUser("resume@example.com", "employee-42")
	f.provisionGroup(userID)
	f.bindUser(t, userID)

	// The relay is unreachable, so the prepared artifact is journaled and the
	// publication fails. This is the crash window the resume exists for.
	f.provisioner.stall = true
	if err := f.scimService.Reconcile(f.ctx); err == nil {
		t.Fatal("a failed publication was reported as success")
	}
	if len(f.provisioner.published) != 1 {
		t.Fatalf("the stalled attempt published %d artifacts", len(f.provisioner.published))
	}
	stalled := f.provisioner.published[0]
	if _, found := f.grantForPrincipal(f.userPub); found {
		t.Fatal("a grant materialized despite the failed publication")
	}
	// The SCIM resource must not claim provisioned on the strength of an attempt.
	f.requireSCIMState("mid-provision", userID, "bound", "pending")

	// Everything in memory is discarded; only the journal on disk survives.
	f.restartDaemon()

	if err := f.scimService.Reconcile(f.ctx); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if len(f.provisioner.published) == 0 {
		t.Fatal("the restarted daemon published nothing; the journal did not resume")
	}
	resumed := f.provisioner.published[0]
	if !bytes.Equal(resumed.InnerEventJSON, stalled.InnerEventJSON) {
		t.Fatal("the restart re-signed the operation instead of resuming the journaled bytes")
	}
	if !bytes.Equal(resumed.GiftWrapEventJSON, stalled.GiftWrapEventJSON) {
		t.Fatal("the restart rebuilt the transport envelope instead of resuming it")
	}
	if resumed.CorrelationID != stalled.CorrelationID || resumed.RequestEventID != stalled.RequestEventID {
		t.Fatalf("the restart changed the operation identity: %s/%s -> %s/%s",
			stalled.RequestEventID, stalled.CorrelationID, resumed.RequestEventID, resumed.CorrelationID)
	}
	// And having resumed, it settles: the grant the original attempt prepared is
	// the grant that materializes.
	//
	// The identity compared is the SIGNED GRANT's, read back out of the journaled
	// ContextVM request rather than off the artifact's transport IDs. Those name
	// the gift wrap and the request that carried the operation, which are a
	// different thing from the operation itself -- and it is the operation the
	// coordinator folds into a grant.
	f.reconcileUntilSettled(t, "resume")
	grant, found := f.grantForPrincipal(f.userPub)
	if !found {
		t.Fatal("the resumed operation never materialized")
	}
	journaled, err := paramEvent(artifactParams(t, stalled), "security_event")
	if err != nil {
		t.Fatalf("the journaled artifact carries no signed security operation: %v", err)
	}
	if grant.GrantID != journaled.ID.Hex() {
		t.Fatalf("the materialized grant %s is not the journaled operation %s",
			grant.GrantID, journaled.ID.Hex())
	}
	f.requireSCIMState("after resume", userID, "bound", "provisioned")
}

// An OIDC token replayed for a DIFFERENT pubkey is refused.
//
// This is the attack the dual proof exists to stop: an attacker who obtains a
// victim's ID token must not be able to bind it to a key they hold. The token is
// genuine and the signature over it verifies; what fails is that it was issued
// under a nonce belonging to another challenge.
func TestReplayedTokenForADifferentPubkeyIsRefused(t *testing.T) {
	f := newFixture(t)
	f.publishFoundation()
	f.grantRetainedMember()
	f.sealTeamAsPrivate()
	f.startDaemon()

	userID := f.provisionUser("victim@example.com", "employee-42")
	f.provisionGroup(userID)

	// The victim completes a genuine flow.
	challenge := f.signChallenge(userID, "victim-proof")
	begin, err := f.runtime.Begin(f.ctx, challenge)
	if err != nil {
		t.Fatal(err)
	}
	state, code := f.idp.login(t, begin.AuthorizationURL)
	if _, err = f.runtime.Callback(f.ctx, state, code); err != nil {
		t.Fatal(err)
	}
	victimToken := f.idp.token()
	if victimToken == "" {
		t.Fatal("the IdP issued no token to replay")
	}

	// The attacker starts their own flow for their own key, then presents the
	// victim's token to it. The nonce the daemon expects belongs to the
	// attacker's flow, and the stolen token does not carry it.
	metadata := identitydaemon.ProviderMetadata{
		Issuer: f.idp.server.URL, AuthorizationEndpoint: f.idp.server.URL + "/authorize",
		TokenEndpoint: f.idp.server.URL + "/token", JWKSURI: f.idp.server.URL + "/jwks",
	}
	verifier := identitydaemon.OIDCClient{
		Issuer: f.idp.server.URL, ClientID: "manifest-acceptance", HTTP: f.idp.server.Client(),
	}
	if _, err = verifier.VerifyIDToken(f.ctx, metadata, victimToken, "a-different-flows-nonce"); err == nil {
		t.Fatal("an ID token was accepted under a nonce it was not issued for")
	}

	// The binding that exists still names the victim's key, and no second
	// binding appeared for anybody else.
	record, found := f.identityBindingRecord(userID)
	if !found || record.Binding.PubKey != f.userPub {
		t.Fatalf("the projected binding is not the victim's proven key: found=%t %#v", found, record.Binding)
	}

	// A challenge signed by a DIFFERENT key for the same subject is refused at
	// the daemon boundary too: the signer must be the key being bound.
	forged := f.forgeChallengeSignedByAnotherKey(userID)
	if _, err = f.runtime.Begin(f.ctx, forged); err == nil {
		t.Fatal("a binding challenge signed by a key other than the one being bound was accepted")
	}
}

// A guest-mapped SCIM group produces GUEST-SCOPED visibility.
//
// The registry-level matrix that cu2 item 4 fixed is asserted in
// internal/taskfabric.TestGuestRoleIsClosedToExplicitTaskProjectReadsAndComments.
// This cross-checks it behaviourally: with a real guest grant materialized from
// the SCIM group mapping, the coordinator refuses each surface in that matrix.
//
// The two are held together rather than restated: the surface list is derived
// from the shipped method registry, so a method that gained guest admission
// would fail here as well as there.
func TestGuestMappedGroupProducesGuestScopedVisibility(t *testing.T) {
	f := newFixture(t)
	f.publishFoundation()
	f.grantRetainedMember()
	f.sealTeamAsPrivate()
	f.startDaemon()

	userID := f.provisionUser("guest@example.com", "employee-42")
	f.provisionGroup(userID)
	f.bindUser(t, userID)
	f.reconcileUntilSettled(t, "guest provisioning")

	grant, found := f.grantForPrincipal(f.userPub)
	if !found || len(grant.Roles) != 1 || grant.Roles[0] != protocol.GrantRoleTeamGuest {
		t.Fatalf("the SCIM group mapping did not produce a guest grant: found=%t %#v", found, grant)
	}

	// The nine-leak matrix, read off the shipped registry rather than retyped:
	// every surface a guest is NOT admitted to must be refused for this guest,
	// by the REAL coordinator seam. Restating the list here would let the two
	// drift, which is the defect class cu2 item 4 closed.
	//
	// The registry's role vocabulary and the signed grant's are deliberately
	// different -- taskfabric.RoleGuest is "guest", protocol.GrantRoleTeamGuest
	// is "team-guest" -- and the registry maps between them, so this reads the
	// exported constants rather than string literals.
	admits := map[string]bool{}
	for _, descriptor := range taskfabric.MethodDescriptors() {
		for _, role := range descriptor.AllowedRoles {
			if role == taskfabric.RoleGuest {
				admits[descriptor.Name] = true
			}
		}
	}
	if len(admits) == 0 {
		t.Fatal("no method admits a guest; this cross-check would pass vacuously")
	}
	// The closed guest surface, as the registry states it. If the registry ever
	// widened, this and the unit-level matrix would disagree and both fail.
	for _, method := range []string{"task/get", "task/list", "task/search", "task/comment-add", "project/get", "project/list"} {
		if !admits[method] {
			t.Errorf("the guest surface lost %s; the matrix and this cross-check disagree", method)
		}
	}

	// Every closed surface is refused behaviourally, for a real guest, against
	// real projected state.
	checked := 0
	for _, descriptor := range taskfabric.MethodDescriptors() {
		if admits[descriptor.Name] {
			continue
		}
		if err := f.authorize(f.userPub, descriptor.Name, guestProbeParams(descriptor.Name, f)); err == nil {
			t.Errorf("guest reached %s, which the registry does not admit", descriptor.Name)
		}
		checked++
	}
	if checked < 20 {
		t.Fatalf("only %d closed methods were exercised; the cross-check is too thin to mean anything", checked)
	}

	// The positive half: the guest reaches the surface it IS admitted to.
	if err := f.authorize(f.userPub, "project/get", map[string]any{"project": f.project}); err != nil {
		t.Fatalf("the guest cannot reach its own granted project: %v", err)
	}
	// And the scope ceiling holds: another project is refused under the same
	// signature.
	if err := f.authorize(f.userPub, "project/get", map[string]any{"project": f.project + "-other"}); err == nil {
		t.Fatal("guest visibility escaped its explicit project scope")
	}

	// Enumeration. project/list IS admitted to guests, and that is deliberate:
	// containment for a listing is VISIBILITY NARROWING rather than refusal, so
	// a guest gets an answer filtered to its grant instead of an error.
	//
	// The narrowing is asserted rather than assumed: the authorization the
	// coordinator returns must carry the project scopes that drive it, because a
	// listing authorized with an EMPTY scope set would be an unfiltered
	// enumeration of the repository.
	decision, err := f.handler.AuthorizeMethod(f.ctx, taskfabric.MethodAuthorizationRequest{
		Method: "project/list", Signer: f.userPub, Repository: f.repository,
		Params: map[string]any{"repo_addr": f.repository}, CommandAt: f.now,
	})
	if err != nil {
		t.Fatalf("the guest was refused the listing it is admitted to: %v", err)
	}
	if string(decision.Role) != string(taskfabric.RoleGuest) {
		t.Fatalf("the listing was authorized as %q, not as a guest", decision.Role)
	}
	if len(decision.ProjectScopes) != 1 || decision.ProjectScopes[0] != f.project {
		t.Fatalf("a guest listing was authorized with project scopes %v; an empty or wider set "+
			"is an unfiltered enumeration of the repository", decision.ProjectScopes)
	}
	// A repository-wide question is refused outright, which is the other half of
	// the same rule: narrowing can filter a listing, but it cannot answer a
	// question that is about the repository as a whole.
	if _, err := f.handler.AuthorizeMethod(f.ctx, taskfabric.MethodAuthorizationRequest{
		Method: "project/list", Signer: f.userPub, Repository: f.repository,
		Params: map[string]any{"repo_addr": f.repository}, CommandAt: f.now,
		RequireRepositoryWide: true,
	}); err == nil {
		t.Fatal("a guest answered a repository-wide question from a project-scoped grant")
	}
}

// guestProbeParams supplies the parameters a probed method needs to reach its
// authorization decision rather than failing earlier on a missing argument.
//
// A refusal for the wrong reason would make this cross-check pass without
// proving anything, so the probe hands each family a plausible target.
func guestProbeParams(method string, f *fixture) map[string]any {
	params := map[string]any{}
	switch {
	case strings.HasPrefix(method, "task/"), strings.HasPrefix(method, "queue/"):
		params["task_id"] = "task-1"
	case strings.HasPrefix(method, "project/"), strings.HasPrefix(method, "roadmap/"), strings.HasPrefix(method, "initiative/"):
		params["project"] = f.project
	case strings.HasPrefix(method, "cycle/"):
		params["cycle"] = "cycle-1"
	case strings.HasPrefix(method, "view/"):
		params["view"] = "view-1"
	case strings.HasPrefix(method, "intake/"):
		params["intake"] = "intake-1"
	case strings.HasPrefix(method, "dashboard/"):
		params["dashboard"] = "dashboard-1"
	}
	params["team"] = f.team
	return params
}

// bindUser walks the OIDC dual proof for one provisioned user.
func (f *fixture) bindUser(t *testing.T, userID string) {
	t.Helper()
	challenge := f.signChallenge(userID, "proof")
	begin, err := f.runtime.Begin(f.ctx, challenge)
	if err != nil {
		t.Fatal(err)
	}
	state, code := f.idp.login(t, begin.AuthorizationURL)
	if _, err = f.runtime.Callback(f.ctx, state, code); err != nil {
		t.Fatal(err)
	}
	if _, found := f.identityBindingRecord(userID); !found {
		t.Fatal("the binding did not materialize")
	}
}

// forgeChallengeSignedByAnotherKey builds a challenge naming the victim's
// subject but signed by the retained member's key.
func (f *fixture) forgeChallengeSignedByAnotherKey(subjectHash string) *gonostr.Event {
	f.t.Helper()
	other, err := nip34.NewPrivateKeySigner(f.retainedKey.Hex())
	if err != nil {
		f.t.Fatal(err)
	}
	event, err := identitydaemon.SignChallenge(f.ctx, other, identitydaemon.BindingChallenge{
		RequestID: "forged-request", Repository: f.repository, Issuer: f.idp.server.URL,
		SubjectHash: subjectHash, PubKey: f.userPub, Nonce: "forged",
	}, time.Now())
	if err != nil {
		f.t.Fatal(err)
	}
	return event
}
