package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/chebizarro/nostrig/internal/indexstore"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/tasktemplate"
)

// resolveTaskCreateTemplate turns a template-backed create into an ordinary
// one, in place, before the create path runs.
//
// The values it writes back are ordinary `task/create` parameters, so
// everything downstream -- normalization, hierarchy, queueing, workflow
// enforcement, signing, publication -- is byte-for-byte the path a hand-written
// create takes. That is the whole design: a template is a prefill, and a
// prefill that needed its own creation path would be a second place every one
// of those rules could drift.
//
// It returns nil when no template was named, which is the ordinary case and
// costs one map lookup.
func (h *Handler) resolveTaskCreateTemplate(ctx context.Context, p map[string]any) (*tasktemplate.IssueInstantiation, error) {
	reference := strings.TrimSpace(stringParam(p, "template_ref"))
	eventID := strings.TrimSpace(stringParam(p, "template_event_id"))
	if reference == "" && eventID == "" {
		return nil, nil
	}
	if reference == "" || eventID == "" {
		// A coordinate alone would resolve to whatever is current, which is the
		// substitution the exact pin exists to forbid.
		return nil, fmt.Errorf("template_ref and template_event_id must be supplied together")
	}
	if h.TemplateInstantiation == nil {
		return nil, fmt.Errorf("template instantiation is unavailable")
	}
	repository := strings.TrimSpace(stringParam(p, "repo_addr"))
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	occurrence, err := taskCreateOccurrence(p)
	if err != nil {
		return nil, err
	}
	request := TemplateInstantiationRequest{
		Repository: repository, TemplateRef: reference, TemplateEventID: eventID,
		Policy: h.templateCreatePolicy(ctx, repository), Overrides: taskCreateOverrides(p),
		Occurrence: occurrence,
	}
	result, err := h.TemplateInstantiation.InstantiateIssue(ctx, request)
	if err != nil {
		return nil, err
	}
	applyInstantiationParams(p, result)
	return &result, nil
}

// templateCreatePolicy names the repository policy revision whose workflow_mode
// decides whether enforcement applies. A create does not carry one, so it is
// read the same way the mutation path reads it; when it cannot be read the
// instantiator's own fail-closed path takes over.
func (h *Handler) templateCreatePolicy(ctx context.Context, repository string) PolicyReference {
	if h == nil || h.RepositoryPolicies == nil {
		return PolicyReference{}
	}
	resolved, err := h.RepositoryPolicies.ResolveCurrent(ctx, repository)
	if err != nil {
		return PolicyReference{}
	}
	return PolicyReference{Coordinate: resolved.PolicyCoordinate, EventID: resolved.EventID}
}

// taskCreateOverrides reads only what the caller actually stated. A parameter
// that is absent stays absent, because "unstated" and "stated as empty" are
// different answers to the override precedence and collapsing them would make
// every template default unclearable.
func taskCreateOverrides(p map[string]any) tasktemplate.IssueOverrides {
	overrides := tasktemplate.IssueOverrides{}
	for _, field := range []struct {
		key   string
		apply func(string)
	}{
		{"title", func(v string) { overrides.Title = &v }},
		{"description", func(v string) { overrides.Description = &v }},
		{"issue_type", func(v string) { overrides.IssueType = &v }},
		{"acceptance_criteria", func(v string) { overrides.AcceptanceCriteria = &v }},
		{"workflow_state_id", func(v string) { overrides.WorkflowStateID = &v }},
	} {
		if _, present := p[field.key]; present {
			field.apply(strings.TrimSpace(stringParam(p, field.key)))
		}
	}
	if raw, present := p["priority"]; present {
		if value, err := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(raw)), 10, 32); err == nil {
			priority := int32(value)
			overrides.Priority = &priority
		}
	}
	if _, present := p["set_label_ids"]; present {
		labels := cleanStrings(paramList(p, "set_label_ids"))
		overrides.LabelIDs = &labels
	}
	return overrides
}

