package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// ProjectKey is the logical identity of one project-family projection: the
// repository it is anchored in, the entity type carrying it, and its id.
//
// The key is deliberately the addressable identity minus the author, which is
// exactly the set of components a kind-30910 `d` value is built from. Two roots
// signed by different authors for the same repository, namespace, and id
// produce the same `d`, so a relay can only ever hold one of them; modelling
// them as two independent rows would have let a workspace report a project as
// current that no relay could serve. They are competing roots of one row
// instead, and only the winner's coordinate resolves as canonical.
//
// A milestone shares the project namespace with a project, so a milestone and a
// project with the same id in one repository are the same key for the same
// reason. Their variants are then competing claims about one identity, which
// the succession rules already refuse to change.
type ProjectKey struct {
	Repository string              `json:"repository"`
	EntityType protocol.EntityType `json:"entity_type"`
	ID         string              `json:"id"`
}

// ProjectKeyForCoordinate derives the projection key a stable project
// coordinate resolves under.
func ProjectKeyForCoordinate(coordinate string) (ProjectKey, error) {
	entityType, _, repository, id, err := protocol.ParseProjectCoordinate(coordinate)
	if err != nil {
		return ProjectKey{}, err
	}
	return ProjectKey{Repository: repository, EntityType: entityType, ID: id}, nil
}

// ProjectRecord is the generation-scoped projection of one caller-signed
// project-family entity revision.
//
// The typed project and its canonical JSON are both retained: the typed form is
// what the mutation and query paths read, and the canonical bytes are what a
// digest and an equality check are taken over.
type ProjectRecord struct {
	Key                             ProjectKey         `json:"key"`
	Coordinate                      string             `json:"coordinate"`
	ProjectionGeneration            string             `json:"projection_generation"`
	Project                         protocol.ProjectV1 `json:"project"`
	ProjectJSON                     json.RawMessage    `json:"project_json"`
	EventID                         string             `json:"event_id"`
	PreviousEventID                 string             `json:"previous_event_id,omitempty"`
	Author                          string             `json:"author"`
	CreatedAt                       int64              `json:"created_at"`
	Policy                          string             `json:"policy"`
	PolicyEventID                   string             `json:"policy_event_id"`
	CanonicalDataDigest             string             `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string             `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness       `json:"completeness"`
	Reason                          ReasonCode         `json:"reason,omitempty"`
	ProjectionDigest                string             `json:"projection_digest"`
	RowRevision                     uint64             `json:"row_revision"`
}

// ProjectQuery selects projected projects or retained revisions. An empty
// Coordinate lists every project in the repository; an exact EventID selects one
// retained revision rather than the current projection.
type ProjectQuery struct {
	Repository           string                  `json:"repository"`
	Coordinate           string                  `json:"coordinate,omitempty"`
	Coordinates          []string                `json:"coordinates,omitempty"`
	VisibilityRestricted bool                    `json:"visibility_restricted,omitempty"`
	Variant              protocol.ProjectVariant `json:"variant,omitempty"`
	Team                 string                  `json:"team,omitempty"`
	Parent               string                  `json:"parent,omitempty"`
	EventID              string                  `json:"event_id,omitempty"`
	// IncludeArchived admits archived projects. Archived projects stay readable,
	// so excluding them is a default rather than a rule.
	IncludeArchived bool `json:"include_archived,omitempty"`
	Limit           int  `json:"limit,omitempty"`
}

// ProjectHealthKey is the identity of one project's folded health.
type ProjectHealthKey struct {
	Repository string `json:"repository"`
	Project    string `json:"project"`
}

// ProjectHealthRecord is one retained project-health update. It is immutable
// evidence keyed by its own event ID; only the disposition the fold assigns it
// changes as later updates arrive.
type ProjectHealthRecord struct {
	Repository           string                 `json:"repository"`
	ProjectionGeneration string                 `json:"projection_generation"`
	EventID              string                 `json:"event_id"`
	Project              string                 `json:"project"`
	ProjectEventID       string                 `json:"project_event_id"`
	Author               string                 `json:"author"`
	CreatedAt            int64                  `json:"created_at"`
	Health               protocol.ProjectHealth `json:"health"`
	Narrative            string                 `json:"narrative"`
	Parents              []string               `json:"parents,omitempty"`
	// PreviousFrontierDigest is the digest the update claims its parents form.
	PreviousFrontierDigest          string           `json:"previous_frontier_digest"`
	AuthorizationEvidenceCoordinate string           `json:"authorization_evidence_coordinate,omitempty"`
	Disposition                     EventDisposition `json:"disposition"`
	Completeness                    Completeness     `json:"completeness"`
	Reason                          ReasonCode       `json:"reason,omitempty"`
	RecordDigest                    string           `json:"record_digest"`
}

