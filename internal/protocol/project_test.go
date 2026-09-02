package protocol

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type projectFixture struct {
	owner        string
	other        string
	repository   string
	otherRepo    string
	policy       string
	policyEvent  string
	coordinate   string
	initiative   string
	organization string
	team         string
}

func newProjectFixture(t *testing.T) projectFixture {
	t.Helper()
	f := projectFixture{
		owner:       strings.Repeat("a", 64),
		other:       strings.Repeat("b", 64),
		policyEvent: strings.Repeat("c", 64),
	}
	f.repository = "30617:" + f.owner + ":manifest"
	f.otherRepo = "30617:" + f.owner + ":other"
	policyD, err := EntityDValue(EntityPolicy, f.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	f.policy = "30910:" + f.owner + ":" + policyD
	if f.coordinate, err = ProjectCoordinate(EntityProject, f.owner, f.repository, "roadmap"); err != nil {
		t.Fatal(err)
	}
	if f.initiative, err = ProjectCoordinate(EntityInitiative, f.owner, f.repository, "north-star"); err != nil {
		t.Fatal(err)
	}
	if f.organization, err = EntityCoordinate(EntityOrganization, f.owner, f.repository, "cascadia"); err != nil {
		t.Fatal(err)
	}
	if f.team, err = EntityCoordinate(EntityTeam, f.owner, f.organization, "fleet"); err != nil {
		t.Fatal(err)
	}
	return f
}

// project returns a minimal valid project.
func (f projectFixture) project() ProjectV1 {
	return ProjectV1{
		Schema: SchemaProjectV1, Variant: ProjectVariantProject, ID: "roadmap",
		ProjectCoordinate: f.coordinate, Repository: f.repository,
		Policy: f.policy, PolicyEventID: f.policyEvent,
		Name: "Roadmap", Owner: f.owner,
		Status: ProjectStatusInProgress, Health: ProjectHealthOnTrack, Priority: 2,
		RollupPolicy: ProjectRollupPolicy{IncludeTasks: true, Subprojects: ProjectSubprojectRollupDirect},
		RoadmapRank:  100,
	}
}

func (f projectFixture) initiativePayload() ProjectV1 {
	payload := f.project()
	payload.Variant = ProjectVariantInitiative
	payload.ID = "north-star"
	payload.ProjectCoordinate = f.initiative
	payload.Name = "North star"
	return payload
}

func (f projectFixture) milestone(t *testing.T) ProjectV1 {
	t.Helper()
	coordinate, err := ProjectCoordinate(EntityProject, f.owner, f.repository, "beta")
	if err != nil {
		t.Fatal(err)
	}
	payload := f.project()
	payload.Variant = ProjectVariantMilestone
	payload.ID = "beta"
	payload.ProjectCoordinate = coordinate
	payload.Name = "Beta"
	payload.Parent = f.coordinate
	return payload
}

func int64Ptr(value int64) *int64 { return &value }

// A valid project round-trips through its entity unchanged, and the entity's
// generic identity is the anchor repository and the project id.
func TestProjectEntityRoundTripsAndIsRepositoryAnchored(t *testing.T) {
	f := newProjectFixture(t)
	payload := f.project()
	entity, err := BuildProjectEntity(payload)
	if err != nil {
		t.Fatal(err)
	}
	if entity.Type != EntityProject || entity.Scope != f.repository || entity.ID != "roadmap" {
		t.Fatalf("entity identity = %s/%s/%s", entity.Type, entity.Scope, entity.ID)
	}
	decoded, err := DecodeProject(entity)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, payload) {
		t.Fatalf("round trip changed the payload:\n got %#v\nwant %#v", decoded, payload)
	}

	initiative, err := BuildProjectEntity(f.initiativePayload())
	if err != nil {
		t.Fatal(err)
	}
	if initiative.Type != EntityInitiative || initiative.Scope != f.repository {
		t.Fatalf("initiative entity identity = %s/%s", initiative.Type, initiative.Scope)
	}
	// A milestone is carried by the project entity type on purpose: it is a
	// project with a mandatory parent, not a third discovery topic.
	milestone, err := BuildProjectEntity(f.milestone(t))
	if err != nil {
		t.Fatal(err)
	}
	if milestone.Type != EntityProject {
		t.Fatalf("milestone entity type = %s, want %s", milestone.Type, EntityProject)
	}
}

