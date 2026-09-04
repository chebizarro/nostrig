import { ALWAYS, OMIT_EMPTY, OMIT_NIL, goStruct } from './go'
import type { JsonObject, JsonValue } from '../wire/types'
import type {
  FormAnswer,
  FormValidation,
  InstantiationEvidence,
  InstantiationFacts,
  IntakeFormFieldV1,
  IntakeFormV1,
  IntakeRequestV1,
  IntakeRequesterV1,
  IssueInstantiation,
  IssueInstantiationInput,
  IssueOverrides,
  Occurrence,
  OccurrenceContext,
  PriorInstance,
  ProjectInstantiation,
  ProjectInstantiationInput,
  ProjectOverrides,
  ProjectRollupPolicy,
  RecurrenceEvidence,
  RecurrencePlan,
  RecurrenceRequest,
  RecurrenceScheduleV1,
  RecurrenceTemplate,
  ScopeFacts,
  SkippedTemplate,
  TemplateFormFieldV1,
  TemplateIntakeFormV1,
  TemplateIssueV1,
  TemplateProjectV1,
  TemplateRevision,
  TemplateRevisionResult,
  TemplateV1,
  WorkflowConfigurationV1,
  WorkflowFacts,
  WorkflowLabelDefinition,
  WorkflowLabelGroup,
  WorkflowPriorityDefinition,
  WorkflowStateDefinition,
  WorkflowTransition,
} from './types'

/**
 * The Go encoding of every structure this evaluator digests or answers with.
 *
 * These functions are the reason the port can be *proven* rather than reviewed.
 * `input_digest`, `result_digest`, `answers_digest`, and `template_digest` are
 * SHA-256 over `encoding/json`'s bytes for these exact structs, so each encoder
 * below is a transcription of a Go struct declaration: same field order, same
 * `omitempty`, same nil-slice-is-null. A field moved one line up here is a
 * different identity for the same template.
 */

function list<T>(values: readonly T[] | undefined, encode: (value: T) => JsonValue): JsonValue[] | undefined {
  return values === undefined ? undefined : values.map(encode)
}

export function encodeRecurrenceSchedule(schedule: RecurrenceScheduleV1): JsonObject {
  return goStruct([
    ['enabled', schedule.enabled, ALWAYS],
    ['frequency', schedule.frequency, ALWAYS],
    ['interval', schedule.interval, ALWAYS],
    ['start_date', schedule.start_date, ALWAYS],
    ['local_time', schedule.local_time, ALWAYS],
    ['time_zone', schedule.time_zone, ALWAYS],
    ['weekdays', schedule.weekdays, OMIT_EMPTY],
    ['end_date', schedule.end_date, OMIT_EMPTY],
    ['count', schedule.count, OMIT_NIL],
    ['missed', schedule.missed, ALWAYS],
  ])
}

export function encodeTemplateFormField(field: TemplateFormFieldV1): JsonObject {
  return goStruct([
    ['key', field.key, ALWAYS],
    ['name', field.name, ALWAYS],
    ['type', field.type, ALWAYS],
    ['required', field.required ?? false, OMIT_EMPTY],
    ['default', field.default, OMIT_EMPTY],
    ['enum', field.enum, OMIT_EMPTY],
    ['min_bytes', field.min_bytes, OMIT_NIL],
    ['max_bytes', field.max_bytes, OMIT_NIL],
    ['min', field.min, OMIT_EMPTY],
    ['max', field.max, OMIT_EMPTY],
  ])
}

export function encodeTemplateIntakeForm(form: TemplateIntakeFormV1): JsonObject {
  return goStruct([['fields', list(form.fields, encodeTemplateFormField), ALWAYS]])
}

