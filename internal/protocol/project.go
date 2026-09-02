package protocol

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"unicode/utf8"
)

// A project is the planning container tasks belong to. Projects, initiatives,
// and milestones are one payload schema and one set of rules, because they
// differ only in what may parent what: an initiative groups initiatives, a
// project groups projects and milestones, and a milestone groups nothing. Three
// schemas would have meant three canonicalizations, three validators, and three
// places for the hierarchy rules to drift apart.
//
// A project never records its member tasks. Membership lives exclusively in the
// task's own project_ids OR-set, so a task belongs to a project by the task's
// own signed statement and there is no second copy to disagree with it.
const SchemaProjectV1 = "manifest.project.v1"

// Frozen project bounds.
const (
	// MaxProjectIdentifierBytes and MaxProjectNameBytes reuse the team-policy
	// rules deliberately: a project may name a team coordinate, so the two
	// vocabularies have to agree on what a canonical identifier and a canonical
	// display name are.
	MaxProjectIdentifierBytes = MaxTeamPolicyIdentifierBytes
	MaxProjectNameBytes       = MaxTeamPolicyDisplayNameBytes
	// MaxProjectDescriptionBytes bounds the long-form description. It is far
	// larger than a name and far smaller than the entity limit, so a description
	// can hold a real brief without letting one project crowd out the rest of a
	// relay's addressable storage.
	MaxProjectDescriptionBytes = 16 << 10
	MaxProjectDependencies     = 256
	// MaxProjectRoadmapRank bounds the sparse ordering key. Ranks are chosen by
	// callers rather than allocated, so the range is wide enough to insert
	// between any two neighbours many times over.
	MaxProjectRoadmapRank = 1_000_000_000
	// MaxProjectPriorityValue is the highest canonical priority. Projects reuse
	// the frozen numeric P0-P4 levels rather than defining a second scale.
	MaxProjectPriorityValue = MaxWorkflowPriorityValue
)

// ProjectVariant is the closed project-family vocabulary.
type ProjectVariant string

const (
	ProjectVariantProject    ProjectVariant = "project"
	ProjectVariantInitiative ProjectVariant = "initiative"
	ProjectVariantMilestone  ProjectVariant = "milestone"
)

// projectVariantEntities maps each variant onto the generic entity type that
// carries it. Milestones share the project entity type and namespace on purpose:
// a milestone is a project with a mandatory parent and no children, and giving
// it a third discovery topic would have split one roadmap across two queries
// without making any reader better informed.
var projectVariantEntities = map[ProjectVariant]EntityType{
	ProjectVariantProject:    EntityProject,
	ProjectVariantInitiative: EntityInitiative,
	ProjectVariantMilestone:  EntityProject,
}

func (v ProjectVariant) Valid() bool {
	_, ok := projectVariantEntities[v]
	return ok
}

// EntityType returns the kind-30910 entity type this variant is published as.
func (v ProjectVariant) EntityType() (EntityType, bool) {
	entityType, ok := projectVariantEntities[v]
	return entityType, ok
}