// ProjectHealthProjectionRecord is the folded current health of one project.
//
// It carries the whole fold rather than only the winner because "at-risk" and
// "at-risk, but two updates are still waiting for their parents" are different
// answers, and a reader that saw only the winner could not tell them apart.
type ProjectHealthProjectionRecord struct {
	Key                  ProjectHealthKey `json:"key"`
	ProjectionGeneration string           `json:"projection_generation"`
	// Seed is the project entity's immutable initial health. It is the effective
	// health only while no update has been applied.
	Seed protocol.ProjectHealth `json:"seed"`
	// Health is the effective health: the fold's current winner, or Seed.
	Health protocol.ProjectHealth `json:"health"`
	// CurrentEventID is the update Health came from; empty when Health is Seed.
	CurrentEventID string `json:"current_event_id,omitempty"`
	// Frontier is the causally maximal set of applied update event IDs.
	Frontier         []string     `json:"frontier"`
	FrontierDigest   string       `json:"frontier_digest"`
	AppliedEventIDs  []string     `json:"applied_event_ids"`
	PendingEventIDs  []string     `json:"pending_event_ids,omitempty"`
	RejectedEventIDs []string     `json:"rejected_event_ids,omitempty"`
	History          []string     `json:"history"`
	UpdateCount      int          `json:"update_count"`
	Completeness     Completeness `json:"completeness"`
	Reason           ReasonCode   `json:"reason,omitempty"`
	ProjectionDigest string       `json:"projection_digest"`
	RowRevision      uint64       `json:"row_revision"`
}

// ProjectHealthQuery selects retained health updates.
type ProjectHealthQuery struct {
	Repository string `json:"repository"`
	Project    string `json:"project,omitempty"`
	EventID    string `json:"event_id,omitempty"`
	Limit      int    `json:"limit,omitempty"`
}

// CanonicalProjectRecord validates and normalizes one project row. The typed
// project, its canonical JSON, the stable coordinate, and the projection key
// must all describe the same project; a row that disagrees with itself is
// refused rather than stored.
func CanonicalProjectRecord(input ProjectRecord) (ProjectRecord, error) {
	out := input
	canonical, err := protocol.CanonicalProjectV1(input.Project)
	if err != nil {
		return ProjectRecord{}, err
	}
	key, err := ProjectKeyForCoordinate(canonical.ProjectCoordinate)
	if err != nil {
		return ProjectRecord{}, err
	}
	if key != input.Key {
		return ProjectRecord{}, fmt.Errorf("project identity does not match projection key")
	}
	if canonical.Repository != input.Key.Repository {
		return ProjectRecord{}, fmt.Errorf("project repository does not match projection key")
	}
	if input.Coordinate != "" && input.Coordinate != canonical.ProjectCoordinate {
		return ProjectRecord{}, fmt.Errorf("project coordinate disagrees with its payload")
	}
	out.Coordinate = canonical.ProjectCoordinate
	if !lowerHexEventID(input.EventID) {
		return ProjectRecord{}, fmt.Errorf("project event id must be a lowercase event ID")
	}
	if input.PreviousEventID != "" && input.PreviousEventID != canonical.PreviousEventID {
		return ProjectRecord{}, fmt.Errorf("project previous event disagrees with its payload")
	}
	out.PreviousEventID = canonical.PreviousEventID
	if input.Policy != "" && input.Policy != canonical.Policy {
		return ProjectRecord{}, fmt.Errorf("project policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return ProjectRecord{}, fmt.Errorf("project policy revision disagrees with its payload")
	}
	out.Policy, out.PolicyEventID = canonical.Policy, canonical.PolicyEventID
	out.Project = canonical
	if out.ProjectJSON, err = canonicalPayloadJSON(canonical, input.ProjectJSON, "project"); err != nil {
		return ProjectRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.ProjectJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("project", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"coordinate=" + out.Coordinate,
			"variant=" + string(out.Project.Variant),
			"previous=" + out.PreviousEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
		})
	return out, nil
}

// CanonicalProjectHealthRecord validates and normalizes one retained update.
func CanonicalProjectHealthRecord(input ProjectHealthRecord) (ProjectHealthRecord, error) {
	out := input
	if _, _, repository, _, err := protocol.ParseProjectCoordinate(input.Project); err != nil {
		return ProjectHealthRecord{}, fmt.Errorf("project health project: %w", err)
	} else if repository != input.Repository {
		return ProjectHealthRecord{}, fmt.Errorf("project health project is not anchored in its repository")
	}
	if !lowerHexEventID(input.EventID) {
		return ProjectHealthRecord{}, fmt.Errorf("project health event id must be a lowercase event ID")
	}
	if !lowerHexEventID(input.ProjectEventID) {
		return ProjectHealthRecord{}, fmt.Errorf("project health project_event_id must be a lowercase event ID")
	}
	if !input.Health.Valid() {
		return ProjectHealthRecord{}, fmt.Errorf("project health value %q is not in the closed vocabulary", input.Health)
	}
	if input.Narrative == "" {
		return ProjectHealthRecord{}, fmt.Errorf("project health narrative is required")
	}
	out.Parents = SortedUniqueStrings(input.Parents)
	if digest := protocol.FrontierDigest(out.Parents); input.PreviousFrontierDigest != digest {
		return ProjectHealthRecord{}, fmt.Errorf("project health frontier digest disagrees with its parents")
	}
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.RecordDigest = teamPolicyDigest("project-health-update",
		ProjectHealthKey{Repository: out.Repository, Project: out.Project},
		out.EventID, out.Author, out.CreatedAt, out.PreviousFrontierDigest,
		out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"health=" + string(out.Health),
			"revision=" + out.ProjectEventID,
			"disposition=" + string(out.Disposition),
			"narrative=" + DigestBytes([]byte(out.Narrative)),
		})
	return out, nil
}

