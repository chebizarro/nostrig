import { parseCycleCoordinate, parseProjectCoordinate } from '../protocol/coordinates'
import { buildEvidence } from './canonical'
import { encodeIssueInstantiation, encodeIssueInstantiationInput, encodeProjectInstantiation, encodeProjectInstantiationInput, ZERO_INSTANTIATION_EVIDENCE } from './encode'
import { goQuote, sortGoStrings } from './go'
import { isTemplateIdentifier, messageOf, parseTemplateCoordinate } from './identity'
import { canonicalRecurrenceRule, recurrenceOccurrenceKey, recurrenceTaskId } from './recurrence-contract'
import { nextOccurrenceAfter, resolveSeries } from './series'
import {
  buildTemplateTaskReference,
  expandTemplateTitlePattern,
  isProjectHealth,
  isProjectStatus,
  titlePatternUsesOccurrence,
  validateTemplate,
} from './template-contract'
import { templateScopeOf } from './template-contract'
import {
  MAX_PROJECT_PRIORITY_VALUE,
  MAX_TEMPLATE_LABEL_IDS,
  MAX_TEMPLATE_PROJECT_DEPENDENCIES,
  MAX_TEMPLATE_PROJECT_IDS,
  MAX_WORKFLOW_PRIORITY_VALUE,
  REASON_CYCLE_FACTS_INCOMPLETE,
  REASON_CYCLE_UNKNOWN,
  REASON_LABEL_DISABLED,
  REASON_LABEL_GROUP_EXCLUSIVE,
  REASON_LABEL_GROUP_REQUIRED,
  REASON_LABEL_UNKNOWN,
  REASON_OCCURRENCE_INVALID,
  REASON_OVERRIDE_INVALID,
  REASON_PRIORITY_INVALID,
  REASON_PROJECT_FACTS_INCOMPLETE,
  REASON_PROJECT_UNKNOWN,
  REASON_RECURRENCE_DISABLED,
  REASON_RECURRENCE_MISSING,
  REASON_STATE_DISABLED,
  REASON_STATE_UNKNOWN,
  REASON_TEMPLATE_BODY,
  REASON_TEMPLATE_INCOMPLETE,
  REASON_TEMPLATE_INVALID,
  REASON_TEMPLATE_SCOPE,
  REASON_TEMPLATE_UNRESOLVED,
  REASON_TEMPLATE_VARIANT,
  REASON_TITLE_CONTEXT,
  REASON_TITLE_MISSING,
  REASON_WORKFLOW_INCOMPLETE,
  REASON_WORKFLOW_SCOPE,
  REASON_WORKFLOW_UNAVAILABLE,
  REVISION_INCOMPLETE,
  REVISION_RESOLVED,
  REVISION_UNRESOLVED,
  TEMPLATE_VARIANT_ISSUE,
  TEMPLATE_VARIANT_PROJECT,
  TOKEN_OCCURRENCE_DATE,
  TOKEN_OCCURRENCE_DATETIME,
  TOKEN_OCCURRENCE_INDEX,
  TOKEN_OCCURRENCE_UTC,
  refuse,
  type InstantiationFacts,
  type IssueInstantiation,
  type IssueInstantiationInput,
  type IssueOverrides,
  type OccurrenceContext,
  type ProjectInstantiation,
  type ProjectInstantiationInput,
  type ProjectOverrides,
  type ScopeFacts,
  type TemplateIssueV1,
  type TemplateRevision,
  type TemplateRevisionResult,
  type TemplateV1,
} from './types'

/**
 * The frozen override precedence, in one sentence so it cannot drift:
 *
 *   a field the caller stated replaces the template's default entirely --
 *   including when the caller stated it as empty, which clears the default --
 *   and a field the caller did not state takes the default unchanged.
 *   Collections replace wholesale; they never merge.
 *
 * Merging was rejected deliberately. A template that adds `needs-triage` and a
 * caller who asks for exactly `security` would, under a merge, get both, and
 * there would be no way to express "not that label" short of inventing a
 * negative-membership syntax.
 */

