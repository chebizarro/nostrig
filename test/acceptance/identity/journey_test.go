package identity

import (
	"net/http"

	gonostr "fiatjaf.com/nostr"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/identitydaemon"
	"github.com/chebizarro/nostrig/internal/indexstore"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// TestEnterpriseIdentityLifecycleJourney is the single full-stack tie-together.
//
// Eight claims, in the order they happen to a real employee, each asserted
// against PROJECTED state derived by the real indexer from real signed events.
// The numbering matches nostrig-gnpu.
func TestEnterpriseIdentityLifecycleJourney(t *testing.T) {
	f := newFixture(t)
	f.publishFoundation()
	// A second member who is already in the team, so a later exclusion is
	// provably about the removed member rather than a rotation that broke.
	f.grantRetainedMember()
	// The team becomes private only once it has a member and a genesis epoch to
	// point at, which is the order the protocol enforces.
	f.sealTeamAsPrivate()
	f.startDaemon()

	// ---------------------------------------------------------------- claim 1
	// SCIM provision creates a PENDING INTENT and no grants.
	//
	// The strong half is the second one: an IdP that has provisioned a user has
	// stated an intention, not an authorization. Until a pubkey is proven there
	// is nobody to grant anything to, and inventing one would be the entire
	// vulnerability this design exists to avoid.
	userID := f.provisionUser("employee@example.com", "employee-42")
	f.provisionGroup(userID)

	if len(f.provisioner.changes) != 0 {
		t.Fatalf("claim 1: SCIM provisioning prepared %d grant changes before any pubkey was proven",
			len(f.provisioner.changes))
	}
	if _, found := f.grantForPrincipal(f.userPub); found {
		t.Fatal("claim 1: a grant exists in the projection before the pubkey was proven")
	}
	// Reconciling now must still produce nothing: the intent is real, the
	// authority to act on it is not.
	if err := f.scimService.Reconcile(f.ctx); err != nil {
		t.Fatalf("claim 1: reconcile: %v", err)
	}
	if len(f.provisioner.changes) != 0 {
		t.Fatalf("claim 1: reconcile invented a grant with no proven pubkey: %#v", f.provisioner.changes)
	}
	f.requireSCIMState("claim 1", userID, "pending", "pending")

	// ---------------------------------------------------------------- claim 2
	// OIDC login plus pubkey challenge, verified as a DUAL PROOF.
	//
	// Two independent facts have to hold at once: the IdP asserts the subject,
	// and the holder of the pubkey signs a challenge naming that same subject
	// hash. Either alone is insufficient, and the daemon compares them.
	challenge := f.signChallenge(userID, "pubkey-proof")
	begin, err := f.runtime.Begin(f.ctx, challenge)
	if err != nil {
		t.Fatalf("claim 2: begin: %v", err)
	}
	state, code := f.idp.login(t, begin.AuthorizationURL)
	binding, err := f.runtime.Callback(f.ctx, state, code)
	if err != nil {
		t.Fatalf("claim 2: callback: %v", err)
	}
	if binding.PubKey != f.userPub {
		t.Fatalf("claim 2: binding names %s, the proven pubkey is %s", binding.PubKey, f.userPub)
	}
	if binding.SubjectHash != userID {
		t.Fatalf("claim 2: binding subject %s is not the SCIM subject %s", binding.SubjectHash, userID)
	}

	// ---------------------------------------------------------------- claim 3
	// The binding materializes as a SIGNED identity/bind operation.
	//
	// Asserted from the projection, not from the publisher: the record the
	// coordinator would read has to carry the bind action and the proven key,
	// and it has to have been signed by the authority through the NIP-46 seam.
	if f.authority.calls == 0 {
		t.Fatal("claim 3: nothing was signed through the NIP-46 authority seam")
	}
	record, found := f.identityBindingRecord(userID)
	if !found {
		t.Fatal("claim 3: the identity binding did not materialize in the projection")
	}
	if record.Binding.Action != protocol.IdentityBindingBind {
		t.Fatalf("claim 3: projected binding action = %q", record.Binding.Action)
	}
	if record.Binding.PubKey != f.userPub {
		t.Fatalf("claim 3: projected binding pubkey = %s", record.Binding.PubKey)
	}
	if record.Author != f.authorityPub {
		t.Fatalf("claim 3: the binding was signed by %s, not the identity authority %s",
			record.Author, f.authorityPub)
	}
	if record.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("claim 3: projected binding evidence is %q", record.Completeness)
	}
	// Claim 8, at the step that distinguishes identification from authorization:
	// the pubkey is proven and the binding is real, and the user still holds
	// NOTHING. A resource that reported provisioned here would be reporting a
	// binding as if it were a grant.
	f.requireSCIMState("claim 3", userID, "bound", "pending")
	if _, found := f.grantForPrincipal(f.userPub); found {
		t.Fatal("claim 3: a grant exists on the strength of a binding alone")
	}

	// ---------------------------------------------------------------- claim 4
	// Grants materialize automatically to the PROVEN pubkey.
	//
	// Automatically: nothing below re-states the pubkey. The daemon resolves it
	// from the binding projection, and the assertion is that the grant the real
	// security reducer folded names exactly that key with exactly the scope the
	// signed group mapping specified.
	f.reconcileUntilSettled(t, "claim 4")

	grant, found := f.grantForPrincipal(f.userPub)
	if !found {
		t.Fatal("claim 4: no grant materialized for the proven pubkey")
	}
	if grant.State != protocol.RoleGrantActive {
		t.Fatalf("claim 4: grant state = %q", grant.State)
	}
	if len(grant.Roles) != 1 || grant.Roles[0] != protocol.GrantRoleTeamGuest {
		t.Fatalf("claim 4: grant roles = %v, the signed group mapping says guest", grant.Roles)
	}
	if len(grant.ProjectScopes) != 1 || grant.ProjectScopes[0] != f.project {
		t.Fatalf("claim 4: grant project scopes = %v, want the mapped project alone", grant.ProjectScopes)
	}
	// The grant must not have been issued to anybody else, which is the failure
	// a hinted key would produce.
	for _, candidate := range f.snapshot().RoleGrants {
		if candidate.Key.Team == f.team && candidate.Key.Principal != f.userPub &&
			candidate.Key.Principal != f.retainedPub {
			t.Fatalf("claim 4: a grant materialized for an unproven principal %s", candidate.Key.Principal)
		}
	}
	f.requireSCIMState("claim 4", userID, "bound", "provisioned")

	// ---------------------------------------------------------------- claim 5
	// The user signs an operation the coordinator ADMITS under those grants.
	//
	// The resolver is the production one, and the snapshot is the projection --
	// so this is the coordinator's real answer about real state, not a decision
	// about a struct this test filled in.
	command, err := nip34.BuildContextVMCommand("project/get", repeatHex(0xee),
		map[string]string{"repo_addr": f.repository, "project": f.project}, f.at.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.userSigner.SignEvent(f.ctx, command); err != nil {
		t.Fatal(err)
	}
	// The resolver runs on the fixture's clock, so the live-dispatch skew window
	// is evaluated against the same instant the signed events carry. Using the
	// wall clock here would make the assertion pass or fail by calendar.
	resolver, err := teampolicy.NewEffectivePermissionResolver(f.store, teampolicy.ResolverOptions{
		Clock: func() time.Time { return f.at.Add(time.Hour) },
	})
	if err != nil {
		t.Fatal(err)
	}
	admitted := resolver.ResolveSnapshot(f.snapshot(), teampolicy.PermissionRequest{
		Repository: f.repository, Signer: command.PubKey.Hex(), CommandAt: int64(command.CreatedAt),
		Check: teampolicy.AuthorityCheckDispatchLive, Method: "project/get", Project: f.project,
	})
	if admitted.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("claim 5: the coordinator refused the proven user's signed scoped operation: %#v", admitted)
	}
	// And the ceiling holds: the same signature outside the granted project is
	// refused. An admission that admitted everything would prove nothing.
	outside := resolver.ResolveSnapshot(f.snapshot(), teampolicy.PermissionRequest{
		Repository: f.repository, Signer: command.PubKey.Hex(), CommandAt: int64(command.CreatedAt),
		Check: teampolicy.AuthorityCheckDispatchLive, Method: "project/get", Project: f.project + "-ungranted",
	})
	if outside.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("claim 5: guest visibility escaped its explicit project scope: %#v", outside)
	}

	epochBeforeRemoval := currentEpoch(f.snapshot(), f.team)

	// ---------------------------------------------------------------- claim 6
	// SCIM deactivate materializes a REVOCATION and an EPOCH ROTATION.
	deactivated := f.deactivateUser(userID)
	if deactivated.code != http.StatusAccepted && deactivated.code != http.StatusOK {
		t.Fatalf("claim 6: SCIM deactivate = %d %s", deactivated.code, deactivated.body)
	}
	f.reconcileUntilSettled(t, "claim 6")

	revoked, found := f.grantForPrincipal(f.userPub)
	if found && revoked.State == protocol.RoleGrantActive {
		t.Fatalf("claim 6: the grant is still active after deprovision: %#v", revoked)
	}
	epochAfterRemoval := currentEpoch(f.snapshot(), f.team)
	if epochAfterRemoval <= epochBeforeRemoval {
		t.Fatalf("claim 6: epoch did not rotate on removal: %d -> %d", epochBeforeRemoval, epochAfterRemoval)
	}
	// The coordinator now refuses what it admitted a moment ago, under the same
	// signature. Revocation that did not change the answer would be decoration.
	after := resolver.ResolveSnapshot(f.snapshot(), teampolicy.PermissionRequest{
		Repository: f.repository, Signer: command.PubKey.Hex(), CommandAt: int64(command.CreatedAt),
		Check: teampolicy.AuthorityCheckDispatchLive, Method: "project/get", Project: f.project,
	})
	if after.Resolution == indexstore.AuthorizationAllowed {
		t.Fatalf("claim 6: the revoked user is still admitted: %#v", after)
	}

	// ---------------------------------------------------------------- claim 7
	// The jfn assertion, reused: a removed member cannot open the next epoch.
	//
	// The recipient set was DERIVED from the projection by
	// teampolicy.RecipientsFromSnapshot, so the exclusion is a property of
	// signed state. The attempt is made, and it fails.
	latest := f.lastEpoch()
	if latest.epoch != epochAfterRemoval {
		t.Fatalf("claim 7: sealed epoch %d is not the projected epoch %d", latest.epoch, epochAfterRemoval)
	}
	if len(latest.deliveries) == 0 {
		t.Fatal("claim 7: the rotation published no sealed delivery; the exclusion below would be vacuous")
	}
	for _, delivery := range latest.deliveries {
		if giftWrapRecipient(delivery) == f.userPub {
			t.Fatal("claim 7: the removed member is still addressed by the next epoch")
		}
	}
	removed := f.receiver(f.userSigner)
	for _, delivery := range latest.deliveries {
		if _, err := removed.Receive(f.ctx, delivery, f.at.Add(30*time.Minute)); err == nil {
			t.Fatal("claim 7: the removed member opened the next epoch's envelope")
		}
	}
	// The retained member opens it normally: exclusion is about the removed
	// member, not a rotation that failed for everyone.
	//
	// The key is not compared against one this test kept, because the shipped
	// distributor never hands one back -- the epoch key exists only inside the
	// rotation that generated it. What is compared is stronger for the claim:
	// the envelope that opens has to be the one this rotation sealed, for this
	// epoch, addressed to this member.
	retainedSigner, err := nip34.NewPrivateKeySigner(f.retainedKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	opened := false
	for _, delivery := range latest.deliveries {
		if giftWrapRecipient(delivery) != f.retainedPub {
			continue
		}
		received, err := f.receiver(retainedSigner).Receive(f.ctx, delivery, f.at.Add(30*time.Minute))
		if err != nil {
			t.Fatalf("claim 7: the retained member could not open the epoch it is entitled to: %v", err)
		}
		if received.Epoch != latest.epoch || received.Rotation != latest.rotationID {
			t.Fatalf("claim 7: the retained member opened epoch %d of rotation %s, not the rotation just committed (%d/%s)",
				received.Epoch, received.Rotation, latest.epoch, latest.rotationID)
		}
		if received.Recipient != f.retainedPub {
			t.Fatalf("claim 7: the opened envelope names %s, not the retained member", received.Recipient)
		}
		opened = true
	}
	if !opened {
		t.Fatal("claim 7: no delivery was addressed to the retained member")
	}

	// ---------------------------------------------------------------- claim 8
	// The SCIM resource reflects MATERIALIZED reality at the end, as it did at
	// every step above.
	f.requireSCIMState("claim 8", userID, "bound", "deprovisioned")
}

