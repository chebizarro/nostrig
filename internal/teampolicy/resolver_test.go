package teampolicy

import (
	"testing"
	"time"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

func (f fixture) resolver(t *testing.T) *EffectivePermissionResolver {
	t.Helper()
	return &EffectivePermissionResolver{options: ResolverOptions{
		Clock: func() time.Time { return time.Unix(f.at, 0).UTC() },
	}}
}

func (f fixture) teamEntity(visibility protocol.OrganizationVisibility) protocol.OrganizationTeamV1 {
	payload := protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
		AuthorityRepository: f.repository, Organization: f.organization, Parent: f.organization,
		Visibility: visibility, RepositoryScopes: []string{f.repository},
		Policy: f.policy, PolicyEventID: f.policyEvent,
	}
	if visibility == protocol.VisibilityPrivate {
		payload.CurrentGroupKeyEpoch = &protocol.TeamGroupKeyEpochRef{Epoch: 1, RotationEventID: key(0xc3)}
	}
	return payload
}

func (f fixture) organizationEntity() protocol.OrganizationTeamV1 {
	return protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "cascadia", DisplayName: "Cascadia",
		AuthorityRepository: f.repository, Visibility: protocol.VisibilityPublic,
		RepositoryScopes: []string{f.repository}, Policy: f.policy, PolicyEventID: f.policyEvent,
	}
}

type snapshotOption func(*indexstore.TeamPolicySnapshot)

func (f fixture) snapshot(t *testing.T, grants []indexstore.RoleGrantRecord, options ...snapshotOption) indexstore.TeamPolicySnapshot {
	t.Helper()
	organization, err := indexstore.CanonicalOrganizationRecord(indexstore.OrganizationRecord{
		Key:          indexstore.OrganizationKey{Repository: f.repository, Coordinate: f.organization},
		Organization: f.organizationEntity(), EventID: key(0x01), Author: f.owner, CreatedAt: f.at,
		Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	team, err := indexstore.CanonicalTeamRecord(indexstore.TeamRecord{
		Key:  indexstore.TeamKey{Repository: f.repository, Coordinate: f.team},
		Team: f.teamEntity(protocol.VisibilityPublic), HierarchyDepth: 1, EventID: key(0x02),
		Author: f.owner, CreatedAt: f.at, Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	security, err := indexstore.CanonicalTeamSecurityRecord(indexstore.TeamSecurityRecord{
		Key:      indexstore.TeamSecurityKey{Repository: f.repository, Team: f.team},
		Frontier: []string{key(0x11)}, AppliedEventIDs: []string{key(0x11)}, Epoch: 1,
		EpochRotationEventID: key(0xc3), Completeness: indexstore.CompletenessComplete,
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := indexstore.TeamPolicySnapshot{
		Repository: f.repository, GenerationID: "live-v1",
		Organizations: []indexstore.OrganizationRecord{organization},
		Teams:         []indexstore.TeamRecord{team},
		RoleGrants:    grants,
		TeamSecurity:  []indexstore.TeamSecurityRecord{security},
	}
	for _, option := range options {
		option(&snapshot)
	}
	return snapshot
}

type grantSpec struct {
	principal    string
	grantID      string
	parent       string
	state        protocol.RoleGrantState
	roles        []protocol.GrantRole
	repositories []string
	projects     []string
	tasks        []string
	methods      []string
	worker       string
	reviewer     string
	delegated    string
	expiresAt    *int64
	depth        int
	issuedAt     int64
	completeness indexstore.Completeness
}

func (f fixture) grantRecord(t *testing.T, spec grantSpec) indexstore.RoleGrantRecord {
	t.Helper()
	if spec.state == "" {
		spec.state = protocol.RoleGrantActive
	}
	if len(spec.roles) == 0 {
		spec.roles = []protocol.GrantRole{protocol.GrantRoleTeamMember}
	}
	if len(spec.repositories) == 0 {
		spec.repositories = []string{f.repository}
	}
	if spec.depth == 0 {
		spec.depth = 1
	}
	if spec.issuedAt == 0 {
		spec.issuedAt = f.at - 100
	}
	if spec.completeness == "" {
		spec.completeness = indexstore.CompletenessComplete
	}
	record, err := indexstore.CanonicalRoleGrantRecord(indexstore.RoleGrantRecord{
		Key:     indexstore.RoleGrantKey{Repository: f.repository, Team: f.team, Principal: spec.principal},
		GrantID: spec.grantID, ParentGrantID: spec.parent, State: spec.state, Roles: spec.roles,
		RepositoryScopes: spec.repositories, ProjectScopes: spec.projects, TaskScopes: spec.tasks, MethodScopes: spec.methods,
		WorkerIdentity: spec.worker, ReviewerIdentity: spec.reviewer, DelegatedKey: spec.delegated,
		ExpiresAt: spec.expiresAt, DelegationDepth: spec.depth, IssuedAt: spec.issuedAt,
		IssuedByEventID: spec.grantID, SecurityFrontier: []string{key(0x11)},
		Policy: f.policy, PolicyEventID: f.policyEvent, Completeness: spec.completeness,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func TestGuestRequiresAnExplicitTaskOrProjectScope(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolver(t)
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
		f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11), roles: []protocol.GrantRole{protocol.GrantRoleTeamGuest}, tasks: []string{"task-a"}, projects: []string{"project-a"}, methods: []string{"task/get", "project/get"}}),
	})
	for name, request := range map[string]PermissionRequest{
		"task allowed":    {Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive, Method: "task/get", Task: "task-a"},
		"project allowed": {Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive, Method: "project/get", Project: "project-a"},
	} {
		if got := resolver.ResolveSnapshot(snapshot, request); got.Resolution != indexstore.AuthorizationAllowed {
			t.Fatalf("%s: %#v", name, got)
		}
	}
	for name, request := range map[string]PermissionRequest{
		"task refused":    {Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive, Method: "task/get", Task: "task-b"},
		"project refused": {Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive, Method: "project/get", Project: "project-b"},
	} {
		if got := resolver.ResolveSnapshot(snapshot, request); got.Resolution != indexstore.AuthorizationDenied {
			t.Fatalf("%s: %#v", name, got)
		}
	}
}

func TestResolveDirectGrant(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolver(t)
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{
		f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11), methods: []string{"task/update"}}),
	})
	decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive, Method: "task/update",
	})
	if decision.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("decision = %#v", decision)
	}
	if decision.RootPrincipal != f.memberA || decision.GrantID != key(0x11) {
		t.Fatalf("decision identity = %#v", decision)
	}
	// A method outside the grant's method scope is denied, not unresolved.
	denied := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive, Method: "task/delete",
	})
	if denied.Resolution != indexstore.AuthorizationDenied || denied.Reason != indexstore.ReasonScopeEscalation {
		t.Fatalf("out-of-scope decision = %#v", denied)
	}
}

