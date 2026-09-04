/**
 * The template contract, as the browser holds it.
 *
 * This is a port of `internal/protocol/{template,recurrence}.go` and
 * `internal/tasktemplate` -- deliberately, and only, those. A template is signed
 * state a relay-direct client must be able to act on for itself: what a template
 * produces, whether an intake request is well formed, and what is due right now
 * are questions the browser answers from the same bytes the coordinator reads,
 * or the local-first claim is a claim about a network round trip.
 *
 * Field names are the Go JSON tags rather than TypeScript camel case. That is
 * not laziness: every digest in this contract is a SHA-256 over `encoding/json`
 * bytes, so the wire name *is* the identity, and a second spelling in the middle
 * would be one more place for the two implementations to drift apart.
 *
 * Vocabulary fields (`variant`, `frequency`, `missed`, `status`, ...) are typed
 * as plain strings, exactly as Go's named string types are: a decoder must be
 * able to hold a value the vocabulary does not contain, so that refusing it is a
 * decision this code makes rather than one the type system hid.
 */

// ---------------------------------------------------------------------------
// protocol: templates
// ---------------------------------------------------------------------------

export const SCHEMA_TEMPLATE_V1 = 'manifest.template.v1'
export const SCHEMA_TEMPLATE_EVALUATION_V1 = 'manifest.template-evaluation.v1'

export const TEMPLATE_VARIANT_ISSUE = 'issue'
export const TEMPLATE_VARIANT_PROJECT = 'project'
export const TEMPLATE_VARIANT_INTAKE_FORM = 'intake-form'

export const TEMPLATE_VARIANTS: readonly string[] = [
  TEMPLATE_VARIANT_INTAKE_FORM,
  TEMPLATE_VARIANT_ISSUE,
  TEMPLATE_VARIANT_PROJECT,
]

export const TEMPLATE_FORM_FIELD_TYPES: readonly string[] = ['boolean', 'date', 'integer', 'string']

/** The frozen title-substitution vocabulary: four names, one pass, no recursion. */
export const TOKEN_OCCURRENCE_DATE = '${occurrence.date}'
export const TOKEN_OCCURRENCE_DATETIME = '${occurrence.datetime}'
export const TOKEN_OCCURRENCE_UTC = '${occurrence.utc}'
export const TOKEN_OCCURRENCE_INDEX = '${occurrence.index}'

export const TEMPLATE_TITLE_TOKENS: readonly string[] = [
  TOKEN_OCCURRENCE_DATE,
  TOKEN_OCCURRENCE_DATETIME,
  TOKEN_OCCURRENCE_INDEX,
  TOKEN_OCCURRENCE_UTC,
]

/** Frozen bounds. Byte counts, not UTF-16 lengths. */
export const MAX_TEMPLATE_IDENTIFIER_BYTES = 64
export const MAX_TEMPLATE_NAME_BYTES = 128
export const MAX_TEMPLATE_DESCRIPTION_BYTES = 16 << 10
export const MAX_TEMPLATE_TITLE_PATTERN_BYTES = 512
export const MAX_TEMPLATE_TEXT_BYTES = 16 << 10
export const MAX_TEMPLATE_LABEL_IDS = 128
export const MAX_TEMPLATE_PROJECT_IDS = 64
export const MAX_TEMPLATE_PROJECT_DEPENDENCIES = 64
export const MAX_TEMPLATE_FORM_FIELDS = 32
export const MAX_TEMPLATE_FORM_ENUM_VALUES = 128
export const MAX_TEMPLATE_FORM_VALUE_BYTES = 4 << 10
export const MAX_TEMPLATE_BYTES = 128 << 10
export const MAX_INTAKE_FORM_KEY_BYTES = 64
export const MAX_FORMULA_FIELD_BYTES = 16 << 10
export const MAX_WORKFLOW_PRIORITY_VALUE = 4
export const MAX_PROJECT_PRIORITY_VALUE = MAX_WORKFLOW_PRIORITY_VALUE
export const MAX_PROJECT_DESCRIPTION_BYTES = 16 << 10
export const MAX_PROJECT_ROADMAP_RANK = 1_000_000_000

export const TEMPLATE_TASK_REFERENCE_PREFIX_V1 = 'template-v1:'

export interface TemplateFormFieldV1 {
  key: string
  name: string
  type: string
  required?: boolean
  default?: string
  enum?: string[]
  min_bytes?: number
  max_bytes?: number
  min?: string
  max?: string
}

export interface TemplateIntakeFormV1 {
  fields?: TemplateFormFieldV1[]
}