export function encodeTemplateIssue(issue: TemplateIssueV1): JsonObject {
  return goStruct([
    ['title_pattern', issue.title_pattern, ALWAYS],
    ['description', issue.description, OMIT_EMPTY],
    ['issue_type', issue.issue_type, OMIT_EMPTY],
    ['acceptance_criteria', issue.acceptance_criteria, OMIT_EMPTY],
    ['workflow_state_id', issue.workflow_state_id, OMIT_EMPTY],
    ['priority', issue.priority, OMIT_NIL],
    ['label_ids', issue.label_ids, OMIT_EMPTY],
    ['project_ids', issue.project_ids, OMIT_EMPTY],
    ['cycle_id', issue.cycle_id, OMIT_EMPTY],
    ['recurrence', issue.recurrence === undefined ? undefined : encodeRecurrenceSchedule(issue.recurrence), OMIT_NIL],
  ])
}

export function encodeProjectRollupPolicy(policy: ProjectRollupPolicy): JsonObject {
  return goStruct([
    ['include_tasks', policy.include_tasks, ALWAYS],
    ['subprojects', policy.subprojects, ALWAYS],
    ['include_archived_subprojects', policy.include_archived_subprojects ?? false, OMIT_EMPTY],
  ])
}

export function encodeTemplateProject(project: TemplateProjectV1): JsonObject {
  return goStruct([
    ['variant', project.variant, ALWAYS],
    ['name', project.name, OMIT_EMPTY],
    ['description', project.description, OMIT_EMPTY],
    ['lead', project.lead, OMIT_EMPTY],
    ['status', project.status, OMIT_EMPTY],
    ['health', project.health, OMIT_EMPTY],
    ['priority', project.priority, OMIT_NIL],
    ['parent', project.parent, OMIT_EMPTY],
    ['depends_on', project.depends_on, OMIT_EMPTY],
    [
      'rollup_policy',
      project.rollup_policy === undefined ? undefined : encodeProjectRollupPolicy(project.rollup_policy),
      OMIT_NIL,
    ],
    ['roadmap_rank', project.roadmap_rank, OMIT_NIL],
  ])
}

export function encodeTemplate(template: TemplateV1): JsonObject {
  return goStruct([
    ['schema', template.schema, ALWAYS],
    ['repository', template.repository, ALWAYS],
    ['team', template.team, OMIT_EMPTY],
    ['template_id', template.template_id, ALWAYS],
    ['variant', template.variant, ALWAYS],
    ['policy', template.policy, ALWAYS],
    ['policy_event_id', template.policy_event_id, ALWAYS],
    ['previous_event_id', template.previous_event_id, OMIT_EMPTY],
    ['name', template.name, ALWAYS],
    ['description', template.description, OMIT_EMPTY],
    ['issue', template.issue === undefined ? undefined : encodeTemplateIssue(template.issue), OMIT_NIL],
    ['project', template.project === undefined ? undefined : encodeTemplateProject(template.project), OMIT_NIL],
    [
      'intake_form',
      template.intake_form === undefined ? undefined : encodeTemplateIntakeForm(template.intake_form),
      OMIT_NIL,
    ],
  ])
}

function encodeWorkflowState(state: WorkflowStateDefinition): JsonObject {
  return goStruct([
    ['id', state.id, ALWAYS],
    ['name', state.name, ALWAYS],
    ['category', state.category, ALWAYS],
    ['disabled', state.disabled ?? false, OMIT_EMPTY],
  ])
}

function encodeWorkflowPriority(priority: WorkflowPriorityDefinition): JsonObject {
  return goStruct([
    ['value', priority.value, ALWAYS],
    ['name', priority.name, ALWAYS],
    ['alias', priority.alias, OMIT_EMPTY],
  ])
}

function encodeWorkflowLabel(label: WorkflowLabelDefinition): JsonObject {
  return goStruct([
    ['id', label.id, ALWAYS],
    ['name', label.name, ALWAYS],
    ['compatibility_label', label.compatibility_label, ALWAYS],
    ['disabled', label.disabled ?? false, OMIT_EMPTY],
  ])
}

function encodeWorkflowLabelGroup(group: WorkflowLabelGroup): JsonObject {
  return goStruct([
    ['id', group.id, ALWAYS],
    ['name', group.name, ALWAYS],
    ['label_ids', group.label_ids, ALWAYS],
    ['required_one', group.required_one ?? false, OMIT_EMPTY],
  ])
}