// ProjectVariants returns the complete sorted vocabulary so consumers and
// documentation can be checked against it rather than a hand-kept copy.
func ProjectVariants() []ProjectVariant {
	out := make([]ProjectVariant, 0, len(projectVariantEntities))
	for variant := range projectVariantEntities {
		out = append(out, variant)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ProjectStatus is the closed project-family planning state. It is separate
// from the task workflow vocabulary and adds no task state: a configured
// workflow governs tasks, and a project's status is a statement about the
// project itself.
type ProjectStatus string

const (
	ProjectStatusBacklog    ProjectStatus = "backlog"
	ProjectStatusPlanned    ProjectStatus = "planned"
	ProjectStatusInProgress ProjectStatus = "in-progress"
	ProjectStatusCompleted  ProjectStatus = "completed"
	ProjectStatusCanceled   ProjectStatus = "canceled"
)

// projectStatusCategories maps each project status onto the frozen category a
// rollup counter is kept under. The mapping exists only so a subproject rollup
// and a task rollup can be counted in the same six buckets; it does not make a
// project status a task status.
var projectStatusCategories = map[ProjectStatus]StatusCategory{
	ProjectStatusBacklog:    StatusBacklog,
	ProjectStatusPlanned:    StatusUnstarted,
	ProjectStatusInProgress: StatusStarted,
	ProjectStatusCompleted:  StatusCompleted,
	ProjectStatusCanceled:   StatusCanceled,
}

func (s ProjectStatus) Valid() bool {
	_, ok := projectStatusCategories[s]
	return ok
}

// StatusCategory returns the rollup category this project status counts under.
func (s ProjectStatus) StatusCategory() (StatusCategory, bool) {
	category, ok := projectStatusCategories[s]
	return category, ok
}

// ProjectStatuses returns the complete sorted status vocabulary.
func ProjectStatuses() []ProjectStatus {
	out := make([]ProjectStatus, 0, len(projectStatusCategories))
	for status := range projectStatusCategories {
		out = append(out, status)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ProjectHealth is the closed health vocabulary. In a project entity it is the
// immutable initial value; thereafter the append-only health stream is
// authoritative, so a later entity revision can neither restate nor reset it.
type ProjectHealth string

const (
	ProjectHealthOnTrack  ProjectHealth = "on-track"
	ProjectHealthAtRisk   ProjectHealth = "at-risk"
	ProjectHealthOffTrack ProjectHealth = "off-track"
)

var projectHealthValues = map[ProjectHealth]struct{}{
	ProjectHealthOnTrack: {}, ProjectHealthAtRisk: {}, ProjectHealthOffTrack: {},
}

func (h ProjectHealth) Valid() bool {
	_, ok := projectHealthValues[h]
	return ok
}

// ProjectHealthValues returns the complete sorted health vocabulary.
func ProjectHealthValues() []ProjectHealth {
	out := make([]ProjectHealth, 0, len(projectHealthValues))
	for health := range projectHealthValues {
		out = append(out, health)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// ProjectSubprojectRollup is the closed vocabulary for how far a project's
// rollup descends into its children.
type ProjectSubprojectRollup string

const (
	ProjectSubprojectRollupNone      ProjectSubprojectRollup = "none"
	ProjectSubprojectRollupDirect    ProjectSubprojectRollup = "direct"
	ProjectSubprojectRollupRecursive ProjectSubprojectRollup = "recursive"
)

func (r ProjectSubprojectRollup) Valid() bool {
	switch r {
	case ProjectSubprojectRollupNone, ProjectSubprojectRollupDirect, ProjectSubprojectRollupRecursive:
		return true
	default:
		return false
	}
}

// ProjectRollupPolicy states which work a project's progress is computed over.
// It is part of the signed payload rather than a reader's option so two readers
// of the same project always compute the same number.
type ProjectRollupPolicy struct {
	IncludeTasks bool                    `json:"include_tasks"`
	Subprojects  ProjectSubprojectRollup `json:"subprojects"`
	// IncludeArchivedSubprojects admits archived children into the rollup. It is
	// meaningful only when subprojects are rolled up at all.
	IncludeArchivedSubprojects bool `json:"include_archived_subprojects,omitempty"`
}

// ProjectV1 is the typed payload of a kind-30910 project-family entity.
//
// ProjectCoordinate is the stable identity fixed by the root revision. It is
// carried in the payload rather than derived from the outer event because a
// later revision may be signed by a different authorized key -- a new owner, or
// a delegated device -- and the tasks that named this project must keep naming
// the same project when that happens.
type ProjectV1 struct {
	Schema            string         `json:"schema"`
	Variant           ProjectVariant `json:"variant"`
	ID                string         `json:"id"`
	ProjectCoordinate string         `json:"project_coordinate"`
	Repository        string         `json:"repository"`
	Team              string         `json:"team,omitempty"`
	Policy            string         `json:"policy"`
	PolicyEventID     string         `json:"policy_event_id"`
	PreviousEventID   string         `json:"previous_event_id,omitempty"`

	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Owner       string `json:"owner"`
	Lead        string `json:"lead,omitempty"`

	Status      ProjectStatus `json:"status"`
	Health      ProjectHealth `json:"health"`
	Priority    int32         `json:"priority"`
	StartAt     *int64        `json:"start_at,omitempty"`
	TargetAt    *int64        `json:"target_at,omitempty"`
	CompletedAt *int64        `json:"completed_at,omitempty"`

	Parent    string   `json:"parent,omitempty"`
	DependsOn []string `json:"depends_on,omitempty"`

	RollupPolicy ProjectRollupPolicy `json:"rollup_policy"`
	RoadmapRank  int64               `json:"roadmap_rank"`
	ArchivedAt   *int64              `json:"archived_at,omitempty"`
}

// EntityType returns the kind-30910 entity type this project is published as.
func (p ProjectV1) EntityType() (EntityType, bool) { return p.Variant.EntityType() }

// Archived reports whether the project has been archived.
func (p ProjectV1) Archived() bool { return p.ArchivedAt != nil }

// ProjectMembershipField is the task OR-set field a project membership is
// recorded in. It is the only place membership exists: a project entity never
// lists its member tasks, so there is no second copy to fall out of step.
const ProjectMembershipField = "project_ids"

// ValidateProjectMembershipOperation enforces the single membership convention
// on a set/add or set/remove naming project_ids.
//
// The element id, the operation target, and (on add) the JSON value must all be
// the same stable project coordinate. Each serves a different reader -- the
// element id is what the OR-set converges on, the target is what a relay
// indexes, and the value is what the materializer writes into project_ids -- so
// letting any two of them disagree would make a task discoverable under one
// project while counting toward another.
func ValidateProjectMembershipOperation(operation *Operation) error {
	if operation == nil || operation.Field != ProjectMembershipField {
		return nil
	}
	if operation.Op != OpSetAdd && operation.Op != OpSetRemove {
		return fmt.Errorf("%s is changed only by set/add and set/remove", ProjectMembershipField)
	}
	coordinate := operation.ElementID
	_, _, repository, _, err := ParseProjectCoordinate(coordinate)
	if err != nil {
		return fmt.Errorf("%s element_id: %w", ProjectMembershipField, err)
	}
	if repository != operation.Repository {
		return fmt.Errorf("%s element_id must be a project in repository %s", ProjectMembershipField, operation.Repository)
	}
	if len(operation.Targets) != 1 || operation.Targets[0] != coordinate {
		return fmt.Errorf("%s requires exactly the project coordinate as its target", ProjectMembershipField)
	}
	if operation.Op == OpSetRemove {
		if len(operation.Value) != 0 {
			return fmt.Errorf("%s set/remove forbids value; the coordinate is already the element id", ProjectMembershipField)
		}
		return nil
	}
	var value string
	if err := strictFormulaDecode(operation.Value, &value); err != nil {
		return fmt.Errorf("%s value must be the project coordinate string: %w", ProjectMembershipField, err)
	}
	if value != coordinate {
		return fmt.Errorf("%s value must equal its element_id", ProjectMembershipField)
	}
	return nil
}

// ProjectCoordinate builds the addressable kind-30910 coordinate of one
// author's project-family entity. Callers never assemble one by hand so a
// repository coordinate's colons stay canonically encoded.
func ProjectCoordinate(entityType EntityType, author, repository, id string) (string, error) {
	if entityType != EntityProject && entityType != EntityInitiative {
		return "", fmt.Errorf("entity type %q is not a project-family entity", entityType)
	}
	if err := validateRepositoryCoordinate(repository); err != nil {
		return "", fmt.Errorf("project repository: %w", err)
	}
	if !projectIdentifier(id) {
		return "", fmt.Errorf("project id must be a canonical lowercase identifier no longer than %d bytes", MaxProjectIdentifierBytes)
	}
	return EntityCoordinate(entityType, author, repository, id)
}

// ParseProjectCoordinate decomposes a project-family coordinate into the entity
// type that carries it, its root author, its anchor repository, and its id.
//
// The entity type is read from the coordinate rather than supplied, because a
// caller holding a dependency or parent reference does not yet know whether it
// points at a project or an initiative -- that is exactly what it is asking.
func ParseProjectCoordinate(coordinate string) (entityType EntityType, author, repository, id string, err error) {
	parts := strings.SplitN(coordinate, ":", 3)
	kind, err := coordinateKind(coordinate)
	if err != nil {
		return "", "", "", "", fmt.Errorf("invalid project coordinate")
	}
	if kind != KindCollaborationEntity {
		return "", "", "", "", fmt.Errorf("project coordinate must use kind %d", KindCollaborationEntity)
	}
	value, err := ParseDValue(parts[2])
	if err != nil {
		return "", "", "", "", fmt.Errorf("project coordinate d value: %w", err)
	}
	found := false
	for _, candidate := range []EntityType{EntityProject, EntityInitiative} {
		namespace, _ := candidate.Namespace()
		if value.Namespace == namespace {
			entityType, found = candidate, true
			break
		}
	}
	if !found {
		return "", "", "", "", fmt.Errorf("project coordinate must use the project or initiative namespace")
	}
	if err := validateRepositoryCoordinate(value.Scope); err != nil {
		return "", "", "", "", fmt.Errorf("project coordinate scope: %w", err)
	}
	if !projectIdentifier(value.ID) {
		return "", "", "", "", fmt.Errorf("project coordinate id is not a canonical identifier")
	}
	return entityType, parts[1], value.Scope, value.ID, nil
}

// ProjectCoordinateRepository returns the repository a project-family
// coordinate is anchored in.
func ProjectCoordinateRepository(coordinate string) (string, error) {
	_, _, repository, _, err := ParseProjectCoordinate(coordinate)
	return repository, err
}

// CanonicalProjectV1 validates a project payload and returns its canonical
// form: dependency coordinates sorted and deduplicated, and every empty
// collection normalized to absent.
func CanonicalProjectV1(input ProjectV1) (ProjectV1, error) {
	payload := input
	if payload.Schema != SchemaProjectV1 {
		return ProjectV1{}, fmt.Errorf("project schema must be %s", SchemaProjectV1)
	}
	if !payload.Variant.Valid() {
		return ProjectV1{}, fmt.Errorf("variant must be one of project, initiative, or milestone")
	}
	entityType, _ := payload.Variant.EntityType()
	if !projectIdentifier(payload.ID) {
		return ProjectV1{}, fmt.Errorf("id must be a canonical lowercase identifier no longer than %d bytes", MaxProjectIdentifierBytes)
	}
	if err := validateRepositoryCoordinate(payload.Repository); err != nil {
		return ProjectV1{}, fmt.Errorf("repository: %w", err)
	}
	if payload.Team != "" {
		anchor, err := TeamAnchorRepository(payload.Team)
		if err != nil {
			return ProjectV1{}, fmt.Errorf("team: %w", err)
		}
		if anchor != payload.Repository {
			return ProjectV1{}, fmt.Errorf("team is not anchored in repository %s", payload.Repository)
		}
	}
	if err := validatePolicyCoordinate(payload.Policy, payload.Repository); err != nil {
		return ProjectV1{}, fmt.Errorf("policy: %w", err)
	}
	if !lowerHexID(payload.PolicyEventID) {
		return ProjectV1{}, fmt.Errorf("policy_event_id must be a lowercase event ID")
	}
	if payload.PreviousEventID != "" && !lowerHexID(payload.PreviousEventID) {
		return ProjectV1{}, fmt.Errorf("previous_event_id must be a lowercase event ID")
	}

	// The stable coordinate must agree with the identity it claims. Its author
	// is deliberately unconstrained here: it is the root author, which need not
	// be the signer of this revision.
	coordinateType, _, coordinateRepository, coordinateID, err := ParseProjectCoordinate(payload.ProjectCoordinate)
	if err != nil {
		return ProjectV1{}, fmt.Errorf("project_coordinate: %w", err)
	}
	if coordinateType != entityType {
		return ProjectV1{}, fmt.Errorf("project_coordinate namespace does not match variant %q", payload.Variant)
	}
	if coordinateRepository != payload.Repository || coordinateID != payload.ID {
		return ProjectV1{}, fmt.Errorf("project_coordinate does not match the project repository and id")
	}

	if !projectDisplayName(payload.Name) {
		return ProjectV1{}, fmt.Errorf("name must be canonical non-empty UTF-8 no longer than %d bytes", MaxProjectNameBytes)
	}
	if payload.Description != "" && !projectDescription(payload.Description) {
		return ProjectV1{}, fmt.Errorf("description must be canonical UTF-8 no longer than %d bytes", MaxProjectDescriptionBytes)
	}
	if !lowerHexID(payload.Owner) {
		return ProjectV1{}, fmt.Errorf("owner must be a lowercase public key")
	}
	if payload.Lead != "" && !lowerHexID(payload.Lead) {
		return ProjectV1{}, fmt.Errorf("lead must be a lowercase public key")
	}

	if !payload.Status.Valid() {
		return ProjectV1{}, fmt.Errorf("status must be one of backlog, planned, in-progress, completed, or canceled")
	}
	if !payload.Health.Valid() {
		return ProjectV1{}, fmt.Errorf("health must be one of on-track, at-risk, or off-track")
	}
	if payload.Priority < 0 || payload.Priority > MaxProjectPriorityValue {
		return ProjectV1{}, fmt.Errorf("priority must be a numeric level between 0 and %d", MaxProjectPriorityValue)
	}
	if err := canonicalProjectSchedule(payload); err != nil {
		return ProjectV1{}, err
	}
	if payload.ArchivedAt != nil && *payload.ArchivedAt <= 0 {
		return ProjectV1{}, fmt.Errorf("archived_at must be a positive Unix timestamp")
	}

	parent, err := canonicalProjectParent(payload)
	if err != nil {
		return ProjectV1{}, err
	}
	payload.Parent = parent

	dependsOn, err := canonicalProjectDependencies(payload)
	if err != nil {
		return ProjectV1{}, err
	}
	payload.DependsOn = dependsOn

	if err := canonicalProjectRollupPolicy(payload.RollupPolicy); err != nil {
		return ProjectV1{}, err
	}
	if payload.RoadmapRank < 0 || payload.RoadmapRank > MaxProjectRoadmapRank {
		return ProjectV1{}, fmt.Errorf("roadmap_rank must be between 0 and %d", MaxProjectRoadmapRank)
	}
	return payload, nil
}

// ValidateProject reports whether a project is valid and already canonically
// ordered. The wire form is required to be canonical so one project has one
// encoding, and so a projection digest means the same thing to every reader.
func ValidateProject(payload ProjectV1) error {
	canonical, err := CanonicalProjectV1(payload)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(canonical, payload) {
		return fmt.Errorf("project is not canonically ordered")
	}
	return nil
}

// ValidateProjectRevisionSuccession enforces the cross-revision invariants a
// new project revision must satisfy against the revision it replaces.
//
// Identity is immutable because tasks, dependencies, and parents already name
// it: a revision that changed its own variant, id, repository, or stable
// coordinate would silently redirect every reference pointing at it. The
// initial health is immutable because the append-only health stream, not the
// entity, is authoritative once any update exists -- rewriting the seed would
// let a revision quietly overrule a signed health history it never cites.
func ValidateProjectRevisionSuccession(previous, next ProjectV1) error {
	if previous.ProjectCoordinate != next.ProjectCoordinate {
		return fmt.Errorf("project revision changes its stable coordinate")
	}
	if previous.Variant != next.Variant {
		return fmt.Errorf("project revision changes its variant")
	}
	if previous.ID != next.ID || previous.Repository != next.Repository {
		return fmt.Errorf("project revision changes its identity")
	}
	if previous.Health != next.Health {
		return fmt.Errorf("project revision changes the initial health; health is recorded by project-health/append")
	}
	if previous.Archived() {
		// Archiving is terminal. Admitting any successor would give an archived
		// project a live content, health, or membership surface again, and the
		// exact-resubmission case is already answered as unchanged before
		// succession is consulted.
		return fmt.Errorf("project is archived and accepts no further revisions")
	}
	if next.Archived() && *next.ArchivedAt <= 0 {
		return fmt.Errorf("archived_at must be a positive Unix timestamp")
	}
	return nil
}

// BuildProjectEntity constructs the kind-30910 project-family entity. Its
// generic scope is the anchor repository coordinate and its generic id is the
// project id, so d is project:<encoded-repository>:<id> for projects and
// milestones and initiative:<encoded-repository>:<id> for initiatives.
func BuildProjectEntity(payload ProjectV1) (CollaborationEntity, error) {
	canonical, err := CanonicalProjectV1(payload)
	if err != nil {
		return CollaborationEntity{}, err
	}
	entityType, _ := canonical.Variant.EntityType()
	return buildTeamPolicyEntity(entityType, canonical.Repository, canonical.ID, canonical)
}

// DecodeProject strictly decodes a project-family entity and proves that its
// generic identity agrees with its typed payload.
func DecodeProject(entity CollaborationEntity) (ProjectV1, error) {
	if entity.Schema != SchemaCollaborationEntityV1 {
		return ProjectV1{}, fmt.Errorf("unsupported collaboration entity schema %q", entity.Schema)
	}
	if entity.Type != EntityProject && entity.Type != EntityInitiative {
		return ProjectV1{}, fmt.Errorf("entity is not a project-family entity")
	}
	var payload ProjectV1
	if err := strictFormulaDecode(entity.Data, &payload); err != nil {
		return ProjectV1{}, fmt.Errorf("decode project: %w", err)
	}
	if err := ValidateProject(payload); err != nil {
		return ProjectV1{}, err
	}
	entityType, _ := payload.Variant.EntityType()
	if entity.Type != entityType {
		return ProjectV1{}, fmt.Errorf("variant %q must be published as a %s entity", payload.Variant, entityType)
	}
	if entity.Scope != payload.Repository || entity.ID != payload.ID {
		return ProjectV1{}, fmt.Errorf("project entity identity does not match data")
	}
	return payload, nil
}

// canonicalProjectSchedule enforces the planning-date ordering rules. Dates are
// Unix seconds so two readers in different zones agree on the same instant.
func canonicalProjectSchedule(payload ProjectV1) error {
	for name, value := range map[string]*int64{
		"start_at": payload.StartAt, "target_at": payload.TargetAt, "completed_at": payload.CompletedAt,
	} {
		if value != nil && *value <= 0 {
			return fmt.Errorf("%s must be a positive Unix timestamp", name)
		}
	}
	if payload.StartAt != nil && payload.TargetAt != nil && *payload.StartAt > *payload.TargetAt {
		return fmt.Errorf("start_at must not be after target_at")
	}
	if payload.Status == ProjectStatusCompleted {
		if payload.CompletedAt == nil {
			return fmt.Errorf("completed projects require completed_at")
		}
	} else if payload.CompletedAt != nil {
		return fmt.Errorf("completed_at is only valid for completed projects")
	}
	if payload.StartAt != nil && payload.CompletedAt != nil && *payload.CompletedAt < *payload.StartAt {
		return fmt.Errorf("completed_at must not precede start_at")
	}
	return nil
}

// canonicalProjectParent enforces the single hierarchy edge and the variant
// rules the coordinate namespace can prove.
//
// Two of the three variant rules are decidable here. An initiative may only be
// parented by an initiative, and that is visible in the namespace. A milestone
// must name a parent, and that is visible in its presence. The remaining half
// -- that a project's parent is never a milestone -- is not decidable from a
// coordinate, because a milestone is published under the project namespace; it
// belongs to the graph layer, where the parent's own projected variant is known.
func canonicalProjectParent(payload ProjectV1) (string, error) {
	parent := strings.TrimSpace(payload.Parent)
	if parent != payload.Parent {
		return "", fmt.Errorf("parent must not carry surrounding whitespace")
	}
	if parent == "" {
		if payload.Variant == ProjectVariantMilestone {
			return "", fmt.Errorf("a milestone requires a parent project or initiative")
		}
		return "", nil
	}
	parentType, _, parentRepository, _, err := ParseProjectCoordinate(parent)
	if err != nil {
		return "", fmt.Errorf("parent: %w", err)
	}
	if parentRepository != payload.Repository {
		return "", fmt.Errorf("parent must belong to repository %s", payload.Repository)
	}
	if parent == payload.ProjectCoordinate {
		return "", fmt.Errorf("parent must not be the project itself")
	}
	if payload.Variant == ProjectVariantInitiative && parentType != EntityInitiative {
		return "", fmt.Errorf("an initiative may only be parented by another initiative")
	}
	return parent, nil
}

// canonicalProjectDependencies sorts, deduplicates, and proves the directional
// dependency list. "A depends_on B" means A waits for B; the reverse blocked-by
// view is derived at query time rather than stored, so the two can never
// disagree.
func canonicalProjectDependencies(payload ProjectV1) ([]string, error) {
	if len(payload.DependsOn) == 0 {
		return nil, nil
	}
	if len(payload.DependsOn) > MaxProjectDependencies {
		return nil, fmt.Errorf("depends_on must contain at most %d coordinates", MaxProjectDependencies)
	}
	dependencies := append([]string(nil), payload.DependsOn...)
	sort.Strings(dependencies)
	for index, coordinate := range dependencies {
		if index > 0 && dependencies[index-1] == coordinate {
			return nil, fmt.Errorf("depends_on contains a duplicate coordinate")
		}
		_, _, repository, _, err := ParseProjectCoordinate(coordinate)
		if err != nil {
			return nil, fmt.Errorf("depends_on: %w", err)
		}
		if repository != payload.Repository {
			return nil, fmt.Errorf("depends_on must contain coordinates in repository %s", payload.Repository)
		}
		if coordinate == payload.ProjectCoordinate {
			return nil, fmt.Errorf("depends_on must not contain the project itself")
		}
		if payload.Parent != "" && coordinate == payload.Parent {
			// A parent already sequences its child. Recording it a second time as
			// a dependency would double an edge the graph layer must then decide
			// how to count, for no additional meaning.
			return nil, fmt.Errorf("depends_on must not repeat the parent coordinate")
		}
	}
	return dependencies, nil
}

func canonicalProjectRollupPolicy(policy ProjectRollupPolicy) error {
	if !policy.Subprojects.Valid() {
		return fmt.Errorf("rollup_policy.subprojects must be none, direct, or recursive")
	}
	if policy.Subprojects == ProjectSubprojectRollupNone && policy.IncludeArchivedSubprojects {
		// Two encodings of one behaviour would mean two projection digests for
		// the same rollup, so the inapplicable combination is refused rather
		// than silently normalized away.
		return fmt.Errorf("rollup_policy.include_archived_subprojects requires subprojects to be rolled up")
	}
	return nil
}

// projectIdentifier and projectDisplayName reuse the team-policy rules; see
// MaxProjectIdentifierBytes for why.
func projectIdentifier(value string) bool { return teamPolicyIdentifier(value) }

func projectDisplayName(value string) bool { return teamPolicyDisplayName(value) }

func projectDescription(value string) bool {
	if len(value) > MaxProjectDescriptionBytes {
		return false
	}
	return value == strings.TrimSpace(value) && utf8.ValidString(value) && !strings.ContainsRune(value, '\x00')
}