export interface TemplateIssueV1 {
  title_pattern: string
  description?: string
  issue_type?: string
  acceptance_criteria?: string
  workflow_state_id?: string
  priority?: number
  label_ids?: string[]
  project_ids?: string[]
  cycle_id?: string
  recurrence?: RecurrenceScheduleV1
}

export interface ProjectRollupPolicy {
  include_tasks: boolean
  subprojects: string
  include_archived_subprojects?: boolean
}

export interface TemplateProjectV1 {
  variant: string
  name?: string
  description?: string
  lead?: string
  status?: string
  health?: string
  priority?: number
  parent?: string
  depends_on?: string[]
  rollup_policy?: ProjectRollupPolicy
  roadmap_rank?: number
}

export interface TemplateV1 {
  schema: string
  repository: string
  team?: string
  template_id: string
  variant: string
  policy: string
  policy_event_id: string
  previous_event_id?: string
  name: string
  description?: string
  issue?: TemplateIssueV1
  project?: TemplateProjectV1
  intake_form?: TemplateIntakeFormV1
}

// ---------------------------------------------------------------------------
// protocol: recurrence
// ---------------------------------------------------------------------------

export const RECURRENCE_EVALUATOR_REVISION_V1 = 'manifest.recurrence.v1'
export const RECURRENCE_OCCURRENCE_FRAMING_V1 = 'manifest.recurrence-occurrence.v1'
export const RECURRENCE_TASK_ID_PREFIX_V1 = 'recurrence-'

export const RECURRENCE_DAILY = 'daily'
export const RECURRENCE_WEEKLY = 'weekly'
export const RECURRENCE_MONTHLY = 'monthly'

export const RECURRENCE_MISSED_CATCH_UP = 'catch-up'
export const RECURRENCE_MISSED_LATEST_ONLY = 'latest-only'

export const MAX_RECURRENCE_DAILY_INTERVAL = 365
export const MAX_RECURRENCE_WEEKLY_INTERVAL = 52
export const MAX_RECURRENCE_MONTHLY_INTERVAL = 24
export const MAX_RECURRENCE_COUNT = 10000
export const MAX_RECURRENCE_HORIZON_YEARS = 10
export const MAX_RECURRENCE_SERIES_LENGTH = MAX_RECURRENCE_COUNT
export const MAX_RECURRENCE_RULE_BYTES = 512
export const MAX_RECURRENCE_PLAN_OCCURRENCES = 256

export interface RecurrenceScheduleV1 {
  enabled: boolean
  frequency: string
  interval: number
  start_date: string
  local_time: string
  time_zone: string
  weekdays?: number[]
  end_date?: string
  count?: number
  missed: string
}

// ---------------------------------------------------------------------------
// protocol: the facts an instantiation reads
// ---------------------------------------------------------------------------

export interface WorkflowStateDefinition {
  id: string
  name: string
  category: string
  disabled?: boolean
}

export interface WorkflowPriorityDefinition {
  value: number
  name: string
  alias?: string
}

export interface WorkflowLabelDefinition {
  id: string
  name: string
  compatibility_label: string
  disabled?: boolean
}

export interface WorkflowLabelGroup {
  id: string
  name: string
  label_ids?: string[]
  required_one?: boolean
}

export interface WorkflowTransition {
  from_state_id: string
  to_state_id: string
  actors?: string[]
}

export interface WorkflowConfigurationV1 {
  schema: string
  repository: string
  team?: string
  policy: string
  policy_event_id: string
  previous_event_id?: string
  initial_state_id: string
  states?: WorkflowStateDefinition[]
  priorities?: WorkflowPriorityDefinition[]
  labels?: WorkflowLabelDefinition[]
  label_groups?: WorkflowLabelGroup[]
  transitions?: WorkflowTransition[]
}

// ---------------------------------------------------------------------------
// protocol: intake requests
// ---------------------------------------------------------------------------

export interface IntakeFormFieldV1 {
  key: string
  value: string
}

export interface IntakeFormV1 {
  template_ref?: string
  template_event_id?: string
  fields?: IntakeFormFieldV1[]
}

export interface IntakeRequesterV1 {
  type: string
  pubkey?: string
  ref?: string
}

export interface IntakeRequestV1 {
  schema: string
  repository: string
  policy: string
  policy_event_id: string
  intake_id: string
  source: string
  requester: IntakeRequesterV1
  title: string
  body?: string
  form: IntakeFormV1
  sla_policy?: string
  configuration_event_id?: string
  supersedes_intake?: string
}

// ---------------------------------------------------------------------------
// evaluator: questions
// ---------------------------------------------------------------------------

