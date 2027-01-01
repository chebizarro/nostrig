package taskfabric

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/testsupport/secretscan"
)

type teamPolicyFixture struct {
	ownerKey     gonostr.SecretKey
	authorityKey gonostr.SecretKey
	memberKey    gonostr.SecretKey
	deviceKey    gonostr.SecretKey
	owner        string
	authority    string
	member       string
	device       string
	repository   string
	policy       string
	policyEvent  string
	organization string
	team         string
	at           time.Time
	state        *stubTeamPolicyState
}

type stubTeamPolicyState struct {
	snapshot indexstore.TeamPolicySnapshot
	found    bool
	err      error
}

func (s *stubTeamPolicyState) LoadTeamPolicy(context.Context, string, indexstore.PermissionEvidenceQuery) (indexstore.TeamPolicySnapshot, bool, error) {
	return s.snapshot, s.found, s.err
}

func newTeamPolicyFixture(t *testing.T) *teamPolicyFixture {
	t.Helper()
	var owner, authority, member, device gonostr.SecretKey
	owner[31], authority[31], member[31], device[31] = 21, 22, 23, 24
	f := &teamPolicyFixture{
		ownerKey: owner, authorityKey: authority, memberKey: member, deviceKey: device,
		owner: owner.Public().Hex(), authority: authority.Public().Hex(),
		member: member.Public().Hex(), device: device.Public().Hex(),
		policyEvent: strings.Repeat("c", 64), at: time.Unix(1_700_000_000, 0).UTC(),
		state: &stubTeamPolicyState{found: true},
	}
	f.repository = "30617:" + f.owner + ":manifest"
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
	f.state.snapshot = indexstore.TeamPolicySnapshot{Repository: f.repository, GenerationID: "live-v1"}
	return f
}

func (f *teamPolicyFixture) preparer() *TeamPolicyMutationPreparer {
	return &TeamPolicyMutationPreparer{State: f.state}
}

func (f *teamPolicyFixture) teamPayload(visibility protocol.OrganizationVisibility, epoch uint64, rotation string) protocol.OrganizationTeamV1 {
	payload := protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
		AuthorityRepository: f.repository, Organization: f.organization, Parent: f.organization,
		Visibility: visibility, RepositoryScopes: []string{f.repository},
		Policy: f.policy, PolicyEventID: f.policyEvent,
	}
	if visibility == protocol.VisibilityPrivate {
		payload.CurrentGroupKeyEpoch = &protocol.TeamGroupKeyEpochRef{Epoch: epoch, RotationEventID: rotation}
	}
	return payload
}

func (f *teamPolicyFixture) withTeam(t *testing.T, visibility protocol.OrganizationVisibility, epoch uint64, rotation string) {
	t.Helper()
	record, err := indexstore.CanonicalTeamRecord(indexstore.TeamRecord{
		Key:  indexstore.TeamKey{Repository: f.repository, Coordinate: f.team},
		Team: f.teamPayload(visibility, epoch, rotation), HierarchyDepth: 1,
		EventID: strings.Repeat("2", 64), Author: f.owner, CreatedAt: f.at.Unix(),
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.state.snapshot.Teams = []indexstore.TeamRecord{record}
	security, err := indexstore.CanonicalTeamSecurityRecord(indexstore.TeamSecurityRecord{
		Key:      indexstore.TeamSecurityKey{Repository: f.repository, Team: f.team},
		Frontier: []string{}, Epoch: epoch, EpochRotationEventID: rotation,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.state.snapshot.TeamSecurity = []indexstore.TeamSecurityRecord{security}
}

func (f *teamPolicyFixture) sign(t *testing.T, event *gonostr.Event, key gonostr.SecretKey) *gonostr.Event {
	t.Helper()
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *teamPolicyFixture) grantEvent(t *testing.T, principal string, parents ...string) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team, Parents: sortedCopy(parents),
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: f.team, Principal: principal,
			Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
			MethodScopes: []string{"task/update"},
		},
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	return f.sign(t, event, f.authorityKey)
}

func (f *teamPolicyFixture) rotationEvent(t *testing.T, epoch uint64, previous string, recipients []string, parents ...string) *gonostr.Event {
	t.Helper()
	sorted := sortedCopy(recipients)
	causal := append([]string(nil), parents...)
	if previous != "" {
		causal = append(causal, previous)
	}
	event, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team, Parents: sortedCopy(causal),
		Payload: protocol.TeamKeyRotationV1{
			Schema: protocol.SchemaTeamKeyRotationV1, Team: f.team, Epoch: epoch,
			PreviousRotationEventID: previous, Reason: protocol.RotationMembershipChange,
			RecipientDigest: protocol.TeamKeyRecipientDigest(epoch, sorted),
			RecipientCount:  uint32(len(sorted)),
		},
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	return f.sign(t, event, f.authorityKey)
}

func (f *teamPolicyFixture) deliveryWraps(t *testing.T, rotation *gonostr.Event, recipients []string) []gonostr.Event {
	t.Helper()
	signer, err := nostrig.NewPrivateKeySigner(f.authorityKey.Hex())
	if err != nil {
		t.Fatal(err)
	}
	distributor, err := nostrig.NewTeamKeyDistributor(signer)
	if err != nil {
		t.Fatal(err)
	}
	key, err := nostrig.GenerateTeamEpochKey()
	if err != nil {
		t.Fatal(err)
	}
	result, err := distributor.Distribute(context.Background(), nostrig.TeamKeyDistributionRequest{
		Rotation: rotation, Recipients: recipients, Key: key, At: f.at, NotAfter: f.at.Add(nostrig.DefaultTeamKeyDistributionNotAfter),
	})
	if err != nil {
		t.Fatal(err)
	}
	wraps := make([]gonostr.Event, 0, len(result.Deliveries))
	for _, delivery := range result.Deliveries {
		wraps = append(wraps, *delivery.GiftWrap)
	}
	return wraps
}

func sortedCopy(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func (f *teamPolicyFixture) request(security *gonostr.Event) GrantMutationRequest {
	return GrantMutationRequest{
		Repository: f.repository, Team: f.team, CommandID: strings.Repeat("9", 64),
		CommandSigner: security.PubKey.Hex(), SecurityEvent: *security,
	}
}

// TestGrantIssuePreservesSignedBytes is the item's acceptance property: the
// exact caller-signed event reaches the publication plan unchanged.
func TestGrantIssuePreservesSignedBytes(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPublic, 0, "")
	grant := f.grantEvent(t, f.member)
	before, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}

	group, err := f.preparer().PrepareGrantIssue(ctx, f.request(grant))
	if err != nil {
		t.Fatal(err)
	}
	if len(group.Bundles) != 1 || len(group.Bundles[0].Operations) != 1 {
		t.Fatalf("group = %#v", group)
	}
	published := group.Bundles[0].Operations[0].Event
	after, err := json.Marshal(&published)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("signed bytes changed:\nbefore %s\n after %s", before, after)
	}
	if published.ID != grant.ID || published.Sig != grant.Sig {
		t.Fatal("signed identity or signature changed")
	}

	// Repeating the same command with the same events is idempotent.
	repeat, err := f.preparer().PrepareGrantIssue(ctx, f.request(grant))
	if err != nil {
		t.Fatal(err)
	}
	if repeat.GroupID != group.GroupID || repeat.PlanDigest != group.PlanDigest {
		t.Fatalf("repeated command produced a different plan: %s/%s vs %s/%s", repeat.GroupID, repeat.PlanDigest, group.GroupID, group.PlanDigest)
	}
	if repeat.Bundles[0].BundleID != group.Bundles[0].BundleID {
		t.Fatal("repeated command produced a different bundle ID")
	}
}