function encodeWorkflowTransition(transition: WorkflowTransition): JsonObject {
  return goStruct([
    ['from_state_id', transition.from_state_id, ALWAYS],
    ['to_state_id', transition.to_state_id, ALWAYS],
    ['actors', transition.actors, ALWAYS],
  ])
}

export function encodeWorkflowConfiguration(configuration: WorkflowConfigurationV1): JsonObject {
  return goStruct([
    ['schema', configuration.schema, ALWAYS],
    ['repository', configuration.repository, ALWAYS],
    ['team', configuration.team, OMIT_EMPTY],
    ['policy', configuration.policy, ALWAYS],
    ['policy_event_id', configuration.policy_event_id, ALWAYS],
    ['previous_event_id', configuration.previous_event_id, OMIT_EMPTY],
    ['initial_state_id', configuration.initial_state_id, ALWAYS],
    ['states', list(configuration.states, encodeWorkflowState), ALWAYS],
    ['priorities', list(configuration.priorities, encodeWorkflowPriority), ALWAYS],
    ['labels', list(configuration.labels, encodeWorkflowLabel), OMIT_EMPTY],
    ['label_groups', list(configuration.label_groups, encodeWorkflowLabelGroup), OMIT_EMPTY],
    ['transitions', list(configuration.transitions, encodeWorkflowTransition), OMIT_EMPTY],
  ])
}

function encodeIntakeFormField(field: IntakeFormFieldV1): JsonObject {
  return goStruct([
    ['key', field.key, ALWAYS],
    ['value', field.value, ALWAYS],
  ])
}

function encodeIntakeForm(form: IntakeFormV1): JsonObject {
  return goStruct([
    ['template_ref', form.template_ref, OMIT_EMPTY],
    ['template_event_id', form.template_event_id, OMIT_EMPTY],
    ['fields', list(form.fields, encodeIntakeFormField), OMIT_EMPTY],
  ])
}

function encodeIntakeRequester(requester: IntakeRequesterV1): JsonObject {
  return goStruct([
    ['type', requester.type, ALWAYS],
    ['pubkey', requester.pubkey, OMIT_EMPTY],
    ['ref', requester.ref, OMIT_EMPTY],
  ])
}

export function encodeIntakeRequest(request: IntakeRequestV1): JsonObject {
  return goStruct([
    ['schema', request.schema, ALWAYS],
    ['repository', request.repository, ALWAYS],
    ['policy', request.policy, ALWAYS],
    ['policy_event_id', request.policy_event_id, ALWAYS],
    ['intake_id', request.intake_id, ALWAYS],
    ['source', request.source, ALWAYS],
    ['requester', encodeIntakeRequester(request.requester), ALWAYS],
    ['title', request.title, ALWAYS],
    ['body', request.body, OMIT_EMPTY],
    ['form', encodeIntakeForm(request.form), ALWAYS],
    ['sla_policy', request.sla_policy, OMIT_EMPTY],
    ['configuration_event_id', request.configuration_event_id, OMIT_EMPTY],
    ['supersedes_intake', request.supersedes_intake, OMIT_EMPTY],
  ])
}

export function encodeTemplateRevision(revision: TemplateRevision): JsonObject {
  return goStruct([
    ['coordinate', revision.coordinate, ALWAYS],
    ['event_id', revision.event_id, ALWAYS],
    ['created_at', revision.created_at, ALWAYS],
    ['template', encodeTemplate(revision.template), ALWAYS],
  ])
}

export function encodeTemplateRevisionResult(result: TemplateRevisionResult): JsonObject {
  return goStruct([
    ['status', result.status, ALWAYS],
    ['reason', result.reason, OMIT_EMPTY],
    ['revision', result.revision === undefined ? undefined : encodeTemplateRevision(result.revision), OMIT_NIL],
  ])
}

export function encodeIssueOverrides(overrides: IssueOverrides): JsonObject {
  return goStruct([
    ['title', overrides.title, OMIT_NIL],
    ['description', overrides.description, OMIT_NIL],
    ['issue_type', overrides.issue_type, OMIT_NIL],
    ['acceptance_criteria', overrides.acceptance_criteria, OMIT_NIL],
    ['workflow_state_id', overrides.workflow_state_id, OMIT_NIL],
    ['priority', overrides.priority, OMIT_NIL],
    ['label_ids', overrides.label_ids, OMIT_NIL],
    ['project_ids', overrides.project_ids, OMIT_NIL],
    ['cycle_id', overrides.cycle_id, OMIT_NIL],
  ])
}

