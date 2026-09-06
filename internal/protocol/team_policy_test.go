package protocol

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	gonostr "fiatjaf.com/nostr"
)

func tpKey(n byte) string {
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = n
	}
	return hex.EncodeToString(raw)
}

type tpFixture struct {
	owner         string
	principal     string
	delegatedKey  string
	repository    string
	policy        string
	policyEventID string
	organization  string
	team          string
	otherTeam     string
	grantID       string
	delegateID    string
	rotationID    string
	createdAt     int64
}

func newTPFixture(t *testing.T) tpFixture {
	t.Helper()
	f := tpFixture{
		owner:         tpKey(0xa1),
		principal:     tpKey(0xb1),
		delegatedKey:  tpKey(0xb2),
		policyEventID: tpKey(0xc0),
		grantID:       tpKey(0xc1),
		delegateID:    tpKey(0xc2),
		rotationID:    tpKey(0xc3),
		createdAt:     1_700_000_000,
	}
	f.repository = "30617:" + f.owner + ":nostrig"
	policyD, err := EntityDValue(EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.organization, err = EntityCoordinate(EntityOrganization, f.owner, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = EntityCoordinate(EntityTeam, f.owner, f.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	otherOrganization, err := EntityCoordinate(EntityOrganization, f.owner, f.repository, "other")
	if err != nil {
		t.Fatal(err)
	}
	if f.otherTeam, err = EntityCoordinate(EntityTeam, f.owner, otherOrganization, "outsiders"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f tpFixture) organization1() OrganizationTeamV1 {
	return OrganizationTeamV1{
		Schema:              SchemaOrganizationTeamV1,
		ID:                  "cascadia",
		DisplayName:         "Cascadia",
		AuthorityRepository: f.repository,
		Visibility:          VisibilityPublic,
		RepositoryScopes:    []string{f.repository},
		Policy:              f.policy,
		PolicyEventID:       f.policyEventID,
	}
}

func (f tpFixture) team1() OrganizationTeamV1 {
	return OrganizationTeamV1{
		Schema:              SchemaOrganizationTeamV1,
		ID:                  "fleet",
		DisplayName:         "Fleet",
		AuthorityRepository: f.repository,
		Organization:        f.organization,
		Parent:              f.organization,
		Visibility:          VisibilityPublic,
		RepositoryScopes:    []string{f.repository},
		Policy:              f.policy,
		PolicyEventID:       f.policyEventID,
	}
}

func (f tpFixture) grant1() RoleGrantSnapshotV1 {
	return RoleGrantSnapshotV1{
		Schema:                 SchemaRoleGrantSnapshotV1,
		Team:                   f.team,
		Principal:              f.principal,
		GrantID:                f.grantID,
		State:                  RoleGrantActive,
		Roles:                  []GrantRole{GrantRoleTeamMember},
		RepositoryScopes:       []string{f.repository},
		Policy:                 f.policy,
		PolicyEventID:          f.policyEventID,
		GrantOperationFrontier: []string{f.grantID},
	}
}

func tpNIP44(t *testing.T, version byte) string {
	t.Helper()
	raw := make([]byte, 128)
	raw[0] = version
	return base64.StdEncoding.EncodeToString(raw)
}

func tpEntityEvent(t *testing.T, entity CollaborationEntity, author string) *gonostr.Event {
	t.Helper()
	content, err := json.Marshal(entity)
	if err != nil {
		t.Fatal(err)
	}
	d, err := EntityDValue(entity.Type, entity.Scope, entity.ID)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := gonostr.PubKeyFromHex(author)
	if err != nil {
		t.Fatal(err)
	}
	return &gonostr.Event{
		Kind:      gonostr.Kind(KindCollaborationEntity),
		PubKey:    pk,
		CreatedAt: gonostr.Timestamp(1_700_000_000),
		Tags: gonostr.Tags{
			{TagSchema, entity.Schema},
			{TagD, d},
			{TagTopic, entity.Type.Topic()},
			{TagAddress, entity.Scope},
		},
		Content: string(content),
	}
}

func tpOperationEvent(t *testing.T, operation Operation, author string, createdAt int64) *gonostr.Event {
	t.Helper()
	content, err := json.Marshal(operation)
	if err != nil {
		t.Fatal(err)
	}
	pk, err := gonostr.PubKeyFromHex(author)
	if err != nil {
		t.Fatal(err)
	}
	tags := gonostr.Tags{
		{TagSchema, operation.Schema},
		{TagTopic, operation.Domain.Topic()},
		{TagOp, string(operation.Op)},
		{TagAddress, operation.Repository},
		{TagAddress, operation.Policy},
	}
	for _, target := range operation.Targets {
		tags = append(tags, gonostr.Tag{TagAddress, target})
	}
	return &gonostr.Event{
		Kind:      gonostr.Kind(KindOperation),
		PubKey:    pk,
		CreatedAt: gonostr.Timestamp(createdAt),
		Tags:      tags,
		Content:   string(content),
	}
}

func (f tpFixture) securityOperation(t *testing.T, op OperationName, payload any, parents ...string) Operation {
	t.Helper()
	value, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return Operation{
		Schema:        SchemaOperationV1,
		Domain:        DomainSecurity,
		Op:            op,
		Repository:    f.repository,
		Targets:       []string{f.team},
		Policy:        f.policy,
		PolicyEventID: f.policyEventID,
		Parents:       parents,
		Value:         value,
	}
}

func TestOrganizationTeamPayloadRules(t *testing.T) {
	f := newTPFixture(t)
	subteam, err := EntityCoordinate(EntityTeam, f.owner, f.organization, "boats")
	if err != nil {
		t.Fatal(err)
	}
	project, err := EntityCoordinate(EntityProject, f.owner, f.repository, "phase-2")
	if err != nil {
		t.Fatal(err)
	}

	organizationCases := []struct {
		name   string
		mutate func(*OrganizationTeamV1)
		wantOK bool
	}{
		{"valid", func(*OrganizationTeamV1) {}, true},
		{"unknown schema", func(p *OrganizationTeamV1) { p.Schema = "manifest.organization-team.v2" }, false},
		{"uppercase id", func(p *OrganizationTeamV1) { p.ID = "Cascadia" }, false},
		{"empty display name", func(p *OrganizationTeamV1) { p.DisplayName = "" }, false},
		{"display name with newline", func(p *OrganizationTeamV1) { p.DisplayName = "Cas\ncadia" }, false},
		{"parent forbidden", func(p *OrganizationTeamV1) { p.Parent = f.organization }, false},
		{"organization reference forbidden", func(p *OrganizationTeamV1) { p.Organization = f.organization }, false},
		{"private visibility refused", func(p *OrganizationTeamV1) {
			p.Visibility = VisibilityPrivate
			p.CurrentGroupKeyEpoch = &TeamGroupKeyEpochRef{Epoch: 1, RotationEventID: f.rotationID}
		}, false},
		{"authority not a repository", func(p *OrganizationTeamV1) { p.AuthorityRepository = f.organization }, false},
		{"scopes missing anchor", func(p *OrganizationTeamV1) {
			p.RepositoryScopes = []string{"30617:" + tpKey(0xee) + ":other"}
		}, false},
		{"empty scopes", func(p *OrganizationTeamV1) { p.RepositoryScopes = nil }, false},
		{"duplicate scope", func(p *OrganizationTeamV1) {
			p.RepositoryScopes = []string{f.repository, f.repository}
		}, false},
		{"policy for another repository", func(p *OrganizationTeamV1) {
			other, err := EntityDValue(EntityPolicy, "30617:"+tpKey(0xee)+":other", "current")
			if err != nil {
				t.Fatal(err)
			}
			p.Policy = "30910:" + f.owner + ":" + other
		}, false},
		{"policy event id not an event", func(p *OrganizationTeamV1) { p.PolicyEventID = "deadbeef" }, false},
		{"public with epoch reference", func(p *OrganizationTeamV1) {
			p.CurrentGroupKeyEpoch = &TeamGroupKeyEpochRef{Epoch: 1, RotationEventID: f.rotationID}
		}, false},
		{"project scope wrong namespace", func(p *OrganizationTeamV1) { p.ProjectScopes = []string{f.team} }, false},
		{"project scope accepted", func(p *OrganizationTeamV1) { p.ProjectScopes = []string{project} }, true},
	}
	for _, test := range organizationCases {
		t.Run("organization/"+test.name, func(t *testing.T) {
			payload := f.organization1()
			test.mutate(&payload)
			_, err := CanonicalOrganizationTeamV1(payload, EntityOrganization)
			if test.wantOK != (err == nil) {
				t.Fatalf("error = %v, wantOK = %v", err, test.wantOK)
			}
		})
	}

	teamCases := []struct {
		name   string
		mutate func(*OrganizationTeamV1)
		wantOK bool
	}{
		{"valid", func(*OrganizationTeamV1) {}, true},
		{"subteam parent", func(p *OrganizationTeamV1) { p.Parent = subteam }, true},
		{"missing parent", func(p *OrganizationTeamV1) { p.Parent = "" }, false},
		{"parent in another organization", func(p *OrganizationTeamV1) { p.Parent = f.otherTeam }, false},
		{"parent is a repository", func(p *OrganizationTeamV1) { p.Parent = f.repository }, false},
		{"organization missing", func(p *OrganizationTeamV1) { p.Organization = "" }, false},
		{"organization is a team", func(p *OrganizationTeamV1) { p.Organization = f.team }, false},
		{"authority not the organization anchor", func(p *OrganizationTeamV1) {
			p.AuthorityRepository = "30617:" + tpKey(0xee) + ":other"
		}, false},
		{"unknown visibility", func(p *OrganizationTeamV1) { p.Visibility = "secret" }, false},
		{"private with epoch", func(p *OrganizationTeamV1) {
			p.Visibility = VisibilityPrivate
			p.CurrentGroupKeyEpoch = &TeamGroupKeyEpochRef{Epoch: 3, RotationEventID: f.rotationID}
		}, true},
		{"private without epoch", func(p *OrganizationTeamV1) { p.Visibility = VisibilityPrivate }, false},
		{"private with zero epoch", func(p *OrganizationTeamV1) {
			p.Visibility = VisibilityPrivate
			p.CurrentGroupKeyEpoch = &TeamGroupKeyEpochRef{Epoch: 0, RotationEventID: f.rotationID}
		}, false},
		{"private with bad rotation reference", func(p *OrganizationTeamV1) {
			p.Visibility = VisibilityPrivate
			p.CurrentGroupKeyEpoch = &TeamGroupKeyEpochRef{Epoch: 3, RotationEventID: strings.ToUpper(f.rotationID)}
		}, false},
	}
	for _, test := range teamCases {
		t.Run("team/"+test.name, func(t *testing.T) {
			payload := f.team1()
			test.mutate(&payload)
			_, err := CanonicalOrganizationTeamV1(payload, EntityTeam)
			if test.wantOK != (err == nil) {
				t.Fatalf("error = %v, wantOK = %v", err, test.wantOK)
			}
		})
	}
}

func TestOrganizationTeamEntityIdentityAgreement(t *testing.T) {
	f := newTPFixture(t)
	organization, err := BuildOrganizationEntity(f.organization1())
	if err != nil {
		t.Fatal(err)
	}
	if organization.Scope != f.repository || organization.ID != "cascadia" {
		t.Fatalf("organization identity = %q/%q", organization.Scope, organization.ID)
	}
	team, err := BuildTeamEntity(f.team1())
	if err != nil {
		t.Fatal(err)
	}
	if team.Scope != f.organization || team.ID != "fleet" {
		t.Fatalf("team identity = %q/%q", team.Scope, team.ID)
	}

	// The generic envelope identity must agree with the typed payload, so a
	// relabelled entity cannot smuggle one team's policy under another's d.
	team.ID = "boats"
	if _, err := DecodeOrganizationTeam(team); err == nil {
		t.Fatal("relabelled team entity accepted")
	}
	organization.Scope = f.organization
	if _, err := DecodeOrganizationTeam(organization); err == nil {
		t.Fatal("rescoped organization entity accepted")
	}
	if _, err := DecodeOrganizationTeam(CollaborationEntity{Schema: SchemaCollaborationEntityV1, Type: EntityFormula}); err == nil {
		t.Fatal("formula entity decoded as an organization")
	}
}

func TestOrganizationTeamEntityEventValidation(t *testing.T) {
	f := newTPFixture(t)
	entity, err := BuildTeamEntity(f.team1())
	if err != nil {
		t.Fatal(err)
	}
	event := tpEntityEvent(t, entity, f.owner)
	if _, err := ValidateCollaborationEntityEvent(event); err != nil {
		t.Fatalf("valid team entity rejected: %v", err)
	}

	// Unknown top-level payload fields fail closed rather than being ignored.
	broken := tpEntityEvent(t, entity, f.owner)
	broken.Content = strings.Replace(broken.Content, `"display_name":"Fleet"`, `"display_name":"Fleet","future":1`, 1)
	if _, err := ValidateCollaborationEntityEvent(broken); err == nil {
		t.Fatal("unknown team payload field accepted")
	}

	// The d tag must remain the canonical namespaced coordinate.
	wrongD := tpEntityEvent(t, entity, f.owner)
	for i, tag := range wrongD.Tags {
		if tag[0] == TagD {
			wrongD.Tags[i] = gonostr.Tag{TagD, "team:" + entity.Scope + ":" + entity.ID}
		}
	}
	if _, err := ValidateCollaborationEntityEvent(wrongD); err == nil {
		t.Fatal("non-canonical team d value accepted")
	}

	// The topic tag must name the entity type.
	wrongTopic := tpEntityEvent(t, entity, f.owner)
	for i, tag := range wrongTopic.Tags {
		if tag[0] == TagTopic {
			wrongTopic.Tags[i] = gonostr.Tag{TagTopic, EntityOrganization.Topic()}
		}
	}
	if _, err := ValidateCollaborationEntityEvent(wrongTopic); err == nil {
		t.Fatal("team entity with organization topic accepted")
	}

	// The scope a tag must equal the content scope.
	wrongAddress := tpEntityEvent(t, entity, f.owner)
	for i, tag := range wrongAddress.Tags {
		if tag[0] == TagAddress {
			wrongAddress.Tags[i] = gonostr.Tag{TagAddress, f.repository}
		}
	}
	if _, err := ValidateCollaborationEntityEvent(wrongAddress); err == nil {
		t.Fatal("team entity with mismatched scope tag accepted")
	}
}

func TestGrantScopeDigestPreservesV1BytesWithoutTaskScopes(t *testing.T) {
	got := GrantScopeDigest(
		[]GrantRole{GrantRoleTeamMember},
		[]string{"repo"},
		[]string{"project"},
		nil,
		[]string{"task/get"},
		"",
		"",
	)
	const want = "fd92baaef8e25150c0b15cbd1e7183c029fa6a5edddfa97b035f0fe54511836e"
	if got != want {
		t.Fatalf("v1 scope digest = %q, want %q", got, want)
	}
}

func TestRoleGrantSnapshotRules(t *testing.T) {
	f := newTPFixture(t)
	expires := f.createdAt + 600
	tests := []struct {
		name   string
		mutate func(*RoleGrantSnapshotV1)
		wantOK bool
	}{
		{"valid", func(*RoleGrantSnapshotV1) {}, true},
		{"v1 task scopes refused", func(p *RoleGrantSnapshotV1) { p.TaskScopes = []string{"nostrig-2xg"} }, false},
		{"v2 task scopes accepted", func(p *RoleGrantSnapshotV1) {
			p.Schema = SchemaRoleGrantSnapshotV2
			p.TaskScopes = []string{"nostrig-2xg"}
		}, true},
		{"revoked", func(p *RoleGrantSnapshotV1) { p.State = RoleGrantRevoked }, true},
		{"unknown state", func(p *RoleGrantSnapshotV1) { p.State = "suspended" }, false},
		{"unknown schema", func(p *RoleGrantSnapshotV1) { p.Schema = SchemaSecurityGrantV1 }, false},
		{"team is an organization", func(p *RoleGrantSnapshotV1) { p.Team = f.organization }, false},
		{"team is a repository", func(p *RoleGrantSnapshotV1) { p.Team = f.repository }, false},
		{"principal not a pubkey", func(p *RoleGrantSnapshotV1) { p.Principal = "fleet-worker" }, false},
		{"uppercase principal", func(p *RoleGrantSnapshotV1) { p.Principal = strings.ToUpper(f.principal) }, false},
		{"grant id not an event", func(p *RoleGrantSnapshotV1) { p.GrantID = "grant-1" }, false},
		{"no roles", func(p *RoleGrantSnapshotV1) { p.Roles = nil }, false},
		{"unknown role", func(p *RoleGrantSnapshotV1) { p.Roles = []GrantRole{"root"} }, false},
		{"organization owner refused", func(p *RoleGrantSnapshotV1) {
			p.Roles = []GrantRole{GrantRoleOrganizationOwner}
		}, false},
		{"duplicate role", func(p *RoleGrantSnapshotV1) {
			p.Roles = []GrantRole{GrantRoleTeamMember, GrantRoleTeamMember}
		}, false},
		{"unsorted roles are canonicalized", func(p *RoleGrantSnapshotV1) {
			p.Roles = []GrantRole{GrantRoleWorker, GrantRoleAdmin}
		}, true},
		{"empty repository scopes", func(p *RoleGrantSnapshotV1) { p.RepositoryScopes = nil }, false},
		{"repository scope wrong kind", func(p *RoleGrantSnapshotV1) { p.RepositoryScopes = []string{f.team} }, false},
		{"method alias case", func(p *RoleGrantSnapshotV1) { p.MethodScopes = []string{"Task/Update"} }, false},
		{"method with underscore", func(p *RoleGrantSnapshotV1) { p.MethodScopes = []string{"task_update"} }, false},
		{"method with extra segment", func(p *RoleGrantSnapshotV1) { p.MethodScopes = []string{"task/update/extra"} }, false},
		{"method canonical", func(p *RoleGrantSnapshotV1) { p.MethodScopes = []string{"queue/claim-next"} }, true},
		{"duplicate method", func(p *RoleGrantSnapshotV1) {
			p.MethodScopes = []string{"task/update", "task/update"}
		}, false},
		{"delegated key without expiry", func(p *RoleGrantSnapshotV1) { p.DelegatedKey = f.delegatedKey }, false},
		{"delegated key with expiry", func(p *RoleGrantSnapshotV1) {
			p.DelegatedKey = f.delegatedKey
			p.ExpiresAt = &expires
		}, true},
		{"delegated key not a pubkey", func(p *RoleGrantSnapshotV1) {
			p.DelegatedKey = "device-1"
			p.ExpiresAt = &expires
		}, false},
		{"parent equals grant", func(p *RoleGrantSnapshotV1) { p.ParentGrantID = p.GrantID }, false},
		{"empty frontier", func(p *RoleGrantSnapshotV1) { p.GrantOperationFrontier = nil }, false},
		{"frontier not event ids", func(p *RoleGrantSnapshotV1) {
			p.GrantOperationFrontier = []string{"head"}
		}, false},
		{"duplicate frontier entry", func(p *RoleGrantSnapshotV1) {
			p.GrantOperationFrontier = []string{f.grantID, f.grantID}
		}, false},
		{"unsorted frontier is canonicalized", func(p *RoleGrantSnapshotV1) {
			p.GrantOperationFrontier = []string{f.rotationID, f.grantID}
		}, true},
		{"policy for another repository", func(p *RoleGrantSnapshotV1) {
			other, err := EntityDValue(EntityPolicy, "30617:"+tpKey(0xee)+":other", "current")
			if err != nil {
				t.Fatal(err)
			}
			p.Policy = "30910:" + f.owner + ":" + other
		}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload := f.grant1()
			test.mutate(&payload)
			canonical, err := CanonicalRoleGrantSnapshotV1(payload)
			if test.wantOK != (err == nil) {
				t.Fatalf("error = %v, wantOK = %v", err, test.wantOK)
			}
			if err != nil {
				return
			}
			if !sortedUniqueGrantRoles(canonical.Roles) {
				t.Fatalf("roles are not canonical: %v", canonical.Roles)
			}
			if !sortedUniqueHexIDs(canonical.GrantOperationFrontier) {
				t.Fatalf("frontier is not canonical: %v", canonical.GrantOperationFrontier)
			}
		})
	}
}

func sortedUniqueGrantRoles(roles []GrantRole) bool {
	for index := 1; index < len(roles); index++ {
		if roles[index-1] >= roles[index] {
			return false
		}
	}
	return true
}

func TestRoleGrantSnapshotEntityIdentity(t *testing.T) {
	f := newTPFixture(t)
	entity, err := BuildRoleGrantSnapshotEntity(f.grant1())
	if err != nil {
		t.Fatal(err)
	}
	if entity.Scope != f.team || entity.ID != f.principal {
		t.Fatalf("grant identity = %q/%q", entity.Scope, entity.ID)
	}
	d, err := RoleGrantDValue(f.team, f.principal)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := EntityDValue(EntityRoleGrantSnapshot, f.team, f.principal); d != want {
		t.Fatalf("RoleGrantDValue = %q, want %q", d, want)
	}
	event := tpEntityEvent(t, entity, f.owner)
	if _, err := ValidateCollaborationEntityEvent(event); err != nil {
		t.Fatalf("valid grant entity rejected: %v", err)
	}

	taskScoped := f.grant1()
	taskScoped.TaskScopes = []string{"nostrig-2xg"}
	taskEntity, err := BuildRoleGrantSnapshotEntity(taskScoped)
	if err != nil {
		t.Fatalf("build task-scoped grant snapshot: %v", err)
	}
	var taskPayload RoleGrantSnapshotV1
	if err := json.Unmarshal(taskEntity.Data, &taskPayload); err != nil || taskPayload.Schema != SchemaRoleGrantSnapshotV2 {
		t.Fatalf("task-scoped snapshot schema = %q, err = %v", taskPayload.Schema, err)
	}
	v1WithEmptyTaskField := entity
	v1WithEmptyTaskField.Data = json.RawMessage(strings.Replace(string(entity.Data), `"team":`, `"task_scopes":[],"team":`, 1))
	if _, err := DecodeRoleGrantSnapshot(v1WithEmptyTaskField); err == nil {
		t.Fatal("v1 snapshot with an empty task_scopes field accepted")
	}

	// The entity ID is the principal; a snapshot filed under a different
	// principal must not be accepted.
	impersonating := entity
	impersonating.ID = tpKey(0xb9)
	if _, err := DecodeRoleGrantSnapshot(impersonating); err == nil {
		t.Fatal("grant snapshot with a foreign entity id accepted")
	}
}

func TestSecurityOperationEnvelopeRules(t *testing.T) {
	f := newTPFixture(t)
	valid := SecurityRevokeOperationV1{Schema: SchemaSecurityRevokeV1, Team: f.team, GrantID: f.grantID}
	tests := []struct {
		name   string
		mutate func(*Operation)
		wantOK bool
	}{
		{"valid", func(*Operation) {}, true},
		{"no target", func(o *Operation) { o.Targets = nil }, false},
		{"two targets", func(o *Operation) { o.Targets = []string{f.team, f.otherTeam} }, false},
		{"organization target", func(o *Operation) { o.Targets = []string{f.organization} }, false},
		{"repository target", func(o *Operation) { o.Targets = []string{f.repository} }, false},
		{"foreign repository pin", func(o *Operation) {
			o.Repository = "30617:" + tpKey(0xee) + ":other"
			other, err := EntityDValue(EntityPolicy, o.Repository, "current")
			if err != nil {
				t.Fatal(err)
			}
			o.Policy = "30910:" + f.owner + ":" + other
		}, false},
		{"task selector", func(o *Operation) { o.TaskID = "nostrig-2xg" }, false},
		{"field selector", func(o *Operation) { o.Field = "status" }, false},
		{"dependency selector", func(o *Operation) { o.EdgeID = "edge-1" }, false},
		{"base checkpoint", func(o *Operation) {
			d, err := TaskCheckpointDValue(f.repository, "nostrig-2xg")
			if err != nil {
				t.Fatal(err)
			}
			o.BaseCheckpoint = "30911:" + f.owner + ":" + d
		}, false},
		{"import metadata", func(o *Operation) { o.Import = &ImportMetadata{BatchID: "b", Source: "s"} }, false},
		{"grant reference without parent", func(o *Operation) { o.Grant = tpKey(0xc8) }, false},
		{"grant reference as parent", func(o *Operation) {
			o.Grant = tpKey(0xc8)
			o.Parents = append(o.Parents, tpKey(0xc8))
			sortStringsForTest(o.Parents)
		}, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			operation := f.securityOperation(t, OpSecurityRevoke, valid, f.grantID)
			test.mutate(&operation)
			event := tpOperationEvent(t, operation, f.owner, f.createdAt)
			_, err := ValidateOperationEvent(event)
			if test.wantOK != (err == nil) {
				t.Fatalf("error = %v, wantOK = %v", err, test.wantOK)
			}
		})
	}
}

func sortStringsForTest(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j-1] > values[j]; j-- {
			values[j-1], values[j] = values[j], values[j-1]
		}
	}
}

