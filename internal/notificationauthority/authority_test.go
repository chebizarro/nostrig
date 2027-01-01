package notificationauthority

import (
	"context"
	"encoding/hex"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/notificationworker"
	"github.com/chebizarro/nostrig/internal/protocol"
)

const authorityTestAt int64 = 1_700_000_000

type authorityFixture struct {
	owner        string
	member       string
	device       string
	otherOwner   string
	repository   string
	otherRepo    string
	organization string
	team         string
	generation   string
	policy       string
	policyEvent  string
}

func newAuthorityFixture(t *testing.T) authorityFixture {
	t.Helper()
	f := authorityFixture{
		owner: key(0xa1), member: key(0xb1), device: key(0xd1), otherOwner: key(0xe1),
		generation: "notification-authority-v1", policyEvent: key(0xc0),
	}
	f.repository = "30617:" + f.owner + ":nostrig"
	f.otherRepo = "30617:" + f.otherOwner + ":other"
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

func key(value byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = value
	}
	return hex.EncodeToString(raw)
}

func (f authorityFixture) grant(t *testing.T, principal string) indexstore.RoleGrantRecord {
	t.Helper()
	record, err := indexstore.CanonicalRoleGrantRecord(indexstore.RoleGrantRecord{
		Key:                  indexstore.RoleGrantKey{Repository: f.repository, Team: f.team, Principal: principal},
		ProjectionGeneration: f.generation,
		GrantID:              key(0x11), State: protocol.RoleGrantActive,
		Roles: []protocol.GrantRole{protocol.GrantRoleTeamMember}, RepositoryScopes: []string{f.repository},
		DelegationDepth: 1, IssuedAt: authorityTestAt - 100, IssuedByEventID: key(0x11),
		SecurityFrontier: []string{key(0x11)}, Policy: f.policy, PolicyEventID: f.policyEvent,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f authorityFixture) organizationRecord(t *testing.T) indexstore.OrganizationRecord {
	t.Helper()
	payload := protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
		AuthorityRepository: f.repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{f.repository}, Policy: f.policy, PolicyEventID: f.policyEvent,
	}
	record, err := indexstore.CanonicalOrganizationRecord(indexstore.OrganizationRecord{
		Key:                  indexstore.OrganizationKey{Repository: f.repository, Coordinate: f.organization},
		ProjectionGeneration: f.generation, Organization: payload,
		EventID: key(0x01), Author: f.owner, CreatedAt: authorityTestAt - 200,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f authorityFixture) teamRecord(t *testing.T) indexstore.TeamRecord {
	t.Helper()
	payload := protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
		AuthorityRepository: f.repository, Organization: f.organization, Parent: f.organization,
		Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{f.repository},
		Policy: f.policy, PolicyEventID: f.policyEvent,
	}
	record, err := indexstore.CanonicalTeamRecord(indexstore.TeamRecord{
		Key:                  indexstore.TeamKey{Repository: f.repository, Coordinate: f.team},
		ProjectionGeneration: f.generation, Team: payload, HierarchyDepth: 1,
		EventID: key(0x02), Author: f.owner, CreatedAt: authorityTestAt - 200,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f authorityFixture) securityRecord(t *testing.T) indexstore.TeamSecurityRecord {
	t.Helper()
	record, err := indexstore.CanonicalTeamSecurityRecord(indexstore.TeamSecurityRecord{
		Key:                  indexstore.TeamSecurityKey{Repository: f.repository, Team: f.team},
		ProjectionGeneration: f.generation, Frontier: []string{key(0x11)},
		AppliedEventIDs: []string{key(0x11)}, Epoch: 1,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func (f authorityFixture) store(t *testing.T, grants []indexstore.RoleGrantRecord, security indexstore.TeamSecurityRecord, revocations map[string]int64) indexstore.Store {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "authority.sqlite"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
			Repository: f.repository, GenerationID: f.generation, Status: indexstore.GenerationStaging,
			Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(f.generation)),
			StartedAt: time.Unix(authorityTestAt-300, 0).UTC(),
		}); err != nil {
			return err
		}
		if _, err := tx.ReplaceOrganizationProjection(ctx, f.organizationRecord(t), 0); err != nil {
			return err
		}
		if _, err := tx.ReplaceTeamProjection(ctx, f.teamRecord(t), 0); err != nil {
			return err
		}
		for _, grant := range grants {
			if _, err := tx.ReplaceRoleGrantProjection(ctx, grant, 0); err != nil {
				return err
			}
		}
		if _, err := tx.ReplaceTeamSecurityProjection(ctx, security, 0); err != nil {
			return err
		}
		for eventID, createdAt := range revocations {
			raw := []byte("{}")
			if _, err := tx.PutValidEvent(ctx, indexstore.ValidEventRecord{
				EventID: eventID, Kind: protocol.KindOperation, PubKey: f.owner, CreatedAt: createdAt,
				Repository: f.repository, Raw: raw, RawDigest: indexstore.DigestBytes(raw),
				Encoding: indexstore.RawEncodingCanonicalNostrJSON, FirstSeenAt: time.Unix(createdAt, 0).UTC(),
			}); err != nil {
				return err
			}
		}
		return tx.ActivateGeneration(ctx, f.repository, f.generation, "")
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

func (f authorityFixture) request() notificationworker.ReadAuthorityRequest {
	return notificationworker.ReadAuthorityRequest{
		Repository: f.repository, Principal: f.member, Team: f.team,
		SourceCreatedAt: authorityTestAt, Now: authorityTestAt + 100,
	}
}

func TestResolveRecipientReadActiveCompleteGrant(t *testing.T) {
	f := newAuthorityFixture(t)
	store := f.store(t, []indexstore.RoleGrantRecord{f.grant(t, f.member)}, f.securityRecord(t), nil)
	authority := New(store)
	decision, err := authority.ResolveRecipientRead(context.Background(), f.request())
	if err != nil {
		t.Fatal(err)
	}
	if !decision.AtSource.Readable || !decision.AtSource.Complete || !decision.Current.Readable || !decision.Current.Complete {
		t.Fatalf("decision = %#v", decision)
	}
	if len(decision.Revision) != 64 {
		t.Fatalf("revision = %q", decision.Revision)
	}
	repeated, err := authority.ResolveRecipientRead(context.Background(), f.request())
	if err != nil || repeated.Revision != decision.Revision {
		t.Fatalf("repeated revision = %q err=%v, want %q", repeated.Revision, err, decision.Revision)
	}
}

func TestResolveRecipientReadRefusesAbsentScopedOutAndIncompleteGrants(t *testing.T) {
	cases := map[string]func(*testing.T, authorityFixture) []indexstore.RoleGrantRecord{
		"no grant": func(_ *testing.T, _ authorityFixture) []indexstore.RoleGrantRecord { return nil },
		"repository outside scope": func(t *testing.T, f authorityFixture) []indexstore.RoleGrantRecord {
			grant := f.grant(t, f.member)
			grant.RepositoryScopes = []string{f.otherRepo}
			canonical, err := indexstore.CanonicalRoleGrantRecord(grant)
			if err != nil {
				t.Fatal(err)
			}
			return []indexstore.RoleGrantRecord{canonical}
		},
		"incomplete projection": func(t *testing.T, f authorityFixture) []indexstore.RoleGrantRecord {
			grant := f.grant(t, f.member)
			grant.Completeness = indexstore.CompletenessBoundedIncomplete
			grant.Reason = indexstore.ReasonIncompleteTeamEvidence
			canonical, err := indexstore.CanonicalRoleGrantRecord(grant)
			if err != nil {
				t.Fatal(err)
			}
			return []indexstore.RoleGrantRecord{canonical}
		},
	}
	for name, grants := range cases {
		t.Run(name, func(t *testing.T) {
			f := newAuthorityFixture(t)
			store := f.store(t, grants(t, f), f.securityRecord(t), nil)
			decision, err := New(store).ResolveRecipientRead(context.Background(), f.request())
			if err != nil {
				t.Fatal(err)
			}
			if decision.AtSource.Readable || decision.Current.Readable {
				t.Fatalf("decision = %#v", decision)
			}
			if name == "incomplete projection" && (decision.AtSource.Complete || decision.Current.Complete) {
				t.Fatalf("incomplete projection was treated as complete: %#v", decision)
			}
		})
	}
}

func TestResolveRecipientReadAppliesRevocationAtItsSignedInstant(t *testing.T) {
	f := newAuthorityFixture(t)
	grant := f.grant(t, f.member)
	grant.State = protocol.RoleGrantRevoked
	grant.RevokedByEventID = key(0x44)
	grant, err := indexstore.CanonicalRoleGrantRecord(grant)
	if err != nil {
		t.Fatal(err)
	}
	store := f.store(t, []indexstore.RoleGrantRecord{grant}, f.securityRecord(t), map[string]int64{
		grant.RevokedByEventID: authorityTestAt + 50,
	})
	decision, err := New(store).ResolveRecipientRead(context.Background(), f.request())
	if err != nil {
		t.Fatal(err)
	}
	if !decision.AtSource.Readable || !decision.AtSource.Complete {
		t.Fatalf("source visibility = %#v", decision.AtSource)
	}
	if decision.Current.Readable || !decision.Current.Complete || decision.Current.Reason != string(indexstore.ReasonGrantRevoked) {
		t.Fatalf("current visibility = %#v", decision.Current)
	}

	request := f.request()
	request.SourceCreatedAt = authorityTestAt + 75
	decision, err = New(store).ResolveRecipientRead(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if decision.AtSource.Readable || !decision.AtSource.Complete {
		t.Fatalf("revocation preceding source was not refused: %#v", decision.AtSource)
	}
}

func TestResolveRootOwnerDelegateAndRetiredDelegation(t *testing.T) {
	f := newAuthorityFixture(t)
	expires := authorityTestAt + 1_000
	grant := f.grant(t, f.member)
	grant.DelegatedKey, grant.ExpiresAt = f.device, &expires
	grant, err := indexstore.CanonicalRoleGrantRecord(grant)
	if err != nil {
		t.Fatal(err)
	}
	store := f.store(t, []indexstore.RoleGrantRecord{grant}, f.securityRecord(t), nil)
	authority := New(store)
	authority.Now = func() time.Time { return time.Unix(authorityTestAt+100, 0).UTC() }
	if root, err := authority.ResolveRoot(context.Background(), f.repository, f.owner, ""); err != nil || root != f.owner {
		t.Fatalf("owner root = %q err=%v", root, err)
	}
	if root, err := authority.ResolveRoot(context.Background(), f.repository, f.device, ""); err != nil || root != f.member {
		t.Fatalf("delegate root = %q err=%v", root, err)
	}

	grant.State = protocol.RoleGrantRevoked
	grant.RevokedByEventID = key(0x45)
	grant, err = indexstore.CanonicalRoleGrantRecord(grant)
	if err != nil {
		t.Fatal(err)
	}
	retiredStore := f.store(t, []indexstore.RoleGrantRecord{grant}, f.securityRecord(t), map[string]int64{
		grant.RevokedByEventID: authorityTestAt + 50,
	})
	retired := New(retiredStore)
	retired.Now = authority.Now
	if root, err := retired.ResolveRoot(context.Background(), f.repository, f.device, ""); root != "" || !errors.Is(err, ErrRootUnresolved) {
		t.Fatalf("retired delegate root = %q err=%v", root, err)
	}
}

func TestResolveRootRevisionReturnsActiveVsRetiredGeneration(t *testing.T) {
	f := newAuthorityFixture(t)
	ctx := context.Background()
	expires := authorityTestAt + 1_000
	grantActive := f.grant(t, f.member)
	grantActive.DelegatedKey, grantActive.ExpiresAt = f.device, &expires
	grantActive, err := indexstore.CanonicalRoleGrantRecord(grantActive)
	if err != nil {
		t.Fatal(err)
	}
	grantRevoked := f.grant(t, f.member)
	grantRevoked.State = protocol.RoleGrantRevoked
	grantRevoked.RevokedByEventID = key(0x99)
	grantRevoked, err = indexstore.CanonicalRoleGrantRecord(grantRevoked)
	if err != nil {
		t.Fatal(err)
	}
	n1, n2 := f.generation+"-N1", f.generation+"-N2"
	store := twoGenerationStore(t, f, n1, grantActive, n2, grantRevoked, grantRevoked.RevokedByEventID)
	authority := New(store)
	authority.Now = func() time.Time { return time.Unix(authorityTestAt+100, 0).UTC() }
	t.Run("N1", func(t *testing.T) {
		if root, err := authority.ResolveRoot(ctx, f.repository, f.device, n1); err != nil || root != f.member {
			t.Fatalf("root = %q err=%v, want %s", root, err, f.member)
		}
	})
	t.Run("N2", func(t *testing.T) {
		if root, err := authority.ResolveRoot(ctx, f.repository, f.device, n2); root != "" || !errors.Is(err, ErrRootUnresolved) {
			t.Fatalf("root = %q err=%v, want ErrRootUnresolved", root, err)
		}
	})
	t.Run("active", func(t *testing.T) {
		if root, err := authority.ResolveRoot(ctx, f.repository, f.device, ""); root != "" || !errors.Is(err, ErrRootUnresolved) {
			t.Fatalf("root = %q err=%v, want ErrRootUnresolved", root, err)
		}
	})
}

func twoGenerationStore(t *testing.T, f authorityFixture, n1ID string, n1Grant indexstore.RoleGrantRecord, n2ID string, n2Grant indexstore.RoleGrantRecord, revokeEventID string) indexstore.Store {
	t.Helper()
	ctx := context.Background()
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "two-gen.sqlite"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Write(ctx, func(tx indexstore.WriteTx) error {
		for _, id := range []string{n1ID, n2ID} {
			if err := tx.CreateGeneration(ctx, indexstore.GenerationRecord{
				Repository: f.repository, GenerationID: id, Status: indexstore.GenerationStaging,
				Mode: indexstore.RebuildFullHistory, InputSetDigest: indexstore.DigestBytes([]byte(id)),
				StartedAt: time.Unix(authorityTestAt-300, 0).UTC(),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	activateGeneration(t, store, f, n1ID, n1Grant, "", "")
	activateGeneration(t, store, f, n2ID, n2Grant, revokeEventID, n1ID)
	return store
}

func activateGeneration(t *testing.T, store indexstore.Store, f authorityFixture, genID string, grant indexstore.RoleGrantRecord, revokeEventID, expectedActive string) {
	t.Helper()
	org, team, security := f.organizationRecord(t), f.teamRecord(t), f.securityRecord(t)
	grant.ProjectionGeneration, org.ProjectionGeneration = genID, genID
	team.ProjectionGeneration, security.ProjectionGeneration = genID, genID
	if err := store.Write(context.Background(), func(tx indexstore.WriteTx) error {
		if _, err := tx.ReplaceOrganizationProjection(context.Background(), org, 0); err != nil {
			return err
		}
		if _, err := tx.ReplaceTeamProjection(context.Background(), team, 0); err != nil {
			return err
		}
		if _, err := tx.ReplaceTeamSecurityProjection(context.Background(), security, 0); err != nil {
			return err
		}
		if _, err := tx.ReplaceRoleGrantProjection(context.Background(), grant, 0); err != nil {
			return err
		}
		if revokeEventID != "" {
			if _, err := tx.PutValidEvent(context.Background(), indexstore.ValidEventRecord{
				EventID: revokeEventID, Kind: protocol.KindOperation, PubKey: f.owner,
				CreatedAt: authorityTestAt + 50, Repository: f.repository, Raw: []byte("{}"),
				RawDigest: indexstore.DigestBytes([]byte("{}")),
				Encoding:  indexstore.RawEncodingCanonicalNostrJSON, FirstSeenAt: time.Unix(authorityTestAt+50, 0).UTC(),
			}); err != nil {
				return err
			}
		}
		return tx.ActivateGeneration(context.Background(), f.repository, genID, expectedActive)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestGrantBackedAuthorityHonorsPinnedGenerationOverActiveSwap(t *testing.T) {
	f := newAuthorityFixture(t)
	ctx := context.Background()
	grantActive := f.grant(t, f.member)
	grantActive, err := indexstore.CanonicalRoleGrantRecord(grantActive)
	if err != nil {
		t.Fatal(err)
	}
	grantRevoked := f.grant(t, f.member)
	grantRevoked.State = protocol.RoleGrantRevoked
	grantRevoked.RevokedByEventID = key(0xaa)
	grantRevoked, err = indexstore.CanonicalRoleGrantRecord(grantRevoked)
	if err != nil {
		t.Fatal(err)
	}
	n1, n2 := f.generation+"-N1", f.generation+"-N2"
	store := twoGenerationStore(t, f, n1, grantActive, n2, grantRevoked, grantRevoked.RevokedByEventID)
	authority := New(store)
	authority.Now = func() time.Time { return time.Unix(authorityTestAt+100, 0).UTC() }

	request := f.request()
	request.Now = authorityTestAt + 100

	request.PinnedGeneration = n1
	decision, err := authority.ResolveRecipientRead(ctx, request)
	if err != nil {
		t.Fatalf("N1 pinned: %v", err)
	}
	if !decision.AtSource.Readable || !decision.Current.Readable {
		t.Fatalf("N1 pinned decision = %#v, want readable", decision)
	}

	request.PinnedGeneration = ""
	decision, err = authority.ResolveRecipientRead(ctx, request)
	if err != nil {
		t.Fatalf("active generation: %v", err)
	}
	if !decision.AtSource.Readable {
		t.Fatalf("active at-source = %#v, want readable (grant active at source time)", decision)
	}
	if decision.Current.Readable {
		t.Fatalf("active current = %#v, want not-readable (grant revoked in N2)", decision)
	}

	request.PinnedGeneration = n2
	decision, err = authority.ResolveRecipientRead(ctx, request)
	if err != nil {
		t.Fatalf("N2 pinned: %v", err)
	}
	if !decision.AtSource.Readable {
		t.Fatalf("N2 pinned at-source = %#v, want readable (active at source time)", decision)
	}
	if decision.Current.Readable {
		t.Fatalf("N2 pinned current = %#v, want not-readable (grant revoked)", decision)
	}
}