export function encodeProjectOverrides(overrides: ProjectOverrides): JsonObject {
  return goStruct([
    ['name', overrides.name, OMIT_NIL],
    ['description', overrides.description, OMIT_NIL],
    ['lead', overrides.lead, OMIT_NIL],
    ['status', overrides.status, OMIT_NIL],
    ['health', overrides.health, OMIT_NIL],
    ['priority', overrides.priority, OMIT_NIL],
    ['parent', overrides.parent, OMIT_NIL],
    ['depends_on', overrides.depends_on, OMIT_NIL],
    [
      'rollup_policy',
      overrides.rollup_policy === undefined ? undefined : encodeProjectRollupPolicy(overrides.rollup_policy),
      OMIT_NIL,
    ],
    ['roadmap_rank', overrides.roadmap_rank, OMIT_NIL],
  ])
}

function encodeWorkflowFacts(facts: WorkflowFacts): JsonObject {
  return goStruct([
    ['required', facts.required, ALWAYS],
    ['complete', facts.complete, ALWAYS],
    ['reason', facts.reason, OMIT_EMPTY],
    ['coordinate', facts.coordinate, OMIT_EMPTY],
    ['event_id', facts.event_id, OMIT_EMPTY],
    [
      'configuration',
      facts.configuration === undefined ? undefined : encodeWorkflowConfiguration(facts.configuration),
      OMIT_NIL,
    ],
  ])
}

function encodeScopeFacts(facts: ScopeFacts): JsonObject {
  return goStruct([
    ['complete', facts.complete, ALWAYS],
    ['reason', facts.reason, OMIT_EMPTY],
    ['coordinates', facts.coordinates, OMIT_EMPTY],
  ])
}

export function encodeInstantiationFacts(facts: InstantiationFacts): JsonObject {
  return goStruct([
    ['repository', facts.repository, ALWAYS],
    ['workflow', encodeWorkflowFacts(facts.workflow), ALWAYS],
    ['projects', encodeScopeFacts(facts.projects), ALWAYS],
    ['cycles', encodeScopeFacts(facts.cycles), ALWAYS],
  ])
}

export function encodeOccurrenceContext(occurrence: OccurrenceContext): JsonObject {
  return goStruct([
    ['utc', occurrence.utc, ALWAYS],
    ['local', occurrence.local, ALWAYS],
    ['index', occurrence.index, ALWAYS],
    ['key', occurrence.key, ALWAYS],
  ])
}

export function encodeIssueInstantiationInput(input: IssueInstantiationInput): JsonObject {
  return goStruct([
    ['revision', encodeTemplateRevisionResult(input.revision), ALWAYS],
    ['overrides', encodeIssueOverrides(input.overrides), ALWAYS],
    ['facts', encodeInstantiationFacts(input.facts), ALWAYS],
    [
      'occurrence',
      input.occurrence === undefined ? undefined : encodeOccurrenceContext(input.occurrence),
      OMIT_NIL,
    ],
  ])
}

export function encodeProjectInstantiationInput(input: ProjectInstantiationInput): JsonObject {
  return goStruct([
    ['revision', encodeTemplateRevisionResult(input.revision), ALWAYS],
    ['overrides', encodeProjectOverrides(input.overrides), ALWAYS],
    ['facts', encodeInstantiationFacts(input.facts), ALWAYS],
  ])
}

export function encodeInstantiationEvidence(evidence: InstantiationEvidence): JsonObject {
  return goStruct([
    ['schema', evidence.schema, ALWAYS],
    ['repository', evidence.repository, ALWAYS],
    ['template_coordinate', evidence.template_coordinate, ALWAYS],
    ['template_event_id', evidence.template_event_id, ALWAYS],
    ['template_digest', evidence.template_digest, ALWAYS],
    ['variant', evidence.variant, ALWAYS],
    ['workflow_event_id', evidence.workflow_event_id, OMIT_EMPTY],
    ['input_digest', evidence.input_digest, ALWAYS],
    ['result_digest', evidence.result_digest, ALWAYS],
  ])
}