func TestSecurityGrantPayloadRules(t *testing.T) {
	f := newTPFixture(t)
	within := f.createdAt + 3600
	past := f.createdAt - 1
	tooLate := f.createdAt + MaxDelegatedKeyLifetimeSeconds + 1
	base := func() SecurityGrantOperationV1 {
		return SecurityGrantOperationV1{
			Schema:           SchemaSecurityGrantV1,
			Team:             f.team,
			Principal:        f.principal,
			Roles:            []GrantRole{GrantRoleTeamMember},
			RepositoryScopes: []string{f.repository},
		}
	}
	tests := []struct {
		name    string
		mutate  func(*SecurityGrantOperationV1)
		parents []string
		wantOK  bool
	}{
		{"valid", func(*SecurityGrantOperationV1) {}, nil, true},
		{"v1 task scopes refused", func(p *SecurityGrantOperationV1) { p.TaskScopes = []string{"nostrig-2xg"} }, nil, false},
		{"v2 task scopes accepted", func(p *SecurityGrantOperationV1) {
			p.Schema = SchemaSecurityGrantV2
			p.TaskScopes = []string{"nostrig-2xg"}
		}, nil, true},
		{"unknown schema", func(p *SecurityGrantOperationV1) { p.Schema = SchemaSecurityRevokeV1 }, nil, false},
		{"team disagrees with target", func(p *SecurityGrantOperationV1) { p.Team = f.otherTeam }, nil, false},
		{"principal not a pubkey", func(p *SecurityGrantOperationV1) { p.Principal = "worker" }, nil, false},
		{"organization owner refused", func(p *SecurityGrantOperationV1) {
			p.Roles = []GrantRole{GrantRoleOrganizationOwner}
		}, nil, false},
		{"delegated key with valid expiry", func(p *SecurityGrantOperationV1) {
			p.DelegatedKey = f.delegatedKey
			p.ExpiresAt = &within
		}, nil, true},
		{"delegated key expiring in the past", func(p *SecurityGrantOperationV1) {
			p.DelegatedKey = f.delegatedKey
			p.ExpiresAt = &past
		}, nil, false},
		{"delegated key beyond 24 hours", func(p *SecurityGrantOperationV1) {
			p.DelegatedKey = f.delegatedKey
			p.ExpiresAt = &tooLate
		}, nil, false},
		{"parent without delegate", func(p *SecurityGrantOperationV1) { p.ParentGrantID = f.grantID },
			[]string{f.grantID}, false},
		{"delegate without parent", func(p *SecurityGrantOperationV1) { p.DelegateEventID = f.delegateID },
			[]string{f.delegateID}, false},
		{"indirect grant missing causal parents", func(p *SecurityGrantOperationV1) {
			p.ParentGrantID = f.grantID
			p.DelegateEventID = f.delegateID
		}, nil, false},
		{"indirect grant with causal parents", func(p *SecurityGrantOperationV1) {
			p.ParentGrantID = f.grantID
			p.DelegateEventID = f.delegateID
		}, []string{f.delegateID, f.grantID}, true},
		{"indirect grant with identical references", func(p *SecurityGrantOperationV1) {
			p.ParentGrantID = f.grantID
			p.DelegateEventID = f.grantID
		}, []string{f.grantID}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			payload := base()
			test.mutate(&payload)
			parents := append([]string(nil), test.parents...)
			sortStringsForTest(parents)
			operation := f.securityOperation(t, OpSecurityGrant, payload, parents...)
			event := tpOperationEvent(t, operation, f.owner, f.createdAt)
			_, err := ValidateOperationEvent(event)
			if test.wantOK != (err == nil) {
				t.Fatalf("error = %v, wantOK = %v", err, test.wantOK)
			}
		})
	}
	payload := base()
	operation := f.securityOperation(t, OpSecurityGrant, payload)
	operation.Value = json.RawMessage(strings.Replace(string(operation.Value), `"team":`, `"task_scopes":[],"team":`, 1))
	if _, err := ValidateOperationEvent(tpOperationEvent(t, operation, f.owner, f.createdAt)); err == nil {
		t.Fatal("v1 grant with an empty task_scopes field accepted")
	}
}

