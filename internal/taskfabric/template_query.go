package taskfabric

import (
	"context"
	"fmt"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
)

// Stable result schemas for the template read surface.
const (
	TemplateReadSchema = "manifest.template-get.v1"
	TemplateListSchema = "manifest.template-list.v1"
)

// TemplateView is the deterministic projection of one template returned by a
// read.
//
// Completeness and Reason travel with it deliberately. A qualified projection
// is a template whose current revision could still be superseded by a pending
// predecessor, and a reader shown the payload without that qualification would
// have no way to tell a settled definition from a provisional one.
type TemplateView struct {
	Repository      string                     `json:"repository"`
	Scope           string                     `json:"scope"`
	Team            string                     `json:"team,omitempty"`
	TemplateID      string                     `json:"template_id"`
	Variant         protocol.TemplateVariantV1 `json:"variant"`
	Coordinate      string                     `json:"coordinate"`
	EventID         string                     `json:"event_id"`
	PreviousEventID string                     `json:"previous_event_id,omitempty"`
	Author          string                     `json:"author"`
	CreatedAt       int64                      `json:"created_at"`
	Generation      string                     `json:"generation,omitempty"`
	Name            string                     `json:"name"`
	Recurring       bool                       `json:"recurring,omitempty"`
	Completeness    indexstore.Completeness    `json:"completeness"`
	Reason          indexstore.ReasonCode      `json:"reason,omitempty"`
	Template        protocol.TemplateV1        `json:"template"`
	// TemplateReference is the exact provenance value a task created from this
	// revision records. It is rendered rather than left to the caller so that a
	// client never assembles one by hand and never gets the encoding wrong.
	TemplateReference string `json:"template_reference"`
}

// TemplateReadResult is the answer to a single-template read.
type TemplateReadResult struct {
	Schema     string       `json:"schema"`
	Repository string       `json:"repository"`
	Scope      string       `json:"scope"`
	TemplateID string       `json:"template_id"`
	Found      bool         `json:"found"`
	Template   TemplateView `json:"template"`
}

// TemplateListResult is the answer to a template listing.
type TemplateListResult struct {
	Schema     string         `json:"schema"`
	Repository string         `json:"repository"`
	Templates  []TemplateView `json:"templates"`
}

// NewTemplateView renders one projected record.
func NewTemplateView(record indexstore.TemplateRecord) TemplateView {
	clone := record.Clone()
	view := TemplateView{
		Repository: clone.Key.Repository, Scope: clone.Key.Scope, Team: clone.Template.Team,
		TemplateID: clone.Key.TemplateID, Variant: clone.Variant, Coordinate: clone.Coordinate,
		EventID: clone.EventID, PreviousEventID: clone.PreviousEventID, Author: clone.Author,
		CreatedAt: clone.CreatedAt, Generation: clone.ProjectionGeneration, Name: clone.Template.Name,
		Recurring: clone.Recurring(), Completeness: clone.Completeness, Reason: clone.Reason,
		Template: clone.Template,
	}
	if reference, err := protocol.BuildTemplateTaskReferenceV1(clone.Coordinate, clone.EventID); err == nil {
		view.TemplateReference = reference
	}
	return view
}

// TemplateQueryResolver answers the read half of the template surface from the
// local index. Reads never publish and never sign.
type TemplateQueryResolver struct {
	State TemplateStateRepository
}

// Get returns the current projection for one template identity.
func (r *TemplateQueryResolver) Get(ctx context.Context, repository, scope, templateID string) (TemplateReadResult, error) {
	if r == nil || r.State == nil {
		return TemplateReadResult{}, fmt.Errorf("template state is unavailable")
	}
	repository = strings.TrimSpace(repository)
	scope = strings.TrimSpace(scope)
	if scope == "" {
		scope = repository
	}
	if _, _, err := protocol.TemplateAnchor(scope); err != nil {
		return TemplateReadResult{}, err
	}
	result := TemplateReadResult{
		Schema: TemplateReadSchema, Repository: repository, Scope: scope, TemplateID: templateID,
	}
	record, found, err := r.State.LoadTemplate(ctx, indexstore.TemplateKey{
		Repository: repository, Scope: scope, TemplateID: templateID,
	})
	if err != nil {
		return TemplateReadResult{}, err
	}
	if found {
		result.Found, result.Template = true, NewTemplateView(record)
	}
	return result, nil
}

// GetRevision returns one exact retained revision. It is a distinct method from
// Get rather than an option on it, so that no caller can reach "the current
// one" by leaving a field empty.
func (r *TemplateQueryResolver) GetRevision(ctx context.Context, repository, eventID string) (TemplateReadResult, error) {
	if r == nil || r.State == nil {
		return TemplateReadResult{}, fmt.Errorf("template state is unavailable")
	}
	repository = strings.TrimSpace(repository)
	record, found, err := r.State.LoadTemplateRevision(ctx, repository, strings.TrimSpace(eventID))
	if err != nil {
		return TemplateReadResult{}, err
	}
	result := TemplateReadResult{Schema: TemplateReadSchema, Repository: repository}
	if found {
		result.Found = true
		result.Scope, result.TemplateID = record.Key.Scope, record.Key.TemplateID
		result.Template = NewTemplateView(record)
	}
	return result, nil
}

// List returns current template projections for one repository.
func (r *TemplateQueryResolver) List(ctx context.Context, query indexstore.TemplateQuery) (TemplateListResult, error) {
	if r == nil || r.State == nil {
		return TemplateListResult{}, fmt.Errorf("template state is unavailable")
	}
	records, err := r.State.ListTemplates(ctx, query)
	if err != nil {
		return TemplateListResult{}, err
	}
	result := TemplateListResult{
		Schema: TemplateListSchema, Repository: query.Repository, Templates: []TemplateView{},
	}
	for _, record := range records {
		result.Templates = append(result.Templates, NewTemplateView(record))
	}
	return result, nil
}