func TestGrantPreparationRefusesMismatchedSubmissions(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPublic, 0, "")
	grant := f.grantEvent(t, f.member)

	t.Run("command signer must equal the operation signer", func(t *testing.T) {
		request := f.request(grant)
		request.CommandSigner = f.owner
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
			t.Fatal("a foreign command signer was accepted")
		}
	})

	t.Run("tampered signature is refused", func(t *testing.T) {
		tampered := *grant
		tampered.Content = strings.Replace(tampered.Content, "task/update", "task/delete", 1)
		request := f.request(grant)
		request.SecurityEvent = tampered
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
			t.Fatal("a tampered event was accepted")
		}
	})

	t.Run("wrong operation for the method", func(t *testing.T) {
		revoke, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
			Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team, Parents: []string{grant.ID.Hex()},
			Payload: protocol.SecurityRevokeOperationV1{Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: grant.ID.Hex()},
		}, f.at)
		if err != nil {
			t.Fatal(err)
		}
		f.sign(t, revoke, f.authorityKey)
		if _, err := f.preparer().PrepareGrantIssue(ctx, f.request(revoke)); err == nil {
			t.Fatal("a revoke was accepted as a grant issue")
		}
	})

	t.Run("team must be anchored in the repository", func(t *testing.T) {
		request := f.request(grant)
		request.Repository = "30617:" + strings.Repeat("e", 64) + ":other"
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
			t.Fatal("a foreign repository was accepted")
		}
	})

	t.Run("grant snapshot must share the coordination signer", func(t *testing.T) {
		snapshot := f.grantSnapshot(t, grant.ID.Hex(), f.ownerKey)
		request := f.request(grant)
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
			t.Fatal("a snapshot signed by another key was accepted")
		}
	})
}

func (f *teamPolicyFixture) grantSnapshot(t *testing.T, grantID string, key gonostr.SecretKey) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildRoleGrantSnapshotEvent(protocol.RoleGrantSnapshotV1{
		Schema: protocol.SchemaRoleGrantSnapshotV1, Team: f.team, Principal: f.member,
		GrantID: grantID, State: protocol.RoleGrantActive,
		Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
		MethodScopes: []string{"task/update"}, Policy: f.policy, PolicyEventID: f.policyEvent,
		GrantOperationFrontier: []string{grantID},
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	return f.sign(t, event, key)
}

// TestPrivateTeamGrantRequiresRotationAndDeliveries proves a private membership
// change cannot reach a relay half-applied.
func TestPrivateTeamGrantRequiresRotationAndDeliveries(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPrivate, 1, strings.Repeat("3", 64))
	grant := f.grantEvent(t, f.member)

	if _, err := f.preparer().PrepareGrantIssue(ctx, f.request(grant)); err == nil {
		t.Fatal("a private team accepted a membership change with no rotation")
	} else {
		var conflict *ConflictError
		if !errors.As(err, &conflict) || conflict.Reason != "rotation_required" {
			t.Fatalf("error = %v, want a rotation_required conflict", err)
		}
	}

	recipients := []string{f.member}
	rotation := f.rotationEvent(t, 2, strings.Repeat("3", 64), recipients, grant.ID.Hex())

	stale := f.request(grant)
	stale.RotationEvent = f.rotationEvent(t, 5, strings.Repeat("3", 64), recipients, grant.ID.Hex())
	if _, err := f.preparer().PrepareGrantIssue(ctx, stale); err == nil {
		t.Fatal("a stale epoch was accepted")
	}

	missingDeliveries := f.request(grant)
	missingDeliveries.RotationEvent = rotation
	if _, err := f.preparer().PrepareGrantIssue(ctx, missingDeliveries); err == nil {
		t.Fatal("a private rotation with no deliveries was accepted")
	}

	complete := f.request(grant)
	complete.RotationEvent = rotation
	complete.DistributionEvents = f.deliveryWraps(t, rotation, recipients)
	group, err := f.preparer().PrepareGrantIssue(ctx, complete)
	if err != nil {
		t.Fatalf("complete private workflow refused: %v", err)
	}
	if len(group.Bundles) != 3 {
		t.Fatalf("group has %d bundles, want operation, rotation, and deliveries", len(group.Bundles))
	}
	// The publication order is fixed: the change, then the rotation, then the
	// encrypted deliveries.
	if len(group.Bundles[0].Operations) != 1 || group.Bundles[0].Operations[0].Event.ID != grant.ID {
		t.Fatal("the primary operation is not first")
	}
	if len(group.Bundles[1].Operations) != 1 || group.Bundles[1].Operations[0].Event.ID != rotation.ID {
		t.Fatal("the rotation is not second")
	}
	deliveries := group.Bundles[2]
	if len(deliveries.Operations) != 0 || len(deliveries.AuxiliaryEvents) != 1 {
		t.Fatalf("delivery bundle = %#v", deliveries)
	}
	if deliveries.AuxiliaryEvents[0].Stage != BundleStageTeamKeyDelivery {
		t.Fatalf("delivery stage = %q", deliveries.AuxiliaryEvents[0].Stage)
	}
	var result map[string]any
	if err := json.Unmarshal(group.Bundles[len(group.Bundles)-1].LegacyResult, &result); err != nil {
		t.Fatal(err)
	}
	if staged, _ := result["staged_for_owner_snapshot"].(bool); !staged {
		t.Fatal("a rotation without its owner team snapshot was not reported as staged")
	}
}