func TestSecurityRevokeAndDelegateCausalPins(t *testing.T) {
	f := newTPFixture(t)
	expires := f.createdAt + 60

	revoke := SecurityRevokeOperationV1{Schema: SchemaSecurityRevokeV1, Team: f.team, GrantID: f.grantID}
	if _, err := ValidateOperationEvent(tpOperationEvent(t, f.securityOperation(t, OpSecurityRevoke, revoke), f.owner, f.createdAt)); err == nil {
		t.Fatal("revoke without the grant as a causal parent accepted")
	}
	if _, err := ValidateOperationEvent(tpOperationEvent(t, f.securityOperation(t, OpSecurityRevoke, revoke, f.grantID), f.owner, f.createdAt)); err != nil {
		t.Fatalf("valid revoke rejected: %v", err)
	}
	oversized := revoke
	oversized.Reason = strings.Repeat("x", MaxSecurityReasonBytes+1)
	if _, err := ValidateOperationEvent(tpOperationEvent(t, f.securityOperation(t, OpSecurityRevoke, oversized, f.grantID), f.owner, f.createdAt)); err == nil {
		t.Fatal("oversized revoke reason accepted")
	}

	delegate := SecurityDelegateOperationV1{
		Schema:           SchemaSecurityDelegateV1,
		Team:             f.team,
		ParentGrantID:    f.grantID,
		Principal:        f.principal,
		Roles:            []GrantRole{GrantRoleTeamMember},
		RepositoryScopes: []string{f.repository},
		DelegatedKey:     f.delegatedKey,
		ExpiresAt:        &expires,
	}
	if _, err := ValidateOperationEvent(tpOperationEvent(t, f.securityOperation(t, OpSecurityDelegate, delegate), f.owner, f.createdAt)); err == nil {
		t.Fatal("delegate without the parent grant as a causal parent accepted")
	}
	if _, err := ValidateOperationEvent(tpOperationEvent(t, f.securityOperation(t, OpSecurityDelegate, delegate, f.grantID), f.owner, f.createdAt)); err != nil {
		t.Fatalf("valid delegate rejected: %v", err)
	}
	delegate.TaskScopes = []string{"nostrig-2xg"}
	if _, err := ValidateOperationEvent(tpOperationEvent(t, f.securityOperation(t, OpSecurityDelegate, delegate, f.grantID), f.owner, f.createdAt)); err == nil {
		t.Fatal("v1 delegate with task scopes accepted")
	}
	delegate.Schema = SchemaSecurityDelegateV2
	if _, err := ValidateOperationEvent(tpOperationEvent(t, f.securityOperation(t, OpSecurityDelegate, delegate, f.grantID), f.owner, f.createdAt)); err != nil {
		t.Fatalf("v2 delegate with task scopes rejected: %v", err)
	}
}