/**
 * Resolves one exact issue-template revision, the caller's overrides, and the
 * evidence in force into the parameters an ordinary `task/create` travels
 * through.
 *
 * It creates nothing. Workflow enforcement, hierarchy, queueing, signing, and
 * publication are the unchanged creation path's job; this function only decides
 * what the parameters are, and refuses with a stable reason when the evidence
 * cannot support them.
 */
export function instantiateIssue(input: IssueInstantiationInput): IssueInstantiation {
  const revision = requireRevision(input.revision, TEMPLATE_VARIANT_ISSUE)
  const template = revision.template
  if (template.issue === undefined) {
    throw refuse(REASON_TEMPLATE_BODY, 'issue template carries no issue body')
  }
  if (input.facts.repository !== template.repository) {
    throw refuse(
      REASON_TEMPLATE_SCOPE,
      `facts describe repository ${input.facts.repository} but the template is anchored in ${template.repository}`,
    )
  }
  const issue = template.issue

  // The occurrence is proven and completed before anything reads it. A caller
  // supplies only the instant and the series index; the wall-clock label the
  // title expands with is derived here from the schedule, so a caller cannot
  // choose what date their own occurrence claims to be.
  const occurrence = resolveOccurrence(revision, issue, input.occurrence)

  const title = resolveTitle(issue.title_pattern, input.overrides.title, occurrence)

  const description = resolveString(input.overrides.description, issue.description)
  const acceptance = resolveString(input.overrides.acceptance_criteria, issue.acceptance_criteria)
  const issueType = resolveString(input.overrides.issue_type, issue.issue_type)
  if (issueType !== '' && !isTemplateIdentifier(issueType)) {
    throw refuse(
      REASON_OVERRIDE_INVALID,
      `issue_type ${goQuote(issueType)} is not a canonical lowercase identifier`,
    )
  }

  let stateId = resolveString(input.overrides.workflow_state_id, issue.workflow_state_id)
  if (stateId !== '' && !isTemplateIdentifier(stateId)) {
    throw refuse(
      REASON_OVERRIDE_INVALID,
      `workflow_state_id ${goQuote(stateId)} is not a canonical lowercase identifier`,
    )
  }

  const priority = input.overrides.priority !== undefined ? input.overrides.priority : issue.priority
  if (priority !== undefined && (priority < 0 || priority > MAX_WORKFLOW_PRIORITY_VALUE)) {
    throw refuse(
      REASON_PRIORITY_INVALID,
      `priority ${priority} is outside the canonical range 0..${MAX_WORKFLOW_PRIORITY_VALUE}`,
    )
  }

  const labels = resolveIdentifierSet('label_ids', input.overrides.label_ids, issue.label_ids, MAX_TEMPLATE_LABEL_IDS)
  const projects = resolveCoordinateSet(
    'project_ids',
    input.overrides.project_ids,
    issue.project_ids,
    MAX_TEMPLATE_PROJECT_IDS,
  )
  const cycleId = resolveString(input.overrides.cycle_id, issue.cycle_id)

  const workflow = checkWorkflow(input.facts, template, stateId, priority, labels ?? [])
  stateId = workflow.stateId

  checkScope('project', projects ?? [], input.facts.projects, REASON_PROJECT_UNKNOWN, REASON_PROJECT_FACTS_INCOMPLETE)
  for (const coordinate of projects ?? []) {
    if (!isProjectIn(coordinate, template.repository)) {
      throw refuse(
        REASON_PROJECT_UNKNOWN,
        `project ${goQuote(coordinate)} is not a project in repository ${template.repository}`,
      )
    }
  }
  if (cycleId !== '') {
    if (!isCycleIn(cycleId, template.repository)) {
      throw refuse(
        REASON_CYCLE_UNKNOWN,
        `cycle ${goQuote(cycleId)} is not a cycle in repository ${template.repository}`,
      )
    }
    checkScope('cycle', [cycleId], input.facts.cycles, REASON_CYCLE_UNKNOWN, REASON_CYCLE_FACTS_INCOMPLETE)
  }

  let reference: string
  try {
    reference = buildTemplateTaskReference(revision.coordinate, revision.event_id)
  } catch (error) {
    throw refuse(REASON_TEMPLATE_INVALID, `template reference: ${messageOf(error)}`)
  }

  const result: IssueInstantiation = {
    title,
    template_reference: reference,
    evidence: ZERO_INSTANTIATION_EVIDENCE,
  }
  if (description !== '') result.description = description
  if (issueType !== '') result.issue_type = issueType
  if (acceptance !== '') result.acceptance_criteria = acceptance
  if (stateId !== '') result.workflow_state_id = stateId
  if (priority !== undefined) result.priority = priority
  if (labels !== undefined) result.label_ids = labels
  if (projects !== undefined) result.project_ids = projects
  if (cycleId !== '') result.cycle_id = cycleId

  if (occurrence !== undefined) {
    const schedule = issue.recurrence
    if (schedule === undefined) {
      throw refuse(REASON_RECURRENCE_MISSING, 'an occurrence was supplied but the template defines no recurrence')
    }
    let rule: string
    try {
      rule = canonicalRecurrenceRule(schedule)
    } catch (error) {
      throw refuse(REASON_TEMPLATE_INVALID, `recurrence rule: ${messageOf(error)}`)
    }
    let taskId: string
    try {
      taskId = recurrenceTaskId(occurrence.key)
    } catch (error) {
      throw refuse(REASON_OCCURRENCE_INVALID, `occurrence task id: ${messageOf(error)}`)
    }
    const next = nextOccurrenceAfter(schedule, occurrence.utc)
    result.task_id = taskId
    result.recurrence_rule = rule
    if (next !== undefined) {
      result.next_occurrence = next
    }
  }

  result.evidence = buildEvidence(
    input.facts.repository,
    revision,
    workflow.eventId,
    encodeIssueInstantiationInput(input),
    encodeIssueInstantiation(result),
  )
  return result
}

