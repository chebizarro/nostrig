package storetest

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

type teamPolicyFixture struct {
	repository   string
	owner        string
	principal    string
	device       string
	policy       string
	policyEvent  string
	organization string
	team         string
}

func newTeamPolicyFixture(t *testing.T) teamPolicyFixture {
	t.Helper()
	f := teamPolicyFixture{
		owner: strings.Repeat("a", 64), principal: strings.Repeat("b", 64),
		device: strings.Repeat("d", 64), policyEvent: strings.Repeat("c", 64),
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
	return f
}

func (f teamPolicyFixture) organizationRecord(generation string) indexstore.OrganizationRecord {
	return indexstore.OrganizationRecord{
		Key:                  indexstore.OrganizationKey{Repository: f.repository, Coordinate: f.organization},
		ProjectionGeneration: generation,
		Organization: protocol.OrganizationTeamV1{
			Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
			AuthorityRepository: f.repository, Visibility: protocol.VisibilityPublic,
			RepositoryScopes: []string{f.repository}, Policy: f.policy, PolicyEventID: f.policyEvent,
		},
		EventID: strings.Repeat("1", 64), Author: f.owner, CreatedAt: 100,
		Completeness: indexstore.CompletenessComplete,
	}
}

func (f teamPolicyFixture) teamRecord(generation string) indexstore.TeamRecord {
	return indexstore.TeamRecord{
		Key:                  indexstore.TeamKey{Repository: f.repository, Coordinate: f.team},
		ProjectionGeneration: generation,
		Team: protocol.OrganizationTeamV1{
			Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
			AuthorityRepository: f.repository, Organization: f.organization, Parent: f.organization,
			Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{f.repository},
			Policy: f.policy, PolicyEventID: f.policyEvent,
		},
		HierarchyDepth: 1, EventID: strings.Repeat("2", 64), Author: f.owner, CreatedAt: 101,
		Completeness: indexstore.CompletenessComplete,
	}
}

func (f teamPolicyFixture) grantRecord(generation string, expires *int64) indexstore.RoleGrantRecord {
	return indexstore.RoleGrantRecord{
		Key:                  indexstore.RoleGrantKey{Repository: f.repository, Team: f.team, Principal: f.principal},
		ProjectionGeneration: generation, GrantID: strings.Repeat("3", 64),
		State: protocol.RoleGrantActive, Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember},
		RepositoryScopes: []string{f.repository}, MethodScopes: []string{"task/update"},
		DelegatedKey: f.device, ExpiresAt: expires, DelegationDepth: 1, IssuedAt: 102,
		IssuedByEventID: strings.Repeat("3", 64), SecurityFrontier: []string{strings.Repeat("3", 64)},
		Policy: f.policy, PolicyEventID: f.policyEvent, Completeness: indexstore.CompletenessComplete,
	}
}

func (f teamPolicyFixture) securityRecord(generation string) indexstore.TeamSecurityRecord {
	return indexstore.TeamSecurityRecord{
		Key:                  indexstore.TeamSecurityKey{Repository: f.repository, Team: f.team},
		ProjectionGeneration: generation, Frontier: []string{strings.Repeat("3", 64)},
		AppliedEventIDs: []string{strings.Repeat("3", 64)}, Epoch: 1,
		EpochRotationEventID: strings.Repeat("4", 64), EpochRecipientDigest: strings.Repeat("5", 64),
		EpochRecipientCount: 1, PendingRecipientCount: 1, Completeness: indexstore.CompletenessComplete,
	}
}

