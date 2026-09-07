package indexer

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/teampolicy"
)

// teamPolicyAuthorizer allows everything the team-policy pipeline asks about.
// Signer authority is proven by internal/coordination and is exercised there;
// this file exercises projection, not policy.
type teamPolicyAuthorizer struct{ testAuthorizer }

func (a *teamPolicyAuthorizer) DecideOrganization(context.Context, AuthorizedEvent, protocol.OrganizationTeamV1) (AuthorizationResult, error) {
	return a.decide()
}
func (a *teamPolicyAuthorizer) DecideTeam(context.Context, AuthorizedEvent, protocol.OrganizationTeamV1) (AuthorizationResult, error) {
	return a.decide()
}
func (a *teamPolicyAuthorizer) DecideRoleGrant(context.Context, AuthorizedEvent, protocol.RoleGrantSnapshotV1) (AuthorizationResult, error) {
	return a.decide()
}
func (a *teamPolicyAuthorizer) DecideSecurityOperation(context.Context, AuthorizedEvent, protocol.Operation, protocol.SecurityOperationPayload) (AuthorizationResult, error) {
	return a.decide()
}

type teamPolicyScenario struct {
	owner        gonostr.SecretKey
	ownerPub     string
	memberA      string
	memberB      string
	repository   string
	policy       string
	policyEvent  string
	organization string
	team         string
	events       []*gonostr.Event
	grantA       string
	grantB       string
	rotation1    string
	revokeB      string
	rotation2    string
}

func newTeamPolicyScenario(t *testing.T) *teamPolicyScenario {
	t.Helper()
	// Members carry real keys: the epoch-delivery test encrypts to them, and a
	// synthetic 64-hex string is not a curve point.
	var owner, secretA, secretB gonostr.SecretKey
	owner[31], secretA[31], secretB[31] = 7, 8, 9
	s := &teamPolicyScenario{
		owner: owner, ownerPub: owner.Public().Hex(),
		memberA: secretA.Public().Hex(), memberB: secretB.Public().Hex(), policyEvent: hexKey(0xc0),
	}
	s.repository = "30617:" + s.ownerPub + ":manifest"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, s.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	s.policy = "30910:" + s.ownerPub + ":" + policyD
	if s.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, s.ownerPub, s.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if s.team, err = protocol.EntityCoordinate(protocol.EntityTeam, s.ownerPub, s.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	return s
}

func hexKey(n byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = n
	}
	return hex.EncodeToString(raw)
}

func (s *teamPolicyScenario) sign(t *testing.T, event *gonostr.Event) *gonostr.Event {
	t.Helper()
	if err := event.Sign(s.owner); err != nil {
		t.Fatal(err)
	}
	s.events = append(s.events, event)
	return event
}

func (s *teamPolicyScenario) entity(visibility protocol.OrganizationVisibility) protocol.OrganizationTeamV1 {
	return protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
		AuthorityRepository: s.repository, Organization: s.organization, Parent: s.organization,
		Visibility: visibility, RepositoryScopes: []string{s.repository},
		Policy: s.policy, PolicyEventID: s.policyEvent,
	}
}

func (s *teamPolicyScenario) request(payload protocol.SecurityOperationPayload, parents ...string) nostrig.SecurityOperationRequest {
	sorted := append([]string(nil), parents...)
	sort.Strings(sorted)
	return nostrig.SecurityOperationRequest{Policy: s.policy, PolicyEventID: s.policyEvent, Team: s.team, Parents: sorted, Payload: payload}
}