/**
 * Resolves one exact project-template revision and the caller's overrides into a
 * project prefill.
 *
 * It publishes nothing and authorizes nothing: the result is fed to the same
 * caller-signed project entity builder a hand-written project uses, so project
 * scope, hierarchy, lead, and publication authority are decided in exactly one
 * place, unchanged.
 */
export function instantiateProject(input: ProjectInstantiationInput): ProjectInstantiation {
  const revision = requireRevision(input.revision, TEMPLATE_VARIANT_PROJECT)
  const template = revision.template
  if (template.project === undefined) {
    throw refuse(REASON_TEMPLATE_BODY, 'project template carries no project body')
  }
  if (input.facts.repository !== template.repository) {
    throw refuse(
      REASON_TEMPLATE_SCOPE,
      `facts describe repository ${input.facts.repository} but the template is anchored in ${template.repository}`,
    )
  }
  const body = template.project
  const overrides = input.overrides

  const result: ProjectInstantiation = { variant: body.variant, evidence: ZERO_INSTANTIATION_EVIDENCE }
  const name = resolveString(overrides.name, body.name)
  const description = resolveString(overrides.description, body.description)
  const lead = resolveString(overrides.lead, body.lead)
  const parent = resolveString(overrides.parent, body.parent)
  const status = overrides.status !== undefined ? overrides.status : body.status ?? ''
  const health = overrides.health !== undefined ? overrides.health : body.health ?? ''
  const priority = overrides.priority !== undefined ? overrides.priority : body.priority
  const rollupPolicy = overrides.rollup_policy !== undefined ? overrides.rollup_policy : body.rollup_policy
  const roadmapRank = overrides.roadmap_rank !== undefined ? overrides.roadmap_rank : body.roadmap_rank
  const dependencies = resolveCoordinateSet(
    'depends_on',
    overrides.depends_on,
    body.depends_on,
    MAX_TEMPLATE_PROJECT_DEPENDENCIES,
  )

  if (name !== '') result.name = name
  if (description !== '') result.description = description
  if (lead !== '') result.lead = lead
  if (status !== '') result.status = status
  if (health !== '') result.health = health
  if (priority !== undefined) result.priority = priority
  if (parent !== '') result.parent = parent
  if (dependencies !== undefined) result.depends_on = dependencies
  if (rollupPolicy !== undefined) result.rollup_policy = rollupPolicy
  if (roadmapRank !== undefined) result.roadmap_rank = roadmapRank

  if (status !== '' && !isProjectStatus(status)) {
    throw refuse(REASON_OVERRIDE_INVALID, `status ${goQuote(status)} is not a project status`)
  }
  if (health !== '' && !isProjectHealth(health)) {
    throw refuse(REASON_OVERRIDE_INVALID, `health ${goQuote(health)} is not a project health`)
  }
  if (priority !== undefined && (priority < 0 || priority > MAX_PROJECT_PRIORITY_VALUE)) {
    throw refuse(
      REASON_PRIORITY_INVALID,
      `priority ${priority} is outside the canonical range 0..${MAX_PROJECT_PRIORITY_VALUE}`,
    )
  }

  // A parent or dependency the reader cannot see would make a project whose
  // graph never resolves, so the same completeness rule as issue membership
  // applies.
  const references = [...(dependencies ?? [])]
  if (parent !== '') {
    references.push(parent)
  }
  for (const coordinate of references) {
    if (!isProjectIn(coordinate, template.repository)) {
      throw refuse(
        REASON_PROJECT_UNKNOWN,
        `project ${goQuote(coordinate)} is not a project in repository ${template.repository}`,
      )
    }
  }
  checkScope('project', references, input.facts.projects, REASON_PROJECT_UNKNOWN, REASON_PROJECT_FACTS_INCOMPLETE)

  result.evidence = buildEvidence(
    input.facts.repository,
    revision,
    '',
    encodeProjectInstantiationInput(input),
    encodeProjectInstantiation(result),
  )
  return result
}

