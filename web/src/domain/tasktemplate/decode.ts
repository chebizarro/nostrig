import {
  optionalInteger,
  optionalString,
  optionalStringArray,
  rejectUnknownFields,
  requireArray,
  requireBoolean,
  requireInteger,
  requireObject,
} from '../wire/strict-json'
import type {
  InstantiationFacts,
  IntakeFormFieldV1,
  IntakeFormV1,
  IntakeRequestV1,
  IntakeRequesterV1,
  IssueInstantiationInput,
  IssueOverrides,
  OccurrenceContext,
  PriorInstance,
  ProjectInstantiationInput,
  ProjectOverrides,
  ProjectRollupPolicy,
  RecurrenceRequest,
  RecurrenceScheduleV1,
  RecurrenceTemplate,
  ScopeFacts,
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
 * Strict decoding of every template-family structure.
 *
 * Every decoder here refuses a field it does not know, exactly as the Go
 * decoders are configured to. That is not pedantry: a relay is an untrusted
 * source, and an unrecognised field means this peer does not understand the
 * event it is holding. Accepting it anyway would let the browser act on a
 * template whose meaning it cannot actually reproduce -- which is the one
 * failure this whole port exists to make impossible.
 *
 * A JSON `null` is read as absent, which is what `encoding/json` does for a
 * pointer and what it leaves a value field at.
 */

function optionalBoolean(value: unknown, path: string): boolean | undefined {
  return value === undefined || value === null ? undefined : requireBoolean(value, path)
}

function optionalArrayOf<T>(
  value: unknown,
  path: string,
  decode: (entry: unknown, path: string) => T,
): T[] | undefined {
  if (value === undefined || value === null) {
    return undefined
  }
  return requireArray(value, path).map((entry, index) => decode(entry, `${path}[${index}]`))
}

function optionalIntegerArray(value: unknown, path: string): number[] | undefined {
  return optionalArrayOf(value, path, (entry, entryPath) => requireInteger(entry, entryPath))
}

/** Assigns only defined values, so an absent field stays absent rather than null. */
function set<T extends object, K extends keyof T>(target: T, key: K, value: T[K] | undefined): void {
  if (value !== undefined) {
    target[key] = value
  }
}

export function decodeRecurrenceSchedule(value: unknown, path: string): RecurrenceScheduleV1 {
  const source = requireObject(value, path)
  rejectUnknownFields(
    source,
    ['enabled', 'frequency', 'interval', 'start_date', 'local_time', 'time_zone', 'weekdays', 'end_date', 'count', 'missed'],
    path,
  )
  const schedule: RecurrenceScheduleV1 = {
    enabled: optionalBoolean(source.enabled, `${path}.enabled`) ?? false,
    frequency: optionalString(source.frequency, `${path}.frequency`) ?? '',
    interval: optionalInteger(source.interval, `${path}.interval`) ?? 0,
    start_date: optionalString(source.start_date, `${path}.start_date`) ?? '',
    local_time: optionalString(source.local_time, `${path}.local_time`) ?? '',
    time_zone: optionalString(source.time_zone, `${path}.time_zone`) ?? '',
    missed: optionalString(source.missed, `${path}.missed`) ?? '',
  }
  set(schedule, 'weekdays', optionalIntegerArray(source.weekdays, `${path}.weekdays`))
  set(schedule, 'end_date', optionalString(source.end_date, `${path}.end_date`))
  set(schedule, 'count', optionalInteger(source.count, `${path}.count`))
  return schedule
}

export function decodeTemplateFormField(value: unknown, path: string): TemplateFormFieldV1 {
  const source = requireObject(value, path)
  rejectUnknownFields(
    source,
    ['key', 'name', 'type', 'required', 'default', 'enum', 'min_bytes', 'max_bytes', 'min', 'max'],
    path,
  )
  const field: TemplateFormFieldV1 = {
    key: optionalString(source.key, `${path}.key`) ?? '',
    name: optionalString(source.name, `${path}.name`) ?? '',
    type: optionalString(source.type, `${path}.type`) ?? '',
  }
  set(field, 'required', optionalBoolean(source.required, `${path}.required`))
  set(field, 'default', optionalString(source.default, `${path}.default`))
  set(field, 'enum', optionalStringArray(source.enum, `${path}.enum`))
  set(field, 'min_bytes', optionalInteger(source.min_bytes, `${path}.min_bytes`))
  set(field, 'max_bytes', optionalInteger(source.max_bytes, `${path}.max_bytes`))
  set(field, 'min', optionalString(source.min, `${path}.min`))
  set(field, 'max', optionalString(source.max, `${path}.max`))
  return field
}

export function decodeTemplateIntakeForm(value: unknown, path: string): TemplateIntakeFormV1 {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['fields'], path)
  const form: TemplateIntakeFormV1 = {}
  set(form, 'fields', optionalArrayOf(source.fields, `${path}.fields`, decodeTemplateFormField))
  return form
}