// TestUnencryptedDistributionIsRefused proves an inner rumor submitted as a
// delivery never becomes a publication slot.
func TestUnencryptedDistributionIsRefused(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPrivate, 1, strings.Repeat("3", 64))
	grant := f.grantEvent(t, f.member)
	rotation := f.rotationEvent(t, 2, strings.Repeat("3", 64), []string{f.member}, grant.ID.Hex())

	rumor, err := nostrig.BuildTeamKeyDistributionRumor(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team, Parents: []string{rotation.ID.Hex()},
		Payload: protocol.TeamKeyDistributionV1{
			Schema: protocol.SchemaTeamKeyDistributionV1, Team: f.team, Epoch: 2,
			RotationEventID: rotation.ID.Hex(), Recipient: f.member,
			KeyCiphertext: nip44TestPayload(), NotAfter: f.at.Unix() + 600,
		},
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	f.sign(t, rumor, f.authorityKey)

	request := f.request(grant)
	request.RotationEvent = rotation
	request.DistributionEvents = []gonostr.Event{*rumor}
	if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
		t.Fatal("an unencrypted distribution was accepted")
	}
}

func nip44TestPayload() string {
	raw := make([]byte, 128)
	raw[0] = 2
	return base64.StdEncoding.EncodeToString(raw)
}

// TestTeamSnapshotMustBeOwnerSignedAndPointAtThisRotation proves the two-signer
// staged flow cannot be short-circuited by the coordination authority.
func TestTeamSnapshotMustBeOwnerSignedAndPointAtThisRotation(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPrivate, 1, strings.Repeat("3", 64))
	grant := f.grantEvent(t, f.member)
	rotation := f.rotationEvent(t, 2, strings.Repeat("3", 64), []string{f.member}, grant.ID.Hex())
	wraps := f.deliveryWraps(t, rotation, []string{f.member})

	build := func(t *testing.T, epoch uint64, rotationID string, key gonostr.SecretKey) *gonostr.Event {
		t.Helper()
		event, err := nostrig.BuildTeamEntityEvent(f.teamPayload(protocol.VisibilityPrivate, epoch, rotationID), f.at)
		if err != nil {
			t.Fatal(err)
		}
		return f.sign(t, event, key)
	}

	authoritySigned := f.request(grant)
	authoritySigned.RotationEvent, authoritySigned.DistributionEvents = rotation, wraps
	authoritySigned.TeamSnapshotEvent = build(t, 2, rotation.ID.Hex(), f.authorityKey)
	if _, err := f.preparer().PrepareGrantIssue(ctx, authoritySigned); err == nil {
		t.Fatal("a team snapshot signed by the coordination authority was accepted")
	}

	wrongRotation := f.request(grant)
	wrongRotation.RotationEvent, wrongRotation.DistributionEvents = rotation, wraps
	wrongRotation.TeamSnapshotEvent = build(t, 2, strings.Repeat("7", 64), f.ownerKey)
	if _, err := f.preparer().PrepareGrantIssue(ctx, wrongRotation); err == nil {
		t.Fatal("a team snapshot naming a different rotation was accepted")
	}

	complete := f.request(grant)
	complete.RotationEvent, complete.DistributionEvents = rotation, wraps
	complete.TeamSnapshotEvent = build(t, 2, rotation.ID.Hex(), f.ownerKey)
	group, err := f.preparer().PrepareGrantIssue(ctx, complete)
	if err != nil {
		t.Fatalf("complete staged workflow refused: %v", err)
	}
	if len(group.Bundles) != 4 {
		t.Fatalf("group has %d bundles, want operation, rotation, team snapshot, deliveries", len(group.Bundles))
	}
	if group.Bundles[2].ResourceKind != ResourceKindTeam {
		t.Fatalf("team snapshot bundle kind = %q", group.Bundles[2].ResourceKind)
	}
}

