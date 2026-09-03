package taskfabric

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	gonostr "fiatjaf.com/nostr"

	beadspb "github.com/chebizarro/nostrig/gen/beads"
	"github.com/chebizarro/nostrig/internal/coordination"
	"github.com/chebizarro/nostrig/internal/indexer"
	"github.com/chebizarro/nostrig/internal/indexstore"
	indexsqlite "github.com/chebizarro/nostrig/internal/indexstore/sqlite"
	"github.com/chebizarro/nostrig/internal/materializer"
	nip34 "github.com/chebizarro/nostrig/internal/nostr"
	"github.com/chebizarro/nostrig/internal/protocol"
	"github.com/chebizarro/nostrig/internal/tasktemplate"
	"github.com/chebizarro/nostrig/internal/workflow"
)

// This is the whole templates story, end to end and in one place.
//
// An owner publishes a workflow configuration, an issue template, and an
// intake-form template. Somebody creates a task from the issue template and the
// workflow vocabulary in force decides what it is allowed to say. An outsider
// submits a request against the form definition and it is judged against the
// exact revision they filled in. A recurring template comes due and produces
// exactly one task per occurrence, through the same ordinary creation path
// everything else uses. And the whole thing rebuilds to the same answers.
//
// It is one narrative rather than a suite of unit tests because the property
// worth proving is that these pieces compose: every one of them passes on its
// own already.
//
// Two boundaries are stubbed, and it is worth saying which. Signed events are
// handed to the indexer directly rather than travelling a relay -- publication
// is `PublishSigned`'s business and is tested there. And the authorizer admits
// every event, because whether a given key may publish a template is settled in
// internal/coordination; what this file is about is what a template does once
// it exists.

type templateAcceptanceAuthorizer struct {
	applied protocol.AppliedRepositoryPolicyV1
}

func (a *templateAcceptanceAuthorizer) allow() (indexer.AuthorizationResult, error) {
	return indexer.AuthorizationResult{
		Resolution: indexstore.AuthorizationAllowed,
		Decision: materializer.AuthorizationDecision{
			Outcome:      materializer.AuthorizationAllow,
			Capabilities: []materializer.AuthorityCapability{materializer.CapabilityMutation},
		},
		CapabilityReference: a.applied.Policy, PolicyRevision: a.applied.PolicyEventID,
	}, nil
}

func (a *templateAcceptanceAuthorizer) DecideOperation(context.Context, indexer.AuthorizedEvent, protocol.Operation) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *templateAcceptanceAuthorizer) DecideCheckpoint(context.Context, indexer.AuthorizedEvent, protocol.TaskCheckpointV3) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *templateAcceptanceAuthorizer) DecideTemplate(context.Context, indexer.AuthorizedEvent, protocol.TemplateV1) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *templateAcceptanceAuthorizer) DecideWorkflowConfiguration(context.Context, indexer.AuthorizedEvent, protocol.WorkflowConfigurationV1) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *templateAcceptanceAuthorizer) DecideIntakeRequest(context.Context, indexer.AuthorizedEvent, protocol.IntakeRequestV1) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *templateAcceptanceAuthorizer) DecideIntakeConfiguration(context.Context, indexer.AuthorizedEvent, protocol.IntakeConfigurationV1) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *templateAcceptanceAuthorizer) DecideTriageDecision(context.Context, indexer.AuthorizedEvent, protocol.Operation, protocol.IntakeDecisionV1) (indexer.AuthorizationResult, error) {
	return a.allow()
}
func (a *templateAcceptanceAuthorizer) ResolveIntakePolicy(context.Context, string) (protocol.AppliedRepositoryPolicyV1, error) {
	return a.applied, nil
}

// templateStoryPolicies is the repository policy a create reads its workflow
// activation from.
type templateStoryPolicies struct{ resolved coordination.ResolvedPolicy }

func (p templateStoryPolicies) ResolveCurrent(context.Context, string) (coordination.ResolvedPolicy, error) {
	return p.resolved, nil
}
func (p templateStoryPolicies) ResolveRevision(context.Context, string, string) (coordination.ResolvedPolicy, error) {
	return p.resolved, nil
}