export function decodeTemplateIssue(value: unknown, path: string): TemplateIssueV1 {
  const source = requireObject(value, path)
  rejectUnknownFields(
    source,
    [
      'title_pattern',
      'description',
      'issue_type',
      'acceptance_criteria',
      'workflow_state_id',
      'priority',
      'label_ids',
      'project_ids',
      'cycle_id',
      'recurrence',
    ],
    path,
  )
  const issue: TemplateIssueV1 = {
    title_pattern: optionalString(source.title_pattern, `${path}.title_pattern`) ?? '',
  }
  set(issue, 'description', optionalString(source.description, `${path}.description`))
  set(issue, 'issue_type', optionalString(source.issue_type, `${path}.issue_type`))
  set(issue, 'acceptance_criteria', optionalString(source.acceptance_criteria, `${path}.acceptance_criteria`))
  set(issue, 'workflow_state_id', optionalString(source.workflow_state_id, `${path}.workflow_state_id`))
  set(issue, 'priority', optionalInteger(source.priority, `${path}.priority`))
  set(issue, 'label_ids', optionalStringArray(source.label_ids, `${path}.label_ids`))
  set(issue, 'project_ids', optionalStringArray(source.project_ids, `${path}.project_ids`))
  set(issue, 'cycle_id', optionalString(source.cycle_id, `${path}.cycle_id`))
  if (source.recurrence !== undefined && source.recurrence !== null) {
    issue.recurrence = decodeRecurrenceSchedule(source.recurrence, `${path}.recurrence`)
  }
  return issue
}

function decodeRollupPolicy(value: unknown, path: string): ProjectRollupPolicy {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['include_tasks', 'subprojects', 'include_archived_subprojects'], path)
  const policy: ProjectRollupPolicy = {
    include_tasks: optionalBoolean(source.include_tasks, `${path}.include_tasks`) ?? false,
    subprojects: optionalString(source.subprojects, `${path}.subprojects`) ?? '',
  }
  set(
    policy,
    'include_archived_subprojects',
    optionalBoolean(source.include_archived_subprojects, `${path}.include_archived_subprojects`),
  )
  return policy
}

export function decodeTemplateProject(value: unknown, path: string): TemplateProjectV1 {
  const source = requireObject(value, path)
  rejectUnknownFields(
    source,
    [
      'variant',
      'name',
      'description',
      'lead',
      'status',
      'health',
      'priority',
      'parent',
      'depends_on',
      'rollup_policy',
      'roadmap_rank',
    ],
    path,
  )
  const project: TemplateProjectV1 = { variant: optionalString(source.variant, `${path}.variant`) ?? '' }
  set(project, 'name', optionalString(source.name, `${path}.name`))
  set(project, 'description', optionalString(source.description, `${path}.description`))
  set(project, 'lead', optionalString(source.lead, `${path}.lead`))
  set(project, 'status', optionalString(source.status, `${path}.status`))
  set(project, 'health', optionalString(source.health, `${path}.health`))
  set(project, 'priority', optionalInteger(source.priority, `${path}.priority`))
  set(project, 'parent', optionalString(source.parent, `${path}.parent`))
  set(project, 'depends_on', optionalStringArray(source.depends_on, `${path}.depends_on`))
  if (source.rollup_policy !== undefined && source.rollup_policy !== null) {
    project.rollup_policy = decodeRollupPolicy(source.rollup_policy, `${path}.rollup_policy`)
  }
  set(project, 'roadmap_rank', optionalInteger(source.roadmap_rank, `${path}.roadmap_rank`))
  return project
}