// TestDelegationChainNarrowsAndNeverBroadens is the central intersection
// property: a child's own record cannot grant more than its ancestors allow.
func TestDelegationChainNarrowsAndNeverBroadens(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolver(t)
	other := "30617:" + f.owner + ":other"
	root := f.grantRecord(t, grantSpec{
		principal: f.memberA, grantID: key(0x11),
		roles:   []protocol.GrantRole{protocol.GrantRoleTeamLead, protocol.GrantRoleTeamMember},
		methods: []string{"task/claim", "task/update"},
	})
	// The child record claims a role, a repository, and a method its parent
	// never held. A projection could hold such a row after a rebuild bug; the
	// resolver must still refuse to hand out what the chain cannot support.
	child := f.grantRecord(t, grantSpec{
		principal: f.memberB, grantID: key(0x12), parent: key(0x11), depth: 2,
		roles:        []protocol.GrantRole{protocol.GrantRoleAdmin, protocol.GrantRoleTeamMember},
		repositories: []string{f.repository, other},
		methods:      []string{"task/update", "task/delete"},
	})
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{root, child})

	allowed := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberB, CommandAt: f.at, Check: AuthorityCheckDispatchLive, Method: "task/update",
	})
	if allowed.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("in-scope delegation = %#v", allowed)
	}
	if len(allowed.EffectiveRoles) != 1 || allowed.EffectiveRoles[0] != protocol.GrantRoleTeamMember {
		t.Fatalf("effective roles = %v, want only the intersection", allowed.EffectiveRoles)
	}
	if allowed.RootPrincipal != f.memberA {
		t.Fatalf("root principal = %q", allowed.RootPrincipal)
	}
	for _, escalation := range []PermissionRequest{
		{Repository: other, Signer: f.memberB, CommandAt: f.at, Check: AuthorityCheckDispatchLive},
		{Repository: f.repository, Signer: f.memberB, CommandAt: f.at, Check: AuthorityCheckDispatchLive, Method: "task/delete"},
	} {
		decision := resolver.ResolveSnapshot(snapshot, escalation)
		if decision.Resolution != indexstore.AuthorizationDenied {
			t.Fatalf("escalation %+v was not denied: %#v", escalation, decision)
		}
	}
}