// taskCreateOccurrence reads the recurrence instance a create belongs to.
//
// Only the instant and the index travel. The occurrence key and the task
// identity are derived by the evaluator from the exact template revision, and
// the evaluator additionally proves the instant is a member of that template's
// own series -- so a caller can replay an occurrence but cannot invent one.
func taskCreateOccurrence(p map[string]any) (*tasktemplate.OccurrenceContext, error) {
	rawUTC, hasUTC := p["occurrence_utc"]
	rawIndex, hasIndex := p["occurrence_index"]
	if !hasUTC && !hasIndex {
		return nil, nil
	}
	if !hasUTC || !hasIndex {
		return nil, fmt.Errorf("occurrence_utc and occurrence_index must be supplied together")
	}
	instant, err := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(rawUTC)), 10, 64)
	if err != nil || instant <= 0 {
		return nil, fmt.Errorf("occurrence_utc must be positive Unix seconds")
	}
	index, err := strconv.ParseInt(strings.TrimSpace(fmt.Sprint(rawIndex)), 10, 32)
	if err != nil || index < 0 {
		return nil, fmt.Errorf("occurrence_index must be a non-negative series index")
	}
	return &tasktemplate.OccurrenceContext{UTC: instant, Index: int32(index)}, nil
}

// applyInstantiationParams writes the resolved values back as ordinary
// creation parameters.
func applyInstantiationParams(p map[string]any, result tasktemplate.IssueInstantiation) {
	setOrDelete(p, "title", result.Title)
	setOrDelete(p, "description", result.Description)
	setOrDelete(p, "issue_type", result.IssueType)
	setOrDelete(p, "acceptance_criteria", result.AcceptanceCriteria)
	setOrDelete(p, "workflow_state_id", result.WorkflowStateID)
	if result.Priority != nil {
		p["priority"] = strconv.FormatInt(int64(*result.Priority), 10)
	} else {
		delete(p, "priority")
	}
	if len(result.LabelIDs) > 0 {
		p["set_label_ids"] = append([]string(nil), result.LabelIDs...)
	} else {
		delete(p, "set_label_ids")
	}
	if result.TaskID != "" {
		// A recurrence instance has a derived identity, so two runners that
		// evaluated the same occurrence converge on one task instead of two.
		p["task_id"] = result.TaskID
	}
	// The exact reference and the occurrence inputs have done their work; they
	// are not creation content and must not reach the compatibility document.
	delete(p, "template_ref")
	delete(p, "template_event_id")
	delete(p, "occurrence_utc")
	delete(p, "occurrence_index")
}

func setOrDelete(p map[string]any, key, value string) {
	if strings.TrimSpace(value) == "" {
		delete(p, key)
		return
	}
	p[key] = value
}

// applyTemplateProvenance records the exact revision a task came from, and the
// recurrence state a recurring instance carries.
//
// Provenance is written here rather than accepted as a parameter deliberately:
// it is derived by the coordinator from the revision it actually resolved, so a
// caller cannot claim a task came from a template that says something else.
func applyTemplateProvenance(delta *TaskProtocolDelta, result *tasktemplate.IssueInstantiation) (*TaskProtocolDelta, error) {
	if result == nil {
		return delta, nil
	}
	if delta == nil {
		delta = &TaskProtocolDelta{}
	}
	scalar := func(field protocol.TaskMutationField, value any) error {
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		mutation, err := protocol.CanonicalTaskScalarMutation(protocol.TaskScalarMutation{
			Field: field, Action: protocol.TaskScalarSet, Value: raw,
		})
		if err != nil {
			return err
		}
		delta.Scalars = append(delta.Scalars, mutation)
		return nil
	}
	if err := scalar(protocol.TaskFieldTemplateID, result.TemplateReference); err != nil {
		return nil, err
	}
	if result.RecurrenceRule != "" {
		if err := scalar(protocol.TaskFieldRecurrenceRule, result.RecurrenceRule); err != nil {
			return nil, err
		}
	}
	if result.NextOccurrence != nil {
		if err := scalar(protocol.TaskFieldNextOccurrence, *result.NextOccurrence); err != nil {
			return nil, err
		}
	}
	return normalizeTaskProtocolDelta(delta)
}

