package tasktemplate

import (
	"sort"
	"strconv"

	"github.com/chebizarro/nostrig/internal/protocol"
)

// The frozen override precedence, in one sentence so it cannot drift:
//
//	a field the caller stated replaces the template's default entirely --
//	including when the caller stated it as empty, which clears the default --
//	and a field the caller did not state takes the default unchanged.
//	Collections replace wholesale; they never merge.
//
// Merging was rejected deliberately. A template that adds `needs-triage` and a
// caller who asks for exactly `security` would, under a merge, get both, and
// there would be no way to express "not that label" short of inventing a
// negative-membership syntax. Wholesale replacement means the caller's stated
// set is the answer and the template's is the default -- which is what every
// reader already assumes when they read a form with values already in it.

// InstantiateIssue resolves one exact issue-template revision, the caller's
// overrides, and the workflow/project/cycle evidence in force into the
// parameters an ordinary task/create then travels through.
//
// It creates nothing. Workflow enforcement, hierarchy, queueing, signing, and
// publication are the unchanged creation path's job; this function only decides
// what the parameters are and refuses, with a stable reason, when the evidence
// cannot support them.
func InstantiateIssue(input IssueInstantiationInput) (IssueInstantiation, error) {
	revision, err := requireRevision(input.Revision, protocol.TemplateVariantIssue)
	if err != nil {
		return IssueInstantiation{}, err
	}
	template := revision.Template
	if template.Issue == nil {
		return IssueInstantiation{}, refuse(ReasonTemplateBody, "issue template carries no issue body")
	}
	if input.Facts.Repository != template.Repository {
		return IssueInstantiation{}, refuse(ReasonTemplateScope,
			"facts describe repository %s but the template is anchored in %s", input.Facts.Repository, template.Repository)
	}
	issue := *template.Issue

	// The occurrence is proven and completed before anything reads it. A caller
	// supplies only the instant and the series index; the wall-clock label the
	// title expands with is derived here from the schedule, so a caller cannot
	// choose what date their own occurrence claims to be.
	occurrence, err := resolveOccurrence(revision, issue, input.Occurrence)
	if err != nil {
		return IssueInstantiation{}, err
	}

	title, err := resolveTitle(issue.TitlePattern, input.Overrides.Title, occurrence)
	if err != nil {
		return IssueInstantiation{}, err
	}

	description := resolveString(input.Overrides.Description, issue.Description)
	acceptance := resolveString(input.Overrides.AcceptanceCriteria, issue.AcceptanceCriteria)
	issueType := resolveString(input.Overrides.IssueType, issue.IssueType)
	if issueType != "" && !protocol.TemplateIdentifierValue(issueType) {
		return IssueInstantiation{}, refuse(ReasonOverrideInvalid, "issue_type %q is not a canonical lowercase identifier", issueType)
	}

	stateID := resolveString(input.Overrides.WorkflowStateID, issue.WorkflowStateID)
	if stateID != "" && !protocol.TemplateIdentifierValue(stateID) {
		return IssueInstantiation{}, refuse(ReasonOverrideInvalid, "workflow_state_id %q is not a canonical lowercase identifier", stateID)
	}

	priority := issue.Priority
	if input.Overrides.Priority != nil {
		value := *input.Overrides.Priority
		priority = &value
	}
	if priority != nil && (*priority < 0 || *priority > protocol.MaxWorkflowPriorityValue) {
		return IssueInstantiation{}, refuse(ReasonPriorityInvalid, "priority %d is outside the canonical range 0..%d", *priority, protocol.MaxWorkflowPriorityValue)
	}

	labels, err := resolveIdentifierSet("label_ids", input.Overrides.LabelIDs, issue.LabelIDs, protocol.MaxTemplateLabelIDs)
	if err != nil {
		return IssueInstantiation{}, err
	}
	projects, err := resolveCoordinateSet("project_ids", input.Overrides.ProjectIDs, issue.ProjectIDs, protocol.MaxTemplateProjectIDs)
	if err != nil {
		return IssueInstantiation{}, err
	}
	cycleID := resolveString(input.Overrides.CycleID, issue.CycleID)

	workflowEventID, resolvedState, err := checkWorkflow(input.Facts, template, stateID, priority, labels)
	if err != nil {
		return IssueInstantiation{}, err
	}
	stateID = resolvedState

	if err := checkScope("project", projects, input.Facts.Projects, ReasonProjectUnknown, ReasonProjectFactsIncomplete); err != nil {
		return IssueInstantiation{}, err
	}
	for _, coordinate := range projects {
		if _, _, projectRepository, _, parseErr := protocol.ParseProjectCoordinate(coordinate); parseErr != nil || projectRepository != template.Repository {
			return IssueInstantiation{}, refuse(ReasonProjectUnknown, "project %q is not a project in repository %s", coordinate, template.Repository)
		}
	}
	if cycleID != "" {
		if _, cycleRepository, _, _, parseErr := protocol.ParseCycleCoordinate(cycleID); parseErr != nil || cycleRepository != template.Repository {
			return IssueInstantiation{}, refuse(ReasonCycleUnknown, "cycle %q is not a cycle in repository %s", cycleID, template.Repository)
		}
		if err := checkScope("cycle", []string{cycleID}, input.Facts.Cycles, ReasonCycleUnknown, ReasonCycleFactsIncomplete); err != nil {
			return IssueInstantiation{}, err
		}
	}

	reference, err := protocol.BuildTemplateTaskReferenceV1(revision.Coordinate, revision.EventID)
	if err != nil {
		return IssueInstantiation{}, refuse(ReasonTemplateInvalid, "template reference: %v", err)
	}

	result := IssueInstantiation{
		Title:              title,
		Description:        description,
		IssueType:          issueType,
		AcceptanceCriteria: acceptance,
		WorkflowStateID:    stateID,
		Priority:           priority,
		LabelIDs:           labels,
		ProjectIDs:         projects,
		CycleID:            cycleID,
		TemplateReference:  reference,
	}

	if occurrence != nil {
		rule, ruleErr := protocol.CanonicalRecurrenceRuleV1(*issue.Recurrence)
		if ruleErr != nil {
			return IssueInstantiation{}, refuse(ReasonTemplateInvalid, "recurrence rule: %v", ruleErr)
		}
		taskID, taskErr := protocol.RecurrenceTaskIDV1(occurrence.Key)
		if taskErr != nil {
			return IssueInstantiation{}, refuse(ReasonOccurrenceInvalid, "occurrence task id: %v", taskErr)
		}
		next, nextErr := nextOccurrenceAfter(*issue.Recurrence, occurrence.UTC)
		if nextErr != nil {
			return IssueInstantiation{}, nextErr
		}
		result.TaskID = taskID
		result.RecurrenceRule = rule
		result.NextOccurrence = next
	}

	evidence, err := buildEvidence(input.Facts.Repository, revision, workflowEventID, input, result)
	if err != nil {
		return IssueInstantiation{}, err
	}
	result.Evidence = evidence
	return result, nil
}

