package protocol

import (
	"strings"
	"testing"
)

func TestIdentityAuthorityCanonicalizesSignedSCIMMapping(t *testing.T) {
	owner := strings.Repeat("a", 64)
	repo := "30617:" + owner + ":repository"
	policyD, err := EntityDValue(EntityPolicy, repo, "current")
	if err != nil {
		t.Fatal(err)
	}
	org, err := EntityCoordinate(EntityOrganization, owner, repo, "acme")
	if err != nil {
		t.Fatal(err)
	}
	team, err := EntityCoordinate(EntityTeam, owner, org, "engineering")
	if err != nil {
		t.Fatal(err)
	}
	issuer := "https://idp.example.com"
	hash, err := SCIMGroupExternalIDHash(strings.Repeat("01", 32), issuer, "okta-group-42")
	if err != nil {
		t.Fatal(err)
	}
	value := IdentityAuthorityV1{Schema: SchemaIdentityAuthorityV1, Repository: repo, Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("b", 64), AuthorityPubKey: strings.Repeat("c", 64), Salt: strings.Repeat("01", 32), OIDCIssuers: []string{issuer}, SCIM: &IdentitySCIMProvisioningV1{Issuer: issuer, Groups: []IdentitySCIMGroupMappingV1{{ExternalIDHash: hash, Team: team, Roles: []GrantRole{GrantRoleTeamGuest}, RepositoryScopes: []string{repo}}}}}
	canonical, err := CanonicalIdentityAuthorityV1(value)
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateIdentityAuthority(canonical); err != nil {
		t.Fatal(err)
	}
	if canonical.SCIM.Groups[0].ExternalIDHash != hash {
		t.Fatal("SCIM group hash changed")
	}
	if canonical.SCIM.Groups[0].Roles[0] != GrantRoleTeamGuest {
		t.Fatalf("guest mapping was not canonicalized: %#v", canonical.SCIM.Groups[0])
	}
	other, err := SCIMGroupExternalIDHash(value.Salt, issuer, "okta-group-43")
	if err != nil || other == hash {
		t.Fatal("SCIM hash framing does not bind externalId")
	}
}

func TestIdentityAuthorityRefusesUnsafeSCIMMapping(t *testing.T) {
	base := identitySCIMFixture(t)
	tests := map[string]func(*IdentityAuthorityV1){"issuer not allowlisted": func(v *IdentityAuthorityV1) { v.SCIM.Issuer = "https://other.example.com" }, "ungrantable role": func(v *IdentityAuthorityV1) { v.SCIM.Groups[0].Roles = []GrantRole{GrantRoleOrganizationOwner} }, "raw group id": func(v *IdentityAuthorityV1) { v.SCIM.Groups[0].ExternalIDHash = "people@example.com" }, "foreign repository scope": func(v *IdentityAuthorityV1) {
		v.SCIM.Groups[0].RepositoryScopes = []string{"30617:" + strings.Repeat("d", 64) + ":other"}
	}}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			v := base
			scim := *base.SCIM
			scim.Groups = append([]IdentitySCIMGroupMappingV1(nil), base.SCIM.Groups...)
			v.SCIM = &scim
			mutate(&v)
			if _, err := CanonicalIdentityAuthorityV1(v); err == nil {
				t.Fatal("unsafe SCIM mapping accepted")
			}
		})
	}
}
func identitySCIMFixture(t *testing.T) IdentityAuthorityV1 {
	t.Helper()
	owner := strings.Repeat("a", 64)
	repo := "30617:" + owner + ":repository"
	policyD, _ := EntityDValue(EntityPolicy, repo, "current")
	org, _ := EntityCoordinate(EntityOrganization, owner, repo, "acme")
	team, _ := EntityCoordinate(EntityTeam, owner, org, "engineering")
	issuer := "https://idp.example.com"
	hash, _ := SCIMGroupExternalIDHash(strings.Repeat("01", 32), issuer, "group")
	return IdentityAuthorityV1{Schema: SchemaIdentityAuthorityV1, Repository: repo, Policy: "30910:" + owner + ":" + policyD, PolicyEventID: strings.Repeat("b", 64), AuthorityPubKey: strings.Repeat("c", 64), Salt: strings.Repeat("01", 32), OIDCIssuers: []string{issuer}, SCIM: &IdentitySCIMProvisioningV1{Issuer: issuer, Groups: []IdentitySCIMGroupMappingV1{{ExternalIDHash: hash, Team: team, Roles: []GrantRole{GrantRoleTeamGuest}, RepositoryScopes: []string{repo}}}}}
}
