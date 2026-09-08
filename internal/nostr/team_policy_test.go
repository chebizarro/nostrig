package nostr

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// updateTeamPolicyGoldens rewrites the frozen team-policy wire vectors. The
// vectors live beside the protocol package because they are the contract; this
// package owns them only because the typed builders are the single authoring
// path for them.
var updateTeamPolicyGoldens = flag.Bool("update-team-policy", false, "rewrite internal/protocol/testdata/team-policy golden vectors")

const teamPolicyGoldenDir = "../protocol/testdata/team-policy"

func teamPolicyKey(n byte) string {
	raw := bytes.Repeat([]byte{n}, 32)
	return hex.EncodeToString(raw)
}

type teamPolicyFixture struct {
	owner         string
	authority     string
	principal     string
	delegatedKey  string
	repository    string
	policy        string
	policyEventID string
	organization  string
	team          string
	grantID       string
	delegateID    string
	rotationID    string
	at            time.Time
}

func newTeamPolicyFixture(t *testing.T) teamPolicyFixture {
	t.Helper()
	fixture := teamPolicyFixture{
		owner:         teamPolicyKey(0xa1),
		authority:     teamPolicyKey(0xa2),
		principal:     teamPolicyKey(0xb1),
		delegatedKey:  teamPolicyKey(0xb2),
		policyEventID: teamPolicyKey(0xc0),
		grantID:       teamPolicyKey(0xc1),
		delegateID:    teamPolicyKey(0xc2),
		rotationID:    teamPolicyKey(0xc3),
		at:            time.Unix(1_700_000_000, 0).UTC(),
	}
	fixture.repository = "30617:" + fixture.owner + ":nostrig"
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, fixture.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	fixture.policy = "30910:" + fixture.owner + ":" + policyD
	if fixture.organization, err = protocol.EntityCoordinate(protocol.EntityOrganization, fixture.owner, fixture.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if fixture.team, err = protocol.EntityCoordinate(protocol.EntityTeam, fixture.owner, fixture.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func (f teamPolicyFixture) organizationPayload() protocol.OrganizationTeamV1 {
	return protocol.OrganizationTeamV1{
		Schema:              protocol.SchemaOrganizationTeamV1,
		ID:                  "cascadia",
		DisplayName:         "Cascadia",
		AuthorityRepository: f.repository,
		Visibility:          protocol.VisibilityPublic,
		RepositoryScopes:    []string{f.repository},
		Policy:              f.policy,
		PolicyEventID:       f.policyEventID,
	}
}

func (f teamPolicyFixture) teamPayload(visibility protocol.OrganizationVisibility) protocol.OrganizationTeamV1 {
	payload := protocol.OrganizationTeamV1{
		Schema:              protocol.SchemaOrganizationTeamV1,
		ID:                  "fleet",
		DisplayName:         "Fleet",
		AuthorityRepository: f.repository,
		Organization:        f.organization,
		Parent:              f.organization,
		Visibility:          visibility,
		RepositoryScopes:    []string{f.repository},
		Policy:              f.policy,
		PolicyEventID:       f.policyEventID,
	}
	if visibility == protocol.VisibilityPrivate {
		payload.CurrentGroupKeyEpoch = &protocol.TeamGroupKeyEpochRef{Epoch: 2, RotationEventID: f.rotationID}
	}
	return payload
}

func (f teamPolicyFixture) grantSnapshotPayload() protocol.RoleGrantSnapshotV1 {
	return protocol.RoleGrantSnapshotV1{
		Schema:                 protocol.SchemaRoleGrantSnapshotV1,
		Team:                   f.team,
		Principal:              f.principal,
		GrantID:                f.grantID,
		State:                  protocol.RoleGrantActive,
		Roles:                  []protocol.GrantRole{protocol.GrantRoleTeamMember, protocol.GrantRoleTeamLead},
		RepositoryScopes:       []string{f.repository},
		MethodScopes:           []string{"task/update", "task/claim"},
		WorkerIdentity:         "fleet-worker-1",
		Policy:                 f.policy,
		PolicyEventID:          f.policyEventID,
		GrantOperationFrontier: []string{f.rotationID, f.grantID},
	}
}

func (f teamPolicyFixture) request(payload protocol.SecurityOperationPayload, parents ...string) SecurityOperationRequest {
	return SecurityOperationRequest{
		Policy:        f.policy,
		PolicyEventID: f.policyEventID,
		Team:          f.team,
		Parents:       parents,
		Payload:       payload,
	}
}

func nip44TestPayload() string {
	raw := make([]byte, 128)
	raw[0] = 2
	for i := 1; i < len(raw); i++ {
		raw[i] = byte(i)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func teamPolicyGoldens(t *testing.T) map[string]*gonostr.Event {
	t.Helper()
	f := newTeamPolicyFixture(t)
	events := map[string]*gonostr.Event{}

	build := func(name string) func(*gonostr.Event, error) {
		return func(event *gonostr.Event, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			events[name] = event
		}
	}

	build("valid_organization")(BuildOrganizationEntityEvent(f.organizationPayload(), f.at))
	build("valid_team_public")(BuildTeamEntityEvent(f.teamPayload(protocol.VisibilityPublic), f.at))
	build("valid_team_private")(BuildTeamEntityEvent(f.teamPayload(protocol.VisibilityPrivate), f.at))
	build("valid_role_grant_snapshot")(BuildRoleGrantSnapshotEvent(f.grantSnapshotPayload(), f.at))

	expires := f.at.Unix() + 3600
	build("valid_security_grant")(BuildSecurityOperationEvent(f.request(protocol.SecurityGrantOperationV1{
		Schema:           protocol.SchemaSecurityGrantV1,
		Team:             f.team,
		Principal:        f.principal,
		Roles:            []protocol.GrantRole{protocol.GrantRoleTeamLead, protocol.GrantRoleTeamMember},
		RepositoryScopes: []string{f.repository},
		MethodScopes:     []string{"task/update"},
		WorkerIdentity:   "fleet-worker-1",
	}), f.at))
	build("valid_security_grant_delegated")(BuildSecurityOperationEvent(f.request(protocol.SecurityGrantOperationV1{
		Schema:           protocol.SchemaSecurityGrantV1,
		Team:             f.team,
		Principal:        f.principal,
		Roles:            []protocol.GrantRole{protocol.GrantRoleTeamMember},
		RepositoryScopes: []string{f.repository},
		DelegatedKey:     f.delegatedKey,
		ExpiresAt:        &expires,
		ParentGrantID:    f.grantID,
		DelegateEventID:  f.delegateID,
	}, f.delegateID, f.grantID), f.at))
	build("valid_security_revoke")(BuildSecurityOperationEvent(f.request(protocol.SecurityRevokeOperationV1{
		Schema:  protocol.SchemaSecurityRevokeV1,
		Team:    f.team,
		GrantID: f.grantID,
		Reason:  "membership ended",
	}, f.grantID), f.at))
	build("valid_security_delegate")(BuildSecurityOperationEvent(f.request(protocol.SecurityDelegateOperationV1{
		Schema:           protocol.SchemaSecurityDelegateV1,
		Team:             f.team,
		ParentGrantID:    f.grantID,
		Principal:        f.principal,
		Roles:            []protocol.GrantRole{protocol.GrantRoleTeamMember},
		RepositoryScopes: []string{f.repository},
		DelegatedKey:     f.delegatedKey,
		ExpiresAt:        &expires,
	}, f.grantID), f.at))
	build("valid_security_key_rotate")(BuildSecurityOperationEvent(f.request(protocol.TeamKeyRotationV1{
		Schema:                  protocol.SchemaTeamKeyRotationV1,
		Team:                    f.team,
		Epoch:                   2,
		PreviousRotationEventID: f.rotationID,
		Reason:                  protocol.RotationMembershipChange,
		RecipientDigest:         protocol.TeamKeyRecipientDigest(2, []string{f.principal, f.owner}),
		RecipientCount:          2,
	}, f.rotationID), f.at))
	build("valid_security_key_distribute")(BuildTeamKeyDistributionRumor(f.request(protocol.TeamKeyDistributionV1{
		Schema:          protocol.SchemaTeamKeyDistributionV1,
		Team:            f.team,
		Epoch:           2,
		RotationEventID: f.rotationID,
		Recipient:       f.principal,
		KeyCiphertext:   nip44TestPayload(),
		NotAfter:        f.at.Unix() + int64(DefaultTeamKeyDistributionNotAfter/time.Second),
	}, f.rotationID), f.at))

	owner, err := gonostr.PubKeyFromHex(f.owner)
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		event.PubKey = owner
	}
	return events
}

// TestTeamPolicyGoldenVectorsAreByteStable proves the frozen wire bytes for
// every organization, team, grant, and security shape are reproducible from
// the typed builders.
func TestTeamPolicyGoldenVectorsAreByteStable(t *testing.T) {
	events := teamPolicyGoldens(t)
	if *updateTeamPolicyGoldens {
		if err := os.MkdirAll(teamPolicyGoldenDir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for name, event := range events {
		name, event := name, event
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, raw, "", "  "); err != nil {
				t.Fatal(err)
			}
			pretty.WriteByte('\n')
			path := filepath.Join(teamPolicyGoldenDir, name+".json")
			if *updateTeamPolicyGoldens {
				if err := os.WriteFile(path, pretty.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(want, pretty.Bytes()) {
				t.Fatalf("golden %s drifted:\n got: %s\nwant: %s", name, pretty.String(), string(want))
			}
		})
	}
}

func TestTeamPolicyBuildersRoundTrip(t *testing.T) {
	for name, event := range teamPolicyGoldens(t) {
		name, event := name, event
		t.Run(name, func(t *testing.T) {
			decoded, err := protocol.DecodeEvent(event)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			switch value := decoded.(type) {
			case *protocol.CollaborationEntity:
				switch value.Type {
				case protocol.EntityOrganization, protocol.EntityTeam:
					if _, err := protocol.DecodeOrganizationTeam(*value); err != nil {
						t.Fatal(err)
					}
				case protocol.EntityRoleGrantSnapshot:
					if _, err := protocol.DecodeRoleGrantSnapshot(*value); err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatalf("unexpected entity type %q", value.Type)
				}
			case *protocol.Operation:
				payload, err := protocol.DecodeSecurityOperation(*value, int64(event.CreatedAt))
				if err != nil {
					t.Fatal(err)
				}
				if payload.SecurityOperation() != value.Op {
					t.Fatalf("payload op = %q, envelope op = %q", payload.SecurityOperation(), value.Op)
				}
			default:
				t.Fatalf("decoded %T", decoded)
			}
		})
	}
}

// TestSecurityOperationBuilderRefusesPublishedKeyDistribution proves the
// publishable builder cannot emit a key-distribution envelope, which exists
// only inside NIP-59 delivery.
func TestSecurityOperationBuilderRefusesPublishedKeyDistribution(t *testing.T) {
	f := newTeamPolicyFixture(t)
	distribution := protocol.TeamKeyDistributionV1{
		Schema:          protocol.SchemaTeamKeyDistributionV1,
		Team:            f.team,
		Epoch:           2,
		RotationEventID: f.rotationID,
		Recipient:       f.principal,
		KeyCiphertext:   nip44TestPayload(),
		NotAfter:        f.at.Unix() + 60,
	}
	if _, err := BuildSecurityOperationEvent(f.request(distribution, f.rotationID), f.at); err == nil {
		t.Fatal("publishable builder accepted a key distribution")
	}
	if _, err := BuildTeamKeyDistributionRumor(f.request(protocol.SecurityRevokeOperationV1{
		Schema:  protocol.SchemaSecurityRevokeV1,
		Team:    f.team,
		GrantID: f.grantID,
	}, f.grantID), f.at); err == nil {
		t.Fatal("rumor builder accepted a non-distribution payload")
	}
}

// TestSecurityOperationBuilderPinsAnchorRepository proves the envelope's
// repository is derived from the team coordinate and cannot be chosen.
func TestSecurityOperationBuilderPinsAnchorRepository(t *testing.T) {
	f := newTeamPolicyFixture(t)
	event, err := BuildSecurityOperationEvent(f.request(protocol.SecurityRevokeOperationV1{
		Schema:  protocol.SchemaSecurityRevokeV1,
		Team:    f.team,
		GrantID: f.grantID,
	}, f.grantID), f.at)
	if err != nil {
		t.Fatal(err)
	}
	operation, err := protocol.ValidateOperationEvent(event)
	if err != nil {
		t.Fatal(err)
	}
	if operation.Repository != f.repository {
		t.Fatalf("repository = %q, want %q", operation.Repository, f.repository)
	}
	mismatched := f.request(protocol.SecurityRevokeOperationV1{
		Schema:  protocol.SchemaSecurityRevokeV1,
		Team:    f.organization,
		GrantID: f.grantID,
	}, f.grantID)
	if _, err := BuildSecurityOperationEvent(mismatched, f.at); err == nil {
		t.Fatal("builder accepted a payload team that is not the request team target")
	}
}