// A payload published under the wrong entity type is refused. Without this a
// project could be published on the initiative topic, and every reader that
// discovered initiatives would count it as one.
func TestDecodeProjectRefusesANamespaceMismatch(t *testing.T) {
	f := newProjectFixture(t)
	entity, err := BuildProjectEntity(f.initiativePayload())
	if err != nil {
		t.Fatal(err)
	}
	entity.Type = EntityProject
	if _, err := DecodeProject(entity); err == nil {
		t.Fatal("an initiative payload was accepted as a project entity")
	}

	projectEntity, err := BuildProjectEntity(f.project())
	if err != nil {
		t.Fatal(err)
	}
	projectEntity.Type = EntityInitiative
	if _, err := DecodeProject(projectEntity); err == nil {
		t.Fatal("a project payload was accepted as an initiative entity")
	}

	mismatched := f.project()
	mismatched.ProjectCoordinate = f.initiative
	if _, err := CanonicalProjectV1(mismatched); err == nil {
		t.Fatal("a project claimed an initiative coordinate")
	}
}

func TestCanonicalProjectRefusesMalformedPayloads(t *testing.T) {
	f := newProjectFixture(t)
	otherCoordinate, err := ProjectCoordinate(EntityProject, f.owner, f.otherRepo, "elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	siblingA, err := ProjectCoordinate(EntityProject, f.owner, f.repository, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	siblingB, err := ProjectCoordinate(EntityProject, f.owner, f.repository, "bravo")
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]func(*ProjectV1){
		"unknown schema":               func(p *ProjectV1) { p.Schema = "manifest.project.v2" },
		"unknown variant":              func(p *ProjectV1) { p.Variant = "epic" },
		"non-canonical id":             func(p *ProjectV1) { p.ID = "Roadmap" },
		"id disagrees with coordinate": func(p *ProjectV1) { p.ID = "other" },
		"empty name":                   func(p *ProjectV1) { p.Name = "" },
		"untrimmed name":               func(p *ProjectV1) { p.Name = " Roadmap " },
		"oversized description":        func(p *ProjectV1) { p.Description = strings.Repeat("x", MaxProjectDescriptionBytes+1) },
		"owner is not a pubkey":        func(p *ProjectV1) { p.Owner = "owner" },
		"uppercase owner":              func(p *ProjectV1) { p.Owner = strings.ToUpper(f.owner) },
		"lead is not a pubkey":         func(p *ProjectV1) { p.Lead = "lead" },
		"unknown status":               func(p *ProjectV1) { p.Status = "shipped" },
		"unknown health":               func(p *ProjectV1) { p.Health = "green" },
		"priority below range":         func(p *ProjectV1) { p.Priority = -1 },
		"priority above range":         func(p *ProjectV1) { p.Priority = MaxProjectPriorityValue + 1 },
		"rank below range":             func(p *ProjectV1) { p.RoadmapRank = -1 },
		"rank above range":             func(p *ProjectV1) { p.RoadmapRank = MaxProjectRoadmapRank + 1 },
		"start after target": func(p *ProjectV1) {
			p.StartAt, p.TargetAt = int64Ptr(200), int64Ptr(100)
		},
		"completed without completed_at": func(p *ProjectV1) { p.Status = ProjectStatusCompleted },
		"completed_at without completed": func(p *ProjectV1) { p.CompletedAt = int64Ptr(100) },
		"completed before start": func(p *ProjectV1) {
			p.Status, p.StartAt, p.CompletedAt = ProjectStatusCompleted, int64Ptr(200), int64Ptr(100)
		},
		"non-positive archived_at":     func(p *ProjectV1) { p.ArchivedAt = int64Ptr(0) },
		"foreign repository policy":    func(p *ProjectV1) { p.Repository = f.otherRepo },
		"policy event is not an id":    func(p *ProjectV1) { p.PolicyEventID = "policy" },
		"previous is not an event id":  func(p *ProjectV1) { p.PreviousEventID = "previous" },
		"team is not a team":           func(p *ProjectV1) { p.Team = f.organization },
		"parent in another repository": func(p *ProjectV1) { p.Parent = otherCoordinate },
		"parent is the project itself": func(p *ProjectV1) { p.Parent = f.coordinate },
		"dependency in another repository": func(p *ProjectV1) {
			p.DependsOn = []string{otherCoordinate}
		},
		"dependency on itself": func(p *ProjectV1) { p.DependsOn = []string{f.coordinate} },
		"duplicate dependency": func(p *ProjectV1) { p.DependsOn = []string{siblingA, siblingA} },
		"dependency repeats parent": func(p *ProjectV1) {
			p.Parent, p.DependsOn = siblingA, []string{siblingA}
		},
		"dependency is not a coordinate": func(p *ProjectV1) { p.DependsOn = []string{"alpha"} },
		"unknown rollup mode":            func(p *ProjectV1) { p.RollupPolicy.Subprojects = "everything" },
		"archived subprojects without rollup": func(p *ProjectV1) {
			p.RollupPolicy = ProjectRollupPolicy{Subprojects: ProjectSubprojectRollupNone, IncludeArchivedSubprojects: true}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			payload := f.project()
			mutate(&payload)
			if _, err := CanonicalProjectV1(payload); err == nil {
				t.Fatalf("accepted %s", name)
			}
		})
	}

	// A milestone must name a parent, and an initiative may only be parented by
	// an initiative. Both are decidable from the coordinate namespace.
	milestone := f.milestone(t)
	milestone.Parent = ""
	if _, err := CanonicalProjectV1(milestone); err == nil {
		t.Fatal("a milestone without a parent was accepted")
	}
	initiative := f.initiativePayload()
	initiative.Parent = siblingB
	if _, err := CanonicalProjectV1(initiative); err == nil {
		t.Fatal("an initiative parented by a project was accepted")
	}
}