// CanonicalProjectHealthProjectionRecord validates and normalizes one folded
// health row.
func CanonicalProjectHealthProjectionRecord(input ProjectHealthProjectionRecord) (ProjectHealthProjectionRecord, error) {
	out := input
	if _, _, repository, _, err := protocol.ParseProjectCoordinate(input.Key.Project); err != nil {
		return ProjectHealthProjectionRecord{}, fmt.Errorf("project health projection key: %w", err)
	} else if repository != input.Key.Repository {
		return ProjectHealthProjectionRecord{}, fmt.Errorf("project health projection key is not anchored in its repository")
	}
	if !input.Seed.Valid() {
		return ProjectHealthProjectionRecord{}, fmt.Errorf("project health seed %q is not in the closed vocabulary", input.Seed)
	}
	if !input.Health.Valid() {
		return ProjectHealthProjectionRecord{}, fmt.Errorf("project health %q is not in the closed vocabulary", input.Health)
	}
	if input.CurrentEventID == "" && input.Health != input.Seed {
		return ProjectHealthProjectionRecord{}, fmt.Errorf("project health without a current update must equal its seed")
	}
	out.Frontier = SortedUniqueStrings(input.Frontier)
	out.AppliedEventIDs = SortedUniqueStrings(input.AppliedEventIDs)
	out.PendingEventIDs = SortedUniqueStrings(input.PendingEventIDs)
	out.RejectedEventIDs = SortedUniqueStrings(input.RejectedEventIDs)
	// History is causal order, not lexical order, so it is preserved as given
	// and only proven to agree with the applied set.
	out.History = append([]string(nil), input.History...)
	if len(out.History) != len(out.AppliedEventIDs) {
		return ProjectHealthProjectionRecord{}, fmt.Errorf("project health history does not cover every applied update")
	}
	applied := make(map[string]struct{}, len(out.AppliedEventIDs))
	for _, id := range out.AppliedEventIDs {
		applied[id] = struct{}{}
	}
	for _, id := range out.History {
		if _, ok := applied[id]; !ok {
			return ProjectHealthProjectionRecord{}, fmt.Errorf("project health history names an update that was not applied")
		}
	}
	out.FrontierDigest = protocol.FrontierDigest(out.Frontier)
	out.UpdateCount = len(out.AppliedEventIDs) + len(out.PendingEventIDs) + len(out.RejectedEventIDs)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("project-health", out.Key, out.CurrentEventID, "", 0,
		out.FrontierDigest, "", out.Completeness, out.Reason, append(append(append(
			[]string{"seed=" + string(out.Seed), "health=" + string(out.Health)},
			prefixed("applied", out.AppliedEventIDs)...),
			prefixed("pending", out.PendingEventIDs)...),
			prefixed("history", out.History)...))
	return out, nil
}

func prefixed(prefix string, values []string) []string {
	out := make([]string, len(values))
	for index, value := range values {
		out[index] = prefix + "=" + value
	}
	return out
}

// Clone returns a defensive copy. Callers of a read transaction must never be
// able to mutate projected state through a returned slice.
func (r ProjectRecord) Clone() ProjectRecord {
	out := r
	out.ProjectJSON = append(json.RawMessage(nil), r.ProjectJSON...)
	out.Project.DependsOn = append([]string(nil), r.Project.DependsOn...)
	if r.Project.StartAt != nil {
		value := *r.Project.StartAt
		out.Project.StartAt = &value
	}
	if r.Project.TargetAt != nil {
		value := *r.Project.TargetAt
		out.Project.TargetAt = &value
	}
	if r.Project.CompletedAt != nil {
		value := *r.Project.CompletedAt
		out.Project.CompletedAt = &value
	}
	if r.Project.ArchivedAt != nil {
		value := *r.Project.ArchivedAt
		out.Project.ArchivedAt = &value
	}
	return out
}

// Clone returns a defensive copy of one retained update.
func (r ProjectHealthRecord) Clone() ProjectHealthRecord {
	out := r
	out.Parents = append([]string(nil), r.Parents...)
	return out
}

// Clone returns a defensive copy of one folded health row.
func (r ProjectHealthProjectionRecord) Clone() ProjectHealthProjectionRecord {
	out := r
	out.Frontier = append([]string(nil), r.Frontier...)
	out.AppliedEventIDs = append([]string(nil), r.AppliedEventIDs...)
	out.PendingEventIDs = append([]string(nil), r.PendingEventIDs...)
	out.RejectedEventIDs = append([]string(nil), r.RejectedEventIDs...)
	out.History = append([]string(nil), r.History...)
	return out
}