export function requireRevision(result: TemplateRevisionResult, variant: string): TemplateRevision {
  switch (result.status) {
    case REVISION_RESOLVED:
      break
    case REVISION_UNRESOLVED:
      throw refuse(
        REASON_TEMPLATE_UNRESOLVED,
        `the exact template revision is unavailable (${result.reason ?? ''})`,
      )
    case REVISION_INCOMPLETE:
      throw refuse(REASON_TEMPLATE_INCOMPLETE, `the template projection is qualified (${result.reason ?? ''})`)
    default:
      throw refuse(REASON_TEMPLATE_UNRESOLVED, `unknown revision status ${goQuote(result.status)}`)
  }
  if (result.revision === undefined) {
    throw refuse(REASON_TEMPLATE_UNRESOLVED, 'a resolved revision carries no template')
  }
  const revision = result.revision
  try {
    validateTemplate(revision.template)
  } catch (error) {
    throw refuse(REASON_TEMPLATE_INVALID, messageOf(error))
  }
  let coordinateScope: string
  let coordinateTemplateId: string
  try {
    const parsed = parseTemplateCoordinate(revision.coordinate)
    coordinateScope = parsed.scope
    coordinateTemplateId = parsed.templateId
  } catch (error) {
    throw refuse(REASON_TEMPLATE_INVALID, `template coordinate: ${messageOf(error)}`)
  }
  let payloadScope: string
  try {
    payloadScope = templateScopeOf(revision.template)
  } catch (error) {
    throw refuse(REASON_TEMPLATE_INVALID, `template scope: ${messageOf(error)}`)
  }
  if (coordinateScope !== payloadScope || coordinateTemplateId !== revision.template.template_id) {
    throw refuse(REASON_TEMPLATE_SCOPE, 'the template coordinate does not name the template it carries')
  }
  if (revision.template.variant !== variant) {
    throw refuse(
      REASON_TEMPLATE_VARIANT,
      `template ${goQuote(revision.coordinate)} is a ${revision.template.variant} template, not a ${variant} template`,
    )
  }
  return revision
}

/**
 * Proves that a supplied occurrence is a real member of the template's own
 * series, and completes it.
 *
 * The caller states only the instant and the index. The key is recomputed rather
 * than trusted, and the wall-clock label is derived from the schedule rather than
 * accepted -- so a caller can replay an occurrence the schedule genuinely
 * produces, and cannot invent one.
 */