export function decodeTemplate(value: unknown, path = 'template'): TemplateV1 {
  const source = requireObject(value, path)
  rejectUnknownFields(
    source,
    [
      'schema',
      'repository',
      'team',
      'template_id',
      'variant',
      'policy',
      'policy_event_id',
      'previous_event_id',
      'name',
      'description',
      'issue',
      'project',
      'intake_form',
    ],
    path,
  )
  const template: TemplateV1 = {
    schema: optionalString(source.schema, `${path}.schema`) ?? '',
    repository: optionalString(source.repository, `${path}.repository`) ?? '',
    template_id: optionalString(source.template_id, `${path}.template_id`) ?? '',
    variant: optionalString(source.variant, `${path}.variant`) ?? '',
    policy: optionalString(source.policy, `${path}.policy`) ?? '',
    policy_event_id: optionalString(source.policy_event_id, `${path}.policy_event_id`) ?? '',
    name: optionalString(source.name, `${path}.name`) ?? '',
  }
  set(template, 'team', optionalString(source.team, `${path}.team`))
  set(template, 'previous_event_id', optionalString(source.previous_event_id, `${path}.previous_event_id`))
  set(template, 'description', optionalString(source.description, `${path}.description`))
  if (source.issue !== undefined && source.issue !== null) {
    template.issue = decodeTemplateIssue(source.issue, `${path}.issue`)
  }
  if (source.project !== undefined && source.project !== null) {
    template.project = decodeTemplateProject(source.project, `${path}.project`)
  }
  if (source.intake_form !== undefined && source.intake_form !== null) {
    template.intake_form = decodeTemplateIntakeForm(source.intake_form, `${path}.intake_form`)
  }
  return template
}

function decodeWorkflowState(value: unknown, path: string): WorkflowStateDefinition {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['id', 'name', 'category', 'disabled'], path)
  const state: WorkflowStateDefinition = {
    id: optionalString(source.id, `${path}.id`) ?? '',
    name: optionalString(source.name, `${path}.name`) ?? '',
    category: optionalString(source.category, `${path}.category`) ?? '',
  }
  set(state, 'disabled', optionalBoolean(source.disabled, `${path}.disabled`))
  return state
}

function decodeWorkflowPriority(value: unknown, path: string): WorkflowPriorityDefinition {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['value', 'name', 'alias'], path)
  const priority: WorkflowPriorityDefinition = {
    value: optionalInteger(source.value, `${path}.value`) ?? 0,
    name: optionalString(source.name, `${path}.name`) ?? '',
  }
  set(priority, 'alias', optionalString(source.alias, `${path}.alias`))
  return priority
}

function decodeWorkflowLabel(value: unknown, path: string): WorkflowLabelDefinition {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['id', 'name', 'compatibility_label', 'disabled'], path)
  const label: WorkflowLabelDefinition = {
    id: optionalString(source.id, `${path}.id`) ?? '',
    name: optionalString(source.name, `${path}.name`) ?? '',
    compatibility_label: optionalString(source.compatibility_label, `${path}.compatibility_label`) ?? '',
  }
  set(label, 'disabled', optionalBoolean(source.disabled, `${path}.disabled`))
  return label
}

function decodeWorkflowLabelGroup(value: unknown, path: string): WorkflowLabelGroup {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['id', 'name', 'label_ids', 'required_one'], path)
  const group: WorkflowLabelGroup = {
    id: optionalString(source.id, `${path}.id`) ?? '',
    name: optionalString(source.name, `${path}.name`) ?? '',
  }
  set(group, 'label_ids', optionalStringArray(source.label_ids, `${path}.label_ids`))
  set(group, 'required_one', optionalBoolean(source.required_one, `${path}.required_one`))
  return group
}

function decodeWorkflowTransition(value: unknown, path: string): WorkflowTransition {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['from_state_id', 'to_state_id', 'actors'], path)
  const transition: WorkflowTransition = {
    from_state_id: optionalString(source.from_state_id, `${path}.from_state_id`) ?? '',
    to_state_id: optionalString(source.to_state_id, `${path}.to_state_id`) ?? '',
  }
  set(transition, 'actors', optionalStringArray(source.actors, `${path}.actors`))
  return transition
}

