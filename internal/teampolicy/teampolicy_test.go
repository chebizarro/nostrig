package teampolicy

import (
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func key(n byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = n
	}
	return hex.EncodeToString(raw)
}

type fixture struct {
	owner        string
	authority    string
	memberA      string
	memberB      string
	deviceA      string
	repository   string
	policy       string
	policyEvent  string
	organization string
	team         string
	otherTeam    string
	at           int64
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	f := fixture{
		owner: key(0xa1), authority: key(0xa2), memberA: key(0xb1), memberB: key(0xb2),
		deviceA: key(0xd1), policyEvent: key(0xc0), at: 1_700_000_000,
	}
	f.repository = "30617:" + f.owner + ":nostrig"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, f.owner, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = protocol.EntityCoordinate(protocol.EntityTeam, f.owner, f.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	if f.otherTeam, err = protocol.EntityCoordinate(protocol.EntityTeam, f.owner, f.organization, "boats"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f fixture) input(eventID, signer string, at int64, payload protocol.SecurityOperationPayload, parents ...string) SecurityInput {
	return SecurityInput{
		EventID: eventID, Signer: signer, CreatedAt: at, Parents: indexstore.SortedUniqueStrings(parents),
		Policy: f.policy, PolicyEventID: f.policyEvent, Payload: payload,
	}
}

func (f fixture) grant(principal string, roles ...protocol.GrantRole) protocol.SecurityGrantOperationV1 {
	if len(roles) == 0 {
		roles = []protocol.GrantRole{protocol.GrantRoleTeamMember}
	}
	return protocol.SecurityGrantOperationV1{
		Schema: protocol.SchemaSecurityGrantV1, Team: f.team, Principal: principal,
		Roles: roles, RepositoryScopes: []string{f.repository},
	}
}

func (f fixture) rotation(epoch uint64, previous string, recipients []string) protocol.TeamKeyRotationV1 {
	return protocol.TeamKeyRotationV1{
		Schema: protocol.SchemaTeamKeyRotationV1, Team: f.team, Epoch: epoch,
		PreviousRotationEventID: previous, Reason: protocol.RotationMembershipChange,
		RecipientDigest: protocol.TeamKeyRecipientDigest(epoch, recipients),
		RecipientCount:  uint32(len(recipients)),
	}
}

func fingerprint(t *testing.T, projection Projection) string {
	t.Helper()
	body, err := json.Marshal(projection)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// permutations returns every rotation of the input slice plus its reverse.
func permutations(inputs []SecurityInput) [][]SecurityInput {
	out := [][]SecurityInput{}
	reversed := make([]SecurityInput, 0, len(inputs))
	for index := len(inputs) - 1; index >= 0; index-- {
		reversed = append(reversed, inputs[index])
	}
	out = append(out, reversed)
	for shift := 1; shift < len(inputs); shift++ {
		out = append(out, append(append([]SecurityInput(nil), inputs[shift:]...), inputs[:shift]...))
	}
	return out
}

func grantByPrincipal(projection Projection, principal string) (Grant, bool) {
	for _, grant := range projection.Effective {
		if grant.Principal == principal {
			return grant, true
		}
	}
	return Grant{}, false
}

func rejectionReason(projection Projection, eventID string) indexstore.ReasonCode {
	for _, node := range projection.Rejected {
		if node.EventID == eventID {
			return node.Reason
		}
	}
	return ""
}

// TestReductionIsPermutationIndependent is the determinism property the whole
// projection rests on: two clients receiving the same events in different
// orders must reach byte-identical state.
func TestReductionIsPermutationIndependent(t *testing.T) {
	f := newFixture(t)
	grantA := f.input(key(0x11), f.owner, f.at, f.grant(f.memberA))
	grantB := f.input(key(0x12), f.owner, f.at+1, f.grant(f.memberB))
	rotate1 := f.input(key(0x13), f.owner, f.at+2, f.rotation(1, "", []string{f.memberA, f.memberB}), grantA.EventID, grantB.EventID)
	revokeB := f.input(key(0x14), f.owner, f.at+3, protocol.SecurityRevokeOperationV1{
		Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: grantB.EventID,
	}, grantB.EventID, rotate1.EventID)
	rotate2 := f.input(key(0x15), f.owner, f.at+4, f.rotation(2, rotate1.EventID, []string{f.memberA}), rotate1.EventID, revokeB.EventID)

	inputs := []SecurityInput{grantA, grantB, rotate1, revokeB, rotate2}
	baseline := Reduce(f.team, inputs, ReducerConfig{})
	want := fingerprint(t, baseline)
	for index, permutation := range permutations(inputs) {
		if got := fingerprint(t, Reduce(f.team, permutation, ReducerConfig{})); got != want {
			t.Fatalf("permutation %d diverged:\n got %s\nwant %s", index, got, want)
		}
	}
	if !baseline.Complete || baseline.RotationRequired {
		t.Fatalf("projection = %#v", baseline)
	}
	if baseline.Epoch != 2 || baseline.EpochRotationEventID != rotate2.EventID {
		t.Fatalf("epoch = %d/%s", baseline.Epoch, baseline.EpochRotationEventID)
	}
	if len(baseline.PendingRecipients) != 1 || baseline.PendingRecipients[0] != f.memberA {
		t.Fatalf("recipients = %v", baseline.PendingRecipients)
	}
	revoked, ok := grantByPrincipal(baseline, f.memberB)
	if !ok || revoked.State != protocol.RoleGrantRevoked || revoked.RevokedByEventID != revokeB.EventID {
		t.Fatalf("member B grant = %#v", revoked)
	}
}

// TestRevocationIsTerminalAndRegrantNeedsANewGrantID proves a revoked grant
// never returns to life, and that a fresh grant is a different grant.
func TestRevocationIsTerminalAndRegrantNeedsANewGrantID(t *testing.T) {
	f := newFixture(t)
	grantA := f.input(key(0x11), f.owner, f.at, f.grant(f.memberA))
	revoke := f.input(key(0x12), f.owner, f.at+1, protocol.SecurityRevokeOperationV1{
		Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: grantA.EventID,
	}, grantA.EventID)
	secondRevoke := f.input(key(0x13), f.owner, f.at+2, protocol.SecurityRevokeOperationV1{
		Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: grantA.EventID,
	}, grantA.EventID)
	regrant := f.input(key(0x14), f.owner, f.at+3, f.grant(f.memberA))

	projection := Reduce(f.team, []SecurityInput{grantA, revoke, secondRevoke, regrant}, ReducerConfig{})
	grant, ok := grantByPrincipal(projection, f.memberA)
	if !ok {
		t.Fatal("member A grant is missing")
	}
	if grant.GrantID != regrant.EventID || grant.State != protocol.RoleGrantActive {
		t.Fatalf("regranted principal = %#v", grant)
	}
	// The revoked grant id keeps its terminal state; only the new id is live.
	byID := Reduce(f.team, []SecurityInput{grantA, revoke}, ReducerConfig{})
	original, _ := grantByPrincipal(byID, f.memberA)
	if original.State != protocol.RoleGrantRevoked || original.RevokedByEventID != revoke.EventID {
		t.Fatalf("original grant = %#v", original)
	}
}

// TestConcurrentGrantAndRevokeConverge proves the fold reaches the same
// terminal state whichever of two concurrent branches is observed first.
func TestConcurrentGrantAndRevokeConverge(t *testing.T) {
	f := newFixture(t)
	grantA := f.input(key(0x11), f.owner, f.at, f.grant(f.memberA))
	revoke := f.input(key(0x12), f.owner, f.at+1, protocol.SecurityRevokeOperationV1{
		Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: grantA.EventID,
	}, grantA.EventID)
	grantB := f.input(key(0x13), f.owner, f.at+1, f.grant(f.memberB))

	forward := Reduce(f.team, []SecurityInput{grantA, revoke, grantB}, ReducerConfig{})
	backward := Reduce(f.team, []SecurityInput{grantB, revoke, grantA}, ReducerConfig{})
	if fingerprint(t, forward) != fingerprint(t, backward) {
		t.Fatal("concurrent grant and revoke did not converge")
	}
	if len(forward.Frontier) != 2 {
		t.Fatalf("frontier = %v", forward.Frontier)
	}
}

// TestMissingParentsLeaveOperationsPending proves a gap is reported as
// incomplete rather than being folded around.
func TestMissingParentsLeaveOperationsPending(t *testing.T) {
	f := newFixture(t)
	grantA := f.input(key(0x11), f.owner, f.at, f.grant(f.memberA))
	revoke := f.input(key(0x12), f.owner, f.at+1, protocol.SecurityRevokeOperationV1{
		Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: grantA.EventID,
	}, grantA.EventID)

	projection := Reduce(f.team, []SecurityInput{revoke}, ReducerConfig{})
	if projection.Complete {
		t.Fatal("a fold missing a causal parent reported itself complete")
	}
	if len(projection.Pending) != 1 || projection.Pending[0] != revoke.EventID {
		t.Fatalf("pending = %v", projection.Pending)
	}
	if projection.Reason != indexstore.ReasonMissingGrantParent {
		t.Fatalf("reason = %q", projection.Reason)
	}
	if len(projection.Grants) != 0 {
		t.Fatal("a pending revoke partially changed grant state")
	}
	_ = grantA
}

func TestDelegationChainDepthAndEscalation(t *testing.T) {
	f := newFixture(t)
	expires := f.at + 3600
	root := f.input(key(0x11), f.owner, f.at, protocol.SecurityGrantOperationV1{
		Schema: protocol.SchemaSecurityGrantV1, Team: f.team, Principal: f.memberA,
		Roles:            []protocol.GrantRole{protocol.GrantRoleTeamLead, protocol.GrantRoleTeamMember},
		RepositoryScopes: []string{f.repository}, MethodScopes: []string{"task/claim", "task/update"},
	})

	build := func(depth int, escalate bool) []SecurityInput {
		inputs := []SecurityInput{root}
		parentGrant := root.EventID
		parentSigner := f.memberA
		for hop := 1; hop <= depth; hop++ {
			principal := key(byte(0xe0 + hop))
			roles := []protocol.GrantRole{protocol.GrantRoleTeamMember}
			methods := []string{"task/update"}
			if escalate && hop == depth {
				roles = []protocol.GrantRole{protocol.GrantRoleAdmin}
			}
			delegate := f.input(key(byte(0x20+hop)), parentSigner, f.at+int64(hop), protocol.SecurityDelegateOperationV1{
				Schema: protocol.SchemaSecurityDelegateV1, Team: f.team, ParentGrantID: parentGrant,
				Principal: principal, Roles: roles, RepositoryScopes: []string{f.repository},
				MethodScopes: methods,
			}, parentGrant)
			committed := f.input(key(byte(0x40+hop)), f.owner, f.at+int64(hop), protocol.SecurityGrantOperationV1{
				Schema: protocol.SchemaSecurityGrantV1, Team: f.team, Principal: principal,
				Roles: roles, RepositoryScopes: []string{f.repository}, MethodScopes: methods,
				ParentGrantID: parentGrant, DelegateEventID: delegate.EventID,
			}, delegate.EventID, parentGrant)
			inputs = append(inputs, delegate, committed)
			parentGrant, parentSigner = committed.EventID, principal
		}
		return inputs
	}

	// Four delegation edges after the root are allowed.
	four := Reduce(f.team, build(3, false), ReducerConfig{})
	deepest, ok := grantByPrincipal(four, key(0xe3))
	if !ok || deepest.Depth != 4 {
		t.Fatalf("three-hop chain = %#v", deepest)
	}
	// A fifth is refused rather than silently truncated.
	five := Reduce(f.team, build(4, false), ReducerConfig{})
	if _, ok := grantByPrincipal(five, key(0xe4)); ok {
		t.Fatal("a fifth delegation edge was accepted")
	}
	if reason := rejectionReason(five, key(0x44)); reason != indexstore.ReasonDelegationDepth {
		t.Fatalf("depth rejection reason = %q", reason)
	}
	// A hop that claims a role its parent never held is refused.
	escalated := Reduce(f.team, build(2, true), ReducerConfig{})
	if _, ok := grantByPrincipal(escalated, key(0xe2)); ok {
		t.Fatal("a scope-escalating delegation was accepted")
	}
	if reason := rejectionReason(escalated, key(0x22)); reason != indexstore.ReasonScopeEscalation {
		t.Fatalf("escalation rejection reason = %q", reason)
	}
	_ = expires
}

// TestDelegateSignerMustBeCertified proves a stranger cannot propose a
// delegation off someone else's grant, and that a certified device key can.
func TestDelegateSignerMustBeCertified(t *testing.T) {
	f := newFixture(t)
	expires := f.at + 3600
	root := f.input(key(0x11), f.owner, f.at, protocol.SecurityGrantOperationV1{
		Schema: protocol.SchemaSecurityGrantV1, Team: f.team, Principal: f.memberA,
		Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
		DelegatedKey: f.deviceA, ExpiresAt: &expires,
	})
	proposal := func(signer string, id byte) SecurityInput {
		return f.input(key(id), signer, f.at+1, protocol.SecurityDelegateOperationV1{
			Schema: protocol.SchemaSecurityDelegateV1, Team: f.team, ParentGrantID: root.EventID,
			Principal: f.memberB, Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember},
			RepositoryScopes: []string{f.repository},
		}, root.EventID)
	}
	stranger := proposal(f.memberB, 0x21)
	impersonation := Reduce(f.team, []SecurityInput{root, stranger}, ReducerConfig{})
	if reason := rejectionReason(impersonation, stranger.EventID); reason != indexstore.ReasonScopeEscalation {
		t.Fatalf("stranger proposal reason = %q", reason)
	}

	device := proposal(f.deviceA, 0x22)
	accepted := Reduce(f.team, []SecurityInput{root, device}, ReducerConfig{})
	if reason := rejectionReason(accepted, device.EventID); reason != "" {
		t.Fatalf("certified device proposal rejected: %q", reason)
	}

	// Once the device key's certification has lapsed it proposes nothing.
	late := f.input(key(0x23), f.deviceA, expires+1, protocol.SecurityDelegateOperationV1{
		Schema: protocol.SchemaSecurityDelegateV1, Team: f.team, ParentGrantID: root.EventID,
		Principal: f.memberB, Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember},
		RepositoryScopes: []string{f.repository},
	}, root.EventID)
	expired := Reduce(f.team, []SecurityInput{root, late}, ReducerConfig{})
	if rejectionReason(expired, late.EventID) == "" {
		t.Fatal("an expired device key proposed a delegation")
	}
}

// TestRevokingAParentRevokesItsDelegations proves capability cannot survive the
// grant it was derived from.
func TestRevokingAParentRevokesItsDelegations(t *testing.T) {
	f := newFixture(t)
	root := f.input(key(0x11), f.owner, f.at, f.grant(f.memberA))
	delegate := f.input(key(0x21), f.memberA, f.at+1, protocol.SecurityDelegateOperationV1{
		Schema: protocol.SchemaSecurityDelegateV1, Team: f.team, ParentGrantID: root.EventID,
		Principal: f.memberB, Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember},
		RepositoryScopes: []string{f.repository},
	}, root.EventID)
	child := f.input(key(0x31), f.owner, f.at+2, protocol.SecurityGrantOperationV1{
		Schema: protocol.SchemaSecurityGrantV1, Team: f.team, Principal: f.memberB,
		Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
		ParentGrantID: root.EventID, DelegateEventID: delegate.EventID,
	}, delegate.EventID, root.EventID)
	revoke := f.input(key(0x41), f.owner, f.at+3, protocol.SecurityRevokeOperationV1{
		Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: root.EventID,
	}, root.EventID)

	projection := Reduce(f.team, []SecurityInput{root, delegate, child, revoke}, ReducerConfig{})
	for _, principal := range []string{f.memberA, f.memberB} {
		grant, ok := grantByPrincipal(projection, principal)
		if !ok || grant.State != protocol.RoleGrantRevoked {
			t.Fatalf("%s grant survived its parent's revocation: %#v", principal, grant)
		}
	}
}