type templateStory struct {
	t                      *testing.T
	ownerKey, outsiderKey  gonostr.SecretKey
	owner, outsider        string
	repository             string
	policy, policyEvent    string
	store                  indexstore.Store
	index                  *indexer.Indexer
	handler                *Handler
	ledger                 *memoryLedger
	at                     time.Time
	workflowEvent          string
	issueTemplateID        string
	issueTemplateEvent     string
	issueTemplateReference string
}

func newTemplateStory(t *testing.T) *templateStory {
	t.Helper()
	ctx := context.Background()
	ownerKey := gonostr.Generate()
	s := &templateStory{
		t: t, ownerKey: ownerKey, owner: ownerKey.Public().Hex(),
		outsiderKey: gonostr.Generate(),
		policyEvent: strings.Repeat("c", 64), at: time.Unix(1_700_000_000, 0).UTC(),
		issueTemplateID: "weekly-report",
	}
	s.outsider = s.outsiderKey.Public().Hex()
	s.repository = nip34.RepoAddress(s.owner, "repo")
	policyD, err := protocol.EntityDValue(protocol.EntityPolicy, s.repository, "current")
	if err != nil {
		t.Fatal(err)
	}
	s.policy = fmt.Sprintf("%d:%s:%s", protocol.KindCollaborationEntity, s.owner, policyD)

	applied := protocol.AppliedRepositoryPolicyV1{
		Repository: s.repository, Policy: s.policy, PolicyEventID: s.policyEvent,
		Settings: protocol.RepositoryPolicy{
			Schema: protocol.SchemaRepositoryPolicyV1, Writers: []string{}, CheckpointPublishers: []string{},
			Coordination: protocol.RepositoryCoordinationPolicy{
				Mode: protocol.CoordinationEventual, Authorities: []string{},
				DefaultLeaseSeconds: 60, MaxLeaseSeconds: 600,
			},
			Intake: &protocol.RepositoryIntakeSettingsV1{Mode: protocol.IntakeModeAnyone},
		},
	}
	store, err := indexsqlite.Open(ctx, filepath.Join(t.TempDir(), "index.db"), indexsqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	s.store = store
	if s.index, err = indexer.New(store, &templateAcceptanceAuthorizer{applied: applied}, nil, indexer.Options{
		Materializer: materializer.Config{ProtocolVersion: "3", MaterializerVersion: "acceptance"},
		Now:          func() time.Time { return s.at.Add(24 * time.Hour) },
	}); err != nil {
		t.Fatal(err)
	}

	resolver, err := workflow.NewResolver(store)
	if err != nil {
		t.Fatal(err)
	}
	templateState := IndexstoreTemplateStateRepository{Store: store}
	policies := templateStoryPolicies{resolved: coordination.ResolvedPolicy{
		Repository: s.repository, PolicyCoordinate: s.policy, EventID: s.policyEvent,
		// Workflow enforcement is ON. A template that named a state nothing
		// configures, or one the team has since disabled, has to be refused --
		// and it is refused here, at instantiation, rather than at publication.
		Policy: protocol.RepositoryPolicy{Schema: protocol.SchemaRepositoryPolicyV1, WorkflowMode: protocol.WorkflowModeRequired},
	}}
	s.ledger = &memoryLedger{tasks: map[string]*beadspb.Issue{}, queues: map[string][]string{}}
	s.handler = &Handler{
		Ledger: s.ledger, Audit: discardAudit{},
		ACL: map[string]CallerPolicy{
			testPubKey(1).Hex(): {Roles: []Role{RoleAdmin}, Repositories: []string{"*"}},
		},
		Templates:          templateState,
		TemplateMutations:  &TemplateMutationPreparer{State: templateState},
		RepositoryPolicies: policies, WorkflowPolicies: policies,
		WorkflowResolver: resolver,
		TemplateInstantiation: &TemplateInstantiator{
			Templates: templateState, Workflows: resolver, Policies: policies,
			Scopes: IndexstoreTemplateScopeResolver{Store: store},
		},
	}
	return s
}

func (s *templateStory) ingest(events ...*gonostr.Event) {
	s.t.Helper()
	ctx := context.Background()
	for _, event := range events {
		result, err := s.index.Ingest(ctx, indexer.SourceEnvelope{Event: event})
		if err != nil {
			s.t.Fatalf("ingest %s: %v", event.ID.Hex(), err)
		}
		if result.Status != indexer.IngestApplied && result.Status != indexer.IngestQuarantined {
			s.t.Fatalf("ingest %s status = %q reason = %q", event.ID.Hex(), result.Status, result.Reason)
		}
	}
}

// publishWorkflow is the owner's signed statement of what states, priorities,
// and labels exist.
func (s *templateStory) publishWorkflow(states []protocol.WorkflowStateDefinition, at time.Time) string {
	s.t.Helper()
	configuration := protocol.WorkflowConfigurationV1{
		Schema: protocol.SchemaWorkflowConfigurationV1, Repository: s.repository,
		Policy: s.policy, PolicyEventID: s.policyEvent, InitialStateID: "backlog", States: states,
		Priorities: []protocol.WorkflowPriorityDefinition{
			{Value: 0, Name: "Critical"}, {Value: 1, Name: "High"}, {Value: 2, Name: "Medium"},
			{Value: 3, Name: "Low"}, {Value: 4, Name: "Later"},
		},
		Labels: []protocol.WorkflowLabelDefinition{
			{ID: "reporting", Name: "Reporting", CompatibilityLabel: "reporting"},
			{ID: "retired", Name: "Retired", CompatibilityLabel: "retired", Disabled: true},
		},
	}
	event, err := nip34.BuildWorkflowConfigurationEntityEvent(configuration, at)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := event.Sign(s.ownerKey); err != nil {
		s.t.Fatal(err)
	}
	s.ingest(event)
	return event.ID.Hex()
}

func (s *templateStory) publishTemplate(payload protocol.TemplateV1, at time.Time) (*gonostr.Event, string) {
	s.t.Helper()
	canonical, err := protocol.CanonicalTemplateV1(payload)
	if err != nil {
		s.t.Fatal(err)
	}
	event, err := nip34.BuildTemplateEntityEvent(canonical, at)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := event.Sign(s.ownerKey); err != nil {
		s.t.Fatal(err)
	}
	s.ingest(event)
	scope, err := canonical.Scope()
	if err != nil {
		s.t.Fatal(err)
	}
	coordinate, err := protocol.TemplateCoordinate(s.owner, scope, canonical.TemplateID)
	if err != nil {
		s.t.Fatal(err)
	}
	return event, coordinate
}

func (s *templateStory) issueTemplate(templateID string, mutate func(*protocol.TemplateIssueV1)) protocol.TemplateV1 {
	issue := &protocol.TemplateIssueV1{
		TitlePattern: "Weekly report", Description: "Summarize the week.",
		IssueType: "task", WorkflowStateID: "backlog", Priority: templateInt32(2),
		LabelIDs: []string{"reporting"},
	}
	if mutate != nil {
		mutate(issue)
	}
	return protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: s.repository,
		TemplateID: templateID, Variant: protocol.TemplateVariantIssue,
		Policy: s.policy, PolicyEventID: s.policyEvent, Name: "Weekly report", Issue: issue,
	}
}