/**
 * The zero evidence a result carries while its own digest is computed.
 *
 * Go hashes the result struct *before* its evidence is filled in -- a value
 * cannot contain a digest of itself -- so the encoded form the digest is taken
 * over carries an empty evidence block rather than no evidence block. Leaving it
 * out here would produce a plausible digest that no Go reader agrees with.
 */
export const ZERO_INSTANTIATION_EVIDENCE: InstantiationEvidence = {
  schema: '',
  repository: '',
  template_coordinate: '',
  template_event_id: '',
  template_digest: '',
  variant: '',
  input_digest: '',
  result_digest: '',
}

export function encodeIssueInstantiation(result: IssueInstantiation): JsonObject {
  return goStruct([
    ['title', result.title, ALWAYS],
    ['description', result.description, OMIT_EMPTY],
    ['issue_type', result.issue_type, OMIT_EMPTY],
    ['acceptance_criteria', result.acceptance_criteria, OMIT_EMPTY],
    ['workflow_state_id', result.workflow_state_id, OMIT_EMPTY],
    ['priority', result.priority, OMIT_NIL],
    ['label_ids', result.label_ids, OMIT_EMPTY],
    ['project_ids', result.project_ids, OMIT_EMPTY],
    ['cycle_id', result.cycle_id, OMIT_EMPTY],
    ['template_reference', result.template_reference, ALWAYS],
    ['task_id', result.task_id, OMIT_EMPTY],
    ['recurrence_rule', result.recurrence_rule, OMIT_EMPTY],
    ['next_occurrence', result.next_occurrence, OMIT_NIL],
    ['evidence', encodeInstantiationEvidence(result.evidence), ALWAYS],
  ])
}

export function encodeProjectInstantiation(result: ProjectInstantiation): JsonObject {
  return goStruct([
    ['variant', result.variant, ALWAYS],
    ['name', result.name, OMIT_EMPTY],
    ['description', result.description, OMIT_EMPTY],
    ['lead', result.lead, OMIT_EMPTY],
    ['status', result.status, OMIT_EMPTY],
    ['health', result.health, OMIT_EMPTY],
    ['priority', result.priority, OMIT_NIL],
    ['parent', result.parent, OMIT_EMPTY],
    ['depends_on', result.depends_on, OMIT_EMPTY],
    [
      'rollup_policy',
      result.rollup_policy === undefined ? undefined : encodeProjectRollupPolicy(result.rollup_policy),
      OMIT_NIL,
    ],
    ['roadmap_rank', result.roadmap_rank, OMIT_NIL],
    ['evidence', encodeInstantiationEvidence(result.evidence), ALWAYS],
  ])
}

export function encodeFormAnswer(answer: FormAnswer): JsonObject {
  return goStruct([
    ['key', answer.key, ALWAYS],
    ['value', answer.value, ALWAYS],
    ['defaulted', answer.defaulted ?? false, OMIT_EMPTY],
  ])
}

export function encodeFormAnswers(answers: readonly FormAnswer[]): JsonValue[] {
  return answers.map(encodeFormAnswer)
}

export function encodeFormValidation(validation: FormValidation): JsonObject {
  return goStruct([
    ['outcome', validation.outcome, ALWAYS],
    ['reason', validation.reason, OMIT_EMPTY],
    ['detail', validation.detail, OMIT_EMPTY],
    ['field_key', validation.field_key, OMIT_EMPTY],
    ['template_coordinate', validation.template_coordinate, OMIT_EMPTY],
    ['template_event_id', validation.template_event_id, OMIT_EMPTY],
    ['template_digest', validation.template_digest, OMIT_EMPTY],
    ['effective_answers', list(validation.effective_answers, encodeFormAnswer), OMIT_EMPTY],
    ['answers_digest', validation.answers_digest, OMIT_EMPTY],
  ])
}