export function decodeWorkflowConfiguration(value: unknown, path: string): WorkflowConfigurationV1 {
  const source = requireObject(value, path)
  rejectUnknownFields(
    source,
    [
      'schema',
      'repository',
      'team',
      'policy',
      'policy_event_id',
      'previous_event_id',
      'initial_state_id',
      'states',
      'priorities',
      'labels',
      'label_groups',
      'transitions',
    ],
    path,
  )
  const configuration: WorkflowConfigurationV1 = {
    schema: optionalString(source.schema, `${path}.schema`) ?? '',
    repository: optionalString(source.repository, `${path}.repository`) ?? '',
    policy: optionalString(source.policy, `${path}.policy`) ?? '',
    policy_event_id: optionalString(source.policy_event_id, `${path}.policy_event_id`) ?? '',
    initial_state_id: optionalString(source.initial_state_id, `${path}.initial_state_id`) ?? '',
  }
  set(configuration, 'team', optionalString(source.team, `${path}.team`))
  set(configuration, 'previous_event_id', optionalString(source.previous_event_id, `${path}.previous_event_id`))
  set(configuration, 'states', optionalArrayOf(source.states, `${path}.states`, decodeWorkflowState))
  set(configuration, 'priorities', optionalArrayOf(source.priorities, `${path}.priorities`, decodeWorkflowPriority))
  set(configuration, 'labels', optionalArrayOf(source.labels, `${path}.labels`, decodeWorkflowLabel))
  set(
    configuration,
    'label_groups',
    optionalArrayOf(source.label_groups, `${path}.label_groups`, decodeWorkflowLabelGroup),
  )
  set(configuration, 'transitions', optionalArrayOf(source.transitions, `${path}.transitions`, decodeWorkflowTransition))
  return configuration
}

export function decodeTemplateRevision(value: unknown, path: string): TemplateRevision {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['coordinate', 'event_id', 'created_at', 'template'], path)
  return {
    coordinate: optionalString(source.coordinate, `${path}.coordinate`) ?? '',
    event_id: optionalString(source.event_id, `${path}.event_id`) ?? '',
    created_at: optionalInteger(source.created_at, `${path}.created_at`) ?? 0,
    template: decodeTemplate(source.template ?? {}, `${path}.template`),
  }
}

export function decodeTemplateRevisionResult(value: unknown, path: string): TemplateRevisionResult {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['status', 'reason', 'revision'], path)
  const result: TemplateRevisionResult = { status: optionalString(source.status, `${path}.status`) ?? '' }
  set(result, 'reason', optionalString(source.reason, `${path}.reason`))
  if (source.revision !== undefined && source.revision !== null) {
    result.revision = decodeTemplateRevision(source.revision, `${path}.revision`)
  }
  return result
}

export function decodeIssueOverrides(value: unknown, path: string): IssueOverrides {
  const source = requireObject(value, path)
  rejectUnknownFields(
    source,
    [
      'title',
      'description',
      'issue_type',
      'acceptance_criteria',
      'workflow_state_id',
      'priority',
      'label_ids',
      'project_ids',
      'cycle_id',
    ],
    path,
  )
  const overrides: IssueOverrides = {}
  set(overrides, 'title', optionalString(source.title, `${path}.title`))
  set(overrides, 'description', optionalString(source.description, `${path}.description`))
  set(overrides, 'issue_type', optionalString(source.issue_type, `${path}.issue_type`))
  set(overrides, 'acceptance_criteria', optionalString(source.acceptance_criteria, `${path}.acceptance_criteria`))
  set(overrides, 'workflow_state_id', optionalString(source.workflow_state_id, `${path}.workflow_state_id`))
  set(overrides, 'priority', optionalInteger(source.priority, `${path}.priority`))
  set(overrides, 'label_ids', optionalStringArray(source.label_ids, `${path}.label_ids`))
  set(overrides, 'project_ids', optionalStringArray(source.project_ids, `${path}.project_ids`))
  set(overrides, 'cycle_id', optionalString(source.cycle_id, `${path}.cycle_id`))
  return overrides
}

export function decodeProjectOverrides(value: unknown, path: string): ProjectOverrides {
  const source = requireObject(value, path)
  rejectUnknownFields(
    source,
    ['name', 'description', 'lead', 'status', 'health', 'priority', 'parent', 'depends_on', 'rollup_policy', 'roadmap_rank'],
    path,
  )
  const overrides: ProjectOverrides = {}
  set(overrides, 'name', optionalString(source.name, `${path}.name`))
  set(overrides, 'description', optionalString(source.description, `${path}.description`))
  set(overrides, 'lead', optionalString(source.lead, `${path}.lead`))
  set(overrides, 'status', optionalString(source.status, `${path}.status`))
  set(overrides, 'health', optionalString(source.health, `${path}.health`))
  set(overrides, 'priority', optionalInteger(source.priority, `${path}.priority`))
  set(overrides, 'parent', optionalString(source.parent, `${path}.parent`))
  set(overrides, 'depends_on', optionalStringArray(source.depends_on, `${path}.depends_on`))
  if (source.rollup_policy !== undefined && source.rollup_policy !== null) {
    overrides.rollup_policy = decodeRollupPolicy(source.rollup_policy, `${path}.rollup_policy`)
  }
  set(overrides, 'roadmap_rank', optionalInteger(source.roadmap_rank, `${path}.roadmap_rank`))
  return overrides
}