func templateInt32(value int32) *int32 { return &value }

// create runs one ordinary task/create through the whole handler.
func (s *templateStory) create(params map[string]any, event byte) (*gonostr.Event, string) {
	s.t.Helper()
	params["repo_addr"] = s.repository
	intent, err := nip34.BuildContextVMCommand("task/create", "server", params, s.at)
	if err != nil {
		s.t.Fatal(err)
	}
	intent.ID, intent.PubKey = testID(event), testPubKey(1)
	response, err := s.handler.HandleIntent(context.Background(), intent, s.at.Add(time.Second))
	if err != nil {
		s.t.Fatalf("transport error: %v", err)
	}
	return response, aliasResponseError(s.t, response)
}

// TestTemplateStoryEndToEnd is the workstream's acceptance criterion.
func TestTemplateStoryEndToEnd(t *testing.T) {
	ctx := context.Background()
	s := newTemplateStory(t)

	// 1. The owner publishes what states exist, then a template that names one.
	s.workflowEvent = s.publishWorkflow([]protocol.WorkflowStateDefinition{
		{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
		{ID: "started", Name: "Started", Category: protocol.StatusStarted},
	}, s.at)
	issueEvent, issueCoordinate := s.publishTemplate(s.issueTemplate(s.issueTemplateID, nil), s.at.Add(time.Minute))
	s.issueTemplateEvent = issueEvent.ID.Hex()
	reference, err := protocol.BuildTemplateTaskReferenceV1(issueCoordinate, s.issueTemplateEvent)
	if err != nil {
		t.Fatal(err)
	}
	s.issueTemplateReference = reference

	// 2. A template-backed create travels the ordinary path and records exact
	//    provenance. Nothing below the resolution step can tell it apart from a
	//    hand-written create.
	if _, refusal := s.create(map[string]any{
		"task_id": "task-from-template", "template_ref": issueCoordinate, "template_event_id": s.issueTemplateEvent,
	}, 1); refusal != "" {
		t.Fatalf("template-backed create was refused: %s", refusal)
	}
	created := s.ledger.tasks["task-from-template"]
	if created == nil || created.Title != "Weekly report" || created.Description != "Summarize the week." {
		t.Fatalf("the template's defaults were not applied: %#v", created)
	}
	if provenance := templateProvenanceFromDelta(s.ledger.lastProtocolDelta); provenance != reference {
		t.Fatalf("provenance = %q, want the exact template reference %q", provenance, reference)
	}
	if state := deltaWorkflowState(s.ledger.lastProtocolDelta); state != "backlog" {
		t.Fatalf("the create did not carry the template's configured destination state: %q", state)
	}

	// 3. A caller's stated value replaces the template's default; an unstated
	//    one keeps it.
	if _, refusal := s.create(map[string]any{
		"task_id": "task-overridden", "template_ref": issueCoordinate, "template_event_id": s.issueTemplateEvent,
		"title": "Ad-hoc report",
	}, 2); refusal != "" {
		t.Fatalf("override create was refused: %s", refusal)
	}
	if overridden := s.ledger.tasks["task-overridden"]; overridden == nil ||
		overridden.Title != "Ad-hoc report" || overridden.Description != "Summarize the week." {
		t.Fatalf("override precedence is wrong: %#v", overridden)
	}

	// 4. Workflow vocabulary is honored AT INSTANTIATION. This template was
	//    perfectly valid when it was published; the state it names has since
	//    been retired, and the create is refused now. Nothing about the signed
	//    template changed -- only the evidence in force did.
	retiredEvent, retiredCoordinate := s.publishTemplate(
		s.issueTemplate("retired-report", func(issue *protocol.TemplateIssueV1) { issue.WorkflowStateID = "started" }),
		s.at.Add(2*time.Minute))
	if _, refusal := s.create(map[string]any{
		"task_id": "task-while-valid", "template_ref": retiredCoordinate, "template_event_id": retiredEvent.ID.Hex(),
	}, 3); refusal != "" {
		t.Fatalf("the template was valid when published: %s", refusal)
	}
	s.publishWorkflow([]protocol.WorkflowStateDefinition{
		{ID: "backlog", Name: "Backlog", Category: protocol.StatusBacklog},
		{ID: "started", Name: "Started", Category: protocol.StatusStarted, Disabled: true},
	}, s.at.Add(3*time.Minute))
	_, refusal := s.create(map[string]any{
		"task_id": "task-after-retirement", "template_ref": retiredCoordinate, "template_event_id": retiredEvent.ID.Hex(),
	}, 4)
	if !strings.Contains(refusal, tasktemplate.ReasonStateDisabled) {
		t.Fatalf("a retired state must refuse at instantiation, got %q", refusal)
	}
	if _, exists := s.ledger.tasks["task-after-retirement"]; exists {
		t.Fatal("a refused instantiation created a task")
	}

	// 5. An intake request is validated against the exact form definition it
	//    pinned. This is intake's deferred boundary, closed.
	formEvent, formCoordinate := s.publishTemplate(protocol.TemplateV1{
		Schema: protocol.SchemaTemplateV1, Repository: s.repository,
		TemplateID: "bug-report", Variant: protocol.TemplateVariantIntakeForm,
		Policy: s.policy, PolicyEventID: s.policyEvent, Name: "Bug report",
		IntakeForm: &protocol.TemplateIntakeFormV1{Fields: []protocol.TemplateFormFieldV1{
			{Key: "severity", Name: "Severity", Type: protocol.TemplateFormFieldString,
				Required: true, Enum: []string{"high", "low"}},
		}},
	}, s.at.Add(4*time.Minute))
	conforming := s.submitIntake(formCoordinate, formEvent.ID.Hex(), "high", s.at.Add(5*time.Minute))
	violating := s.submitIntake(formCoordinate, formEvent.ID.Hex(), "catastrophic", s.at.Add(6*time.Minute))
	s.requireConformance(conforming, tasktemplate.FormComplete)
	s.requireConformance(violating, tasktemplate.FormInvalid)

	// 6. A recurring template comes due. The plan is a pure function of the
	//    signed facts and one explicit instant.
	recurringEvent, recurringCoordinate := s.publishTemplate(
		s.issueTemplate("daily-report", func(issue *protocol.TemplateIssueV1) {
			issue.TitlePattern = "Daily report ${occurrence.date}"
			count := int32(10)
			issue.Recurrence = &protocol.RecurrenceScheduleV1{
				Enabled: true, Frequency: protocol.RecurrenceDaily, Interval: 1,
				StartDate: "2023-11-15", LocalTime: "09:00", TimeZone: "UTC",
				Count: &count, Missed: protocol.RecurrenceMissedCatchUp,
			}
		}), s.at.Add(7*time.Minute))
	evaluateAt := time.Date(2023, 11, 17, 12, 0, 0, 0, time.UTC).Unix()
	plan := s.planRecurrence(recurringCoordinate, recurringEvent.ID.Hex(), evaluateAt, nil)
	if len(plan.Occurrences) != 3 {
		t.Fatalf("plan = %d occurrences, want the three that are due", len(plan.Occurrences))
	}

	// The same instant plans the same set, every time.
	again := s.planRecurrence(recurringCoordinate, recurringEvent.ID.Hex(), evaluateAt, nil)
	if !reflect.DeepEqual(plan, again) {
		t.Fatal("two evaluations of the same instant disagreed")
	}

	// Each occurrence creates exactly one task, through the ordinary path.
	for index, occurrence := range plan.Occurrences {
		_, refusal := s.createOccurrence(recurringCoordinate, recurringEvent.ID.Hex(), occurrence, byte(10+index))
		if refusal != "" {
			t.Fatalf("occurrence %d was refused: %s", index, refusal)
		}
		task := s.ledger.tasks[occurrence.TaskID]
		if task == nil || task.Title != occurrence.Title {
			t.Fatalf("occurrence %d did not create its task: %#v", index, task)
		}
		if rule := deltaScalarString(s.ledger.lastProtocolDelta, protocol.TaskFieldRecurrenceRule); rule != occurrence.RecurrenceRule {
			t.Fatalf("occurrence %d did not record its rule: %q", index, rule)
		}
		if _, err := protocol.ParseRecurrenceRuleV1(deltaScalarString(s.ledger.lastProtocolDelta, protocol.TaskFieldRecurrenceRule)); err != nil {
			t.Fatalf("the recorded rule does not parse back: %v", err)
		}
	}

	// Replaying an occurrence creates nothing: the identity is derived, so the
	// second attempt collides with the task the first one made.
	_, replay := s.createOccurrence(recurringCoordinate, recurringEvent.ID.Hex(), plan.Occurrences[0], 20)
	if !strings.Contains(replay, "already_exists") && !strings.Contains(replay, "conflict") {
		t.Fatalf("replaying an occurrence must not create a second task: %q", replay)
	}
	if len(s.ledger.tasks) != 3+3 {
		t.Fatalf("task count = %d, want the three template creates plus three occurrences", len(s.ledger.tasks))
	}

	// A second run at the same instant, told what already exists, plans nothing.
	prior := make([]tasktemplate.PriorInstance, 0, len(plan.Occurrences))
	for _, occurrence := range plan.Occurrences {
		prior = append(prior, tasktemplate.PriorInstance{
			TemplateCoordinate: occurrence.TemplateCoordinate, OccurrenceUTC: occurrence.OccurrenceUTC,
			OccurrenceKey: occurrence.OccurrenceKey, TaskID: occurrence.TaskID,
		})
	}
	if suppressed := s.planRecurrence(recurringCoordinate, recurringEvent.ID.Hex(), evaluateAt, prior); len(suppressed.Occurrences) != 0 {
		t.Fatalf("suppression was not honored: %d occurrences replanned", len(suppressed.Occurrences))
	}

	// 7. Everything rebuilds to the same answers: the same conformance
	//    outcomes, and -- because occurrence identity is derived from signed
	//    template state rather than from a cursor -- the same occurrence keys
	//    and the same task IDs, still suppressed by the same prior instances.
	before := s.conformanceFingerprint()
	result, err := s.index.RebuildRepository(ctx, s.repository, indexer.RebuildOptions{Mode: indexstore.RebuildFullHistory})
	if err != nil || !result.Activated {
		t.Fatalf("rebuild: result=%#v err=%v", result, err)
	}
	if after := s.conformanceFingerprint(); after != before {
		t.Fatalf("intake conformance changed across a rebuild:\n before=%s\n  after=%s", before, after)
	}
	rebuilt := s.planRecurrence(recurringCoordinate, recurringEvent.ID.Hex(), evaluateAt, nil)
	if !reflect.DeepEqual(rebuilt, plan) {
		t.Fatal("the recurrence plan changed across a rebuild")
	}
	if suppressed := s.planRecurrence(recurringCoordinate, recurringEvent.ID.Hex(), evaluateAt, prior); len(suppressed.Occurrences) != 0 {
		t.Fatal("a rebuilt index re-created occurrences that already exist")
	}
}

// createOccurrence submits one occurrence through the ordinary create path.
// Only the instant and the index travel; the coordinator derives the rest.
func (s *templateStory) createOccurrence(coordinate, eventID string, occurrence tasktemplate.Occurrence, event byte) (*gonostr.Event, string) {
	s.t.Helper()
	return s.create(map[string]any{
		"task_id": occurrence.TaskID, "template_ref": coordinate, "template_event_id": eventID,
		"occurrence_utc":   strconv.FormatInt(occurrence.OccurrenceUTC, 10),
		"occurrence_index": strconv.FormatInt(int64(occurrence.Index), 10),
	}, event)
}

// planRecurrence reads the current recurring templates out of the index and
// evaluates them at one explicit instant.
func (s *templateStory) planRecurrence(coordinate, eventID string, at int64, prior []tasktemplate.PriorInstance) tasktemplate.RecurrencePlan {
	s.t.Helper()
	ctx := context.Background()
	resolver := &TemplateQueryResolver{State: IndexstoreTemplateStateRepository{Store: s.store}}
	listing, err := resolver.List(ctx, indexstore.TemplateQuery{Repository: s.repository, Recurring: true})
	if err != nil {
		s.t.Fatal(err)
	}
	candidates := make([]tasktemplate.RecurrenceTemplate, 0, len(listing.Templates))
	for _, view := range listing.Templates {
		if view.Coordinate != coordinate || view.EventID != eventID {
			continue
		}
		candidates = append(candidates, tasktemplate.RecurrenceTemplate{
			Coordinate: view.Coordinate, EventID: view.EventID,
			CreatedAt: view.CreatedAt, Template: view.Template,
		})
	}
	plan, err := tasktemplate.EvaluateRecurrence(tasktemplate.RecurrenceRequest{
		Repository: s.repository, Templates: candidates, Prior: prior, At: at,
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return plan
}

func (s *templateStory) submitIntake(templateRef, templateEventID, severity string, at time.Time) string {
	s.t.Helper()
	payload, err := protocol.CanonicalIntakeRequestV1(protocol.IntakeRequestV1{
		Schema: protocol.SchemaIntakeRequestV1, Repository: s.repository,
		Policy: s.policy, PolicyEventID: s.policyEvent,
		Source:    protocol.IntakeSourceSelfService,
		Requester: protocol.IntakeRequesterV1{Type: protocol.IntakeRequesterPrincipal, PubKey: s.outsider},
		Title:     "Login fails after upgrade",
		Form: protocol.IntakeFormV1{
			TemplateRef: templateRef, TemplateEventID: templateEventID,
			Fields: []protocol.IntakeFormFieldV1{{Key: "severity", Value: severity}},
		},
	})
	if err != nil {
		s.t.Fatal(err)
	}
	event, err := nip34.BuildIntakeRequestEntityEvent(payload, s.outsider, at)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := event.Sign(s.outsiderKey); err != nil {
		s.t.Fatal(err)
	}
	s.ingest(event)
	coordinate, err := protocol.IntakeRequestCoordinate(s.outsider, s.repository, payload.IntakeID)
	if err != nil {
		s.t.Fatal(err)
	}
	return coordinate
}

func (s *templateStory) requireConformance(coordinate string, want tasktemplate.FormOutcome) {
	s.t.Helper()
	record := s.triageRecord(coordinate)
	if record.FormConformance == nil || record.FormConformance.Outcome != want {
		s.t.Fatalf("conformance for %s = %#v, want %s", coordinate, record.FormConformance, want)
	}
}

func (s *templateStory) triageRecord(coordinate string) indexstore.IntakeTriageRecord {
	s.t.Helper()
	ctx := context.Background()
	key, err := indexstore.IntakeRequestKeyForCoordinate(coordinate)
	if err != nil {
		s.t.Fatal(err)
	}
	var record indexstore.IntakeTriageRecord
	if err := s.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, s.repository)
		if e != nil || !ok {
			s.t.Fatalf("no active generation: ok=%t err=%v", ok, e)
		}
		record, _, e = tx.IntakeTriage(ctx, key, generation)
		return e
	}); err != nil {
		s.t.Fatal(err)
	}
	return record
}