func TestTeamKeyRotationAndDistributionRules(t *testing.T) {
	f := newTPFixture(t)
	digest := TeamKeyRecipientDigest(2, []string{f.principal, f.owner})

	rotationCases := []struct {
		name    string
		mutate  func(*TeamKeyRotationV1)
		parents []string
		wantOK  bool
	}{
		{"valid", func(*TeamKeyRotationV1) {}, []string{f.rotationID}, true},
		{"genesis epoch", func(p *TeamKeyRotationV1) {
			p.Epoch = 1
			p.PreviousRotationEventID = ""
			p.RecipientDigest = TeamKeyRecipientDigest(1, []string{f.owner})
			p.RecipientCount = 1
		}, nil, true},
		{"zero epoch", func(p *TeamKeyRotationV1) { p.Epoch = 0 }, []string{f.rotationID}, false},
		{"genesis with previous rotation", func(p *TeamKeyRotationV1) { p.Epoch = 1 }, []string{f.rotationID}, false},
		{"later epoch without previous rotation", func(p *TeamKeyRotationV1) { p.PreviousRotationEventID = "" }, nil, false},
		{"previous rotation not a causal parent", func(*TeamKeyRotationV1) {}, nil, false},
		{"unknown reason", func(p *TeamKeyRotationV1) { p.Reason = "because" }, []string{f.rotationID}, false},
		{"digest not a sha256", func(p *TeamKeyRotationV1) { p.RecipientDigest = "abc" }, []string{f.rotationID}, false},
		{"zero recipients", func(p *TeamKeyRotationV1) { p.RecipientCount = 0 }, []string{f.rotationID}, false},
	}
	for _, test := range rotationCases {
		t.Run("rotate/"+test.name, func(t *testing.T) {
			payload := TeamKeyRotationV1{
				Schema:                  SchemaTeamKeyRotationV1,
				Team:                    f.team,
				Epoch:                   2,
				PreviousRotationEventID: f.rotationID,
				Reason:                  RotationMembershipChange,
				RecipientDigest:         digest,
				RecipientCount:          2,
			}
			test.mutate(&payload)
			operation := f.securityOperation(t, OpSecurityKeyRotate, payload, test.parents...)
			_, err := ValidateOperationEvent(tpOperationEvent(t, operation, f.owner, f.createdAt))
			if test.wantOK != (err == nil) {
				t.Fatalf("error = %v, wantOK = %v", err, test.wantOK)
			}
		})
	}

	distributionCases := []struct {
		name    string
		mutate  func(*TeamKeyDistributionV1)
		parents []string
		wantOK  bool
	}{
		{"valid", func(*TeamKeyDistributionV1) {}, []string{f.rotationID}, true},
		{"rotation not a causal parent", func(*TeamKeyDistributionV1) {}, nil, false},
		{"zero epoch", func(p *TeamKeyDistributionV1) { p.Epoch = 0 }, []string{f.rotationID}, false},
		{"recipient not a pubkey", func(p *TeamKeyDistributionV1) { p.Recipient = "device" }, []string{f.rotationID}, false},
		{"plaintext key material", func(p *TeamKeyDistributionV1) { p.KeyCiphertext = tpKey(0xf0) }, []string{f.rotationID}, false},
		{"empty ciphertext", func(p *TeamKeyDistributionV1) { p.KeyCiphertext = "" }, []string{f.rotationID}, false},
		{"wrong nip44 version", func(p *TeamKeyDistributionV1) { p.KeyCiphertext = tpNIP44(t, 1) }, []string{f.rotationID}, false},
		{"expiry in the past", func(p *TeamKeyDistributionV1) { p.NotAfter = f.createdAt - 1 }, []string{f.rotationID}, false},
		{"expiry beyond the window", func(p *TeamKeyDistributionV1) {
			p.NotAfter = f.createdAt + MaxTeamKeyDistributionLifetimeSeconds + 1
		}, []string{f.rotationID}, false},
	}
	for _, test := range distributionCases {
		t.Run("distribute/"+test.name, func(t *testing.T) {
			payload := TeamKeyDistributionV1{
				Schema:          SchemaTeamKeyDistributionV1,
				Team:            f.team,
				Epoch:           2,
				RotationEventID: f.rotationID,
				Recipient:       f.principal,
				KeyCiphertext:   tpNIP44(t, 2),
				NotAfter:        f.createdAt + 600,
			}
			test.mutate(&payload)
			operation := f.securityOperation(t, OpSecurityKeyDistribute, payload, test.parents...)
			_, err := ValidateOperationEvent(tpOperationEvent(t, operation, f.owner, f.createdAt))
			if test.wantOK != (err == nil) {
				t.Fatalf("error = %v, wantOK = %v", err, test.wantOK)
			}
		})
	}
}