func TestRotationRecipientCommitmentIsVerified(t *testing.T) {
	f := newFixture(t)
	grantA := f.input(key(0x11), f.owner, f.at, f.grant(f.memberA))
	honest := f.input(key(0x12), f.owner, f.at+1, f.rotation(1, "", []string{f.memberA}), grantA.EventID)
	projection := Reduce(f.team, []SecurityInput{grantA, honest}, ReducerConfig{})
	if projection.Epoch != 1 || projection.RotationRequired {
		t.Fatalf("honest rotation = %#v", projection)
	}

	// A rotation that commits to a member the grants do not produce is refused,
	// so it cannot address a key the team never authorized.
	forged := f.input(key(0x13), f.owner, f.at+1, f.rotation(1, "", []string{f.memberA, f.memberB}), grantA.EventID)
	rejected := Reduce(f.team, []SecurityInput{grantA, forged}, ReducerConfig{})
	if reason := rejectionReason(rejected, forged.EventID); reason != indexstore.ReasonRecipientDigestMismatch {
		t.Fatalf("forged rotation reason = %q", reason)
	}
	if rejected.Epoch != 0 {
		t.Fatalf("forged rotation took effect: epoch %d", rejected.Epoch)
	}
}

// TestMembershipChangeRequiresRotation proves a private team's state is marked
// unsettled between a membership change and the rotation that commits it.
func TestMembershipChangeRequiresRotation(t *testing.T) {
	f := newFixture(t)
	grantA := f.input(key(0x11), f.owner, f.at, f.grant(f.memberA))
	rotate := f.input(key(0x12), f.owner, f.at+1, f.rotation(1, "", []string{f.memberA}), grantA.EventID)
	grantB := f.input(key(0x13), f.owner, f.at+2, f.grant(f.memberB))

	settled := Reduce(f.team, []SecurityInput{grantA, rotate}, ReducerConfig{})
	if settled.RotationRequired {
		t.Fatal("a settled team demanded a rotation")
	}
	changed := Reduce(f.team, []SecurityInput{grantA, rotate, grantB}, ReducerConfig{})
	if !changed.RotationRequired {
		t.Fatal("a membership change did not demand a rotation")
	}
	catchUp := f.input(key(0x14), f.owner, f.at+3, f.rotation(2, rotate.EventID, []string{f.memberA, f.memberB}), rotate.EventID, grantB.EventID)
	resettled := Reduce(f.team, []SecurityInput{grantA, rotate, grantB, catchUp}, ReducerConfig{})
	if resettled.RotationRequired || resettled.Epoch != 2 {
		t.Fatalf("rotation did not settle the team: %#v", resettled)
	}
}