// conformanceFingerprint is the derived evidence a rebuild must reproduce.
func (s *templateStory) conformanceFingerprint() string {
	s.t.Helper()
	ctx := context.Background()
	var records []indexstore.IntakeTriageRecord
	if err := s.store.View(ctx, func(tx indexstore.ReadTx) error {
		generation, ok, e := tx.ActiveGeneration(ctx, s.repository)
		if e != nil || !ok {
			s.t.Fatalf("no active generation: ok=%t err=%v", ok, e)
		}
		records, e = tx.ListIntakeTriage(ctx, generation, indexstore.IntakeRequestQuery{
			Repository: s.repository, Disposition: indexstore.IntakeDispositionFilterAll,
		})
		return e
	}); err != nil {
		s.t.Fatal(err)
	}
	rows := make([]string, 0, len(records))
	for _, record := range records {
		outcome := "none"
		if record.FormConformance != nil {
			outcome = string(record.FormConformance.Outcome) + ":" + record.FormConformance.Reason +
				":" + record.FormConformance.TemplateEventID + ":" + record.FormConformance.AnswersDigest
		}
		rows = append(rows, record.Coordinate+"="+outcome)
	}
	sort.Strings(rows)
	body, err := json.Marshal(rows)
	if err != nil {
		s.t.Fatal(err)
	}
	return string(body)
}

func templateProvenanceFromDelta(delta *TaskProtocolDelta) string {
	return deltaScalarString(delta, protocol.TaskFieldTemplateID)
}

func deltaScalarString(delta *TaskProtocolDelta, field protocol.TaskMutationField) string {
	if delta == nil {
		return ""
	}
	for _, scalar := range delta.Scalars {
		if scalar.Field != field || scalar.Action != protocol.TaskScalarSet {
			continue
		}
		var value string
		if err := json.Unmarshal(scalar.Value, &value); err != nil {
			return ""
		}
		return value
	}
	return ""
}

func deltaWorkflowState(delta *TaskProtocolDelta) string {
	if delta == nil || delta.Lifecycle == nil {
		return ""
	}
	return delta.Lifecycle.WorkflowStateID
}
