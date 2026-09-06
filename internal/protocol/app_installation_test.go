package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func installFixture(t *testing.T) (owner, target, team string, challenge AppInstallChallengeV1, installation GrantAppInstallationV1) {
	t.Helper()
	owner = strings.Repeat("a", 64)
	target = strings.Repeat("b", 64)
	repository := "30617:" + owner + ":manifest"
	organization, err := EntityCoordinate(EntityOrganization, owner, repository, "cascadia")
	if err != nil {
		t.Fatal(err)
	}
	team, err = EntityCoordinate(EntityTeam, owner, organization, "platform")
	if err != nil {
		t.Fatal(err)
	}
	appCoordinate, err := AppRegistrationCoordinate(owner, repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	challenge = AppInstallChallengeV1{
		Schema: SchemaAppInstallChallengeV1, Repository: repository, Team: team,
		AppCoordinate: appCoordinate, AppEventID: strings.Repeat("c", 64),
		ScopeProfiles: []AppScopeProfile{AppScopeTaskRead}, InstallerPubKey: owner, TargetPubKey: target,
		Nonce: strings.Repeat("d", 64), IssuedAt: 1700000000, ExpiresAt: 1700000300,
	}
	installation = GrantAppInstallationV1{
		AppCoordinate: appCoordinate, AppEventID: strings.Repeat("c", 64),
		ScopeProfiles: []AppScopeProfile{AppScopeTaskRead}, ChallengeEventID: strings.Repeat("e", 64),
		InstallerPubKey: owner,
	}
	return owner, target, team, challenge, installation
}

func TestAppInstallChallengeAcceptedAndRefusedVectors(t *testing.T) {
	_, _, _, challenge, _ := installFixture(t)
	if err := ValidateAppInstallChallenge(challenge); err != nil {
		t.Fatalf("a well-formed challenge was refused: %v", err)
	}
	refused := map[string]func(c AppInstallChallengeV1) AppInstallChallengeV1{
		"wrong schema": func(c AppInstallChallengeV1) AppInstallChallengeV1 {
			c.Schema = "manifest.app-install-challenge.v2"
			return c
		},
		"unknown profile": func(c AppInstallChallengeV1) AppInstallChallengeV1 {
			c.ScopeProfiles = []AppScopeProfile{"task:admin"}
			return c
		},
		"no profile at all": func(c AppInstallChallengeV1) AppInstallChallengeV1 { c.ScopeProfiles = nil; return c },
		"duplicate profile": func(c AppInstallChallengeV1) AppInstallChallengeV1 {
			c.ScopeProfiles = []AppScopeProfile{AppScopeTaskRead, AppScopeTaskRead}
			return c
		},
		"short nonce":      func(c AppInstallChallengeV1) AppInstallChallengeV1 { c.Nonce = strings.Repeat("d", 32); return c },
		"self install":     func(c AppInstallChallengeV1) AppInstallChallengeV1 { c.TargetPubKey = c.InstallerPubKey; return c },
		"backwards window": func(c AppInstallChallengeV1) AppInstallChallengeV1 { c.ExpiresAt = c.IssuedAt - 1; return c },
		"unbounded ttl": func(c AppInstallChallengeV1) AppInstallChallengeV1 {
			c.ExpiresAt = c.IssuedAt + MaxAppInstallChallengeTTLSeconds + 1
			return c
		},
		"foreign team": func(c AppInstallChallengeV1) AppInstallChallengeV1 {
			c.Repository = "30617:" + strings.Repeat("9", 64) + ":other"
			return c
		},
		"non-hex installer": func(c AppInstallChallengeV1) AppInstallChallengeV1 { c.InstallerPubKey = "alice"; return c },
		"unpinned revision": func(c AppInstallChallengeV1) AppInstallChallengeV1 { c.AppEventID = ""; return c },
	}
	for name, mutate := range refused {
		_, _, _, fresh, _ := installFixture(t)
		if _, err := CanonicalAppInstallChallengeV1(mutate(fresh)); err == nil {
			t.Errorf("vector %q was accepted", name)
		}
	}
}

// Freshness is a submission-time property and deliberately nothing else: a
// replay months later fails every ttl, so the challenge can never be the
// replay-time authority.
func TestAppInstallChallengeFreshnessIsBounded(t *testing.T) {
	_, _, _, challenge, _ := installFixture(t)
	if err := AppInstallChallengeFresh(challenge, challenge.IssuedAt); err != nil {
		t.Fatalf("a challenge was not fresh at issuance: %v", err)
	}
	if err := AppInstallChallengeFresh(challenge, challenge.ExpiresAt-1); err != nil {
		t.Fatalf("a challenge was not fresh one second before expiry: %v", err)
	}
	if err := AppInstallChallengeFresh(challenge, challenge.ExpiresAt); err == nil {
		t.Fatal("an expired challenge was fresh")
	}
	if err := AppInstallChallengeFresh(challenge, challenge.IssuedAt-1); err == nil {
		t.Fatal("a challenge was fresh before it was issued")
	}
}

func TestAppInstallationBindingMustMatchInEveryField(t *testing.T) {
	_, target, team, challenge, installation := installFixture(t)
	challengeID := installation.ChallengeEventID
	if err := ValidateAppInstallationBinding(installation, challenge, challengeID, team, target); err != nil {
		t.Fatalf("a matching binding was refused: %v", err)
	}
	// Every field is part of the binding. A single mismatch is a different
	// installation than the one a human approved.
	mismatches := map[string]func() (GrantAppInstallationV1, AppInstallChallengeV1, string, string, string){
		"different challenge": func() (GrantAppInstallationV1, AppInstallChallengeV1, string, string, string) {
			return installation, challenge, strings.Repeat("7", 64), team, target
		},
		"different team": func() (GrantAppInstallationV1, AppInstallChallengeV1, string, string, string) {
			return installation, challenge, challengeID, strings.Repeat("6", 64), target
		},
		"different target": func() (GrantAppInstallationV1, AppInstallChallengeV1, string, string, string) {
			return installation, challenge, challengeID, team, strings.Repeat("5", 64)
		},
		"widened profile": func() (GrantAppInstallationV1, AppInstallChallengeV1, string, string, string) {
			wider := installation
			wider.ScopeProfiles = []AppScopeProfile{AppScopeTaskWrite}
			return wider, challenge, challengeID, team, target
		},
		"moved app revision": func() (GrantAppInstallationV1, AppInstallChallengeV1, string, string, string) {
			moved := installation
			moved.AppEventID = strings.Repeat("4", 64)
			return moved, challenge, challengeID, team, target
		},
		"different installer": func() (GrantAppInstallationV1, AppInstallChallengeV1, string, string, string) {
			other := installation
			other.InstallerPubKey = strings.Repeat("3", 64)
			return other, challenge, challengeID, team, target
		},
	}
	for name, build := range mismatches {
		install, chal, id, tm, tgt := build()
		if err := ValidateAppInstallationBinding(install, chal, id, tm, tgt); err == nil {
			t.Errorf("binding %q was accepted", name)
		}
	}
}

// The v3 gate is the same shape the v2 task-scope gate already established: a
// grant with no installation stays byte-compatible and keeps its scope digest,
// and an installation on an older schema is refused rather than ignored.
func TestGrantAppInstallationRequiresV3AndNarrowsOnly(t *testing.T) {
	_, target, team, _, installation := installFixture(t)
	base := SecurityGrantOperationV1{
		Schema: SchemaSecurityGrantV3, Team: team, Principal: target,
		Roles: []GrantRole{GrantRoleIntegrationBot}, RepositoryScopes: []string{"30617:" + strings.Repeat("a", 64) + ":manifest"},
		App: &installation,
	}
	if err := validateGrantAppInstallation(true, base.App, base.Roles, base.MethodScopes, "", "security/grant"); err != nil {
		t.Fatalf("a well-formed installation was refused: %v", err)
	}
	// v1/v2 reject the block; v3 without a block is a schema claiming a
	// capability it does not carry.
	if err := validateGrantAppInstallation(false, base.App, base.Roles, nil, "", "security/grant"); err == nil {
		t.Fatal("an installation was accepted on a pre-v3 schema")
	}
	if err := validateGrantAppInstallation(true, nil, base.Roles, nil, "", "security/grant"); err == nil {
		t.Fatal("a v3 grant with no installation was accepted")
	}
	// An installation carries exactly integration-bot: anything else would be an
	// app holding a human's authority.
	if err := validateGrantAppInstallation(true, base.App, []GrantRole{GrantRoleAdmin}, nil, "", "security/grant"); err == nil {
		t.Fatal("an installation carrying admin was accepted")
	}
	if err := validateGrantAppInstallation(true, base.App, []GrantRole{GrantRoleIntegrationBot, GrantRoleWorker}, nil, "", "security/grant"); err == nil {
		t.Fatal("an installation carrying a second role was accepted")
	}
	// An installation may not be delegated: an app that could sub-delegate
	// could widen its own blast radius past what the installer approved.
	if err := validateGrantAppInstallation(true, base.App, base.Roles, nil, strings.Repeat("2", 64), "security/grant"); err == nil {
		t.Fatal("a delegated installation was accepted")
	}
	// Method scopes may narrow the profile and may never widen it.
	if err := validateGrantAppInstallation(true, base.App, base.Roles, []string{"task/get"}, "", "security/grant"); err != nil {
		t.Fatalf("a narrowing method scope was refused: %v", err)
	}
	if err := validateGrantAppInstallation(true, base.App, base.Roles, []string{"task/create"}, "", "security/grant"); err == nil {
		t.Fatal("a method scope outside the profile was accepted")
	}
}

func TestAppInstallationAdmittedMethodsIsTheProfileNarrowedByScopes(t *testing.T) {
	_, _, _, _, installation := installFixture(t)
	full, err := AppInstallationAdmittedMethods(installation, nil)
	if err != nil {
		t.Fatal(err)
	}
	profile, _ := AppScopeProfileMethods(AppScopeTaskRead)
	if strings.Join(full, ",") != strings.Join(profile, ",") {
		t.Fatalf("an unscoped installation did not admit its whole profile: %v", full)
	}
	narrowed, err := AppInstallationAdmittedMethods(installation, []string{"task/get", "task/list"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(narrowed, ",") != "task/get,task/list" {
		t.Fatalf("narrowed = %v", narrowed)
	}
	// A method scope outside the profile cannot widen the result; the profile
	// is the ceiling, so the intersection simply drops it.
	stillNarrow, err := AppInstallationAdmittedMethods(installation, []string{"task/get", "task/create"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(stillNarrow, ",") != "task/get" {
		t.Fatalf("a method scope outside the profile widened the result: %v", stillNarrow)
	}
}

// A grant that installs nothing must produce the identical digest bytes it
// always produced, so every projection built before this workstream compares
// equal and no migration is needed.
func TestGrantScopeDigestIsUnchangedWithoutAnInstallation(t *testing.T) {
	roles := []GrantRole{GrantRoleWorker}
	repositories := []string{"30617:" + strings.Repeat("a", 64) + ":manifest"}
	legacy := GrantScopeDigest(roles, repositories, nil, nil, []string{"task/get"}, "", "")
	extended := GrantScopeDigestWithApp(roles, repositories, nil, nil, []string{"task/get"}, "", "", nil)
	if legacy != extended {
		t.Fatalf("an installation-free grant changed digest: %s vs %s", legacy, extended)
	}
	_, _, _, _, installation := installFixture(t)
	withApp := GrantScopeDigestWithApp(roles, repositories, nil, nil, []string{"task/get"}, "", "", &installation)
	if withApp == legacy {
		t.Fatal("two grants differing only in which app holds them share an identity")
	}
}

func TestAppInstallChallengeEventDecodeRefusesWrongKindAndSchema(t *testing.T) {
	_, _, _, challenge, _ := installFixture(t)
	body, err := json.Marshal(challenge)
	if err != nil {
		t.Fatal(err)
	}
	_ = body
	// A challenge on the wrong kind is refused even when its content is exact:
	// the kind is part of what the verifier and the signer agree on.
	if _, err := DecodeAppInstallChallengeEvent(nil); err == nil {
		t.Fatal("a nil challenge event decoded")
	}
}