// TestConcurrentRotationsForkAndResolve proves two rotations off one parent
// leave the epoch unresolved rather than silently picking a winner.
func TestConcurrentRotationsForkAndResolve(t *testing.T) {
	f := newFixture(t)
	grantA := f.input(key(0x11), f.owner, f.at, f.grant(f.memberA))
	genesis := f.input(key(0x12), f.owner, f.at+1, f.rotation(1, "", []string{f.memberA}), grantA.EventID)
	left := f.input(key(0x13), f.owner, f.at+2, f.rotation(2, genesis.EventID, []string{f.memberA}), genesis.EventID)
	right := f.input(key(0x14), f.owner, f.at+2, f.rotation(2, genesis.EventID, []string{f.memberA}), genesis.EventID)

	forked := Reduce(f.team, []SecurityInput{grantA, genesis, left, right}, ReducerConfig{})
	if forked.Complete || forked.Reason != indexstore.ReasonEpochFork {
		t.Fatalf("fork was not reported: %#v", forked)
	}
	if len(forked.EpochForkHeads) != 2 {
		t.Fatalf("fork heads = %v", forked.EpochForkHeads)
	}

	// A later rotation naming every head absorbs the fork.
	merge := f.input(key(0x15), f.owner, f.at+3, f.rotation(3, left.EventID, []string{f.memberA}), left.EventID, right.EventID)
	resolved := Reduce(f.team, []SecurityInput{grantA, genesis, left, right, merge}, ReducerConfig{})
	if !resolved.Complete || resolved.Epoch != 3 || resolved.EpochRotationEventID != merge.EventID {
		t.Fatalf("fork was not resolved: %#v", resolved)
	}
}