/**
 * The three-valued outcome of resolving one exact revision.
 *
 * `unresolved` never means "use the current one". A template resolved through a
 * replaceable coordinate would let a later revision retroactively change whether
 * an already-signed request was well formed.
 */
export const REVISION_RESOLVED = 'resolved'
export const REVISION_UNRESOLVED = 'unresolved'
export const REVISION_INCOMPLETE = 'incomplete'

export interface TemplateRevision {
  coordinate: string
  event_id: string
  created_at: number
  template: TemplateV1
}

export interface TemplateRevisionResult {
  status: string
  reason?: string
  revision?: TemplateRevision
}

export interface WorkflowFacts {
  required: boolean
  complete: boolean
  reason?: string
  coordinate?: string
  event_id?: string
  configuration?: WorkflowConfigurationV1
}

export interface ScopeFacts {
  complete: boolean
  reason?: string
  coordinates?: string[]
}

export interface InstantiationFacts {
  repository: string
  workflow: WorkflowFacts
  projects: ScopeFacts
  cycles: ScopeFacts
}

/**
 * What the caller explicitly stated.
 *
 * `undefined` is Go's nil pointer -- unstated, take the template's default --
 * and a present value replaces the default outright, including an empty string
 * or an empty collection, which clears it.
 */
export interface IssueOverrides {
  title?: string
  description?: string
  issue_type?: string
  acceptance_criteria?: string
  workflow_state_id?: string
  priority?: number
  label_ids?: string[]
  project_ids?: string[]
  cycle_id?: string
}

export interface OccurrenceContext {
  utc: number
  local: string
  index: number
  key: string
}

export interface IssueInstantiationInput {
  revision: TemplateRevisionResult
  overrides: IssueOverrides
  facts: InstantiationFacts
  occurrence?: OccurrenceContext
}

export interface ProjectOverrides {
  name?: string
  description?: string
  lead?: string
  status?: string
  health?: string
  priority?: number
  parent?: string
  depends_on?: string[]
  rollup_policy?: ProjectRollupPolicy
  roadmap_rank?: number
}

export interface ProjectInstantiationInput {
  revision: TemplateRevisionResult
  overrides: ProjectOverrides
  facts: InstantiationFacts
}

// ---------------------------------------------------------------------------
// evaluator: answers
// ---------------------------------------------------------------------------

export interface InstantiationEvidence {
  schema: string
  repository: string
  template_coordinate: string
  template_event_id: string
  template_digest: string
  variant: string
  workflow_event_id?: string
  input_digest: string
  result_digest: string
}

export interface IssueInstantiation {
  title: string
  description?: string
  issue_type?: string
  acceptance_criteria?: string
  workflow_state_id?: string
  priority?: number
  label_ids?: string[]
  project_ids?: string[]
  cycle_id?: string
  template_reference: string
  task_id?: string
  recurrence_rule?: string
  next_occurrence?: number
  evidence: InstantiationEvidence
}

export interface ProjectInstantiation {
  variant: string
  name?: string
  description?: string
  lead?: string
  status?: string
  health?: string
  priority?: number
  parent?: string
  depends_on?: string[]
  rollup_policy?: ProjectRollupPolicy
  roadmap_rank?: number
  evidence: InstantiationEvidence
}

export const FORM_COMPLETE = 'complete'
export const FORM_INVALID = 'invalid'
export const FORM_INCOMPLETE = 'incomplete'

export interface FormAnswer {
  key: string
  value: string
  defaulted?: boolean
}

export interface FormValidation {
  outcome: string
  reason?: string
  detail?: string
  field_key?: string
  template_coordinate?: string
  template_event_id?: string
  template_digest?: string
  effective_answers?: FormAnswer[]
  answers_digest?: string
}

// ---------------------------------------------------------------------------
// evaluator: recurrence
// ---------------------------------------------------------------------------

export interface RecurrenceTemplate {
  coordinate: string
  event_id: string
  created_at: number
  template: TemplateV1
}

export interface PriorInstance {
  template_coordinate: string
  occurrence_utc: number
  occurrence_key?: string
  task_id?: string
}

export interface RecurrenceRequest {
  repository: string
  templates?: RecurrenceTemplate[]
  prior?: PriorInstance[]
  at: number
  limit?: number
}

export interface SkippedTemplate {
  coordinate: string
  event_id: string
  reason: string
}

export interface Occurrence {
  template_coordinate: string
  template_event_id: string
  occurrence_utc: number
  occurrence_local: string
  index: number
  occurrence_key: string
  task_id: string
  title: string
  recurrence_rule: string
  next_occurrence?: number
}