// TestGrantScopeAliasesAreRefusedAtPreparation proves the registry-alias rule
// applies to a signed grant before it can be published.
func TestGrantScopeAliasesAreRefusedAtPreparation(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPublic, 0, "")
	event, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team,
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: f.team, Principal: f.member,
			Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
			MethodScopes: []string{"queue/dequeue"},
		},
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	f.sign(t, event, f.authorityKey)
	if _, err := f.preparer().PrepareGrantIssue(ctx, f.request(event)); err == nil {
		t.Fatal("a grant naming a registry alias was accepted")
	}
}

// TestEntityPublishCASAndSignerBinding covers the organization/team publication
// path's concurrency and identity rules.
func TestEntityPublishCASAndSignerBinding(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	organization, err := nostrig.BuildOrganizationEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
		AuthorityRepository: f.repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{f.repository}, Policy: f.policy, PolicyEventID: f.policyEvent,
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	f.sign(t, organization, f.ownerKey)
	base := EntityPublishRequest{
		Repository: f.repository, SignedEntity: *organization,
		CommandID: strings.Repeat("9", 64), CommandSigner: f.owner,
	}

	bundle, err := f.preparer().PrepareOrganizationPublish(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if bundle.EntityEvent.ID != organization.ID || bundle.EntityEvent.Sig != organization.Sig {
		t.Fatal("organization publication altered the signed event")
	}
	if bundle.ResourceKind != ResourceKindOrganization {
		t.Fatalf("resource kind = %q", bundle.ResourceKind)
	}

	stale := base
	stale.ExpectedEventID = strings.Repeat("4", 64)
	if _, err := f.preparer().PrepareOrganizationPublish(ctx, stale); err == nil {
		t.Fatal("an expected event ID with no indexed organization was accepted")
	} else {
		var conflict *ConflictError
		if !errors.As(err, &conflict) || conflict.Reason != "stale_projection" {
			t.Fatalf("error = %v, want a stale_projection conflict", err)
		}
	}

	foreign := base
	foreign.CommandSigner = f.authority
	if _, err := f.preparer().PrepareOrganizationPublish(ctx, foreign); err == nil {
		t.Fatal("a command signed by another key was accepted")
	}

	// A team entity submitted to the organization method is refused.
	teamEvent, err := nostrig.BuildTeamEntityEvent(f.teamPayload(protocol.VisibilityPublic, 0, ""), f.at)
	if err != nil {
		t.Fatal(err)
	}
	f.sign(t, teamEvent, f.ownerKey)
	crossed := base
	crossed.SignedEntity = *teamEvent
	if _, err := f.preparer().PrepareOrganizationPublish(ctx, crossed); err == nil {
		t.Fatal("a team entity was accepted as an organization")
	}
}

// TestPublicationSlotsNeverCarryAKeyDistribution proves the last guard before a
// relay: even a hand-assembled bundle cannot publish an epoch envelope.
func TestPublicationSlotsNeverCarryAKeyDistribution(t *testing.T) {
	f := newTeamPolicyFixture(t)
	rotation := f.rotationEvent(t, 1, "", []string{f.member})
	rumor, err := nostrig.BuildTeamKeyDistributionRumor(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team, Parents: []string{rotation.ID.Hex()},
		Payload: protocol.TeamKeyDistributionV1{
			Schema: protocol.SchemaTeamKeyDistributionV1, Team: f.team, Epoch: 1,
			RotationEventID: rotation.ID.Hex(), Recipient: f.member,
			KeyCiphertext: nip44TestPayload(), NotAfter: f.at.Unix() + 600,
		},
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	f.sign(t, rumor, f.authorityKey)

	bundle := &MutationBundle{
		BundleID: "hand-assembled", Repository: f.repository, ResourceKind: ResourceKindTeamSecurity,
		Operations: []PreparedOperation{
			{Event: *rotation, LogicalOrdinal: 0},
			{Event: *rumor, LogicalOrdinal: 1},
		},
	}
	published := signedPublicationBundle(bundle)
	for _, slot := range published.Events {
		if slot.Event.ID == rumor.ID {
			t.Fatal("a key distribution reached a public publication slot")
		}
	}
	if len(published.Events) != 1 {
		t.Fatalf("published %d slots, want only the rotation", len(published.Events))
	}
}

// TestGrantGroupSurvivesJournalRoundTrip proves the durable path preserves every
// signed byte. The journal serializes a group and reloads it after a restart;
// an event whose ID or signature changed in that round trip would be published
// as a different event than the caller signed.
func TestGrantGroupSurvivesJournalRoundTrip(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPrivate, 1, strings.Repeat("3", 64))
	grant := f.grantEvent(t, f.member)
	recipients := []string{f.member}
	rotation := f.rotationEvent(t, 2, strings.Repeat("3", 64), recipients, grant.ID.Hex())
	snapshot := f.grantSnapshot(t, grant.ID.Hex(), f.authorityKey)

	request := f.request(grant)
	request.RotationEvent = rotation
	request.GrantSnapshotEvent = snapshot
	request.DistributionEvents = f.deliveryWraps(t, rotation, recipients)

	group, err := f.preparer().PrepareGrantIssue(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(group)
	if err != nil {
		t.Fatal(err)
	}

	// canonicalMutationGroup is what the journal applies on save; a JSON round
	// trip is what a restart applies on reload.
	reloaded := &MutationGroup{}
	if err := json.Unmarshal(before, reloaded); err != nil {
		t.Fatal(err)
	}
	restored, err := canonicalMutationGroup(reloaded)
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(restored)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("group changed across a journal round trip:\nbefore %s\n after %s", before, after)
	}

	signed := map[string]gonostr.Event{}
	for _, bundle := range restored.Bundles {
		for _, operation := range bundle.Operations {
			signed[operation.Event.ID.Hex()] = operation.Event
		}
		if bundle.EntityEvent != nil {
			signed[bundle.EntityEvent.ID.Hex()] = *bundle.EntityEvent
		}
		for _, auxiliary := range bundle.AuxiliaryEvents {
			signed[auxiliary.Event.ID.Hex()] = auxiliary.Event
		}
	}
	for _, original := range []*gonostr.Event{grant, rotation, snapshot} {
		restoredEvent, ok := signed[original.ID.Hex()]
		if !ok {
			t.Fatalf("event %s vanished from the reloaded group", original.ID.Hex())
		}
		if restoredEvent.Sig != original.Sig || !restoredEvent.CheckID() {
			t.Fatalf("event %s lost its identity or signature", original.ID.Hex())
		}
	}
	for _, wrap := range request.DistributionEvents {
		if _, ok := signed[wrap.ID.Hex()]; !ok {
			t.Fatalf("gift wrap %s vanished from the reloaded group", wrap.ID.Hex())
		}
	}

	// Nothing in the durable representation may carry an epoch key: the group
	// is journaled, so a leak here would persist to disk.
	//
	// The scan walks the group field by field rather than substring-scanning
	// the serialized bytes, because the group CONTAINS the distribution gift
	// wrap and that wrap's content is base64 NIP-44 ciphertext. A raw scan for
	// "nsec" read the ciphertext too, and four base64 characters spell the
	// marker by accident roughly once in a couple of hundred runs -- measured
	// here at 1-in-175, every hit inside the wrap, never on anything leaked.
	// The wrap is now exempted from the marker scan and proved opaque instead,
	// which is the stronger claim: content journaled in the clear fails whether
	// or not it happens to spell a marker. See internal/testsupport/secretscan.
	//
	// "\"key\":" is gone from the marker list because it was punctuation
	// smuggled into a substring scan to avoid matching "pubkey"; the shared
	// scan matches the field name "key" exactly instead.
	opaque := secretscan.Assert(t, after, []string{f.authorityKey.Hex(), "epoch_key", "nsec"})
	// Exactly one ciphertext field is exempt -- the single distribution wrap
	// this rotation produces. Pinning the count keeps the exemption from
	// silently widening into a hiding place.
	if opaque != 1 {
		t.Fatalf("the secret scan exempted %d ciphertext fields, want the one distribution wrap", opaque)
	}
}

func (f *teamPolicyFixture) grantSnapshotPayload(grantID string) protocol.RoleGrantSnapshotV1 {
	return protocol.RoleGrantSnapshotV1{
		Schema: protocol.SchemaRoleGrantSnapshotV1, Team: f.team, Principal: f.member,
		GrantID: grantID, State: protocol.RoleGrantActive,
		Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
		MethodScopes: []string{"task/update"}, Policy: f.policy, PolicyEventID: f.policyEvent,
		GrantOperationFrontier: []string{grantID},
	}
}

func (f *teamPolicyFixture) grantSnapshotWith(t *testing.T, payload protocol.RoleGrantSnapshotV1) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildRoleGrantSnapshotEvent(payload, f.at)
	if err != nil {
		t.Fatal(err)
	}
	return f.sign(t, event, f.authorityKey)
}