// InstantiateProject resolves one exact project-template revision and the
// caller's overrides into a project prefill.
//
// It publishes nothing and authorizes nothing: the result is fed to the same
// caller-signed project entity builder a hand-written project uses, so project
// scope, hierarchy, owner/lead, and publication authority are decided in
// exactly one place, unchanged.
func InstantiateProject(input ProjectInstantiationInput) (ProjectInstantiation, error) {
	revision, err := requireRevision(input.Revision, protocol.TemplateVariantProject)
	if err != nil {
		return ProjectInstantiation{}, err
	}
	template := revision.Template
	if template.Project == nil {
		return ProjectInstantiation{}, refuse(ReasonTemplateBody, "project template carries no project body")
	}
	if input.Facts.Repository != template.Repository {
		return ProjectInstantiation{}, refuse(ReasonTemplateScope,
			"facts describe repository %s but the template is anchored in %s", input.Facts.Repository, template.Repository)
	}
	body := *template.Project

	result := ProjectInstantiation{
		Variant:      body.Variant,
		Name:         resolveString(input.Overrides.Name, body.Name),
		Description:  resolveString(input.Overrides.Description, body.Description),
		Lead:         resolveString(input.Overrides.Lead, body.Lead),
		Status:       body.Status,
		Health:       body.Health,
		Priority:     body.Priority,
		Parent:       resolveString(input.Overrides.Parent, body.Parent),
		RollupPolicy: body.RollupPolicy,
		RoadmapRank:  body.RoadmapRank,
	}
	if input.Overrides.Status != nil {
		result.Status = *input.Overrides.Status
	}
	if input.Overrides.Health != nil {
		result.Health = *input.Overrides.Health
	}
	if input.Overrides.Priority != nil {
		value := *input.Overrides.Priority
		result.Priority = &value
	}
	if input.Overrides.RollupPolicy != nil {
		value := *input.Overrides.RollupPolicy
		result.RollupPolicy = &value
	}
	if input.Overrides.RoadmapRank != nil {
		value := *input.Overrides.RoadmapRank
		result.RoadmapRank = &value
	}
	dependencies, err := resolveCoordinateSet("depends_on", input.Overrides.DependsOn, body.DependsOn, protocol.MaxTemplateProjectDependencies)
	if err != nil {
		return ProjectInstantiation{}, err
	}
	result.DependsOn = dependencies

	if result.Status != "" && !result.Status.Valid() {
		return ProjectInstantiation{}, refuse(ReasonOverrideInvalid, "status %q is not a project status", result.Status)
	}
	if result.Health != "" && !result.Health.Valid() {
		return ProjectInstantiation{}, refuse(ReasonOverrideInvalid, "health %q is not a project health", result.Health)
	}
	if result.Priority != nil && (*result.Priority < 0 || *result.Priority > protocol.MaxProjectPriorityValue) {
		return ProjectInstantiation{}, refuse(ReasonPriorityInvalid, "priority %d is outside the canonical range 0..%d", *result.Priority, protocol.MaxProjectPriorityValue)
	}

	// A parent or dependency the reader cannot see would make a project whose
	// graph never resolves, so the same completeness rule as issue membership
	// applies.
	references := append([]string(nil), dependencies...)
	if result.Parent != "" {
		references = append(references, result.Parent)
	}
	for _, coordinate := range references {
		if _, _, projectRepository, _, parseErr := protocol.ParseProjectCoordinate(coordinate); parseErr != nil || projectRepository != template.Repository {
			return ProjectInstantiation{}, refuse(ReasonProjectUnknown, "project %q is not a project in repository %s", coordinate, template.Repository)
		}
	}
	if err := checkScope("project", references, input.Facts.Projects, ReasonProjectUnknown, ReasonProjectFactsIncomplete); err != nil {
		return ProjectInstantiation{}, err
	}

	evidence, err := buildEvidence(input.Facts.Repository, revision, "", input, result)
	if err != nil {
		return ProjectInstantiation{}, err
	}
	result.Evidence = evidence
	return result, nil
}