// dispatchTemplateQuery answers the read half of the template surface from the
// local index. Reads never publish and never sign, so they are routed directly
// rather than through durable execution.
func (h *Handler) dispatchTemplateQuery(ctx context.Context, descriptor MethodDescriptor, params map[string]any) (any, error) {
	if h == nil || h.Templates == nil {
		return nil, fmt.Errorf("template index is unavailable")
	}
	repository := strings.TrimSpace(stringParam(params, "repo_addr"))
	if repository == "" {
		return nil, fmt.Errorf("repo_addr is required")
	}
	scope, err := templateQueryScope(params, repository)
	if err != nil {
		return nil, err
	}
	allowIncomplete := boolParam(params, "allow_incomplete")
	resolver := &TemplateQueryResolver{State: h.Templates}
	switch descriptor.Name {
	case "template/get":
		if eventID := strings.TrimSpace(stringParam(params, "event_id")); eventID != "" {
			// An exact revision read is a different question from "what is
			// current", and it is answered by a different method on the
			// resolver so no caller reaches the current one by omission.
			result, err := resolver.GetRevision(ctx, repository, eventID)
			if err != nil {
				return nil, err
			}
			return result, requireCompleteTemplateEvidence(result, allowIncomplete)
		}
		templateID := strings.TrimSpace(stringParam(params, "template_id"))
		if templateID == "" {
			return nil, fmt.Errorf("template_id or event_id is required")
		}
		result, err := resolver.Get(ctx, repository, scope, templateID)
		if err != nil {
			return nil, err
		}
		return result, requireCompleteTemplateEvidence(result, allowIncomplete)
	case "template/list":
		query := indexstore.TemplateQuery{
			Repository: repository, Scope: strings.TrimSpace(stringParam(params, "scope")),
			Team:      strings.TrimSpace(stringParam(params, "team")),
			Variant:   protocol.TemplateVariantV1(strings.TrimSpace(stringParam(params, "variant"))),
			Recurring: boolParam(params, "recurring"),
		}
		if query.Variant != "" && !query.Variant.Valid() {
			return nil, fmt.Errorf("unknown template variant %q", query.Variant)
		}
		if raw := strings.TrimSpace(stringParam(params, "limit")); raw != "" {
			limit, err := strconv.Atoi(raw)
			if err != nil || limit <= 0 {
				return nil, fmt.Errorf("limit must be a positive integer")
			}
			query.Limit = limit
		}
		result, err := resolver.List(ctx, query)
		if err != nil {
			return nil, err
		}
		if !allowIncomplete {
			for _, view := range result.Templates {
				if view.Completeness != indexstore.CompletenessComplete {
					return result, fmt.Errorf("template %s evidence is %s: %s", view.Coordinate, view.Completeness, view.Reason)
				}
			}
		}
		return result, nil
	default:
		return nil, fmt.Errorf("unsupported template query %s", descriptor.Name)
	}
}

// templateQueryScope resolves the scope a read addresses: an explicit scope, a
// team coordinate, or the repository itself.
func templateQueryScope(params map[string]any, repository string) (string, error) {
	scope := strings.TrimSpace(stringParam(params, "scope"))
	team := strings.TrimSpace(stringParam(params, "team"))
	if scope != "" && team != "" && scope != team {
		return "", fmt.Errorf("scope and team name different scopes")
	}
	if scope == "" {
		scope = team
	}
	if scope == "" {
		return repository, nil
	}
	anchor, _, err := protocol.TemplateAnchor(scope)
	if err != nil {
		return "", err
	}
	if anchor != repository {
		return "", fmt.Errorf("template scope is not anchored in repository %s", repository)
	}
	return scope, nil
}

func requireCompleteTemplateEvidence(result TemplateReadResult, allowIncomplete bool) error {
	if allowIncomplete || !result.Found {
		return nil
	}
	if result.Template.Completeness == indexstore.CompletenessComplete {
		return nil
	}
	return fmt.Errorf("template %s evidence is %s: %s",
		result.Template.Coordinate, result.Template.Completeness, result.Template.Reason)
}
