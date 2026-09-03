package indexstore

import (
	"encoding/json"
	"fmt"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// TemplateKey is the logical identity of one template: the repository it is
// anchored in, the scope it belongs to, and its caller-chosen ID.
//
// Unlike a workflow configuration, the ID participates in the key. A scope has
// exactly one workflow, so scope alone identifies it; a scope has many
// templates, and two of them are two independent rows rather than competing
// revisions of one. The author does not participate, for the same reason it
// does not there: a scope's `weekly-report` is one thing, and two authorized
// admins editing it are competing revisions with a deterministic winner rather
// than two templates with no precedence between them.
type TemplateKey struct {
	Repository string `json:"repository"`
	Scope      string `json:"scope"`
	TemplateID string `json:"template_id"`
}

// TemplateRecord is the generation-scoped projection of one caller-signed
// template entity.
//
// The typed template and its canonical JSON are both retained: the typed form
// is what the instantiation path reads, and the canonical bytes are what a
// digest and an equality check are taken over.
type TemplateRecord struct {
	Key                             TemplateKey                `json:"key"`
	Coordinate                      string                     `json:"coordinate"`
	ProjectionGeneration            string                     `json:"projection_generation"`
	Template                        protocol.TemplateV1        `json:"template"`
	TemplateJSON                    json.RawMessage            `json:"template_json"`
	Variant                         protocol.TemplateVariantV1 `json:"variant"`
	EventID                         string                     `json:"event_id"`
	PreviousEventID                 string                     `json:"previous_event_id,omitempty"`
	Author                          string                     `json:"author"`
	CreatedAt                       int64                      `json:"created_at"`
	Policy                          string                     `json:"policy"`
	PolicyEventID                   string                     `json:"policy_event_id"`
	CanonicalDataDigest             string                     `json:"canonical_data_digest"`
	AuthorizationEvidenceCoordinate string                     `json:"authorization_evidence_coordinate,omitempty"`
	Completeness                    Completeness               `json:"completeness"`
	Reason                          ReasonCode                 `json:"reason,omitempty"`
	ProjectionDigest                string                     `json:"projection_digest"`
	RowRevision                     uint64                     `json:"row_revision"`
}

// Recurring reports whether this revision defines an enabled recurrence, so the
// recurrence runner can select candidates without decoding every template.
func (r TemplateRecord) Recurring() bool { return r.Template.Recurring() }

// TemplateQuery selects projected templates. An empty Scope lists every
// template in the repository; an exact EventID selects one retained revision
// rather than the current projection.
type TemplateQuery struct {
	Repository string                     `json:"repository"`
	Scope      string                     `json:"scope,omitempty"`
	Team       string                     `json:"team,omitempty"`
	TemplateID string                     `json:"template_id,omitempty"`
	Variant    protocol.TemplateVariantV1 `json:"variant,omitempty"`
	EventID    string                     `json:"event_id,omitempty"`
	// Recurring restricts the result to templates that define an enabled
	// recurrence. It exists so a runner asks the index a question it can answer
	// from an indexed column instead of scanning and decoding.
	Recurring bool `json:"recurring,omitempty"`
	Limit     int  `json:"limit,omitempty"`
}

// CanonicalTemplateRecord validates and normalizes one template row. The typed
// template, its canonical JSON, the entity coordinate, and the projection key
// must all describe the same template; a row that disagrees with itself is
// refused rather than stored.
func CanonicalTemplateRecord(input TemplateRecord) (TemplateRecord, error) {
	out := input
	canonical, err := protocol.CanonicalTemplateV1(input.Template)
	if err != nil {
		return TemplateRecord{}, err
	}
	scope, err := canonical.Scope()
	if err != nil {
		return TemplateRecord{}, err
	}
	if scope != input.Key.Scope {
		return TemplateRecord{}, fmt.Errorf("template scope does not match projection key")
	}
	if canonical.Repository != input.Key.Repository {
		return TemplateRecord{}, fmt.Errorf("template repository does not match projection key")
	}
	if canonical.TemplateID != input.Key.TemplateID {
		return TemplateRecord{}, fmt.Errorf("template id does not match projection key")
	}
	coordinate, err := protocol.TemplateCoordinate(input.Author, scope, canonical.TemplateID)
	if err != nil {
		return TemplateRecord{}, err
	}
	if input.Coordinate != "" && input.Coordinate != coordinate {
		return TemplateRecord{}, fmt.Errorf("template identity does not match projection key")
	}
	out.Coordinate = coordinate
	if !lowerHexEventID(input.EventID) {
		return TemplateRecord{}, fmt.Errorf("template event id must be a lowercase event ID")
	}
	if input.PreviousEventID != "" && input.PreviousEventID != canonical.PreviousEventID {
		return TemplateRecord{}, fmt.Errorf("template previous event disagrees with its payload")
	}
	out.PreviousEventID = canonical.PreviousEventID
	if input.Policy != "" && input.Policy != canonical.Policy {
		return TemplateRecord{}, fmt.Errorf("template policy disagrees with its payload")
	}
	if input.PolicyEventID != "" && input.PolicyEventID != canonical.PolicyEventID {
		return TemplateRecord{}, fmt.Errorf("template policy revision disagrees with its payload")
	}
	if input.Variant != "" && input.Variant != canonical.Variant {
		return TemplateRecord{}, fmt.Errorf("template variant disagrees with its payload")
	}
	out.Policy, out.PolicyEventID, out.Variant = canonical.Policy, canonical.PolicyEventID, canonical.Variant
	out.Template = canonical
	if out.TemplateJSON, err = canonicalPayloadJSON(canonical, input.TemplateJSON, "template"); err != nil {
		return TemplateRecord{}, err
	}
	out.CanonicalDataDigest = DigestBytes(out.TemplateJSON)
	if out.Completeness == "" {
		out.Completeness = CompletenessComplete
	}
	out.ProjectionDigest = teamPolicyDigest("template", out.Key, out.EventID, out.Author, out.CreatedAt,
		out.CanonicalDataDigest, out.AuthorizationEvidenceCoordinate, out.Completeness, out.Reason, []string{
			"coordinate=" + out.Coordinate,
			"previous=" + out.PreviousEventID,
			"policy=" + out.Policy + "@" + out.PolicyEventID,
			"variant=" + string(out.Variant),
		})
	return out, nil
}

// Clone returns a defensive copy of a record. Callers of a read transaction
// must never be able to mutate projected state through a returned slice.
func (r TemplateRecord) Clone() TemplateRecord {
	out := r
	out.TemplateJSON = append(json.RawMessage(nil), r.TemplateJSON...)
	if r.Template.Issue != nil {
		issue := *r.Template.Issue
		issue.LabelIDs = append([]string(nil), r.Template.Issue.LabelIDs...)
		issue.ProjectIDs = append([]string(nil), r.Template.Issue.ProjectIDs...)
		if r.Template.Issue.Recurrence != nil {
			schedule := *r.Template.Issue.Recurrence
			schedule.Weekdays = append([]int32(nil), r.Template.Issue.Recurrence.Weekdays...)
			if r.Template.Issue.Recurrence.Count != nil {
				count := *r.Template.Issue.Recurrence.Count
				schedule.Count = &count
			}
			issue.Recurrence = &schedule
		}
		if r.Template.Issue.Priority != nil {
			priority := *r.Template.Issue.Priority
			issue.Priority = &priority
		}
		out.Template.Issue = &issue
	}
	if r.Template.Project != nil {
		project := *r.Template.Project
		project.DependsOn = append([]string(nil), r.Template.Project.DependsOn...)
		if r.Template.Project.Priority != nil {
			priority := *r.Template.Project.Priority
			project.Priority = &priority
		}
		if r.Template.Project.RollupPolicy != nil {
			rollup := *r.Template.Project.RollupPolicy
			project.RollupPolicy = &rollup
		}
		if r.Template.Project.RoadmapRank != nil {
			rank := *r.Template.Project.RoadmapRank
			project.RoadmapRank = &rank
		}
		out.Template.Project = &project
	}
	if r.Template.IntakeForm != nil {
		form := protocol.TemplateIntakeFormV1{
			Fields: append([]protocol.TemplateFormFieldV1(nil), r.Template.IntakeForm.Fields...),
		}
		for index := range form.Fields {
			form.Fields[index].Enum = append([]string(nil), r.Template.IntakeForm.Fields[index].Enum...)
			if source := r.Template.IntakeForm.Fields[index].MinBytes; source != nil {
				value := *source
				form.Fields[index].MinBytes = &value
			}
			if source := r.Template.IntakeForm.Fields[index].MaxBytes; source != nil {
				value := *source
				form.Fields[index].MaxBytes = &value
			}
		}
		out.Template.IntakeForm = &form
	}
	return out
}