func TestSecurityPayloadStrictDecoding(t *testing.T) {
	f := newTPFixture(t)
	payload := SecurityRevokeOperationV1{Schema: SchemaSecurityRevokeV1, Team: f.team, GrantID: f.grantID}
	operation := f.securityOperation(t, OpSecurityRevoke, payload, f.grantID)
	base := tpOperationEvent(t, operation, f.owner, f.createdAt)
	if _, err := ValidateOperationEvent(base); err != nil {
		t.Fatalf("valid revoke rejected: %v", err)
	}

	for _, test := range []struct {
		name    string
		content string
	}{
		{"unknown payload field", strings.Replace(base.Content, `"grant_id":`, `"future":1,"grant_id":`, 1)},
		{"duplicate payload key", strings.Replace(base.Content, `"grant_id":"`+f.grantID+`"`, `"grant_id":"`+f.grantID+`","grant_id":"`+f.grantID+`"`, 1)},
		{"value is an array", strings.Replace(base.Content, `"value":{`, `"value":[{`, 1) + "]"},
	} {
		t.Run(test.name, func(t *testing.T) {
			event := tpOperationEvent(t, operation, f.owner, f.createdAt)
			event.Content = test.content
			if _, err := ValidateOperationEvent(event); err == nil {
				t.Fatal("malformed security payload accepted")
			}
		})
	}
}