// Dependencies are canonicalized, and a wire form that is not already canonical
// is refused: one project must have exactly one encoding, or two readers would
// digest the same project differently.
func TestProjectDependenciesAreCanonicalOnTheWire(t *testing.T) {
	f := newProjectFixture(t)
	first, err := ProjectCoordinate(EntityProject, f.owner, f.repository, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	second, err := ProjectCoordinate(EntityProject, f.owner, f.repository, "bravo")
	if err != nil {
		t.Fatal(err)
	}
	unsorted := f.project()
	if first > second {
		first, second = second, first
	}
	unsorted.DependsOn = []string{second, first}
	canonical, err := CanonicalProjectV1(unsorted)
	if err != nil {
		t.Fatal(err)
	}
	if canonical.DependsOn[0] != first || canonical.DependsOn[1] != second {
		t.Fatalf("dependencies were not sorted: %v", canonical.DependsOn)
	}
	if err := ValidateProject(unsorted); err == nil {
		t.Fatal("an unsorted wire form was accepted as canonical")
	}
	if err := ValidateProject(canonical); err != nil {
		t.Fatalf("canonical form rejected: %v", err)
	}
}

func TestProjectRevisionSuccessionProtectsIdentityHealthAndArchive(t *testing.T) {
	f := newProjectFixture(t)
	previous := f.project()
	rename := previous
	rename.Name = "Renamed"
	if err := ValidateProjectRevisionSuccession(previous, rename); err != nil {
		t.Fatalf("an ordinary rename was refused: %v", err)
	}

	for name, mutate := range map[string]func(*ProjectV1){
		"variant changes":    func(p *ProjectV1) { p.Variant = ProjectVariantInitiative },
		"id changes":         func(p *ProjectV1) { p.ID = "other" },
		"repository changes": func(p *ProjectV1) { p.Repository = f.otherRepo },
		"coordinate changes": func(p *ProjectV1) { p.ProjectCoordinate = f.initiative },
		"health changes":     func(p *ProjectV1) { p.Health = ProjectHealthAtRisk },
	} {
		t.Run(name, func(t *testing.T) {
			next := previous
			mutate(&next)
			if err := ValidateProjectRevisionSuccession(previous, next); err == nil {
				t.Fatalf("succession accepted %s", name)
			}
		})
	}

	archived := previous
	archived.ArchivedAt = int64Ptr(1_700_000_000)
	if err := ValidateProjectRevisionSuccession(previous, archived); err != nil {
		t.Fatalf("archiving a live project was refused: %v", err)
	}
	// Archiving is terminal: neither unarchiving nor any further content change
	// is a legal successor.
	unarchived := previous
	if err := ValidateProjectRevisionSuccession(archived, unarchived); err == nil {
		t.Fatal("an archived project was unarchived")
	}
	renamedAfterArchive := archived
	renamedAfterArchive.Name = "Renamed"
	if err := ValidateProjectRevisionSuccession(archived, renamedAfterArchive); err == nil {
		t.Fatal("an archived project accepted a content revision")
	}
}

func TestParseProjectCoordinateReadsTheFamilyFromTheNamespace(t *testing.T) {
	f := newProjectFixture(t)
	entityType, author, repository, id, err := ParseProjectCoordinate(f.coordinate)
	if err != nil {
		t.Fatal(err)
	}
	if entityType != EntityProject || author != f.owner || repository != f.repository || id != "roadmap" {
		t.Fatalf("parsed %s/%s/%s/%s", entityType, author, repository, id)
	}
	entityType, _, _, _, err = ParseProjectCoordinate(f.initiative)
	if err != nil || entityType != EntityInitiative {
		t.Fatalf("initiative parsed as %s: %v", entityType, err)
	}
	for name, coordinate := range map[string]string{
		"repository coordinate": f.repository,
		"team coordinate":       f.team,
		"policy coordinate":     f.policy,
		"garbage":               "not-a-coordinate",
	} {
		if _, _, _, _, err := ParseProjectCoordinate(coordinate); err == nil {
			t.Fatalf("%s was accepted as a project coordinate", name)
		}
	}
}

// Every status maps to exactly one frozen rollup category, and the mapping is
// total: a status with no category would make a project uncountable in the very
// rollup the status exists to feed.
func TestEveryProjectStatusMapsToAFrozenCategory(t *testing.T) {
	for _, status := range ProjectStatuses() {
		category, ok := status.StatusCategory()
		if !ok || !category.Valid() {
			t.Fatalf("status %q has no valid rollup category", status)
		}
	}
	if _, ok := ProjectStatus("shipped").StatusCategory(); ok {
		t.Fatal("an unknown status produced a category")
	}
	for _, variant := range ProjectVariants() {
		if _, ok := variant.EntityType(); !ok {
			t.Fatalf("variant %q has no entity type", variant)
		}
	}
}

// A project entity refuses unknown and duplicated JSON fields, so a document
// written against a future revision is a refusal rather than a silent drop.
func TestDecodeProjectIsStrictAboutUnknownFields(t *testing.T) {
	f := newProjectFixture(t)
	entity, err := BuildProjectEntity(f.project())
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(entity.Data, &fields); err != nil {
		t.Fatal(err)
	}
	fields["future"] = json.RawMessage(`true`)
	extended, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	entity.Data = extended
	if _, err := DecodeProject(entity); err == nil {
		t.Fatal("an unknown project field was accepted")
	}
}