// grantRetainedMember puts a second principal in the private team by the
// ordinary signed path, so the team has somebody who stays.
func (f *fixture) grantRetainedMember() {
	f.t.Helper()
	event, err := nip34.BuildSecurityOperationEvent(nip34.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: acceptancePolicyEventID, Team: f.team,
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: f.team, Principal: f.retainedPub,
			Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
		},
	}, f.at.Add(5*time.Second))
	if err != nil {
		f.t.Fatal(err)
	}
	f.ingest(f.sign(event, f.ownerKey))
}

// provisionUser is the IdP creating a user over the wire.
func (f *fixture) provisionUser(userName, externalID string) string {
	f.t.Helper()
	response := f.scim(http.MethodPost, "/scim/v2/Users", map[string]any{
		"schemas": []string{identitydaemon.SCIMUserSchema}, "externalId": externalID,
		"userName": userName, "active": true,
	}, "")
	if response.code != http.StatusCreated && response.code != http.StatusAccepted {
		f.t.Fatalf("SCIM create user = %d %s", response.code, response.body)
	}
	id, _ := response.decode(f.t)["id"].(string)
	if id == "" {
		f.t.Fatalf("SCIM create user returned no id: %s", response.body)
	}
	return id
}

// provisionGroup adds the user to the guest-mapped group.
func (f *fixture) provisionGroup(userID string) {
	f.t.Helper()
	response := f.scim(http.MethodPost, "/scim/v2/Groups", map[string]any{
		"schemas": []string{identitydaemon.SCIMGroupSchema}, "externalId": "guests",
		"displayName": "Guests", "members": []map[string]string{{"value": userID}},
	}, "")
	if response.code != http.StatusCreated && response.code != http.StatusAccepted {
		f.t.Fatalf("SCIM create group = %d %s", response.code, response.body)
	}
}