function resolveOccurrence(
  revision: TemplateRevision,
  issue: TemplateIssueV1,
  input: OccurrenceContext | undefined,
): OccurrenceContext | undefined {
  if (input === undefined) {
    return undefined
  }
  if (issue.recurrence === undefined) {
    throw refuse(REASON_RECURRENCE_MISSING, 'an occurrence was supplied but the template defines no recurrence')
  }
  if (!issue.recurrence.enabled) {
    throw refuse(REASON_RECURRENCE_DISABLED, "an occurrence was supplied but the template's recurrence is disabled")
  }
  if (input.index < 0) {
    throw refuse(REASON_OCCURRENCE_INVALID, 'occurrence index must not be negative')
  }
  const series = resolveSeries(issue.recurrence)
  const point = series[input.index]
  if (point === undefined || point.utc !== input.utc) {
    throw refuse(
      REASON_OCCURRENCE_INVALID,
      `occurrence ${input.index} at ${input.utc} is not a member of this template's series`,
    )
  }
  if (input.utc < revision.created_at) {
    // A revision cannot have produced an occurrence from before it existed, so
    // accepting one would let a back-dated schedule invent history it never had.
    throw refuse(REASON_OCCURRENCE_INVALID, `occurrence ${input.utc} precedes the revision that defines it`)
  }
  let key: string
  try {
    key = recurrenceOccurrenceKey(revision.coordinate, revision.event_id, input.utc, input.index)
  } catch (error) {
    throw refuse(REASON_OCCURRENCE_INVALID, `occurrence key: ${messageOf(error)}`)
  }
  if (input.key !== '' && input.key !== key) {
    throw refuse(REASON_OCCURRENCE_INVALID, 'occurrence key does not match the occurrence it names')
  }
  if (input.local !== '' && input.local !== point.local) {
    throw refuse(REASON_OCCURRENCE_INVALID, 'occurrence local instant does not match the occurrence it names')
  }
  return { utc: input.utc, local: point.local, index: input.index, key }
}

export function resolveTitle(
  pattern: string,
  override: string | undefined,
  occurrence: OccurrenceContext | undefined,
): string {
  if (override !== undefined) {
    // A stated title replaces the pattern outright, so a recurrence token in the
    // template can never surface in a title the caller wrote.
    if (override === '') {
      throw refuse(REASON_TITLE_MISSING, 'title was stated as empty, but a task must have one')
    }
    return override
  }
  if (titlePatternUsesOccurrence(pattern) && occurrence === undefined) {
    throw refuse(
      REASON_TITLE_CONTEXT,
      'title_pattern names an occurrence token but no occurrence context was supplied; state a title instead',
    )
  }
  const values = new Map<string, string>()
  if (occurrence !== undefined) {
    const date = occurrence.local.length >= 10 ? occurrence.local.slice(0, 10) : occurrence.local
    values.set(TOKEN_OCCURRENCE_DATE, date)
    values.set(TOKEN_OCCURRENCE_DATETIME, occurrence.local)
    values.set(TOKEN_OCCURRENCE_UTC, String(occurrence.utc))
    values.set(TOKEN_OCCURRENCE_INDEX, String(occurrence.index))
  }
  try {
    return expandTemplateTitlePattern(pattern, values)
  } catch (error) {
    throw refuse(REASON_TITLE_CONTEXT, messageOf(error))
  }
}

function resolveString(override: string | undefined, fallback: string | undefined): string {
  return override !== undefined ? override : fallback ?? ''
}