func requireRevision(result TemplateRevisionResult, variant protocol.TemplateVariantV1) (TemplateRevision, error) {
	switch result.Status {
	case RevisionResolved:
	case RevisionUnresolved:
		return TemplateRevision{}, refuse(ReasonTemplateUnresolved, "the exact template revision is unavailable (%s)", result.Reason)
	case RevisionIncomplete:
		return TemplateRevision{}, refuse(ReasonTemplateIncomplete, "the template projection is qualified (%s)", result.Reason)
	default:
		return TemplateRevision{}, refuse(ReasonTemplateUnresolved, "unknown revision status %q", result.Status)
	}
	if result.Revision == nil {
		return TemplateRevision{}, refuse(ReasonTemplateUnresolved, "a resolved revision carries no template")
	}
	revision := *result.Revision
	if err := protocol.ValidateTemplate(revision.Template); err != nil {
		return TemplateRevision{}, refuse(ReasonTemplateInvalid, "%v", err)
	}
	_, scope, _, _, templateID, err := protocol.ParseTemplateCoordinate(revision.Coordinate)
	if err != nil {
		return TemplateRevision{}, refuse(ReasonTemplateInvalid, "template coordinate: %v", err)
	}
	payloadScope, err := revision.Template.Scope()
	if err != nil {
		return TemplateRevision{}, refuse(ReasonTemplateInvalid, "template scope: %v", err)
	}
	if scope != payloadScope || templateID != revision.Template.TemplateID {
		return TemplateRevision{}, refuse(ReasonTemplateScope, "the template coordinate does not name the template it carries")
	}
	if revision.Template.Variant != variant {
		return TemplateRevision{}, refuse(ReasonTemplateVariant, "template %q is a %s template, not a %s template", revision.Coordinate, revision.Template.Variant, variant)
	}
	return revision, nil
}