func TestGrantSnapshotMustAgreeWithOperation(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPublic, 0, "")
	grant := f.grantEvent(t, f.member)
	projScope, err := protocol.EntityCoordinate(protocol.EntityProject, f.owner, f.repository, "test-p")
	if err != nil {
		t.Fatal(err)
	}
	appCoord, err := protocol.EntityCoordinate(protocol.EntityAppRegistration, f.owner, f.repository, "test-app")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("matching snapshot accepted", func(t *testing.T) {
		snapshot := f.grantSnapshot(t, grant.ID.Hex(), f.authorityKey)
		request := f.request(grant)
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err != nil {
			t.Fatalf("a matching snapshot was refused: %v", err)
		}
	})

	t.Run("principal differs", func(t *testing.T) {
		payload := f.grantSnapshotPayload(grant.ID.Hex())
		payload.Principal = f.device
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(grant)
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
			t.Fatal("a snapshot with different principal was accepted")
		}
	})

	t.Run("roles differ", func(t *testing.T) {
		payload := f.grantSnapshotPayload(grant.ID.Hex())
		payload.Roles = []protocol.GrantRole{protocol.GrantRoleTeamMember, protocol.GrantRoleTeamLead}
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(grant)
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
			t.Fatal("a snapshot with different roles was accepted")
		}
	})

	t.Run("repository scopes differ", func(t *testing.T) {
		payload := f.grantSnapshotPayload(grant.ID.Hex())
		payload.RepositoryScopes = []string{"30617:" + strings.Repeat("d", 64) + ":other"}
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(grant)
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
			t.Fatal("a snapshot with different repository scopes was accepted")
		}
	})

	t.Run("method scopes differ", func(t *testing.T) {
		payload := f.grantSnapshotPayload(grant.ID.Hex())
		payload.MethodScopes = []string{"task/delete"}
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(grant)
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
			t.Fatal("a snapshot with different method scopes was accepted")
		}
	})

	t.Run("task scopes differ", func(t *testing.T) {
		payload := f.grantSnapshotPayload(grant.ID.Hex())
		payload.TaskScopes = []string{"30617:" + strings.Repeat("a", 64) + ":"}
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(grant)
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
			t.Fatal("a snapshot with different task scopes was accepted")
		}
	})

	t.Run("project scopes differ", func(t *testing.T) {
		payload := f.grantSnapshotPayload(grant.ID.Hex())
		payload.ProjectScopes = []string{projScope}
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(grant)
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
			t.Fatal("a snapshot with different project scopes was accepted")
		}
	})

	t.Run("app differs", func(t *testing.T) {
		payload := f.grantSnapshotPayload(grant.ID.Hex())
		payload.Schema = protocol.SchemaRoleGrantSnapshotV3
		payload.Roles = []protocol.GrantRole{protocol.GrantRoleIntegrationBot}
		payload.App = &protocol.GrantAppInstallationV1{
			AppCoordinate:    appCoord,
			AppEventID:       strings.Repeat("f", 64),
			ScopeProfiles:    []protocol.AppScopeProfile{protocol.AppScopeTaskWrite},
			ChallengeEventID: strings.Repeat("c", 64),
			InstallerPubKey:  f.owner,
		}
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(grant)
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
			t.Fatal("a snapshot with mismatched app was accepted")
		}
	})
}