func TestSecurityVocabularyIsClosedAndComplete(t *testing.T) {
	want := []OperationName{
		OpSecurityDelegate, OpSecurityGrant, OpSecurityKeyDistribute,
		OpSecurityKeyRotate, OpSecurityRevoke,
	}
	got := DomainOperations(DomainSecurity)
	if len(got) != len(want) {
		t.Fatalf("security operations = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("security operations = %v, want %v", got, want)
		}
	}
	if OperationName("security/rotate").Valid() {
		t.Fatal("unknown security operation accepted")
	}
	for _, name := range got {
		domain, ok := name.Domain()
		if !ok || domain != DomainSecurity {
			t.Fatalf("%q domain = %q, %v", name, domain, ok)
		}
	}

	roles := GrantRoles()
	if len(roles) != 15 {
		t.Fatalf("got %d signed roles, want 15", len(roles))
	}
	for _, role := range roles {
		if !role.Valid() {
			t.Fatalf("catalog role %q is invalid", role)
		}
	}
	if GrantRoleOrganizationOwner.Grantable() {
		t.Fatal("organization-owner must not be grantable")
	}
	if !GrantRoleAdmin.Grantable() || GrantRole("root").Valid() {
		t.Fatal("role vocabulary is not closed")
	}
}

func TestTeamCoordinateHelpers(t *testing.T) {
	f := newTPFixture(t)
	repository, organizationID, err := ParseOrganizationCoordinate(f.organization)
	if err != nil {
		t.Fatal(err)
	}
	if repository != f.repository || organizationID != "cascadia" {
		t.Fatalf("organization = %q/%q", repository, organizationID)
	}
	organization, teamID, err := ParseTeamCoordinate(f.team)
	if err != nil {
		t.Fatal(err)
	}
	if organization != f.organization || teamID != "fleet" {
		t.Fatalf("team = %q/%q", organization, teamID)
	}
	anchor, err := TeamAnchorRepository(f.team)
	if err != nil {
		t.Fatal(err)
	}
	if anchor != f.repository {
		t.Fatalf("anchor = %q, want %q", anchor, f.repository)
	}
	for _, bad := range []string{f.repository, f.organization, f.policy, "30910:" + f.owner + ":team:x:y", ""} {
		if _, err := TeamAnchorRepository(bad); err == nil {
			t.Fatalf("accepted %q as a team coordinate", bad)
		}
	}

	// A nested coordinate whose names are long enough to overflow the frozen
	// 512-byte d limit must fail closed rather than silently truncate.
	long := strings.Repeat("z", MaxTeamPolicyIdentifierBytes)
	deepRepository := "30617:" + f.owner + ":" + long
	deepOrganization, err := EntityCoordinate(EntityOrganization, f.owner, deepRepository, long)
	if err != nil {
		t.Fatal(err)
	}
	deepTeam, err := EntityCoordinate(EntityTeam, f.owner, deepOrganization, long)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RoleGrantDValue(deepTeam, f.principal); err == nil {
		t.Fatal("oversized grant d value accepted")
	}
}