export function resolveIdentifierSet(
  name: string,
  override: readonly string[] | undefined,
  fallback: readonly string[] | undefined,
  limit: number,
): string[] | undefined {
  const values = override !== undefined ? override : fallback ?? []
  if (values.length === 0) {
    return undefined
  }
  if (values.length > limit) {
    throw refuse(REASON_OVERRIDE_INVALID, `${name} names more than ${limit} values`)
  }
  const sorted = sortGoStrings(values)
  sorted.forEach((value, index) => {
    if (!isTemplateIdentifier(value)) {
      throw refuse(REASON_OVERRIDE_INVALID, `${name} value ${goQuote(value)} is not a canonical lowercase identifier`)
    }
    if (index > 0 && sorted[index - 1] === value) {
      throw refuse(REASON_OVERRIDE_INVALID, `${name} repeats ${goQuote(value)}`)
    }
  })
  return sorted
}

export function resolveCoordinateSet(
  name: string,
  override: readonly string[] | undefined,
  fallback: readonly string[] | undefined,
  limit: number,
): string[] | undefined {
  const values = override !== undefined ? override : fallback ?? []
  if (values.length === 0) {
    return undefined
  }
  if (values.length > limit) {
    throw refuse(REASON_OVERRIDE_INVALID, `${name} names more than ${limit} values`)
  }
  const sorted = sortGoStrings(values)
  sorted.forEach((value, index) => {
    if (value === '') {
      throw refuse(REASON_OVERRIDE_INVALID, `${name} contains an empty coordinate`)
    }
    if (index > 0 && sorted[index - 1] === value) {
      throw refuse(REASON_OVERRIDE_INVALID, `${name} repeats ${goQuote(value)}`)
    }
  })
  return sorted
}

interface WorkflowDecision {
  readonly eventId: string
  readonly stateId: string
}

/**
 * Validates the resolved state, priority, and labels against the exact workflow
 * revision in force at instantiation.
 *
 * The workflow revision is authoritative here rather than at publication because
 * a template may outlive or precede one: a state that was enabled when somebody
 * wrote the template proves nothing about whether it is enabled now. Incomplete
 * evidence refuses; it is never read as "no constraint".
 */
function checkWorkflow(
  facts: InstantiationFacts,
  template: TemplateV1,
  stateId: string,
  priority: number | undefined,
  labels: readonly string[],
): WorkflowDecision {
  const workflow = facts.workflow
  if (!workflow.complete) {
    throw refuse(REASON_WORKFLOW_INCOMPLETE, `workflow evidence is qualified (${workflow.reason ?? ''})`)
  }
  if (workflow.configuration === undefined) {
    if (workflow.required) {
      throw refuse(REASON_WORKFLOW_UNAVAILABLE, 'workflow enforcement is required but no configuration resolved')
    }
    // No configuration governs this repository yet. Configured-label and
    // configured-state values are then uninterpreted strings, exactly as they
    // are for a hand-written create in the same repository.
    return { eventId: '', stateId }
  }
  const configuration = workflow.configuration
  if (configuration.repository !== template.repository) {
    throw refuse(
      REASON_WORKFLOW_SCOPE,
      `the workflow configuration governs ${configuration.repository}, not ${template.repository}`,
    )
  }
  if ((configuration.team ?? '') !== (template.team ?? '')) {
    throw refuse(REASON_WORKFLOW_SCOPE, 'the workflow configuration governs a different scope than the template')
  }
  let resolvedState = stateId
  if (resolvedState === '') {
    resolvedState = configuration.initial_state_id
  }
  const state = (configuration.states ?? []).find((candidate) => candidate.id === resolvedState)
  if (state === undefined) {
    throw refuse(REASON_STATE_UNKNOWN, `workflow state ${goQuote(resolvedState)} is not configured`)
  }
  if (state.disabled === true) {
    throw refuse(REASON_STATE_DISABLED, `workflow state ${goQuote(resolvedState)} is disabled`)
  }
  if (priority !== undefined) {
    const known = (configuration.priorities ?? []).some((level) => level.value === priority)
    if (!known) {
      throw refuse(REASON_PRIORITY_INVALID, `priority ${priority} is not a configured level`)
    }
  }
  const selected = new Set<string>()
  for (const id of labels) {
    const label = (configuration.labels ?? []).find((candidate) => candidate.id === id)
    if (label === undefined) {
      throw refuse(REASON_LABEL_UNKNOWN, `label ${goQuote(id)} is not configured`)
    }
    if (label.disabled === true) {
      throw refuse(REASON_LABEL_DISABLED, `label ${goQuote(id)} is disabled`)
    }
    selected.add(id)
  }
  for (const group of configuration.label_groups ?? []) {
    const count = (group.label_ids ?? []).filter((id) => selected.has(id)).length
    if (count > 1) {
      throw refuse(
        REASON_LABEL_GROUP_EXCLUSIVE,
        `label group ${goQuote(group.id)} admits at most one label but ${count} were selected`,
      )
    }
    if (group.required_one === true && count === 0) {
      throw refuse(REASON_LABEL_GROUP_REQUIRED, `label group ${goQuote(group.id)} requires exactly one label`)
    }
  }
  return { eventId: workflow.event_id ?? '', stateId: resolvedState }
}

