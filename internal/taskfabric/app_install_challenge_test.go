package taskfabric

import (
	"reflect"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	nostrig "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type installChallengeFixture struct {
	*teamPolicyFixture
	appCoordinate string
	appEventID    string
	target        string
}

func newInstallChallengeFixture(t *testing.T) *installChallengeFixture {
	t.Helper()
	base := newTeamPolicyFixture(t)
	coordinate, err := protocol.AppRegistrationCoordinate(base.owner, base.repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	return &installChallengeFixture{
		teamPolicyFixture: base, appCoordinate: coordinate,
		appEventID: strings.Repeat("c", 64), target: base.member,
	}
}

func (f *installChallengeFixture) challenge(profiles ...protocol.AppScopeProfile) protocol.AppInstallChallengeV1 {
	return protocol.AppInstallChallengeV1{
		Schema: protocol.SchemaAppInstallChallengeV1, Repository: f.repository, Team: f.team,
		AppCoordinate: f.appCoordinate, AppEventID: f.appEventID, ScopeProfiles: profiles,
		InstallerPubKey: f.owner, TargetPubKey: f.target, Nonce: strings.Repeat("d", 64),
		IssuedAt: f.at.Unix(), ExpiresAt: f.at.Unix() + 300,
	}
}

func (f *installChallengeFixture) challengeEvent(t *testing.T, payload protocol.AppInstallChallengeV1, key gonostr.SecretKey) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildAppInstallChallengeEvent(payload, f.at)
	if err != nil {
		t.Fatal(err)
	}
	if err := event.Sign(key); err != nil {
		t.Fatal(err)
	}
	return event
}

func (f *installChallengeFixture) installGrant(t *testing.T, installation protocol.GrantAppInstallationV1, methodScopes []string) *gonostr.Event {
	t.Helper()
	event, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team,
		Payload: protocol.SecurityGrantOperationV1{
			Schema: protocol.SchemaSecurityGrantV3, Team: f.team, Principal: f.target,
			Roles:            []protocol.GrantRole{protocol.GrantRoleIntegrationBot},
			RepositoryScopes: []string{f.repository}, MethodScopes: methodScopes,
			App: &installation,
		},
	}, f.at)
	if err != nil {
		t.Fatal(err)
	}
	return f.sign(t, event, f.ownerKey)
}

func (f *installChallengeFixture) request(t *testing.T, profiles ...protocol.AppScopeProfile) (GrantMutationRequest, protocol.GrantAppInstallationV1) {
	t.Helper()
	challengeEvent := f.challengeEvent(t, f.challenge(profiles...), f.ownerKey)
	installation := protocol.GrantAppInstallationV1{
		AppCoordinate: f.appCoordinate, AppEventID: f.appEventID, ScopeProfiles: profiles,
		ChallengeEventID: challengeEvent.ID.Hex(), InstallerPubKey: f.owner,
	}
	grant := f.installGrant(t, installation, nil)
	return GrantMutationRequest{
		Repository: f.repository, Team: f.team, CommandID: strings.Repeat("9", 64),
		CommandSigner: f.owner, SecurityEvent: *grant, ChallengeEvent: challengeEvent,
	}, installation
}