function decodeWorkflowFacts(value: unknown, path: string): WorkflowFacts {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['required', 'complete', 'reason', 'coordinate', 'event_id', 'configuration'], path)
  const facts: WorkflowFacts = {
    required: optionalBoolean(source.required, `${path}.required`) ?? false,
    complete: optionalBoolean(source.complete, `${path}.complete`) ?? false,
  }
  set(facts, 'reason', optionalString(source.reason, `${path}.reason`))
  set(facts, 'coordinate', optionalString(source.coordinate, `${path}.coordinate`))
  set(facts, 'event_id', optionalString(source.event_id, `${path}.event_id`))
  if (source.configuration !== undefined && source.configuration !== null) {
    facts.configuration = decodeWorkflowConfiguration(source.configuration, `${path}.configuration`)
  }
  return facts
}

function decodeScopeFacts(value: unknown, path: string): ScopeFacts {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['complete', 'reason', 'coordinates'], path)
  const facts: ScopeFacts = { complete: optionalBoolean(source.complete, `${path}.complete`) ?? false }
  set(facts, 'reason', optionalString(source.reason, `${path}.reason`))
  set(facts, 'coordinates', optionalStringArray(source.coordinates, `${path}.coordinates`))
  return facts
}

export function decodeInstantiationFacts(value: unknown, path: string): InstantiationFacts {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['repository', 'workflow', 'projects', 'cycles'], path)
  return {
    repository: optionalString(source.repository, `${path}.repository`) ?? '',
    workflow: decodeWorkflowFacts(source.workflow ?? {}, `${path}.workflow`),
    projects: decodeScopeFacts(source.projects ?? {}, `${path}.projects`),
    cycles: decodeScopeFacts(source.cycles ?? {}, `${path}.cycles`),
  }
}

export function decodeOccurrenceContext(value: unknown, path: string): OccurrenceContext {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['utc', 'local', 'index', 'key'], path)
  return {
    utc: optionalInteger(source.utc, `${path}.utc`) ?? 0,
    local: optionalString(source.local, `${path}.local`) ?? '',
    index: optionalInteger(source.index, `${path}.index`) ?? 0,
    key: optionalString(source.key, `${path}.key`) ?? '',
  }
}

export function decodeIssueInstantiationInput(value: unknown, path = 'issue'): IssueInstantiationInput {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['revision', 'overrides', 'facts', 'occurrence'], path)
  const input: IssueInstantiationInput = {
    revision: decodeTemplateRevisionResult(source.revision ?? {}, `${path}.revision`),
    overrides: decodeIssueOverrides(source.overrides ?? {}, `${path}.overrides`),
    facts: decodeInstantiationFacts(source.facts ?? {}, `${path}.facts`),
  }
  if (source.occurrence !== undefined && source.occurrence !== null) {
    input.occurrence = decodeOccurrenceContext(source.occurrence, `${path}.occurrence`)
  }
  return input
}

export function decodeProjectInstantiationInput(value: unknown, path = 'project'): ProjectInstantiationInput {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['revision', 'overrides', 'facts'], path)
  return {
    revision: decodeTemplateRevisionResult(source.revision ?? {}, `${path}.revision`),
    overrides: decodeProjectOverrides(source.overrides ?? {}, `${path}.overrides`),
    facts: decodeInstantiationFacts(source.facts ?? {}, `${path}.facts`),
  }
}

function decodeIntakeFormField(value: unknown, path: string): IntakeFormFieldV1 {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['key', 'value'], path)
  return {
    key: optionalString(source.key, `${path}.key`) ?? '',
    value: optionalString(source.value, `${path}.value`) ?? '',
  }
}