func TestAggregatedSnapshotAgreement(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPublic, 0, "")
	projScope, err := protocol.EntityCoordinate(protocol.EntityProject, f.owner, f.repository, "test-p")
	if err != nil {
		t.Fatal(err)
	}
	appCoord, err := protocol.EntityCoordinate(protocol.EntityAppRegistration, f.owner, f.repository, "test-app")
	if err != nil {
		t.Fatal(err)
	}
	grantID := strings.Repeat("a", 64)

	prove := func(t *testing.T, name string, modify func(payload *protocol.RoleGrantSnapshotV1)) {
		t.Run(name, func(t *testing.T) {
			grant := f.grantEvent(t, f.member)
			payload := f.grantSnapshotPayload(grant.ID.Hex())
			modify(&payload)
			snapshot := f.grantSnapshotWith(t, payload)
			request := f.request(grant)
			request.GrantSnapshotEvent = snapshot
			if _, err := f.preparer().PrepareGrantIssue(ctx, request); err == nil {
				t.Fatal("divergent snapshot was accepted — agreement check is missing")
			}
		})
	}

	prove(t, "principal", func(p *protocol.RoleGrantSnapshotV1) { p.Principal = f.device })
	prove(t, "roles", func(p *protocol.RoleGrantSnapshotV1) { p.Roles = append(p.Roles, protocol.GrantRoleTeamLead) })
	prove(t, "repository scopes", func(p *protocol.RoleGrantSnapshotV1) {
		p.RepositoryScopes = []string{"30617:" + strings.Repeat("d", 64) + ":other"}
	})
	prove(t, "project scopes", func(p *protocol.RoleGrantSnapshotV1) {
		p.ProjectScopes = []string{projScope}
	})
	prove(t, "task scopes", func(p *protocol.RoleGrantSnapshotV1) {
		p.TaskScopes = []string{"30617:" + strings.Repeat("a", 64) + ":"}
	})
	prove(t, "method scopes", func(p *protocol.RoleGrantSnapshotV1) {
		p.MethodScopes = []string{"task/delete"}
	})
	prove(t, "app", func(p *protocol.RoleGrantSnapshotV1) {
		p.Schema = protocol.SchemaRoleGrantSnapshotV3
		p.Roles = []protocol.GrantRole{protocol.GrantRoleIntegrationBot}
		p.App = &protocol.GrantAppInstallationV1{
			AppCoordinate:    appCoord,
			AppEventID:       strings.Repeat("f", 64),
			ScopeProfiles:    []protocol.AppScopeProfile{protocol.AppScopeTaskWrite},
			ChallengeEventID: strings.Repeat("c", 64),
			InstallerPubKey:  f.owner,
		}
	})

	t.Run("revoke grant id differs", func(t *testing.T) {
		revoke, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
			Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team,
			Parents: []string{grantID},
			Payload: protocol.SecurityRevokeOperationV1{
				Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: grantID,
			},
		}, f.at)
		if err != nil {
			t.Fatal(err)
		}
		f.sign(t, revoke, f.authorityKey)
		payload := f.grantSnapshotPayload(revoke.ID.Hex())
		payload.GrantID = strings.Repeat("b", 64)
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(revoke)
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantRevoke(ctx, request); err == nil {
			t.Fatal("a revoke snapshot with mismatched grant ID was accepted")
		}
	})

	t.Run("revoke grant id matches is allowed", func(t *testing.T) {
		revoke, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
			Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team,
			Parents: []string{grantID},
			Payload: protocol.SecurityRevokeOperationV1{
				Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: grantID,
			},
		}, f.at)
		if err != nil {
			t.Fatal(err)
		}
		f.sign(t, revoke, f.authorityKey)
		payload := f.grantSnapshotPayload(revoke.ID.Hex())
		payload.GrantID = grantID
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(revoke)
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantRevoke(ctx, request); err != nil {
			t.Fatalf("a matching revoke snapshot was refused: %v", err)
		}
	})
}