func TestResolverRefusesRevokedExpiredAndUnissuedChains(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolver(t)
	past := f.at - 1
	future := f.at + 3600
	cases := []struct {
		name   string
		grant  grantSpec
		reason indexstore.ReasonCode
	}{
		{"revoked", grantSpec{principal: f.memberA, grantID: key(0x11), state: protocol.RoleGrantRevoked}, indexstore.ReasonGrantRevoked},
		{"expired", grantSpec{principal: f.memberA, grantID: key(0x11), expiresAt: &past}, indexstore.ReasonGrantExpired},
		{"issued after the command", grantSpec{principal: f.memberA, grantID: key(0x11), issuedAt: future}, indexstore.ReasonGrantAbsent},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{f.grantRecord(t, test.grant)})
			decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
				Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive,
			})
			if decision.Resolution != indexstore.AuthorizationDenied || decision.Reason != test.reason {
				t.Fatalf("decision = %#v", decision)
			}
		})
	}

	// An unexpired grant on the boundary is still live.
	live := f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11), expiresAt: &future})
	decision := resolver.ResolveSnapshot(f.snapshot(t, []indexstore.RoleGrantRecord{live}), PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive,
	})
	if decision.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("unexpired grant = %#v", decision)
	}
}

func TestDelegatedDeviceKeyAuthorizesOnlyWhileCertified(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolver(t)
	future := f.at + 3600
	past := f.at - 1

	certified := f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11), delegated: f.deviceA, expiresAt: &future})
	decision := resolver.ResolveSnapshot(f.snapshot(t, []indexstore.RoleGrantRecord{certified}), PermissionRequest{
		Repository: f.repository, Signer: f.deviceA, CommandAt: f.at, Check: AuthorityCheckDispatchLive,
	})
	if decision.Resolution != indexstore.AuthorizationAllowed || decision.RootPrincipal != f.memberA {
		t.Fatalf("certified device = %#v", decision)
	}

	lapsed := f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11), delegated: f.deviceA, expiresAt: &past})
	expired := resolver.ResolveSnapshot(f.snapshot(t, []indexstore.RoleGrantRecord{lapsed}), PermissionRequest{
		Repository: f.repository, Signer: f.deviceA, CommandAt: f.at, Check: AuthorityCheckDispatchLive,
	})
	if expired.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("lapsed device = %#v", expired)
	}

	// An impostor presenting an unrelated key holds nothing at all.
	impostor := resolver.ResolveSnapshot(f.snapshot(t, []indexstore.RoleGrantRecord{certified}), PermissionRequest{
		Repository: f.repository, Signer: key(0xff), CommandAt: f.at, Check: AuthorityCheckDispatchLive,
	})
	if impostor.Resolution != indexstore.AuthorizationDenied || impostor.Reason != indexstore.ReasonGrantAbsent {
		t.Fatalf("impostor = %#v", impostor)
	}
}

// TestIncompleteEvidenceIsUnresolvedAndAbsenceIsDenied is the distinction the
// whole fail-closed design turns on.
func TestIncompleteEvidenceIsUnresolvedAndAbsenceIsDenied(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolver(t)
	request := PermissionRequest{Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive}

	empty := resolver.ResolveSnapshot(indexstore.TeamPolicySnapshot{Repository: f.repository}, request)
	if empty.Resolution != indexstore.AuthorizationDenied || empty.Reason != indexstore.ReasonTeamPolicyAbsent {
		t.Fatalf("absent policy = %#v", empty)
	}

	grant := f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11)})
	incomplete := f.snapshot(t, []indexstore.RoleGrantRecord{grant}, func(s *indexstore.TeamPolicySnapshot) {
		record := s.TeamSecurity[0]
		record.Completeness = indexstore.CompletenessBoundedIncomplete
		record.Reason = indexstore.ReasonMissingGrantParent
		canonical, err := indexstore.CanonicalTeamSecurityRecord(record)
		if err != nil {
			t.Fatal(err)
		}
		s.TeamSecurity[0] = canonical
	})
	decision := resolver.ResolveSnapshot(incomplete, request)
	if decision.Resolution != indexstore.AuthorizationUnresolved || decision.Reason != indexstore.ReasonMissingGrantParent {
		t.Fatalf("incomplete evidence = %#v", decision)
	}

	// A chain whose parent grant is not projected is unresolved, never denied.
	orphan := f.grantRecord(t, grantSpec{principal: f.memberB, grantID: key(0x12), parent: key(0x99), depth: 2})
	missingParent := resolver.ResolveSnapshot(f.snapshot(t, []indexstore.RoleGrantRecord{orphan}), PermissionRequest{
		Repository: f.repository, Signer: f.memberB, CommandAt: f.at, Check: AuthorityCheckDispatchLive,
	})
	if missingParent.Resolution != indexstore.AuthorizationUnresolved || missingParent.Reason != indexstore.ReasonMissingGrantParent {
		t.Fatalf("missing parent = %#v", missingParent)
	}
}