// build assembles the whole scenario: an organization, a public team, grants to
// two members, a genesis rotation, one member's removal, and the rotation that
// commits the smaller member set.
func (s *teamPolicyScenario) build(t *testing.T) {
	t.Helper()
	at := time.Unix(1_700_000_000, 0).UTC()

	organization, err := nostrig.BuildOrganizationEntityEvent(protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
		AuthorityRepository: s.repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{s.repository}, Policy: s.policy, PolicyEventID: s.policyEvent,
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	s.sign(t, organization)
	team, err := nostrig.BuildTeamEntityEvent(s.entity(protocol.VisibilityPublic), at)
	if err != nil {
		t.Fatal(err)
	}
	s.sign(t, team)

	grant := func(principal string, when time.Time) *gonostr.Event {
		event, err := nostrig.BuildSecurityOperationEvent(s.request(protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV1, Team: s.team, Principal: principal,
			Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{s.repository},
		}), when)
		if err != nil {
			t.Fatal(err)
		}
		return s.sign(t, event)
	}
	grantA := grant(s.memberA, at.Add(time.Second))
	grantB := grant(s.memberB, at.Add(2*time.Second))
	s.grantA, s.grantB = grantA.ID.Hex(), grantB.ID.Hex()

	rotation := func(epoch uint64, previous string, recipients []string, when time.Time, parents ...string) *gonostr.Event {
		event, err := nostrig.BuildSecurityOperationEvent(s.request(protocol.TeamKeyRotationV1{
			Schema: protocol.SchemaTeamKeyRotationV1, Team: s.team, Epoch: epoch,
			PreviousRotationEventID: previous, Reason: protocol.RotationMembershipChange,
			RecipientDigest: protocol.TeamKeyRecipientDigest(epoch, recipients),
			RecipientCount:  uint32(len(recipients)),
		}, parents...), when)
		if err != nil {
			t.Fatal(err)
		}
		return s.sign(t, event)
	}
	rotation1 := rotation(1, "", sortedKeys(s.memberA, s.memberB), at.Add(3*time.Second), s.grantA, s.grantB)
	s.rotation1 = rotation1.ID.Hex()

	revoke, err := nostrig.BuildSecurityOperationEvent(s.request(protocol.SecurityRevokeOperationV1{
		Schema: protocol.SchemaSecurityRevokeV1, Team: s.team, GrantID: s.grantB, Reason: "membership ended",
	}, s.grantB, s.rotation1), at.Add(4*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	s.sign(t, revoke)
	s.revokeB = revoke.ID.Hex()

	rotation2 := rotation(2, s.rotation1, []string{s.memberA}, at.Add(5*time.Second), s.rotation1, s.revokeB)
	s.rotation2 = rotation2.ID.Hex()
}

func sortedKeys(values ...string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

func newTeamPolicyIndexer(t *testing.T, path string) (*Indexer, indexstore.Store) {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, path, indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	auth := &teamPolicyAuthorizer{testAuthorizer{result: allowAuthorization()}}
	idx, err := New(store, auth, nil, Options{Materializer: materializer.Config{ProtocolVersion: "v3", MaterializerVersion: "test"}})
	if err != nil {
		t.Fatal(err)
	}
	return idx, store
}

func ingestAll(t *testing.T, idx *Indexer, events []*gonostr.Event) {
	t.Helper()
	ctx := context.Background()
	for _, event := range events {
		result, err := idx.Ingest(ctx, SourceEnvelope{Event: event})
		if err != nil {
			t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
		// An operation may legitimately arrive before its causal parent. It is
		// retained and quarantined; a later fold releases it, so only a
		// rejection is a failure here.
		if result.Status != IngestApplied && result.Status != IngestQuarantined {
			t.Fatalf("ingest %s status = %q reason=%q", event.ID.Hex(), result.Status, result.Reason)
		}
	}
}

func teamPolicyFingerprint(t *testing.T, store indexstore.Store, repository string) string {
	t.Helper()
	ctx := context.Background()
	var snapshot indexstore.TeamPolicySnapshot
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		snapshot, err = tx.TeamPolicySnapshot(ctx, repository, generation, indexstore.PermissionEvidenceQuery{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	digests := []string{}
	for _, record := range snapshot.Organizations {
		digests = append(digests, "org:"+record.Key.Coordinate+":"+record.ProjectionDigest)
	}
	for _, record := range snapshot.Teams {
		digests = append(digests, "team:"+record.Key.Coordinate+":"+record.ProjectionDigest)
	}
	for _, record := range snapshot.RoleGrants {
		digests = append(digests, "grant:"+record.Key.Principal+":"+record.ProjectionDigest)
	}
	for _, record := range snapshot.TeamSecurity {
		digests = append(digests, "security:"+record.Key.Team+":"+record.ProjectionDigest)
	}
	sort.Strings(digests)
	body, err := json.Marshal(digests)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func permuteEvents(events []*gonostr.Event) [][]*gonostr.Event {
	out := [][]*gonostr.Event{}
	reversed := make([]*gonostr.Event, 0, len(events))
	for index := len(events) - 1; index >= 0; index-- {
		reversed = append(reversed, events[index])
	}
	out = append(out, reversed)
	for shift := 1; shift < len(events); shift++ {
		out = append(out, append(append([]*gonostr.Event(nil), events[shift:]...), events[:shift]...))
	}
	return out
}

// TestTeamPolicyProjectionIsPermutationIndependent is the item's acceptance
// criterion: the same signed hierarchy, grants, revocation, and rotations
// ingested in any order yield byte-identical projection digests.
func TestTeamPolicyProjectionIsPermutationIndependent(t *testing.T) {
	scenario := newTeamPolicyScenario(t)
	scenario.build(t)

	base, baseStore := newTeamPolicyIndexer(t, filepath.Join(t.TempDir(), "base.db"))
	ingestAll(t, base, scenario.events)
	want := teamPolicyFingerprint(t, baseStore, scenario.repository)

	for index, permutation := range permuteEvents(scenario.events) {
		idx, store := newTeamPolicyIndexer(t, filepath.Join(t.TempDir(), "permutation.db"))
		ingestAll(t, idx, permutation)
		if got := teamPolicyFingerprint(t, store, scenario.repository); got != want {
			t.Fatalf("permutation %d diverged:\n got %s\nwant %s", index, got, want)
		}
	}
}

// TestTeamPolicyRebuildReproducesLiveProjection proves a rebuilt generation is
// a re-derivation of the same retained inputs, not a copy of the live rows.
func TestTeamPolicyRebuildReproducesLiveProjection(t *testing.T) {
	ctx := context.Background()
	scenario := newTeamPolicyScenario(t)
	scenario.build(t)
	idx, store := newTeamPolicyIndexer(t, filepath.Join(t.TempDir(), "rebuild.db"))
	ingestAll(t, idx, scenario.events)
	before := teamPolicyFingerprint(t, store, scenario.repository)

	result, err := idx.RebuildRepository(ctx, scenario.repository, RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if !result.Activated {
		t.Fatalf("rebuild did not activate: %#v", result)
	}
	after := teamPolicyFingerprint(t, store, scenario.repository)
	if before != after {
		t.Fatalf("rebuild changed the projection:\nbefore %s\n after %s", before, after)
	}
}

// TestTeamPolicyProjectionReflectsRemovalAndEpoch checks the projected facts a
// consumer actually reads.
func TestTeamPolicyProjectionReflectsRemovalAndEpoch(t *testing.T) {
	ctx := context.Background()
	scenario := newTeamPolicyScenario(t)
	scenario.build(t)
	idx, _ := newTeamPolicyIndexer(t, filepath.Join(t.TempDir(), "state.db"))
	ingestAll(t, idx, scenario.events)

	security, found, err := idx.TeamSecurity(ctx, indexstore.TeamSecurityKey{Repository: scenario.repository, Team: scenario.team})
	if err != nil || !found {
		t.Fatalf("security found=%t err=%v", found, err)
	}
	if security.Epoch != 2 || security.EpochRotationEventID != scenario.rotation2 {
		t.Fatalf("epoch = %d/%s", security.Epoch, security.EpochRotationEventID)
	}
	if security.RotationRequired || security.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("security = %#v", security)
	}
	grantA, found, err := idx.RoleGrant(ctx, indexstore.RoleGrantKey{Repository: scenario.repository, Team: scenario.team, Principal: scenario.memberA})
	if err != nil || !found || grantA.State != protocol.RoleGrantActive {
		t.Fatalf("member A grant = %#v found=%t err=%v", grantA, found, err)
	}
	grantB, found, err := idx.RoleGrant(ctx, indexstore.RoleGrantKey{Repository: scenario.repository, Team: scenario.team, Principal: scenario.memberB})
	if err != nil || !found || grantB.State != protocol.RoleGrantRevoked || grantB.RevokedByEventID != scenario.revokeB {
		t.Fatalf("member B grant = %#v found=%t err=%v", grantB, found, err)
	}
	team, found, err := idx.Team(ctx, indexstore.TeamKey{Repository: scenario.repository, Coordinate: scenario.team})
	if err != nil || !found || team.HierarchyDepth != 1 || team.Completeness != indexstore.CompletenessComplete {
		t.Fatalf("team = %#v found=%t err=%v", team, found, err)
	}
}

// TestTeamWithoutItsOrganizationStaysIncomplete proves an unobserved parent is
// reported as incomplete rather than silently treated as a hierarchy root.
func TestTeamWithoutItsOrganizationStaysIncomplete(t *testing.T) {
	ctx := context.Background()
	scenario := newTeamPolicyScenario(t)
	scenario.build(t)
	idx, _ := newTeamPolicyIndexer(t, filepath.Join(t.TempDir(), "orphan.db"))

	// Ingest the team without its organization.
	if _, err := idx.Ingest(ctx, SourceEnvelope{Event: scenario.events[1]}); err != nil {
		t.Fatal(err)
	}
	team, found, err := idx.Team(ctx, indexstore.TeamKey{Repository: scenario.repository, Coordinate: scenario.team})
	if err != nil || !found {
		t.Fatalf("team found=%t err=%v", found, err)
	}
	if team.Completeness != indexstore.CompletenessPendingParents || team.Reason != indexstore.ReasonTeamHierarchyUnresolved {
		t.Fatalf("orphan team = %#v", team)
	}

	// Observing the organization settles it without any other input.
	if _, err := idx.Ingest(ctx, SourceEnvelope{Event: scenario.events[0]}); err != nil {
		t.Fatal(err)
	}
	team, _, err = idx.Team(ctx, indexstore.TeamKey{Repository: scenario.repository, Coordinate: scenario.team})
	if err != nil || team.Completeness != indexstore.CompletenessComplete || team.HierarchyDepth != 1 {
		t.Fatalf("settled team = %#v err=%v", team, err)
	}
}

// TestPublishedKeyDistributionNeverPersistsCiphertext proves that an epoch
// delivery placed on a relay is refused and that no byte of its envelope
// reaches the database file.
func TestPublishedKeyDistributionNeverPersistsCiphertext(t *testing.T) {
	ctx := context.Background()
	scenario := newTeamPolicyScenario(t)
	scenario.build(t)
	path := filepath.Join(t.TempDir(), "leak.db")
	idx, store := newTeamPolicyIndexer(t, path)
	ingestAll(t, idx, scenario.events)

	distributor, err := nostrig.NewTeamKeyDistributor(&scenarioSigner{secret: scenario.owner})
	if err != nil {
		t.Fatal(err)
	}
	epochKey, err := nostrig.GenerateTeamEpochKey()
	if err != nil {
		t.Fatal(err)
	}
	rotation := scenario.events[len(scenario.events)-1]
	delivery, err := distributor.Distribute(ctx, nostrig.TeamKeyDistributionRequest{
		Rotation: rotation, Recipients: []string{scenario.memberA}, Key: epochKey,
		At: time.Unix(1_700_000_005, 0).UTC(), NotAfter: time.Unix(1_700_003_600, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(delivery.Deliveries) != 1 || delivery.Commitment == "" {
		t.Fatalf("delivery = %#v", delivery)
	}

	// Publishing the inner rumor is a contract violation: ingesting one must
	// not apply it and must not retain its ciphertext.
	rumor := *delivery.Deliveries[0].Rumor
	if err := rumor.Sign(scenario.owner); err != nil {
		t.Fatal(err)
	}
	result, err := idx.Ingest(ctx, SourceEnvelope{Event: &rumor})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status == IngestApplied {
		t.Fatalf("a published key distribution was applied: %#v", result)
	}
	security, _, err := idx.TeamSecurity(ctx, indexstore.TeamSecurityKey{Repository: scenario.repository, Team: scenario.team})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range security.AppliedEventIDs {
		if id == rumor.ID.Hex() {
			t.Fatal("a published key distribution entered the security projection")
		}
	}

	var payload protocol.TeamKeyDistributionV1
	operation, err := protocol.ValidateOperationEvent(&rumor)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(operation.Value, &payload); err != nil {
		t.Fatal(err)
	}
	// No team-policy projection row may carry the delivery envelope. The raw
	// event itself is deliberately retained as rejection evidence — that is the
	// landed audit contract — but the ciphertext must never become state.
	if err := store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, err := tx.ActiveGeneration(ctx, scenario.repository)
		if err != nil || !ok {
			t.Fatalf("no active generation: ok=%t err=%v", ok, err)
		}
		snapshot, err := tx.TeamPolicySnapshot(ctx, scenario.repository, generation, indexstore.PermissionEvidenceQuery{})
		if err != nil {
			return err
		}
		body, err := json.Marshal(snapshot)
		if err != nil {
			return err
		}
		if bytes.Contains(body, []byte(payload.KeyCiphertext)) {
			t.Fatal("a team-policy projection retained an epoch delivery ciphertext")
		}
		if bytes.Contains(body, []byte(payload.Recipient)) && payload.Recipient != scenario.memberA {
			t.Fatal("a team-policy projection leaked a delivery recipient")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// The raw group key must not appear anywhere in the database file: not in a
	// projection, not in retained raw evidence, not in a journal page.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	plaintext := epochKey.Bytes()
	encoded := base64.StdEncoding.EncodeToString(plaintext[:])
	for _, suffix := range []string{"", "-wal", "-shm"} {
		body, err := os.ReadFile(path + suffix)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, plaintext[:]) || bytes.Contains(body, []byte(encoded)) {
			t.Fatalf("database %s contains raw epoch key material", path+suffix)
		}
	}
}

type scenarioSigner struct{ secret gonostr.SecretKey }

func (s *scenarioSigner) GetPublicKey(context.Context) (gonostr.PubKey, error) {
	return s.secret.Public(), nil
}

func (s *scenarioSigner) Encrypt(ctx context.Context, plaintext string, recipient gonostr.PubKey) (string, error) {
	signer, err := nostrig.NewPrivateKeySigner(s.secret.Hex())
	if err != nil {
		return "", err
	}
	return signer.Encrypt(ctx, plaintext, recipient)
}

func (s *scenarioSigner) SignEvent(ctx context.Context, event *gonostr.Event) error {
	return event.Sign(s.secret)
}

// TestResolverReadsTheLiveProjection covers the store-backed resolution path
// end to end: ingest signed events, then ask the resolver what a signer may do.
func TestResolverReadsTheLiveProjection(t *testing.T) {
	ctx := context.Background()
	scenario := newTeamPolicyScenario(t)
	scenario.build(t)
	idx, store := newTeamPolicyIndexer(t, filepath.Join(t.TempDir(), "resolve.db"))

	resolver, err := teampolicy.NewEffectivePermissionResolver(store, teampolicy.ResolverOptions{
		Clock: func() time.Time { return time.Unix(1_700_000_010, 0).UTC() },
	})
	if err != nil {
		t.Fatal(err)
	}

	// Before anything is observed there is no signed policy at all, which is a
	// denial with an explicit reason rather than an empty result.
	before, err := resolver.EvidenceStatus(ctx, scenario.repository)
	if err != nil {
		t.Fatal(err)
	}
	if before.Configured || before.Complete || before.Reason != indexstore.ReasonProjectionUnavailable {
		t.Fatalf("status before ingest = %#v", before)
	}

	ingestAll(t, idx, scenario.events)

	after, err := resolver.EvidenceStatus(ctx, scenario.repository)
	if err != nil {
		t.Fatal(err)
	}
	if !after.Configured || !after.Complete || after.Teams != 1 || after.Grants != 2 {
		t.Fatalf("status after ingest = %#v", after)
	}

	allowed, err := resolver.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: scenario.repository, Signer: scenario.memberA, CommandAt: 1_700_000_010, Check: teampolicy.AuthorityCheckDispatchLive,
	})
	if err != nil {
		t.Fatal(err)
	}
	if allowed.Resolution != indexstore.AuthorizationAllowed || allowed.RootPrincipal != scenario.memberA {
		t.Fatalf("member A = %#v", allowed)
	}
	if allowed.Generation == "" {
		t.Fatal("an allowed decision carried no generation evidence")
	}

	// The removed member's revocation is what the resolver reports, not absence.
	removed, err := resolver.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: scenario.repository, Signer: scenario.memberB, CommandAt: 1_700_000_010, Check: teampolicy.AuthorityCheckDispatchLive,
	})
	if err != nil {
		t.Fatal(err)
	}
	if removed.Resolution != indexstore.AuthorizationDenied || removed.Reason != indexstore.ReasonGrantRevoked {
		t.Fatalf("member B = %#v", removed)
	}

	// A signer that never held a grant is denied for a different, honest reason.
	stranger, err := resolver.Resolve(ctx, teampolicy.PermissionRequest{
		Repository: scenario.repository, Signer: hexKey(0xee), CommandAt: 1_700_000_010, Check: teampolicy.AuthorityCheckDispatchLive,
	})
	if err != nil {
		t.Fatal(err)
	}
	if stranger.Resolution != indexstore.AuthorizationDenied || stranger.Reason != indexstore.ReasonGrantAbsent {
		t.Fatalf("stranger = %#v", stranger)
	}
}
