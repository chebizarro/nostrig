package teampolicy

import (
	"testing"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (f fixture) installation(t *testing.T, profiles ...protocol.AppScopeProfile) protocol.GrantAppInstallationV1 {
	t.Helper()
	coordinate, err := protocol.AppRegistrationCoordinate(f.owner, f.repository, "helpdesk")
	if err != nil {
		t.Fatal(err)
	}
	return protocol.GrantAppInstallationV1{
		AppCoordinate: coordinate, AppEventID: key(0xc1), ScopeProfiles: profiles,
		ChallengeEventID: key(0xc2), InstallerPubKey: f.owner,
	}
}

// An installation survives the whole path a restart re-walks: the security DAG
// fold, the projection record, and the resolver decision. If any hop dropped
// the block, a restarted coordinator would treat an installed app as an
// ordinary grant.
func TestInstallationSurvivesTheFoldProjectionAndResolution(t *testing.T) {
	f := newFixture(t)
	installation := f.installation(t, protocol.AppScopeCommentWrite, protocol.AppScopeTaskRead)
	grant := f.grant(f.memberA, protocol.GrantRoleIntegrationBot)
	grant.Schema = protocol.SchemaSecurityGrantV3
	grant.App = &installation

	reducer := NewReducer(f.team, ReducerConfig{})
	reducer.Apply(f.input(key(0x11), f.authority, f.at, grant))
	projection := reducer.Snapshot()
	if len(projection.Effective) != 1 {
		t.Fatalf("effective grants = %d", len(projection.Effective))
	}
	folded := projection.Effective[0]
	if folded.App == nil || folded.App.AppCoordinate != installation.AppCoordinate {
		t.Fatalf("the fold dropped the installation: %+v", folded.App)
	}
	if protocol.AppScopeProfileList(folded.App.ScopeProfiles) != "comment:write,task:read" {
		t.Fatalf("profiles = %v", folded.App.ScopeProfiles)
	}

	record, err := indexstore.CanonicalRoleGrantRecord(indexstore.RoleGrantRecord{
		Key:              indexstore.RoleGrantKey{Repository: f.repository, Team: f.team, Principal: folded.Principal},
		GrantID:          folded.GrantID,
		State:            folded.State,
		Roles:            folded.Roles,
		RepositoryScopes: folded.RepositoryScopes,
		App:              folded.App,
		IssuedAt:         folded.IssuedAt,
		IssuedByEventID:  folded.IssuedByEventID,
		DelegationDepth:  folded.Depth,
		SecurityFrontier: projection.Frontier,
		Policy:           f.policy, PolicyEventID: f.policyEvent,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	if record.App == nil {
		t.Fatal("the projection record dropped the installation")
	}
	// The scope digest commits to the installation, so two grants differing
	// only in which app holds them can never share an identity.
	plain := record
	plain.App = nil
	plain, err = indexstore.CanonicalRoleGrantRecord(plain)
	if err != nil {
		t.Fatal(err)
	}
	if plain.ScopeDigest == record.ScopeDigest {
		t.Fatal("the scope digest does not commit to the installation")
	}

	resolver := f.resolver(t)
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{record})
	decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at + 1,
		Check: AuthorityCheckDispatchLive,
		Team:  f.team, Method: "task/get",
	})
	if decision.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("decision = %#v", decision)
	}
	if decision.AppInstallation == nil {
		t.Fatal("the resolver decision dropped the installation, so the coordinator would treat an app as an ordinary grant")
	}
	if decision.AppInstallation.AppCoordinate != installation.AppCoordinate {
		t.Fatalf("installation = %+v", decision.AppInstallation)
	}
}

// An ordinary grant carries no installation, and nothing about this workstream
// may make one appear.
func TestOrdinaryGrantsCarryNoInstallation(t *testing.T) {
	f := newFixture(t)
	reducer := NewReducer(f.team, ReducerConfig{})
	reducer.Apply(f.input(key(0x11), f.authority, f.at, f.grant(f.memberA)))
	projection := reducer.Snapshot()
	if projection.Effective[0].App != nil {
		t.Fatal("an ordinary grant grew an installation")
	}
}