export function encodeRecurrenceTemplate(template: RecurrenceTemplate): JsonObject {
  return goStruct([
    ['coordinate', template.coordinate, ALWAYS],
    ['event_id', template.event_id, ALWAYS],
    ['created_at', template.created_at, ALWAYS],
    ['template', encodeTemplate(template.template), ALWAYS],
  ])
}

export function encodePriorInstance(prior: PriorInstance): JsonObject {
  return goStruct([
    ['template_coordinate', prior.template_coordinate, ALWAYS],
    ['occurrence_utc', prior.occurrence_utc, ALWAYS],
    ['occurrence_key', prior.occurrence_key, OMIT_EMPTY],
    ['task_id', prior.task_id, OMIT_EMPTY],
  ])
}

export function encodeRecurrenceRequest(request: RecurrenceRequest): JsonObject {
  return goStruct([
    ['repository', request.repository, ALWAYS],
    ['templates', list(request.templates, encodeRecurrenceTemplate), ALWAYS],
    ['prior', list(request.prior, encodePriorInstance), OMIT_EMPTY],
    ['at', request.at, ALWAYS],
    ['limit', request.limit ?? 0, OMIT_EMPTY],
  ])
}

export function encodeOccurrence(occurrence: Occurrence): JsonObject {
  return goStruct([
    ['template_coordinate', occurrence.template_coordinate, ALWAYS],
    ['template_event_id', occurrence.template_event_id, ALWAYS],
    ['occurrence_utc', occurrence.occurrence_utc, ALWAYS],
    ['occurrence_local', occurrence.occurrence_local, ALWAYS],
    ['index', occurrence.index, ALWAYS],
    ['occurrence_key', occurrence.occurrence_key, ALWAYS],
    ['task_id', occurrence.task_id, ALWAYS],
    ['title', occurrence.title, ALWAYS],
    ['recurrence_rule', occurrence.recurrence_rule, ALWAYS],
    ['next_occurrence', occurrence.next_occurrence, OMIT_NIL],
  ])
}

export function encodeSkippedTemplate(skipped: SkippedTemplate): JsonObject {
  return goStruct([
    ['coordinate', skipped.coordinate, ALWAYS],
    ['event_id', skipped.event_id, ALWAYS],
    ['reason', skipped.reason, ALWAYS],
  ])
}

export function encodeRecurrenceEvidence(evidence: RecurrenceEvidence): JsonObject {
  return goStruct([
    ['schema', evidence.schema, ALWAYS],
    ['repository', evidence.repository, ALWAYS],
    ['evaluator_revision', evidence.evaluator_revision, ALWAYS],
    ['evaluated_at', evidence.evaluated_at, ALWAYS],
    ['template_count', evidence.template_count, ALWAYS],
    ['occurrence_count', evidence.occurrence_count, ALWAYS],
    ['truncated', evidence.truncated ?? false, OMIT_EMPTY],
    ['input_digest', evidence.input_digest, ALWAYS],
    ['result_digest', evidence.result_digest, ALWAYS],
  ])
}

export function encodeRecurrencePlan(plan: RecurrencePlan): JsonObject {
  return goStruct([
    ['occurrences', list(plan.occurrences, encodeOccurrence), OMIT_EMPTY],
    ['skipped', list(plan.skipped, encodeSkippedTemplate), OMIT_EMPTY],
    ['evidence', encodeRecurrenceEvidence(plan.evidence), ALWAYS],
  ])
}

/**
 * The body a plan's `result_digest` is taken over.
 *
 * Go hashes an anonymous struct whose two collections are *not* `omitempty`, so
 * an empty plan digests `{"occurrences":null,"skipped":null}` rather than `{}`.
 * The plan itself omits them. Both spellings are deliberate and neither is
 * interchangeable with the other.
 */
export function encodeRecurrenceResultBody(plan: RecurrencePlan): JsonObject {
  return goStruct([
    ['occurrences', list(plan.occurrences, encodeOccurrence), ALWAYS],
    ['skipped', list(plan.skipped, encodeSkippedTemplate), ALWAYS],
  ])
}