func TestSnapshotRefusalTypedCodes(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPublic, 0, "")
	grant := f.grantEvent(t, f.member)
	projScope, err := protocol.EntityCoordinate(protocol.EntityProject, f.owner, f.repository, "test-p")
	if err != nil {
		t.Fatal(err)
	}

	prove := func(t *testing.T, label string, wantReason SnapshotReason, modify func(payload *protocol.RoleGrantSnapshotV1)) {
		t.Helper()
		payload := f.grantSnapshotPayload(grant.ID.Hex())
		modify(&payload)
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(grant)
		request.GrantSnapshotEvent = snapshot
		_, err := f.preparer().PrepareGrantIssue(ctx, request)
		if err == nil {
			t.Fatalf("%s: snapshot was accepted — typed code absent", label)
		}
		got := SnapshotRefusalReason(err)
		if got != wantReason {
			t.Fatalf("%s: SnapshotRefusalReason = %q, want %q", label, got, wantReason)
		}
	}

	t.Run("principal mismatch", func(t *testing.T) {
		prove(t, "principal", SnapshotReasonPrincipal, func(p *protocol.RoleGrantSnapshotV1) { p.Principal = f.device })
	})
	t.Run("roles mismatch", func(t *testing.T) {
		prove(t, "roles", SnapshotReasonRoles, func(p *protocol.RoleGrantSnapshotV1) { p.Roles = append(p.Roles, protocol.GrantRoleTeamLead) })
	})
	t.Run("repository scopes mismatch", func(t *testing.T) {
		prove(t, "repo_scopes", SnapshotReasonRepositoryScopes, func(p *protocol.RoleGrantSnapshotV1) {
			p.RepositoryScopes = []string{"30617:" + strings.Repeat("d", 64) + ":other"}
		})
	})
	t.Run("project scopes mismatch", func(t *testing.T) {
		prove(t, "project_scopes", SnapshotReasonProjectScopes, func(p *protocol.RoleGrantSnapshotV1) {
			p.ProjectScopes = []string{projScope}
		})
	})
	t.Run("task scopes mismatch", func(t *testing.T) {
		prove(t, "task_scopes", SnapshotReasonTaskScopes, func(p *protocol.RoleGrantSnapshotV1) {
			p.TaskScopes = []string{"30617:" + strings.Repeat("a", 64) + ":"}
		})
	})
	t.Run("method scopes mismatch", func(t *testing.T) {
		prove(t, "method_scopes", SnapshotReasonMethodScopes, func(p *protocol.RoleGrantSnapshotV1) {
			p.MethodScopes = []string{"task/delete"}
		})
	})

	t.Run("revoke grant id mismatch", func(t *testing.T) {
		revoke, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
			Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team,
			Parents: []string{strings.Repeat("a", 64)},
			Payload: protocol.SecurityRevokeOperationV1{
				Schema: protocol.SchemaSecurityRevokeV1, Team: f.team, GrantID: strings.Repeat("a", 64),
			},
		}, f.at)
		if err != nil {
			t.Fatal(err)
		}
		f.sign(t, revoke, f.authorityKey)
		payload := f.grantSnapshotPayload(revoke.ID.Hex())
		payload.GrantID = strings.Repeat("b", 64)
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(revoke)
		request.GrantSnapshotEvent = snapshot
		_, err = f.preparer().PrepareGrantRevoke(ctx, request)
		if err == nil {
			t.Fatal("grant id mismatch was accepted")
		}
		if got := SnapshotRefusalReason(err); got != SnapshotReasonRevokeGrantID {
			t.Fatalf("SnapshotRefusalReason = %q, want %q", got, SnapshotReasonRevokeGrantID)
		}
	})
}

func (f *teamPolicyFixture) delegateEvent(t *testing.T, principal string, parentGrantID string, parents ...string) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team, Parents: sortedCopy(append([]string{parentGrantID}, parents...)),
		Payload: protocol.SecurityDelegateOperationV1{
			Schema: protocol.SchemaSecurityDelegateV1, Team: f.team, Principal: principal,
			ParentGrantID: parentGrantID,
			Roles:         []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
			MethodScopes: []string{"task/update"},
		},
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	return f.sign(t, event, f.authorityKey)
}

func (f *teamPolicyFixture) committedGrantFromDelegate(t *testing.T, delegate *gonostr.Event) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team, Parents: []string{delegate.ID.Hex()},
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: f.team, Principal: f.member,
			Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
			MethodScopes: []string{"task/update"},
		},
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	return f.sign(t, event, f.authorityKey)
}

// TestDelegateSnapshotMustAgreeWithOperation proves validateGrantSnapshotAgreement
// covers the delegate code path. It mirrors TestGrantSnapshotMustAgreeWithOperation
// but exercises the SecurityDelegateOperationV1 branch.
func TestDelegateSnapshotMustAgreeWithOperation(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPublic, 0, "")
	parentGrantID := strings.Repeat("b", 64)
	delegate := f.delegateEvent(t, f.member, parentGrantID)
	committed := f.committedGrantFromDelegate(t, delegate)
	projScope, err := protocol.EntityCoordinate(protocol.EntityProject, f.owner, f.repository, "test-p")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("matching snapshot accepted", func(t *testing.T) {
		snapshot := f.grantSnapshot(t, committed.ID.Hex(), f.authorityKey)
		request := f.request(delegate)
		request.GrantEvent = committed
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantDelegate(ctx, request); err != nil {
			t.Fatalf("a matching delegate snapshot was refused: %v", err)
		}
	})

	t.Run("principal differs", func(t *testing.T) {
		payload := f.grantSnapshotPayload(committed.ID.Hex())
		payload.Principal = f.device
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(delegate)
		request.GrantEvent = committed
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantDelegate(ctx, request); err == nil {
			t.Fatal("a delegate snapshot with different principal was accepted")
		}
	})

	t.Run("roles differ", func(t *testing.T) {
		payload := f.grantSnapshotPayload(committed.ID.Hex())
		payload.Roles = []protocol.GrantRole{protocol.GrantRoleTeamMember, protocol.GrantRoleTeamLead}
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(delegate)
		request.GrantEvent = committed
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantDelegate(ctx, request); err == nil {
			t.Fatal("a delegate snapshot with different roles was accepted")
		}
	})

	t.Run("repository scopes differ", func(t *testing.T) {
		payload := f.grantSnapshotPayload(committed.ID.Hex())
		payload.RepositoryScopes = []string{"30617:" + strings.Repeat("d", 64) + ":other"}
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(delegate)
		request.GrantEvent = committed
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantDelegate(ctx, request); err == nil {
			t.Fatal("a delegate snapshot with different repository scopes was accepted")
		}
	})

	t.Run("method scopes differ", func(t *testing.T) {
		payload := f.grantSnapshotPayload(committed.ID.Hex())
		payload.MethodScopes = []string{"task/delete"}
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(delegate)
		request.GrantEvent = committed
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantDelegate(ctx, request); err == nil {
			t.Fatal("a delegate snapshot with different method scopes was accepted")
		}
	})

	t.Run("task scopes differ", func(t *testing.T) {
		payload := f.grantSnapshotPayload(committed.ID.Hex())
		payload.TaskScopes = []string{"30617:" + strings.Repeat("a", 64) + ":"}
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(delegate)
		request.GrantEvent = committed
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantDelegate(ctx, request); err == nil {
			t.Fatal("a delegate snapshot with different task scopes was accepted")
		}
	})

	t.Run("project scopes differ", func(t *testing.T) {
		payload := f.grantSnapshotPayload(committed.ID.Hex())
		payload.ProjectScopes = []string{projScope}
		snapshot := f.grantSnapshotWith(t, payload)
		request := f.request(delegate)
		request.GrantEvent = committed
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantDelegate(ctx, request); err == nil {
			t.Fatal("a delegate snapshot with different project scopes was accepted")
		}
	})

	t.Run("delegate has no App axis", func(t *testing.T) {
		// SecurityDelegateOperationV1 has no App field, unlike
		// SecurityGrantOperationV1. The agreement check in
		// validateGrantSnapshotAgreement skips App for delegates. A matching
		// snapshot without App is accepted here; the grant App mismatch test
		// in TestGrantSnapshotMustAgreeWithOperation proves the grant path
		// does check App. This test is the positive assertion that delegates
		// skip it.
		snapshot := f.grantSnapshot(t, committed.ID.Hex(), f.authorityKey)
		request := f.request(delegate)
		request.GrantEvent = committed
		request.GrantSnapshotEvent = snapshot
		if _, err := f.preparer().PrepareGrantDelegate(ctx, request); err != nil {
			t.Fatalf("a matching delegate snapshot was refused: %v", err)
		}
	})
}