// TestPrivateTeamAwaitingRotationIsUnresolved proves a private team's
// authorization is not settled between a membership change and its rotation.
func TestPrivateTeamAwaitingRotationIsUnresolved(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolver(t)
	grant := f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11)})
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{grant}, func(s *indexstore.TeamPolicySnapshot) {
		team := s.Teams[0]
		team.Team = f.teamEntity(protocol.VisibilityPrivate)
		team.TeamJSON = nil
		canonicalTeam, err := indexstore.CanonicalTeamRecord(team)
		if err != nil {
			t.Fatal(err)
		}
		s.Teams[0] = canonicalTeam
		security := s.TeamSecurity[0]
		security.RotationRequired = true
		canonicalSecurity, err := indexstore.CanonicalTeamSecurityRecord(security)
		if err != nil {
			t.Fatal(err)
		}
		s.TeamSecurity[0] = canonicalSecurity
	})
	decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive,
	})
	if decision.Resolution != indexstore.AuthorizationUnresolved || decision.Reason != indexstore.ReasonRotationRequired {
		t.Fatalf("private team awaiting rotation = %#v", decision)
	}
}

// TestForkedEpochIsUnresolved proves a client cannot act on a team whose epoch
// two coordination events disagree about.
func TestForkedEpochIsUnresolved(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolver(t)
	grant := f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11)})
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{grant}, func(s *indexstore.TeamPolicySnapshot) {
		security := s.TeamSecurity[0]
		security.EpochForkHeads = []string{key(0x51), key(0x52)}
		canonical, err := indexstore.CanonicalTeamSecurityRecord(security)
		if err != nil {
			t.Fatal(err)
		}
		s.TeamSecurity[0] = canonical
	})
	decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive,
	})
	if decision.Resolution != indexstore.AuthorizationUnresolved || decision.Reason != indexstore.ReasonEpochFork {
		t.Fatalf("forked epoch = %#v", decision)
	}
}

// TestClockSkewBoundIsClampedNotWidened proves a caller cannot configure a
// wider skew window than the frozen contract allows.
func TestClockSkewBoundIsClampedNotWidened(t *testing.T) {
	f := newFixture(t)
	grant := f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11)})
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{grant})
	limit := int64(protocol.MaxSecurityClockSkewSeconds)

	wide := &EffectivePermissionResolver{options: ResolverOptions{
		Clock:        func() time.Time { return time.Unix(f.at, 0).UTC() },
		MaxClockSkew: 24 * time.Hour,
	}}
	beyond := wide.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at + limit + 1, Check: AuthorityCheckDispatchLive,
	})
	if beyond.Resolution != indexstore.AuthorizationDenied || beyond.Reason != indexstore.ReasonClockSkew {
		t.Fatalf("a configured wide skew was honored: %#v", beyond)
	}

	narrow := &EffectivePermissionResolver{options: ResolverOptions{
		Clock:        func() time.Time { return time.Unix(f.at, 0).UTC() },
		MaxClockSkew: 10 * time.Second,
	}}
	inside := narrow.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at + 60, Check: AuthorityCheckDispatchLive,
	})
	if inside.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("a narrowed skew was not honored: %#v", inside)
	}
}

