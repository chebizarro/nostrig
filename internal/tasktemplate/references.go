package tasktemplate

import "github.com/chebizarro/nostrig/internal/protocol"

// IssueReferences reports the project and cycle coordinates one instantiation
// will actually name, after the template's defaults and the caller's overrides
// have been resolved.
//
// It exists so a coordinator can fetch exactly the evidence the evaluation will
// need -- a bounded set of key lookups rather than a repository-wide listing --
// without reimplementing the override precedence and drifting from it. There is
// one precedence rule and it lives in exactly one place; this function reads
// the same one InstantiateIssue does.
//
// It resolves nothing and proves nothing. A coordinate appearing here is a
// coordinate the instantiation intends to use, not one that exists.
func IssueReferences(result TemplateRevisionResult, overrides IssueOverrides) (projects []string, cycles []string, err error) {
	revision, err := requireRevision(result, protocol.TemplateVariantIssue)
	if err != nil {
		return nil, nil, err
	}
	if revision.Template.Issue == nil {
		return nil, nil, refuse(ReasonTemplateBody, "issue template carries no issue body")
	}
	issue := *revision.Template.Issue
	projects, err = resolveCoordinateSet("project_ids", overrides.ProjectIDs, issue.ProjectIDs, protocol.MaxTemplateProjectIDs)
	if err != nil {
		return nil, nil, err
	}
	if cycleID := resolveString(overrides.CycleID, issue.CycleID); cycleID != "" {
		cycles = []string{cycleID}
	}
	return projects, cycles, nil
}

// ProjectReferences reports the project coordinates one project prefill will
// name -- its parent and its dependencies -- for the same reason.
func ProjectReferences(result TemplateRevisionResult, overrides ProjectOverrides) ([]string, error) {
	revision, err := requireRevision(result, protocol.TemplateVariantProject)
	if err != nil {
		return nil, err
	}
	if revision.Template.Project == nil {
		return nil, refuse(ReasonTemplateBody, "project template carries no project body")
	}
	body := *revision.Template.Project
	references, err := resolveCoordinateSet("depends_on", overrides.DependsOn, body.DependsOn, protocol.MaxTemplateProjectDependencies)
	if err != nil {
		return nil, err
	}
	if parent := resolveString(overrides.Parent, body.Parent); parent != "" {
		references = append(references, parent)
	}
	return references, nil
}