// TestAggregatedDelegateSnapshotAgreement mirrors TestAggregatedSnapshotAgreement
// for the delegate path, proving each axis of disagreement is caught.
func TestAggregatedDelegateSnapshotAgreement(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPublic, 0, "")
	projScope, err := protocol.EntityCoordinate(protocol.EntityProject, f.owner, f.repository, "test-p")
	if err != nil {
		t.Fatal(err)
	}
	parentGrantID := strings.Repeat("b", 64)
	delegate := f.delegateEvent(t, f.member, parentGrantID)
	committed := f.committedGrantFromDelegate(t, delegate)

	prove := func(t *testing.T, name string, modify func(payload *protocol.RoleGrantSnapshotV1)) {
		t.Run(name, func(t *testing.T) {
			payload := f.grantSnapshotPayload(committed.ID.Hex())
			modify(&payload)
			snapshot := f.grantSnapshotWith(t, payload)
			request := f.request(delegate)
			request.GrantEvent = committed
			request.GrantSnapshotEvent = snapshot
			if _, err := f.preparer().PrepareGrantDelegate(ctx, request); err == nil {
				t.Fatal("divergent delegate snapshot was accepted — agreement check is missing")
			}
		})
	}

	prove(t, "principal", func(p *protocol.RoleGrantSnapshotV1) { p.Principal = f.device })
	prove(t, "roles", func(p *protocol.RoleGrantSnapshotV1) { p.Roles = append(p.Roles, protocol.GrantRoleTeamLead) })
	prove(t, "repository scopes", func(p *protocol.RoleGrantSnapshotV1) {
		p.RepositoryScopes = []string{"30617:" + strings.Repeat("d", 64) + ":other"}
	})
	prove(t, "project scopes", func(p *protocol.RoleGrantSnapshotV1) {
		p.ProjectScopes = []string{projScope}
	})
	prove(t, "task scopes", func(p *protocol.RoleGrantSnapshotV1) {
		p.TaskScopes = []string{"30617:" + strings.Repeat("a", 64) + ":"}
	})
	prove(t, "method scopes", func(p *protocol.RoleGrantSnapshotV1) {
		p.MethodScopes = []string{"task/delete"}
	})
}

// TestDelegateIngestionHappyPath proves a valid delegate operation ingests
// successfully through PrepareGrantDelegate with all expected publication slots.
func TestDelegateIngestionHappyPath(t *testing.T) {
	ctx := context.Background()
	f := newTeamPolicyFixture(t)
	f.withTeam(t, protocol.VisibilityPublic, 0, "")
	parentGrantID := strings.Repeat("b", 64)
	delegate := f.delegateEvent(t, f.member, parentGrantID)
	committed := f.committedGrantFromDelegate(t, delegate)
	snapshot := f.grantSnapshot(t, committed.ID.Hex(), f.authorityKey)

	request := f.request(delegate)
	request.GrantEvent = committed
	request.GrantSnapshotEvent = snapshot

	group, err := f.preparer().PrepareGrantDelegate(ctx, request)
	if err != nil {
		t.Fatalf("valid delegate workflow refused: %v", err)
	}
	if group.Kind != MutationGroupGrantDelegate {
		t.Fatalf("group kind = %q, want grant_delegate", group.Kind)
	}
	// Expect three bundles: primary (delegate), committed grant, snapshot.
	if len(group.Bundles) != 3 {
		t.Fatalf("group has %d bundles, want 3 (delegate, grant, snapshot)", len(group.Bundles))
	}
	if group.Bundles[0].Operations[0].Event.ID != delegate.ID {
		t.Fatal("the primary bundle is not the delegate event")
	}
	if group.Bundles[1].Operations[0].Event.ID != committed.ID {
		t.Fatal("the second bundle is not the committed grant")
	}
	if group.Bundles[2].EntityEvent.ID != snapshot.ID {
		t.Fatal("the third bundle is not the grant snapshot")
	}
}