// TestPinnedGrantReferenceMustBePartOfTheChain proves a delegated signer cannot
// claim authority from a grant its chain does not contain.
func TestPinnedGrantReferenceMustBePartOfTheChain(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolver(t)
	grant := f.grantRecord(t, grantSpec{principal: f.memberA, grantID: key(0x11)})
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{grant})
	matching := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive, GrantReference: key(0x11),
	})
	if matching.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("matching pin = %#v", matching)
	}
	foreign := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive, GrantReference: key(0x99),
	})
	if foreign.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("foreign pin = %#v", foreign)
	}
}

func TestWorkerAndReviewerIdentityIntersection(t *testing.T) {
	f := newFixture(t)
	resolver := f.resolver(t)
	grant := f.grantRecord(t, grantSpec{
		principal: f.memberA, grantID: key(0x11), worker: "fleet-worker-1", reviewer: "fleet-reviewer",
	})
	snapshot := f.snapshot(t, []indexstore.RoleGrantRecord{grant})
	if decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive, WorkerIdentity: "fleet-worker-1",
	}); decision.Resolution != indexstore.AuthorizationAllowed {
		t.Fatalf("matching worker identity = %#v", decision)
	}
	if decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive, WorkerIdentity: "someone-else",
	}); decision.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("foreign worker identity = %#v", decision)
	}
	if decision := resolver.ResolveSnapshot(snapshot, PermissionRequest{
		Repository: f.repository, Signer: f.memberA, CommandAt: f.at, Check: AuthorityCheckDispatchLive, ReviewerIdentity: "someone-else",
	}); decision.Resolution != indexstore.AuthorizationDenied {
		t.Fatalf("foreign reviewer identity = %#v", decision)
	}
}

func TestHierarchyCyclesAndDepthFailClosed(t *testing.T) {
	f := newFixture(t)
	self := protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "fleet", DisplayName: "Fleet",
		AuthorityRepository: f.repository, Organization: f.organization, Parent: f.team,
		Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{f.repository},
		Policy: f.policy, PolicyEventID: f.policyEvent,
	}
	view := HierarchyView{
		Organizations: map[string]protocol.OrganizationTeamV1{f.organization: f.organizationEntity()},
		Teams:         map[string]protocol.OrganizationTeamV1{f.team: self},
	}
	if result := view.Resolve(f.team); result.Reason != indexstore.ReasonTeamHierarchyCycle {
		t.Fatalf("self-parenting team = %#v", result)
	}

	// A two-team cycle terminates as well.
	left := self
	left.Parent = f.otherTeam
	right := protocol.OrganizationTeamV1{
		Schema: protocol.SchemaOrganizationTeamV1, ID: "boats", DisplayName: "Boats",
		AuthorityRepository: f.repository, Organization: f.organization, Parent: f.team,
		Visibility: protocol.VisibilityPublic, RepositoryScopes: []string{f.repository},
		Policy: f.policy, PolicyEventID: f.policyEvent,
	}
	cyclic := HierarchyView{
		Organizations: map[string]protocol.OrganizationTeamV1{f.organization: f.organizationEntity()},
		Teams:         map[string]protocol.OrganizationTeamV1{f.team: left, f.otherTeam: right},
	}
	if result := cyclic.Resolve(f.team); result.Reason != indexstore.ReasonTeamHierarchyCycle {
		t.Fatalf("two-team cycle = %#v", result)
	}

	// A team whose parent has not been observed is unresolved, not a root.
	orphan := self
	orphan.Parent = f.otherTeam
	missing := HierarchyView{
		Organizations: map[string]protocol.OrganizationTeamV1{f.organization: f.organizationEntity()},
		Teams:         map[string]protocol.OrganizationTeamV1{f.team: orphan},
	}
	if result := missing.Resolve(f.team); result.Reason != indexstore.ReasonTeamHierarchyUnresolved {
		t.Fatalf("orphan team = %#v", result)
	}

	// A well-formed subteam resolves to depth two.
	child := self
	child.Parent = f.otherTeam
	parent := right
	parent.Parent = f.organization
	nested := HierarchyView{
		Organizations: map[string]protocol.OrganizationTeamV1{f.organization: f.organizationEntity()},
		Teams:         map[string]protocol.OrganizationTeamV1{f.team: child, f.otherTeam: parent},
	}
	result := nested.Resolve(f.team)
	if result.Reason != "" || result.Depth != 2 {
		t.Fatalf("nested team = %#v", result)
	}
}