/**
 * Proves that every coordinate a prefill names is one the reader can actually
 * see. An unknown coordinate under complete facts is a settled error; under
 * qualified facts it is unproven, and refusing to guess is the whole point of
 * carrying the completeness flag.
 */
function checkScope(
  kind: string,
  coordinates: readonly string[],
  facts: ScopeFacts,
  unknownReason: string,
  incompleteReason: string,
): void {
  if (coordinates.length === 0) {
    return
  }
  const known = new Set(facts.coordinates ?? [])
  for (const coordinate of coordinates) {
    if (known.has(coordinate)) {
      continue
    }
    if (!facts.complete) {
      throw refuse(
        incompleteReason,
        `${kind} ${goQuote(coordinate)} is not in a qualified projection (${facts.reason ?? ''})`,
      )
    }
    throw refuse(unknownReason, `${kind} ${goQuote(coordinate)} does not exist in this repository`)
  }
}

function isProjectIn(coordinate: string, repository: string): boolean {
  try {
    return parseProjectCoordinate(coordinate).repository === repository
  } catch {
    return false
  }
}

function isCycleIn(coordinate: string, repository: string): boolean {
  try {
    return parseCycleCoordinate(coordinate).repository === repository
  } catch {
    return false
  }
}

/**
 * The project and cycle coordinates one instantiation will actually name, after
 * defaults and overrides have been resolved.
 *
 * It exists so a coordinator can fetch exactly the evidence the evaluation will
 * need without reimplementing the override precedence and drifting from it.
 * There is one precedence rule and it lives in exactly one place; this function
 * reads the same one `instantiateIssue` does. It resolves nothing and proves
 * nothing: a coordinate appearing here is one the instantiation intends to use,
 * not one that exists.
 */
export function issueReferences(
  result: TemplateRevisionResult,
  overrides: IssueOverrides,
): { projects: string[]; cycles: string[] } {
  const revision = requireRevision(result, TEMPLATE_VARIANT_ISSUE)
  if (revision.template.issue === undefined) {
    throw refuse(REASON_TEMPLATE_BODY, 'issue template carries no issue body')
  }
  const issue = revision.template.issue
  const projects = resolveCoordinateSet(
    'project_ids',
    overrides.project_ids,
    issue.project_ids,
    MAX_TEMPLATE_PROJECT_IDS,
  )
  const cycleId = resolveString(overrides.cycle_id, issue.cycle_id)
  return { projects: projects ?? [], cycles: cycleId === '' ? [] : [cycleId] }
}

/** The project coordinates one project prefill will name, for the same reason. */
export function projectReferences(result: TemplateRevisionResult, overrides: ProjectOverrides): string[] {
  const revision = requireRevision(result, TEMPLATE_VARIANT_PROJECT)
  if (revision.template.project === undefined) {
    throw refuse(REASON_TEMPLATE_BODY, 'project template carries no project body')
  }
  const body = revision.template.project
  const references = [
    ...(resolveCoordinateSet('depends_on', overrides.depends_on, body.depends_on, MAX_TEMPLATE_PROJECT_DEPENDENCIES) ??
      []),
  ]
  const parent = resolveString(overrides.parent, body.parent)
  if (parent !== '') {
    references.push(parent)
  }
  return references
}