func TestTeamKeyRecipientDigestIsOrderIndependent(t *testing.T) {
	f := newTPFixture(t)
	forward := TeamKeyRecipientDigest(7, []string{f.owner, f.principal})
	reverse := TeamKeyRecipientDigest(7, []string{f.principal, f.owner})
	if forward != reverse {
		t.Fatalf("digest depends on input order: %s != %s", forward, reverse)
	}
	if TeamKeyRecipientDigest(8, []string{f.owner, f.principal}) == forward {
		t.Fatal("digest does not bind the epoch")
	}
	if TeamKeyRecipientDigest(7, []string{f.owner}) == forward {
		t.Fatal("digest does not bind the recipient set")
	}
	if !lowerHexDigest(forward) {
		t.Fatalf("digest %q is not a lowercase sha256", forward)
	}
}

func TestDecodeSecurityOperationRequiresCreatedAt(t *testing.T) {
	f := newTPFixture(t)
	operation := f.securityOperation(t, OpSecurityRevoke,
		SecurityRevokeOperationV1{Schema: SchemaSecurityRevokeV1, Team: f.team, GrantID: f.grantID}, f.grantID)
	if _, err := DecodeSecurityOperation(operation, 0); err == nil {
		t.Fatal("security operation decoded without a signed instant")
	}
	payload, err := DecodeSecurityOperation(operation, f.createdAt)
	if err != nil {
		t.Fatal(err)
	}
	if payload.SecurityOperation() != OpSecurityRevoke || payload.TeamCoordinate() != f.team {
		t.Fatalf("payload = %#v", payload)
	}
	if _, err := DecodeSecurityOperation(Operation{Domain: DomainTask, Op: OpFieldSet}, f.createdAt); err == nil {
		t.Fatal("task operation decoded as a security operation")
	}
}
