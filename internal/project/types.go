// Package project resolves projects, initiatives, and milestones together with
// the evidence a resolution rests on.
//
// A project answer is never just a record. A rollup counts tasks the workspace
// may not have finished fetching, a hierarchy walks parents that may not have
// arrived, and a health value is the winner of a fold that may still be missing
// causal parents. Every shape here therefore carries its own completeness, so a
// caller that is about to authorize something can demand settled evidence and a
// caller that is only displaying state can accept qualified evidence knowingly
// -- but neither can mistake one for the other.
//
// This file is the vocabulary only. The reducers and the store-backed resolver
// that produce these shapes land with the projection they read.
package project

import (
	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Key identifies one project-family projection. The logical key is the stable
// coordinate rather than the id: two roots may claim the same id, and only the
// coordinate says which one a task actually named.
type Key struct {
	Repository string `json:"repository"`
	// Coordinate is the stable project coordinate fixed by the root revision.
	Coordinate string `json:"coordinate"`
}

// ResolutionRequest selects one project or one listing of projects.
type ResolutionRequest struct {
	Repository string `json:"repository"`
	// Coordinate names the stable project. It is empty for a listing.
	Coordinate string `json:"coordinate,omitempty"`
	// EventID pins an exact retained revision. It is how an already-signed
	// health update is re-checked against the revision it actually described.
	EventID string `json:"event_id,omitempty"`
	// Variant restricts a listing to one project-family variant.
	Variant protocol.ProjectVariant `json:"variant,omitempty"`
	// Team restricts a listing to one team's roadmap scope.
	Team string `json:"team,omitempty"`
	// IncludeArchived admits archived projects into a listing. Archived
	// projects stay readable, so excluding them is a default rather than a rule.
	IncludeArchived bool `json:"include_archived,omitempty"`
	// Limit bounds a health listing. Zero returns the whole retained stream,
	// which is what a fold has to be read over.
	Limit int `json:"limit,omitempty"`
	// RequireComplete refuses a qualified projection. A caller that is about to
	// authorize a mutation sets it; a caller that is only displaying state
	// need not.
	RequireComplete bool `json:"require_complete"`
}

// Revision is one projected project-family revision: the signed payload plus
// the facts optimistic concurrency is decided on.
//
// It is declared here rather than in the index store because the publication
// path needs to state what it reads before any projection exists to read it.
// The store-backed projection is adapted into this shape; nothing downstream
// depends on the storage row.
type Revision struct {
	Key Key `json:"key"`
	// EventID is the exact revision. It is the compare-and-swap token: a caller
	// replacing a project must name the revision it believes is current.
	EventID         string `json:"event_id"`
	PreviousEventID string `json:"previous_event_id,omitempty"`
	// Author is the signer of this revision, which need not be the root author
	// that fixed the stable coordinate.
	Author    string             `json:"author"`
	CreatedAt int64              `json:"created_at"`
	Project   protocol.ProjectV1 `json:"project"`

	Generation   string                  `json:"generation,omitempty"`
	Completeness indexstore.Completeness `json:"completeness"`
	Reason       indexstore.ReasonCode   `json:"reason,omitempty"`
}

// ListQuery bounds a project listing.
type ListQuery struct {
	Repository           string                  `json:"repository"`
	Variant              protocol.ProjectVariant `json:"variant,omitempty"`
	Team                 string                  `json:"team,omitempty"`
	Parent               string                  `json:"parent,omitempty"`
	IncludeArchived      bool                    `json:"include_archived,omitempty"`
	Limit                int                     `json:"limit,omitempty"`
	Coordinates          []string                `json:"coordinates,omitempty"`
	VisibilityRestricted bool                    `json:"visibility_restricted,omitempty"`
}

// Evidence is what one project answer rests on. It is reported alongside every
// decision because "no project" and "the project may not have arrived yet" are
// different answers that a bare record cannot distinguish.
type Evidence struct {
	Generation string `json:"generation,omitempty"`
	// RecordCompleteness qualifies the project entity revision itself.
	RecordCompleteness indexstore.Completeness `json:"record_completeness"`
	// HealthCompleteness qualifies the folded health stream. A health fold with
	// missing causal parents has no authoritative winner.
	HealthCompleteness indexstore.Completeness `json:"health_completeness"`
	// HealthFrontier is the causally maximal set of applied health event IDs.
	HealthFrontier []string              `json:"health_frontier,omitempty"`
	Reason         indexstore.ReasonCode `json:"reason,omitempty"`
	Detail         string                `json:"detail,omitempty"`
}

// ResolutionDecision is the fail-closed outcome of one resolution. Absent,
// incomplete, and denied are three different answers and are never collapsed.
type ResolutionDecision struct {
	Resolution indexstore.AuthorizationResolution `json:"resolution"`
	Repository string                             `json:"repository"`
	Coordinate string                             `json:"coordinate,omitempty"`
	Found      bool                               `json:"found"`
	// Project is the resolved payload. It is meaningful only when the decision
	// allowed.
	Project protocol.ProjectV1 `json:"project"`
	// EventID is the revision the payload came from.
	EventID string `json:"event_id,omitempty"`
	// Health is the effective health: the health fold's current winner, or the
	// entity's immutable seed when no update has been observed.
	Health   protocol.ProjectHealth `json:"health,omitempty"`
	Evidence Evidence               `json:"evidence"`
}

// Complete reports whether both halves of the evidence are settled. A caller
// that must not act on qualified data asks this rather than reading the two
// completeness values apart, so neither can be checked and the other forgotten.
func (d ResolutionDecision) Complete() bool {
	return d.Evidence.RecordCompleteness == indexstore.CompletenessComplete &&
		d.Evidence.HealthCompleteness == indexstore.CompletenessComplete
}

// Reason codes specific to the project family. They extend the shared
// indexstore vocabulary rather than replacing it, so a project answer and a
// task answer stay comparable.
const (
	// ReasonProjectAbsent is a decided no: the repository has been indexed and
	// holds no such project.
	ReasonProjectAbsent indexstore.ReasonCode = "project_absent"
	// ReasonProjectIdentityConflict marks a stable coordinate claimed by more
	// than one root revision. The nonwinning roots are retained, so the
	// conflict is reported rather than silently resolved out of view.
	ReasonProjectIdentityConflict indexstore.ReasonCode = "project_identity_conflict"
	// ReasonProjectHierarchyUnresolved marks a parent coordinate that has not
	// been observed. A project whose ancestry is unknown cannot be placed.
	ReasonProjectHierarchyUnresolved indexstore.ReasonCode = "project_hierarchy_unresolved"
	// ReasonProjectHierarchyCycle marks a parent chain that repeats.
	ReasonProjectHierarchyCycle indexstore.ReasonCode = "project_hierarchy_cycle"
	// ReasonProjectDependencyUnresolved marks a depends_on coordinate that has
	// not been observed.
	ReasonProjectDependencyUnresolved indexstore.ReasonCode = "project_dependency_unresolved"
	// ReasonProjectDependencyCycle marks a dependency graph that repeats. The
	// parent and dependency graphs are checked separately, so a cycle in one is
	// never reported as a cycle in the other.
	ReasonProjectDependencyCycle indexstore.ReasonCode = "project_dependency_cycle"
	// ReasonProjectHealthPendingParents marks a health fold holding updates
	// whose causal parents have not arrived.
	ReasonProjectHealthPendingParents indexstore.ReasonCode = "project_health_pending_parents"
	// ReasonProjectRevisionUnknown marks a pinned revision the workspace has
	// not retained.
	ReasonProjectRevisionUnknown indexstore.ReasonCode = "project_revision_unknown"
	// ReasonProjectArchived marks a mutation refused because its project is
	// archived. Archiving is terminal, so this is a decided no.
	ReasonProjectArchived indexstore.ReasonCode = "project_archived"
	// ReasonProjectHierarchyInvalidParent marks a parent edge the coordinate
	// namespace could not refuse: a milestone parent, or a non-initiative parent
	// for an initiative. Both need the parent's projected variant.
	ReasonProjectHierarchyInvalidParent indexstore.ReasonCode = "project_hierarchy_invalid_parent"
	// ReasonProjectHierarchyDepth marks a parent chain deeper than the bound.
	ReasonProjectHierarchyDepth indexstore.ReasonCode = "project_hierarchy_depth"
	// ReasonProjectGraphNodeLimit marks a repository with more projects than one
	// graph supports. There is no authoritative partial answer.
	ReasonProjectGraphNodeLimit indexstore.ReasonCode = "project_graph_node_limit"
	// ReasonProjectGraphTaskLimit marks a membership read that hit its bound.
	ReasonProjectGraphTaskLimit indexstore.ReasonCode = "project_graph_task_limit"
)