func runTeamPolicyContract(t *testing.T, factory Factory) {
	t.Helper()
	t.Run("team-policy-projections", func(t *testing.T) {
		store := fresh(t, factory)
		ctx := context.Background()
		f := newTeamPolicyFixture(t)
		expires := int64(9_999_999)
		const generation = "team-generation"
		const other = "other-generation"

		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			for _, id := range []string{generation, other} {
				if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
					Repository: f.repository, GenerationID: id, Status: indexstore.GenerationStaging,
					Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(id)),
					StartedAt: time.Unix(100, 0).UTC(),
				}); err != nil {
					return err
				}
			}
			if _, err := tx.ReplaceOrganizationProjection(ctx, f.organizationRecord(generation), 0); err != nil {
				return err
			}
			if _, err := tx.ReplaceTeamProjection(ctx, f.teamRecord(generation), 0); err != nil {
				return err
			}
			if _, err := tx.ReplaceRoleGrantProjection(ctx, f.grantRecord(generation, &expires), 0); err != nil {
				return err
			}
			_, err := tx.ReplaceTeamSecurityProjection(ctx, f.securityRecord(generation), 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			organization, found, err := tx.Organization(ctx, indexstore.OrganizationKey{Repository: f.repository, Coordinate: f.organization}, generation)
			if err != nil || !found || organization.Organization.ID != "cascadia" || organization.RowRevision != 1 {
				t.Fatalf("organization=%#v found=%t err=%v", organization, found, err)
			}
			team, found, err := tx.Team(ctx, indexstore.TeamKey{Repository: f.repository, Coordinate: f.team}, generation)
			if err != nil || !found || team.HierarchyDepth != 1 {
				t.Fatalf("team=%#v found=%t err=%v", team, found, err)
			}
			grant, found, err := tx.RoleGrant(ctx, indexstore.RoleGrantKey{Repository: f.repository, Team: f.team, Principal: f.principal}, generation)
			if err != nil || !found || grant.State != protocol.RoleGrantActive {
				t.Fatalf("grant=%#v found=%t err=%v", grant, found, err)
			}
			security, found, err := tx.TeamSecurity(ctx, indexstore.TeamSecurityKey{Repository: f.repository, Team: f.team}, generation)
			if err != nil || !found || security.Epoch != 1 {
				t.Fatalf("security=%#v found=%t err=%v", security, found, err)
			}

			// The delegated-key lookup is the index an authorization path needs.
			byDevice, err := tx.ListRoleGrants(ctx, generation, indexstore.RoleGrantQuery{Repository: f.repository, DelegatedKey: f.device})
			if err != nil || len(byDevice) != 1 {
				t.Fatalf("delegated key lookup = %#v err=%v", byDevice, err)
			}
			byState, err := tx.ListRoleGrants(ctx, generation, indexstore.RoleGrantQuery{Repository: f.repository, State: protocol.RoleGrantRevoked})
			if err != nil || len(byState) != 0 {
				t.Fatalf("revoked lookup = %#v err=%v", byState, err)
			}
			byParent, err := tx.ListRoleGrants(ctx, generation, indexstore.RoleGrantQuery{Repository: f.repository, ParentGrantID: strings.Repeat("9", 64)})
			if err != nil || len(byParent) != 0 {
				t.Fatalf("parent lookup = %#v err=%v", byParent, err)
			}

			// Generations are isolated: another generation sees nothing.
			if _, found, err := tx.Team(ctx, indexstore.TeamKey{Repository: f.repository, Coordinate: f.team}, other); err != nil || found {
				t.Fatalf("team leaked across generations: found=%t err=%v", found, err)
			}
			snapshot, err := tx.TeamPolicySnapshot(ctx, f.repository, other, indexstore.PermissionEvidenceQuery{})
			if err != nil || len(snapshot.Teams) != 0 || len(snapshot.RoleGrants) != 0 {
				t.Fatalf("snapshot leaked across generations: %#v err=%v", snapshot, err)
			}
			snapshot, err = tx.TeamPolicySnapshot(ctx, f.repository, generation, indexstore.PermissionEvidenceQuery{Team: f.team})
			if err != nil || len(snapshot.Organizations) != 1 || len(snapshot.Teams) != 1 || len(snapshot.RoleGrants) != 1 || len(snapshot.TeamSecurity) != 1 {
				t.Fatalf("snapshot=%#v err=%v", snapshot, err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}

		// A stale expected revision is a conflict, never a silent overwrite.
		err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			_, e := tx.ReplaceRoleGrantProjection(ctx, f.grantRecord(generation, &expires), 0)
			return e
		})
		if !errors.Is(err, indexstore.ErrProjectionConflict) {
			t.Fatalf("stale grant revision error = %v, want ErrProjectionConflict", err)
		}
		for _, conflict := range []func(indexstore.WriteTx) error{
			func(tx indexstore.WriteTx) error {
				_, e := tx.ReplaceOrganizationProjection(ctx, f.organizationRecord(generation), 0)
				return e
			},
			func(tx indexstore.WriteTx) error {
				_, e := tx.ReplaceTeamProjection(ctx, f.teamRecord(generation), 0)
				return e
			},
			func(tx indexstore.WriteTx) error {
				_, e := tx.ReplaceTeamSecurityProjection(ctx, f.securityRecord(generation), 0)
				return e
			},
		} {
			if err := store.Write(ctx, conflict); !errors.Is(err, indexstore.ErrProjectionConflict) {
				t.Fatalf("stale revision error = %v, want ErrProjectionConflict", err)
			}
		}

		// Resetting the generation clears only disposable projections.
		if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
			return tx.ResetGeneration(ctx, f.repository, generation)
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.View(ctx, func(tx indexstore.ReadTx) error {
			snapshot, err := tx.TeamPolicySnapshot(ctx, f.repository, generation, indexstore.PermissionEvidenceQuery{})
			if err != nil {
				return err
			}
			if len(snapshot.Organizations)+len(snapshot.Teams)+len(snapshot.RoleGrants)+len(snapshot.TeamSecurity) != 0 {
				t.Fatalf("generation reset left team-policy rows: %#v", snapshot)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}