// TestPublishedKeyDistributionIsRefused proves an inner rumor observed on a
// relay never becomes projected state.
func TestPublishedKeyDistributionIsRefused(t *testing.T) {
	f := newFixture(t)
	distribution := f.input(key(0x11), f.owner, f.at, protocol.TeamKeyDistributionV1{
		Schema: protocol.SchemaTeamKeyDistributionV1, Team: f.team, Epoch: 1,
		RotationEventID: key(0x12), Recipient: f.memberA, KeyCiphertext: "ignored", NotAfter: f.at + 60,
	})
	reducer := NewReducer(f.team, ReducerConfig{})
	if result := reducer.Apply(distribution); result.Accepted || result.Reason != indexstore.ReasonPrivateDeliveryOnly {
		t.Fatalf("apply result = %#v", result)
	}
	projection := Reduce(f.team, []SecurityInput{distribution}, ReducerConfig{})
	if reason := rejectionReason(projection, distribution.EventID); reason != indexstore.ReasonPrivateDeliveryOnly {
		t.Fatalf("reason = %q", reason)
	}
}

// TestGrantConfersReadVisibilityUsesEffectiveRoleAndMethodScope keeps the audit
// aligned with signed-role mapping and method ceilings.
func TestGrantConfersReadVisibilityUsesEffectiveRoleAndMethodScope(t *testing.T) {
	for _, role := range []protocol.GrantRole{
		protocol.GrantRoleOperator,
		protocol.GrantRoleDispatcher,
		protocol.GrantRoleTriager,
	} {
		if !grantConfersReadVisibility(PublishedGrant{Roles: []protocol.GrantRole{role}}) {
			t.Fatalf("read-capable role %q omitted from audit", role)
		}
	}
	if !grantConfersReadVisibility(PublishedGrant{Roles: []protocol.GrantRole{protocol.GrantRoleTeamGuest, protocol.GrantRoleOperator}}) {
		t.Fatal("guest role masked a broader read-capable role")
	}
	if grantConfersReadVisibility(PublishedGrant{Roles: []protocol.GrantRole{protocol.GrantRoleOperator}, MethodScopes: []string{"task/update"}}) {
		t.Fatal("write-only method scope reported as read visibility")
	}
	if grantConfersReadVisibility(PublishedGrant{Roles: []protocol.GrantRole{protocol.GrantRoleTeamGuest}, MethodScopes: []string{"project/get"}, TaskScopes: []string{"task-1"}}) {
		t.Fatal("project-only method scope exposed task visibility")
	}
}

// TestForeignTeamOperationsAreRefused proves one team's fold cannot be moved by
// another team's events.
func TestForeignTeamOperationsAreRefused(t *testing.T) {
	f := newFixture(t)
	foreign := f.input(key(0x11), f.owner, f.at, protocol.SecurityGrantOperationV1{
		Schema: protocol.SchemaSecurityGrantV1, Team: f.otherTeam, Principal: f.memberA,
		Roles: []protocol.GrantRole{protocol.GrantRoleAdmin}, RepositoryScopes: []string{f.repository},
	})
	projection := Reduce(f.team, []SecurityInput{foreign}, ReducerConfig{})
	if len(projection.Effective) != 0 {
		t.Fatal("a foreign team's grant entered this team's projection")
	}
	if reason := rejectionReason(projection, foreign.EventID); reason != indexstore.ReasonCoordinateMismatch {
		t.Fatalf("reason = %q", reason)
	}
}