function decodeIntakeForm(value: unknown, path: string): IntakeFormV1 {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['template_ref', 'template_event_id', 'fields'], path)
  const form: IntakeFormV1 = {}
  set(form, 'template_ref', optionalString(source.template_ref, `${path}.template_ref`))
  set(form, 'template_event_id', optionalString(source.template_event_id, `${path}.template_event_id`))
  set(form, 'fields', optionalArrayOf(source.fields, `${path}.fields`, decodeIntakeFormField))
  return form
}

function decodeIntakeRequester(value: unknown, path: string): IntakeRequesterV1 {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['type', 'pubkey', 'ref'], path)
  const requester: IntakeRequesterV1 = { type: optionalString(source.type, `${path}.type`) ?? '' }
  set(requester, 'pubkey', optionalString(source.pubkey, `${path}.pubkey`))
  set(requester, 'ref', optionalString(source.ref, `${path}.ref`))
  return requester
}

export function decodeIntakeRequest(value: unknown, path = 'request'): IntakeRequestV1 {
  const source = requireObject(value, path)
  rejectUnknownFields(
    source,
    [
      'schema',
      'repository',
      'policy',
      'policy_event_id',
      'intake_id',
      'source',
      'requester',
      'title',
      'body',
      'form',
      'sla_policy',
      'configuration_event_id',
      'supersedes_intake',
    ],
    path,
  )
  const request: IntakeRequestV1 = {
    schema: optionalString(source.schema, `${path}.schema`) ?? '',
    repository: optionalString(source.repository, `${path}.repository`) ?? '',
    policy: optionalString(source.policy, `${path}.policy`) ?? '',
    policy_event_id: optionalString(source.policy_event_id, `${path}.policy_event_id`) ?? '',
    intake_id: optionalString(source.intake_id, `${path}.intake_id`) ?? '',
    source: optionalString(source.source, `${path}.source`) ?? '',
    requester: decodeIntakeRequester(source.requester ?? {}, `${path}.requester`),
    title: optionalString(source.title, `${path}.title`) ?? '',
    form: decodeIntakeForm(source.form ?? {}, `${path}.form`),
  }
  set(request, 'body', optionalString(source.body, `${path}.body`))
  set(request, 'sla_policy', optionalString(source.sla_policy, `${path}.sla_policy`))
  set(request, 'configuration_event_id', optionalString(source.configuration_event_id, `${path}.configuration_event_id`))
  set(request, 'supersedes_intake', optionalString(source.supersedes_intake, `${path}.supersedes_intake`))
  return request
}

function decodeRecurrenceTemplate(value: unknown, path: string): RecurrenceTemplate {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['coordinate', 'event_id', 'created_at', 'template'], path)
  return {
    coordinate: optionalString(source.coordinate, `${path}.coordinate`) ?? '',
    event_id: optionalString(source.event_id, `${path}.event_id`) ?? '',
    created_at: optionalInteger(source.created_at, `${path}.created_at`) ?? 0,
    template: decodeTemplate(source.template ?? {}, `${path}.template`),
  }
}

function decodePriorInstance(value: unknown, path: string): PriorInstance {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['template_coordinate', 'occurrence_utc', 'occurrence_key', 'task_id'], path)
  const prior: PriorInstance = {
    template_coordinate: optionalString(source.template_coordinate, `${path}.template_coordinate`) ?? '',
    occurrence_utc: optionalInteger(source.occurrence_utc, `${path}.occurrence_utc`) ?? 0,
  }
  set(prior, 'occurrence_key', optionalString(source.occurrence_key, `${path}.occurrence_key`))
  set(prior, 'task_id', optionalString(source.task_id, `${path}.task_id`))
  return prior
}

export function decodeRecurrenceRequest(value: unknown, path = 'recurrence'): RecurrenceRequest {
  const source = requireObject(value, path)
  rejectUnknownFields(source, ['repository', 'templates', 'prior', 'at', 'limit'], path)
  const request: RecurrenceRequest = {
    repository: optionalString(source.repository, `${path}.repository`) ?? '',
    at: optionalInteger(source.at, `${path}.at`) ?? 0,
  }
  set(request, 'templates', optionalArrayOf(source.templates, `${path}.templates`, decodeRecurrenceTemplate))
  set(request, 'prior', optionalArrayOf(source.prior, `${path}.prior`, decodePriorInstance))
  set(request, 'limit', optionalInteger(source.limit, `${path}.limit`))
  return request
}