export interface RecurrenceEvidence {
  schema: string
  repository: string
  evaluator_revision: string
  evaluated_at: number
  template_count: number
  occurrence_count: number
  truncated?: boolean
  input_digest: string
  result_digest: string
}

export interface RecurrencePlan {
  occurrences?: Occurrence[]
  skipped?: SkippedTemplate[]
  evidence: RecurrenceEvidence
}

// ---------------------------------------------------------------------------
// Stable reason codes and the refusal that carries them
// ---------------------------------------------------------------------------

export const REASON_TEMPLATE_UNRESOLVED = 'template_unresolved'
export const REASON_TEMPLATE_INCOMPLETE = 'template_incomplete'
export const REASON_TEMPLATE_INVALID = 'template_invalid'
export const REASON_TEMPLATE_VARIANT = 'template_variant_mismatch'
export const REASON_TEMPLATE_SCOPE = 'template_scope_mismatch'
export const REASON_TEMPLATE_BODY = 'template_body_missing'
export const REASON_WORKFLOW_UNAVAILABLE = 'template_workflow_unavailable'
export const REASON_WORKFLOW_INCOMPLETE = 'template_workflow_incomplete'
export const REASON_WORKFLOW_SCOPE = 'template_workflow_scope_mismatch'
export const REASON_STATE_UNKNOWN = 'template_state_unknown'
export const REASON_STATE_DISABLED = 'template_state_disabled'
export const REASON_PRIORITY_INVALID = 'template_priority_invalid'
export const REASON_LABEL_UNKNOWN = 'template_label_unknown'
export const REASON_LABEL_DISABLED = 'template_label_disabled'
export const REASON_LABEL_GROUP_EXCLUSIVE = 'template_label_group_exclusive'
export const REASON_LABEL_GROUP_REQUIRED = 'template_label_group_required'
export const REASON_PROJECT_UNKNOWN = 'template_project_unknown'
export const REASON_PROJECT_FACTS_INCOMPLETE = 'template_project_facts_incomplete'
export const REASON_CYCLE_UNKNOWN = 'template_cycle_unknown'
export const REASON_CYCLE_FACTS_INCOMPLETE = 'template_cycle_facts_incomplete'
export const REASON_TITLE_MISSING = 'template_title_missing'
export const REASON_TITLE_CONTEXT = 'template_title_occurrence_context_missing'
export const REASON_OVERRIDE_INVALID = 'template_override_invalid'
export const REASON_OCCURRENCE_INVALID = 'template_occurrence_invalid'
export const REASON_RECURRENCE_MISSING = 'template_recurrence_missing'
export const REASON_RECURRENCE_DISABLED = 'template_recurrence_disabled'
export const REASON_FACTS_INVALID = 'template_facts_invalid'

export const REASON_FORM_UNPINNED = 'form_unpinned'
export const REASON_FORM_CONFORMS = 'form_conforms'
export const REASON_FORM_REVISION_UNSEEN = 'form_revision_unresolved'
export const REASON_FORM_REVISION_STALE = 'form_revision_incomplete'
export const REASON_FORM_COORDINATE = 'form_coordinate_mismatch'
export const REASON_FORM_VARIANT = 'form_template_not_a_form'
export const REASON_FORM_UNKNOWN_FIELD = 'form_unknown_field'
export const REASON_FORM_MISSING_FIELD = 'form_required_field_missing'
export const REASON_FORM_FIELD_INVALID = 'form_field_invalid'

export const REASON_SKIP_NOT_RECURRING = 'recurrence_not_defined'
export const REASON_SKIP_DISABLED = 'recurrence_disabled'
export const REASON_SKIP_SERIES_EXHAUSTED = 'recurrence_series_exhausted'

/**
 * A typed evaluator refusal carrying a stable reason code.
 *
 * The code is the contract; the message is evidence. A caller decides what to do
 * about a refusal by reading `reason`, never by matching text -- and the text is
 * nevertheless reproduced exactly, because the Go corpus freezes it and a port
 * that "meant the same thing" would be unfalsifiable.
 */
export class TemplateRefusal extends Error {
  readonly reason: string
  readonly detail: string

  constructor(reason: string, detail = '') {
    super(detail === '' ? reason : `${reason}: ${detail}`)
    this.name = 'TemplateRefusal'
    this.reason = reason
    this.detail = detail
  }
}

export function refuse(reason: string, detail = ''): TemplateRefusal {
  return new TemplateRefusal(reason, detail)
}

/** The stable reason code of an evaluator error, or '' for anything else. */
export function refusalReason(error: unknown): string {
  return error instanceof TemplateRefusal ? error.reason : ''
}