// resolveOccurrence proves that a supplied occurrence is a real member of the
// template's own series, and completes it.
//
// The caller states only the instant and the index. The occurrence key is
// recomputed here rather than trusted, and the wall-clock label is derived from
// the schedule rather than accepted -- so a caller can replay an occurrence the
// schedule genuinely produces, and cannot invent one.
//
// Recomputing the key alone would not be enough: a key is a digest of the tuple
// it is given, so any instant has a self-consistent key. What makes forgery
// impossible is proving the tuple is in the series.
func resolveOccurrence(revision TemplateRevision, issue protocol.TemplateIssueV1, input *OccurrenceContext) (*OccurrenceContext, error) {
	if input == nil {
		return nil, nil
	}
	if issue.Recurrence == nil {
		return nil, refuse(ReasonRecurrenceMissing, "an occurrence was supplied but the template defines no recurrence")
	}
	if !issue.Recurrence.Enabled {
		return nil, refuse(ReasonRecurrenceDisabled, "an occurrence was supplied but the template's recurrence is disabled")
	}
	if input.Index < 0 {
		return nil, refuse(ReasonOccurrenceInvalid, "occurrence index must not be negative")
	}
	series, err := resolveSeries(*issue.Recurrence)
	if err != nil {
		return nil, err
	}
	if int(input.Index) >= len(series) || series[input.Index].utc != input.UTC {
		return nil, refuse(ReasonOccurrenceInvalid,
			"occurrence %d at %d is not a member of this template's series", input.Index, input.UTC)
	}
	if input.UTC < revision.CreatedAt {
		// A revision cannot have produced an occurrence from before it existed,
		// so accepting one would let a back-dated schedule invent history it
		// never had.
		return nil, refuse(ReasonOccurrenceInvalid,
			"occurrence %d precedes the revision that defines it", input.UTC)
	}
	key, err := protocol.RecurrenceOccurrenceKeyV1(revision.Coordinate, revision.EventID, input.UTC, input.Index)
	if err != nil {
		return nil, refuse(ReasonOccurrenceInvalid, "occurrence key: %v", err)
	}
	if input.Key != "" && input.Key != key {
		return nil, refuse(ReasonOccurrenceInvalid, "occurrence key does not match the occurrence it names")
	}
	if input.Local != "" && input.Local != series[input.Index].local {
		return nil, refuse(ReasonOccurrenceInvalid, "occurrence local instant does not match the occurrence it names")
	}
	return &OccurrenceContext{
		UTC: input.UTC, Local: series[input.Index].local, Index: input.Index, Key: key,
	}, nil
}

func resolveTitle(pattern string, override *string, occurrence *OccurrenceContext) (string, error) {
	if override != nil {
		// A stated title replaces the pattern outright, so a recurrence token
		// in the template can never surface in a title the caller wrote.
		if *override == "" {
			return "", refuse(ReasonTitleMissing, "title was stated as empty, but a task must have one")
		}
		return *override, nil
	}
	if protocol.TemplateTitlePatternUsesOccurrence(pattern) && occurrence == nil {
		return "", refuse(ReasonTitleContext, "title_pattern names an occurrence token but no occurrence context was supplied; state a title instead")
	}
	values := map[string]string{}
	if occurrence != nil {
		date := occurrence.Local
		if len(date) >= 10 {
			date = date[:10]
		}
		values[protocol.TemplateTokenOccurrenceDate] = date
		values[protocol.TemplateTokenOccurrenceDateTime] = occurrence.Local
		values[protocol.TemplateTokenOccurrenceUTC] = strconv.FormatInt(occurrence.UTC, 10)
		values[protocol.TemplateTokenOccurrenceIndex] = strconv.FormatInt(int64(occurrence.Index), 10)
	}
	expanded, err := protocol.ExpandTemplateTitlePattern(pattern, values)
	if err != nil {
		return "", refuse(ReasonTitleContext, "%v", err)
	}
	return expanded, nil
}

func resolveString(override *string, fallback string) string {
	if override != nil {
		return *override
	}
	return fallback
}

func resolveIdentifierSet(name string, override *[]string, fallback []string, limit int) ([]string, error) {
	values := fallback
	if override != nil {
		values = *override
	}
	if len(values) == 0 {
		return nil, nil
	}
	if len(values) > limit {
		return nil, refuse(ReasonOverrideInvalid, "%s names more than %d values", name, limit)
	}
	sorted := append([]string(nil), values...)
	sort.Strings(sorted)
	for index, value := range sorted {
		if !protocol.TemplateIdentifierValue(value) {
			return nil, refuse(ReasonOverrideInvalid, "%s value %q is not a canonical lowercase identifier", name, value)
		}
		if index > 0 && sorted[index-1] == value {
			return nil, refuse(ReasonOverrideInvalid, "%s repeats %q", name, value)
		}
	}
	return sorted, nil
}