func (f *fixture) deactivateUser(userID string) scimResponse {
	f.t.Helper()
	current := f.scimUser(userID)
	return f.scim(http.MethodPatch, "/scim/v2/Users/"+userID, map[string]any{
		"schemas": []string{identitydaemon.SCIMPatchSchema},
		"Operations": []map[string]any{{
			"op": "Replace", "path": "active", "value": false,
		}},
	}, current.etag)
}

// signChallenge produces the user's own proof of pubkey possession.
func (f *fixture) signChallenge(subjectHash, nonce string) *gonostr.Event {
	f.t.Helper()
	event, err := identitydaemon.SignChallenge(f.ctx, f.userSigner, identitydaemon.BindingChallenge{
		RequestID: "acceptance-request-" + nonce, Repository: f.repository, Issuer: f.idp.server.URL,
		SubjectHash: subjectHash, PubKey: f.userPub, Nonce: nonce,
	}, time.Now())
	if err != nil {
		f.t.Fatal(err)
	}
	return event
}

// reconcileUntilSettled drives the daemon's worker to a fixed point.
//
// The worker deliberately does one step per call -- prepare, publish, observe --
// so a caller that ran it once would be asserting on a half-finished state
// machine. The bound is small and explicit: a loop that needed more than this
// is a defect, not a slow convergence.
func (f *fixture) reconcileUntilSettled(t *testing.T, step string) {
	t.Helper()
	const maxSteps = 12
	for i := 0; i < maxSteps; i++ {
		before := len(f.provisioner.published)
		if err := f.scimService.Reconcile(f.ctx); err != nil {
			t.Fatalf("%s: reconcile: %v", step, err)
		}
		if len(f.provisioner.published) == before {
			return
		}
	}
	t.Fatalf("%s: the provisioning worker did not settle in %d steps", step, maxSteps)
}

// identityBindingRecord reads the projected binding.
func (f *fixture) identityBindingRecord(subjectHash string) (indexstore.IdentityBindingRecord, bool) {
	f.t.Helper()
	var record indexstore.IdentityBindingRecord
	var found bool
	if err := f.store.View(f.ctx, func(tx indexstore.ReadTx) error {
		generation, active, err := tx.ActiveGeneration(f.ctx, f.repository)
		if err != nil || !active {
			return err
		}
		record, found, err = tx.IdentityBinding(f.ctx, indexstore.IdentityBindingKey{
			Repository: f.repository, SubjectHash: subjectHash,
		}, generation)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return record, found
}