func TestAppInstallChallengeIsVerifiedBeforeAnInstallIsAccepted(t *testing.T) {
	f := newInstallChallengeFixture(t)
	request, installation := f.request(t, protocol.AppScopeTaskRead)

	got, challenge, err := verifyAppInstallChallenge(request, f.at)
	if err != nil {
		t.Fatalf("a well-formed install was refused: %v", err)
	}
	if !reflect.DeepEqual(got, installation) || protocol.AppScopeProfileList(challenge.ScopeProfiles) != "task:read" {
		t.Fatalf("installation = %+v challenge = %+v", got, challenge)
	}

	t.Run("expired challenge", func(t *testing.T) {
		// Freshness is a submission-time property: the same bytes that were
		// accepted a moment ago are refused once the window closes.
		if _, _, err := verifyAppInstallChallenge(request, f.at.Add(301*time.Second)); err == nil {
			t.Fatal("an expired consent challenge was accepted")
		}
	})

	t.Run("challenge from the future", func(t *testing.T) {
		if _, _, err := verifyAppInstallChallenge(request, f.at.Add(-time.Second)); err == nil {
			t.Fatal("a challenge was accepted before it was issued")
		}
	})

	t.Run("signed by somebody else", func(t *testing.T) {
		other := f
		stolen, _ := other.request(t, protocol.AppScopeTaskRead)
		stolen.ChallengeEvent = f.challengeEvent(t, f.challenge(protocol.AppScopeTaskRead), f.memberKey)
		if _, _, err := verifyAppInstallChallenge(stolen, f.at); err == nil {
			t.Fatal("a challenge signed by another key was accepted")
		}
	})

	t.Run("command signed by somebody else", func(t *testing.T) {
		mismatched := request
		mismatched.CommandSigner = f.member
		if _, _, err := verifyAppInstallChallenge(mismatched, f.at); err == nil {
			t.Fatal("a command from a principal who did not consent was accepted")
		}
	})

	t.Run("grant pins a different challenge", func(t *testing.T) {
		other := installation
		other.ChallengeEventID = strings.Repeat("7", 64)
		unpinned := request
		unpinned.SecurityEvent = *f.installGrant(t, other, nil)
		if _, _, err := verifyAppInstallChallenge(unpinned, f.at); err == nil {
			t.Fatal("a grant pinning a different challenge was accepted")
		}
	})

	t.Run("grant widens the consented profile", func(t *testing.T) {
		widened := installation
		widened.ScopeProfiles = []protocol.AppScopeProfile{protocol.AppScopeTaskWrite}
		wider := request
		wider.SecurityEvent = *f.installGrant(t, widened, nil)
		if _, _, err := verifyAppInstallChallenge(wider, f.at); err == nil {
			t.Fatal("a grant widening the consented profile was accepted")
		}
	})

	t.Run("grant moves the consented app revision", func(t *testing.T) {
		moved := installation
		moved.AppEventID = strings.Repeat("6", 64)
		later := request
		later.SecurityEvent = *f.installGrant(t, moved, nil)
		if _, _, err := verifyAppInstallChallenge(later, f.at); err == nil {
			t.Fatal("a grant naming a different app revision was accepted")
		}
	})

	t.Run("no challenge at all", func(t *testing.T) {
		bare := request
		bare.ChallengeEvent = nil
		if _, _, err := verifyAppInstallChallenge(bare, f.at); err == nil {
			t.Fatal("an install with no consent challenge was accepted")
		}
		if _, err := f.preparer().PrepareAppInstall(t.Context(), bare); err == nil {
			t.Fatal("the preparer accepted an install with no consent challenge")
		}
	})

	t.Run("grant carries no installation", func(t *testing.T) {
		plain := request
		plain.SecurityEvent = *f.grantEvent(t, f.member)
		if _, _, err := verifyAppInstallChallenge(plain, f.at); err == nil {
			t.Fatal("an ordinary grant was accepted as an installation")
		}
	})
}

// An installation is an ordinary grant, so it publishes through the ordinary
// grant workflow: operation first, snapshot second, one group.
func TestAppInstallPreparesTheOrdinaryGrantWorkflow(t *testing.T) {
	f := newInstallChallengeFixture(t)
	request, _ := f.request(t, protocol.AppScopeTaskRead)
	group, err := f.preparer().PrepareAppInstall(t.Context(), request)
	if err != nil {
		t.Fatalf("install preparation failed: %v", err)
	}
	if group == nil || len(group.Bundles) != 1 || len(group.Bundles[0].Operations) != 1 {
		t.Fatalf("group = %#v", group)
	}
	if group.Kind != MutationGroupGrantIssue {
		t.Fatalf("an installation did not publish as a grant issue: %s", group.Kind)
	}
}

// Rotation is revoke plus install, and there is deliberately no refresh
// surface. Both halves are ordinary signed workflows, and re-preparing the same
// command is idempotent because the bundle identity is derived from the command
// and the signed events rather than from a clock.
func TestInstallationRotationIsRevokePlusInstall(t *testing.T) {
	f := newInstallChallengeFixture(t)
	request, _ := f.request(t, protocol.AppScopeTaskRead)
	first, err := f.preparer().PrepareAppInstall(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.preparer().PrepareAppInstall(t.Context(), request)
	if err != nil {
		t.Fatal(err)
	}
	if first.GroupID != again.GroupID || first.PlanDigest != again.PlanDigest {
		t.Fatalf("re-preparing one install produced a different plan: %s/%s vs %s/%s",
			first.GroupID, first.PlanDigest, again.GroupID, again.PlanDigest)
	}
	// The revoke half is the ordinary grant/revoke: no app-specific surface.
	revoke, err := nostrig.BuildSecurityOperationEvent(nostrig.SecurityOperationRequest{
		Policy: f.policy, PolicyEventID: f.policyEvent, Team: f.team,
		Parents: []string{request.SecurityEvent.ID.Hex()},
		Payload: protocol.SecurityRevokeOperationV1{
			Schema: protocol.SchemaSecurityRevokeV1, Team: f.team,
			GrantID: request.SecurityEvent.ID.Hex(), Reason: "rotating the installation",
		},
	}, f.at.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	signed := f.sign(t, revoke, f.ownerKey)
	group, err := f.preparer().PrepareGrantRevoke(t.Context(), GrantMutationRequest{
		Repository: f.repository, Team: f.team, CommandID: strings.Repeat("8", 64),
		CommandSigner: f.owner, SecurityEvent: *signed,
	})
	if err != nil {
		t.Fatalf("revoking an installation through grant/revoke failed: %v", err)
	}
	if group == nil || len(group.Bundles) == 0 {
		t.Fatal("revoking an installation prepared nothing")
	}
}