func resolveCoordinateSet(name string, override *[]string, fallback []string, limit int) ([]string, error) {
	values := fallback
	if override != nil {
		values = *override
	}
	if len(values) == 0 {
		return nil, nil
	}
	if len(values) > limit {
		return nil, refuse(ReasonOverrideInvalid, "%s names more than %d values", name, limit)
	}
	sorted := append([]string(nil), values...)
	sort.Strings(sorted)
	for index, value := range sorted {
		if value == "" {
			return nil, refuse(ReasonOverrideInvalid, "%s contains an empty coordinate", name)
		}
		if index > 0 && sorted[index-1] == value {
			return nil, refuse(ReasonOverrideInvalid, "%s repeats %q", name, value)
		}
	}
	return sorted, nil
}

// checkWorkflow validates the resolved state, priority, and labels against the
// exact workflow revision in force at instantiation.
//
// The workflow revision is authoritative here rather than at publication
// because a template may outlive or precede one: a state that was enabled when
// somebody wrote the template proves nothing about whether it is enabled now.
// Incomplete evidence refuses; it is never read as "no constraint".
func checkWorkflow(facts InstantiationFacts, template protocol.TemplateV1, stateID string, priority *int32, labels []string) (workflowEventID, resolvedState string, err error) {
	workflow := facts.Workflow
	if !workflow.Complete {
		return "", "", refuse(ReasonWorkflowIncomplete, "workflow evidence is qualified (%s)", workflow.Reason)
	}
	if workflow.Configuration == nil {
		if workflow.Required {
			return "", "", refuse(ReasonWorkflowUnavailable, "workflow enforcement is required but no configuration resolved")
		}
		// No configuration governs this repository yet. Configured-label and
		// configured-state values are then uninterpreted strings, exactly as
		// they are for a hand-written create in the same repository.
		return "", stateID, nil
	}
	configuration := *workflow.Configuration
	if configuration.Repository != template.Repository {
		return "", "", refuse(ReasonWorkflowScope, "the workflow configuration governs %s, not %s", configuration.Repository, template.Repository)
	}
	if configuration.Team != template.Team {
		return "", "", refuse(ReasonWorkflowScope, "the workflow configuration governs a different scope than the template")
	}
	if stateID == "" {
		stateID = configuration.InitialStateID
	}
	state, found := configuration.WorkflowState(stateID)
	if !found {
		return "", "", refuse(ReasonStateUnknown, "workflow state %q is not configured", stateID)
	}
	if state.Disabled {
		return "", "", refuse(ReasonStateDisabled, "workflow state %q is disabled", stateID)
	}
	if priority != nil {
		known := false
		for _, level := range configuration.Priorities {
			if level.Value == *priority {
				known = true
				break
			}
		}
		if !known {
			return "", "", refuse(ReasonPriorityInvalid, "priority %d is not a configured level", *priority)
		}
	}
	selected := make(map[string]struct{}, len(labels))
	for _, id := range labels {
		label, labelFound := configuration.WorkflowLabel(id)
		if !labelFound {
			return "", "", refuse(ReasonLabelUnknown, "label %q is not configured", id)
		}
		if label.Disabled {
			return "", "", refuse(ReasonLabelDisabled, "label %q is disabled", id)
		}
		selected[id] = struct{}{}
	}
	for _, group := range configuration.LabelGroups {
		count := 0
		for _, id := range group.LabelIDs {
			if _, present := selected[id]; present {
				count++
			}
		}
		if count > 1 {
			return "", "", refuse(ReasonLabelGroupExclusive, "label group %q admits at most one label but %d were selected", group.ID, count)
		}
		if group.RequiredOne && count == 0 {
			return "", "", refuse(ReasonLabelGroupRequired, "label group %q requires exactly one label", group.ID)
		}
	}
	return workflow.EventID, stateID, nil
}

// checkScope proves that every coordinate a prefill names is one the reader can
// actually see. An unknown coordinate under complete facts is a settled error;
// under qualified facts it is unproven, and refusing to guess is the whole
// point of carrying the completeness flag.
func checkScope(kind string, coordinates []string, facts ScopeFacts, unknownReason, incompleteReason string) error {
	if len(coordinates) == 0 {
		return nil
	}
	known := make(map[string]struct{}, len(facts.Coordinates))
	for _, coordinate := range facts.Coordinates {
		known[coordinate] = struct{}{}
	}
	for _, coordinate := range coordinates {
		if _, present := known[coordinate]; present {
			continue
		}
		if !facts.Complete {
			return refuse(incompleteReason, "%s %q is not in a qualified projection (%s)", kind, coordinate, facts.Reason)
		}
		return refuse(unknownReason, "%s %q does not exist in this repository", kind, coordinate)
	}
	return nil
}
