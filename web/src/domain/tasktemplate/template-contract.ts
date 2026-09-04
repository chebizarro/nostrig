import { compareGoStrings, encodeGoJson } from '../wire/canonical-json'
import { assertPolicyCoordinate, parseCycleCoordinate, parseProjectCoordinate } from '../protocol/coordinates'
import { isTemplateDate, parseTemplateDate } from './civil'
import { digestGoJson, goByteLength, goDeepEqual, goQuote, parseCanonicalInt64, sortGoStrings } from './go'
import {
  isIntakeFormKey,
  isLowerHexId,
  isTemplateDisplayName,
  isTemplateIdentifier,
  isTemplateText,
  messageOf,
  parseTemplateCoordinate,
  templateScope,
} from './identity'
import { canonicalRecurrenceSchedule } from './recurrence-contract'
import { encodeTemplate } from './encode'
import {
  MAX_FORMULA_FIELD_BYTES,
  MAX_PROJECT_DESCRIPTION_BYTES,
  MAX_PROJECT_PRIORITY_VALUE,
  MAX_PROJECT_ROADMAP_RANK,
  MAX_TEMPLATE_BYTES,
  MAX_TEMPLATE_DESCRIPTION_BYTES,
  MAX_TEMPLATE_FORM_ENUM_VALUES,
  MAX_TEMPLATE_FORM_FIELDS,
  MAX_TEMPLATE_FORM_VALUE_BYTES,
  MAX_TEMPLATE_IDENTIFIER_BYTES,
  MAX_TEMPLATE_LABEL_IDS,
  MAX_TEMPLATE_NAME_BYTES,
  MAX_TEMPLATE_PROJECT_DEPENDENCIES,
  MAX_TEMPLATE_PROJECT_IDS,
  MAX_TEMPLATE_TEXT_BYTES,
  MAX_TEMPLATE_TITLE_PATTERN_BYTES,
  MAX_WORKFLOW_PRIORITY_VALUE,
  SCHEMA_TEMPLATE_V1,
  TEMPLATE_FORM_FIELD_TYPES,
  TEMPLATE_TASK_REFERENCE_PREFIX_V1,
  TEMPLATE_TITLE_TOKENS,
  TEMPLATE_VARIANTS,
  TEMPLATE_VARIANT_INTAKE_FORM,
  TEMPLATE_VARIANT_ISSUE,
  TEMPLATE_VARIANT_PROJECT,
  type ProjectRollupPolicy,
  type TemplateFormFieldV1,
  type TemplateIntakeFormV1,
  type TemplateIssueV1,
  type TemplateProjectV1,
  type TemplateV1,
} from './types'

/**
 * The template contract: what a signed template may say, and what one template
 * encodes to.
 *
 * Canonicalization is not tidiness. A projection digest, a task's provenance
 * reference, and an intake request's conformance verdict all name a template by
 * the bytes it encodes to, so a template with two legal spellings would have two
 * identities -- and a browser and a coordinator holding the same signed event
 * would disagree about which one they read.
 */

const PROJECT_STATUSES: readonly string[] = ['backlog', 'planned', 'in-progress', 'completed', 'canceled']
const PROJECT_HEALTHS: readonly string[] = ['on-track', 'at-risk', 'off-track']
const PROJECT_VARIANTS: readonly string[] = ['project', 'initiative', 'milestone']
const SUBPROJECT_ROLLUPS: readonly string[] = ['none', 'direct', 'recursive']

export function isProjectStatus(value: string): boolean {
  return PROJECT_STATUSES.includes(value)
}

export function isProjectHealth(value: string): boolean {
  return PROJECT_HEALTHS.includes(value)
}

/** The definition of one form key, or undefined. */
export function formField(form: TemplateIntakeFormV1, key: string): TemplateFormFieldV1 | undefined {
  return (form.fields ?? []).find((field) => field.key === key)
}

/** Reports whether this template defines an enabled recurrence. */
export function isRecurringTemplate(template: TemplateV1): boolean {
  return (
    template.variant === TEMPLATE_VARIANT_ISSUE &&
    template.issue !== undefined &&
    template.issue.recurrence !== undefined &&
    template.issue.recurrence.enabled
  )
}

export function templateScopeOf(template: TemplateV1): string {
  return templateScope(template.repository, template.team)
}

/**
 * Validates a template and returns its canonical form: every collection sorted
 * by its stable identity and every empty collection normalized to absent.
 */
export function canonicalTemplate(input: TemplateV1): TemplateV1 {
  const payload: TemplateV1 = { ...input }
  if (payload.schema !== SCHEMA_TEMPLATE_V1) {
    throw new Error(`template schema must be ${SCHEMA_TEMPLATE_V1}`)
  }
  templateScope(payload.repository, payload.team)
  if (!isTemplateIdentifier(payload.template_id)) {
    throw new Error(
      `template_id must be a canonical lowercase identifier no longer than ${MAX_TEMPLATE_IDENTIFIER_BYTES} bytes`,
    )
  }
  if (!TEMPLATE_VARIANTS.includes(payload.variant)) {
    throw new Error(`unknown template variant ${goQuote(payload.variant)}`)
  }
  assertTemplatePolicy(payload.policy, payload.repository)
  if (!isLowerHexId(payload.policy_event_id)) {
    throw new Error('policy_event_id must be a lowercase event ID')
  }
  if ((payload.previous_event_id ?? '') !== '' && !isLowerHexId(payload.previous_event_id as string)) {
    throw new Error('previous_event_id must be a lowercase event ID')
  }
  if (!isTemplateDisplayName(payload.name)) {
    throw new Error(`name must be canonical non-empty UTF-8 no longer than ${MAX_TEMPLATE_NAME_BYTES} bytes`)
  }
  if (
    (payload.description ?? '') !== '' &&
    !isTemplateText(payload.description as string, MAX_TEMPLATE_DESCRIPTION_BYTES)
  ) {
    throw new Error(
      `description must be canonical UTF-8 no longer than ${MAX_TEMPLATE_DESCRIPTION_BYTES} bytes`,
    )
  }

  // Exactly one body, and it is the one the variant names. An unused body is
  // refused rather than dropped: silently discarding it would let a signer
  // believe they published rules nothing would ever read.
  const bodies = [payload.issue, payload.project, payload.intake_form].filter(
    (body) => body !== undefined,
  ).length
  if (bodies !== 1) {
    throw new Error('a template must carry exactly the one body its variant names')
  }

  if (payload.variant === TEMPLATE_VARIANT_ISSUE) {
    if (payload.issue === undefined) {
      throw new Error('an issue template must carry an issue body')
    }
    payload.issue = canonicalTemplateIssue(payload.repository, payload.issue)
  } else if (payload.variant === TEMPLATE_VARIANT_PROJECT) {
    if (payload.project === undefined) {
      throw new Error('a project template must carry a project body')
    }
    payload.project = canonicalTemplateProject(payload.repository, payload.project)
  } else if (payload.variant === TEMPLATE_VARIANT_INTAKE_FORM) {
    if (payload.intake_form === undefined) {
      throw new Error('an intake-form template must carry an intake_form body')
    }
    // An intake request is anchored at its repository and is authored by a
    // submitter who may hold no grant at all, so nothing in a request can prove
    // that a team-scoped form was the one intended.
    if ((payload.team ?? '') !== '') {
      throw new Error(
        'an intake-form template must be repository-scoped, because an intake request cannot prove a team-scoped form was intended',
      )
    }
    payload.intake_form = canonicalTemplateIntakeForm(payload.intake_form)
  }

  if (goByteLength(encodeGoJson(encodeTemplate(payload))) > MAX_TEMPLATE_BYTES) {
    throw new Error(`template exceeds ${MAX_TEMPLATE_BYTES} bytes`)
  }
  return payload
}

/** Reports whether a template is valid and already canonically ordered. */
export function validateTemplate(payload: TemplateV1): void {
  const canonical = canonicalTemplate(payload)
  if (!goDeepEqual(canonical, payload)) {
    throw new Error('template is not canonically ordered')
  }
}

/** The stable identity of one canonical template payload. */
export function templateDigest(payload: TemplateV1): string {
  return digestGoJson(encodeTemplate(canonicalTemplate(payload)))
}

/**
 * The policy pin, held to the same rule every other entity family is held to.
 *
 * The shared coordinate layer already knows what a policy coordinate is; this
 * only supplies the contract's error prefix, so there is one grammar rather than
 * a second copy that could drift.
 */
function assertTemplatePolicy(policy: string, repository: string): void {
  try {
    assertPolicyCoordinate(policy, repository)
  } catch (error) {
    throw new Error(`policy: ${messageOf(error)}`)
  }
}

function canonicalTemplateIssue(repository: string, input: TemplateIssueV1): TemplateIssueV1 {
  const issue: TemplateIssueV1 = { ...input }
  validateTemplateTitlePattern(issue.title_pattern)
  if ((issue.description ?? '') !== '' && !isTemplateText(issue.description as string, MAX_TEMPLATE_TEXT_BYTES)) {
    throw new Error(`issue.description must be canonical UTF-8 no longer than ${MAX_TEMPLATE_TEXT_BYTES} bytes`)
  }
  if (
    (issue.acceptance_criteria ?? '') !== '' &&
    !isTemplateText(issue.acceptance_criteria as string, MAX_TEMPLATE_TEXT_BYTES)
  ) {
    throw new Error(
      `issue.acceptance_criteria must be canonical UTF-8 no longer than ${MAX_TEMPLATE_TEXT_BYTES} bytes`,
    )
  }
  if ((issue.issue_type ?? '') !== '' && !isTemplateIdentifier(issue.issue_type as string)) {
    throw new Error('issue.issue_type must be a canonical lowercase identifier')
  }
  if ((issue.workflow_state_id ?? '') !== '' && !isTemplateIdentifier(issue.workflow_state_id as string)) {
    throw new Error('issue.workflow_state_id must be a canonical lowercase identifier')
  }
  if (issue.priority !== undefined && (issue.priority < 0 || issue.priority > MAX_WORKFLOW_PRIORITY_VALUE)) {
    throw new Error(`issue.priority must be the numeric level 0..${MAX_WORKFLOW_PRIORITY_VALUE}`)
  }

  const labels = canonicalTemplateIdentifierSet('issue.label_ids', issue.label_ids, MAX_TEMPLATE_LABEL_IDS)
  if (labels === undefined) {
    delete issue.label_ids
  } else {
    issue.label_ids = labels
  }

  const projectIds = issue.project_ids ?? []
  if (projectIds.length > MAX_TEMPLATE_PROJECT_IDS) {
    throw new Error(`issue.project_ids must contain at most ${MAX_TEMPLATE_PROJECT_IDS} entries`)
  }
  if (projectIds.length === 0) {
    delete issue.project_ids
  } else {
    const projects = sortGoStrings(projectIds)
    projects.forEach((coordinate, index) => {
      let projectRepository: string
      try {
        projectRepository = parseProjectCoordinate(coordinate).repository
      } catch (error) {
        throw new Error(`issue.project_ids: ${messageOf(error)}`)
      }
      if (projectRepository !== repository) {
        throw new Error(`issue.project_ids names a project outside repository ${repository}`)
      }
      if (index > 0 && projects[index - 1] === coordinate) {
        throw new Error(`issue.project_ids repeats ${goQuote(coordinate)}`)
      }
    })
    issue.project_ids = projects
  }

  if ((issue.cycle_id ?? '') !== '') {
    let cycleRepository: string
    try {
      cycleRepository = parseCycleCoordinate(issue.cycle_id as string).repository
    } catch (error) {
      throw new Error(`issue.cycle_id: ${messageOf(error)}`)
    }
    if (cycleRepository !== repository) {
      throw new Error(`issue.cycle_id names a cycle outside repository ${repository}`)
    }
  }

  if (issue.recurrence !== undefined) {
    try {
      issue.recurrence = canonicalRecurrenceSchedule(issue.recurrence)
    } catch (error) {
      throw new Error(`issue.recurrence: ${messageOf(error)}`)
    }
  }
  return issue
}

function canonicalTemplateProject(repository: string, input: TemplateProjectV1): TemplateProjectV1 {
  const project: TemplateProjectV1 = { ...input }
  if (!PROJECT_VARIANTS.includes(project.variant)) {
    throw new Error(`project.variant ${goQuote(project.variant)} is not a project-family variant`)
  }
  if ((project.name ?? '') !== '' && !isTemplateDisplayName(project.name as string)) {
    throw new Error(`project.name must be canonical non-empty UTF-8 no longer than ${MAX_TEMPLATE_NAME_BYTES} bytes`)
  }
  if (
    (project.description ?? '') !== '' &&
    !isTemplateText(project.description as string, MAX_PROJECT_DESCRIPTION_BYTES)
  ) {
    throw new Error(
      `project.description must be canonical UTF-8 no longer than ${MAX_PROJECT_DESCRIPTION_BYTES} bytes`,
    )
  }
  if ((project.lead ?? '') !== '' && !isLowerHexId(project.lead as string)) {
    throw new Error('project.lead must be a lowercase public key')
  }
  if ((project.status ?? '') !== '' && !isProjectStatus(project.status as string)) {
    throw new Error(`project.status ${goQuote(project.status as string)} is not a project status`)
  }
  if ((project.health ?? '') !== '' && !isProjectHealth(project.health as string)) {
    throw new Error(`project.health ${goQuote(project.health as string)} is not a project health`)
  }
  if (project.priority !== undefined && (project.priority < 0 || project.priority > MAX_PROJECT_PRIORITY_VALUE)) {
    throw new Error(`project.priority must be the numeric level 0..${MAX_PROJECT_PRIORITY_VALUE}`)
  }
  if ((project.parent ?? '') !== '') {
    let parentRepository: string
    try {
      parentRepository = parseProjectCoordinate(project.parent as string).repository
    } catch (error) {
      throw new Error(`project.parent: ${messageOf(error)}`)
    }
    if (parentRepository !== repository) {
      throw new Error(`project.parent names a project outside repository ${repository}`)
    }
  }
  const dependsOn = project.depends_on ?? []
  if (dependsOn.length > MAX_TEMPLATE_PROJECT_DEPENDENCIES) {
    throw new Error(`project.depends_on must contain at most ${MAX_TEMPLATE_PROJECT_DEPENDENCIES} entries`)
  }
  if (dependsOn.length === 0) {
    delete project.depends_on
  } else {
    const dependencies = sortGoStrings(dependsOn)
    dependencies.forEach((coordinate, index) => {
      let dependencyRepository: string
      try {
        dependencyRepository = parseProjectCoordinate(coordinate).repository
      } catch (error) {
        throw new Error(`project.depends_on: ${messageOf(error)}`)
      }
      if (dependencyRepository !== repository) {
        throw new Error(`project.depends_on names a project outside repository ${repository}`)
      }
      if (index > 0 && dependencies[index - 1] === coordinate) {
        throw new Error(`project.depends_on repeats ${goQuote(coordinate)}`)
      }
    })
    project.depends_on = dependencies
  }
  if (project.rollup_policy !== undefined && !isSubprojectRollup(project.rollup_policy)) {
    throw new Error(`project.rollup_policy.subprojects ${goQuote(project.rollup_policy.subprojects)} is unknown`)
  }
  if (
    project.roadmap_rank !== undefined &&
    (project.roadmap_rank < 0 || project.roadmap_rank > MAX_PROJECT_ROADMAP_RANK)
  ) {
    throw new Error(`project.roadmap_rank must be 0..${MAX_PROJECT_ROADMAP_RANK}`)
  }
  return project
}

function isSubprojectRollup(policy: ProjectRollupPolicy): boolean {
  return SUBPROJECT_ROLLUPS.includes(policy.subprojects)
}

function canonicalTemplateIntakeForm(input: TemplateIntakeFormV1): TemplateIntakeFormV1 {
  const source = input.fields ?? []
  if (source.length === 0) {
    throw new Error('intake_form.fields must not be empty')
  }
  if (source.length > MAX_TEMPLATE_FORM_FIELDS) {
    throw new Error(`intake_form.fields must contain at most ${MAX_TEMPLATE_FORM_FIELDS} entries`)
  }
  const fields = stableSortByKey(source)
  const canonical: TemplateFormFieldV1[] = []
  fields.forEach((candidate, index) => {
    const field = canonicalTemplateFormField(candidate)
    if (index > 0 && (fields[index - 1] as TemplateFormFieldV1).key === field.key) {
      throw new Error(`intake_form.fields repeats key ${goQuote(field.key)}`)
    }
    canonical.push(field)
  })
  return { ...input, fields: canonical }
}

/** `sort.SliceStable` by key, compared as UTF-8 bytes. */
function stableSortByKey(fields: readonly TemplateFormFieldV1[]): TemplateFormFieldV1[] {
  return fields
    .map((field, index) => ({ field, index }))
    .sort((left, right) => {
      const byKey = compareGoStrings(left.field.key, right.field.key)
      return byKey !== 0 ? byKey : left.index - right.index
    })
    .map((entry) => entry.field)
}

function canonicalTemplateFormField(input: TemplateFormFieldV1): TemplateFormFieldV1 {
  const field: TemplateFormFieldV1 = { ...input }
  if (!isIntakeFormKey(field.key)) {
    throw new Error(
      `form field key ${goQuote(field.key)} is not a canonical lowercase key no longer than 64 bytes`,
    )
  }
  if (!isTemplateDisplayName(field.name)) {
    throw new Error(
      `form field ${goQuote(field.key)} name must be canonical non-empty UTF-8 no longer than ${MAX_TEMPLATE_NAME_BYTES} bytes`,
    )
  }
  if (!TEMPLATE_FORM_FIELD_TYPES.includes(field.type)) {
    throw new Error(`form field ${goQuote(field.key)} type ${goQuote(field.type)} is unknown`)
  }
  if ((field.required ?? false) && (field.default ?? '') !== '') {
    throw new Error(`form field ${goQuote(field.key)} is required and must not carry a default`)
  }

  const hasMin = (field.min ?? '') !== ''
  const hasMax = (field.max ?? '') !== ''
  // Type-inapplicable constraints are refused rather than ignored: a signer who
  // set max_bytes on a boolean believes something is being enforced.
  switch (field.type) {
    case 'string':
      if (hasMin || hasMax) {
        throw new Error(
          `form field ${goQuote(field.key)} is a string and bounds its length with min_bytes/max_bytes`,
        )
      }
      if (field.min_bytes !== undefined && (field.min_bytes < 0 || field.min_bytes > MAX_TEMPLATE_FORM_VALUE_BYTES)) {
        throw new Error(`form field ${goQuote(field.key)} min_bytes must be 0..${MAX_TEMPLATE_FORM_VALUE_BYTES}`)
      }
      if (field.max_bytes !== undefined && (field.max_bytes < 1 || field.max_bytes > MAX_TEMPLATE_FORM_VALUE_BYTES)) {
        throw new Error(`form field ${goQuote(field.key)} max_bytes must be 1..${MAX_TEMPLATE_FORM_VALUE_BYTES}`)
      }
      if (field.min_bytes !== undefined && field.max_bytes !== undefined && field.min_bytes > field.max_bytes) {
        throw new Error(`form field ${goQuote(field.key)} min_bytes exceeds max_bytes`)
      }
      break
    case 'integer': {
      if (field.min_bytes !== undefined || field.max_bytes !== undefined) {
        throw new Error(`form field ${goQuote(field.key)} is an integer and bounds its value with min/max`)
      }
      const minimum = hasMin ? parseCanonicalInt64(field.min as string) : undefined
      const maximum = hasMax ? parseCanonicalInt64(field.max as string) : undefined
      if (hasMin && minimum === undefined) {
        throw new Error(`form field ${goQuote(field.key)} min must be a canonical decimal integer`)
      }
      if (hasMax && maximum === undefined) {
        throw new Error(`form field ${goQuote(field.key)} max must be a canonical decimal integer`)
      }
      if (minimum !== undefined && maximum !== undefined && minimum > maximum) {
        throw new Error(`form field ${goQuote(field.key)} min exceeds max`)
      }
      break
    }
    case 'boolean':
      if (
        field.min_bytes !== undefined ||
        field.max_bytes !== undefined ||
        hasMin ||
        hasMax ||
        (field.enum ?? []).length > 0
      ) {
        throw new Error(
          `form field ${goQuote(field.key)} is a boolean and admits no enum or bounds; it already has exactly two values`,
        )
      }
      break
    case 'date':
      if (field.min_bytes !== undefined || field.max_bytes !== undefined) {
        throw new Error(`form field ${goQuote(field.key)} is a date and bounds its value with min/max`)
      }
      if (hasMin) {
        try {
          parseTemplateDate(field.min as string)
        } catch (error) {
          throw new Error(`form field ${goQuote(field.key)} min: ${messageOf(error)}`)
        }
      }
      if (hasMax) {
        try {
          parseTemplateDate(field.max as string)
        } catch (error) {
          throw new Error(`form field ${goQuote(field.key)} max: ${messageOf(error)}`)
        }
      }
      if (hasMin && hasMax && (field.min as string) > (field.max as string)) {
        throw new Error(`form field ${goQuote(field.key)} min is later than max`)
      }
      break
    default:
      break
  }

  const enumeration = field.enum ?? []
  if (enumeration.length > 0) {
    if (field.type !== 'string' && field.type !== 'integer') {
      throw new Error(`form field ${goQuote(field.key)} type ${goQuote(field.type)} admits no enum`)
    }
    if (hasMin || hasMax || field.min_bytes !== undefined || field.max_bytes !== undefined) {
      throw new Error(
        `form field ${goQuote(field.key)} closes its values with an enum and must not also carry bounds`,
      )
    }
    if (enumeration.length > MAX_TEMPLATE_FORM_ENUM_VALUES) {
      throw new Error(
        `form field ${goQuote(field.key)} enum must contain at most ${MAX_TEMPLATE_FORM_ENUM_VALUES} values`,
      )
    }
    const values = sortGoStrings(enumeration)
    const bare: TemplateFormFieldV1 = { key: field.key, name: field.name, type: field.type }
    values.forEach((value, index) => {
      if (index > 0 && values[index - 1] === value) {
        throw new Error(`form field ${goQuote(field.key)} enum repeats ${goQuote(value)}`)
      }
      try {
        validateTemplateFormAnswer(bare, value)
      } catch (error) {
        throw new Error(`form field ${goQuote(field.key)} enum value ${goQuote(value)} ${messageOf(error)}`)
      }
    })
    field.enum = values
  } else {
    delete field.enum
  }

  if ((field.default ?? '') !== '') {
    try {
      validateTemplateFormAnswer(field, field.default as string)
    } catch (error) {
      throw new Error(`form field ${goQuote(field.key)} default ${messageOf(error)}`)
    }
  }
  return field
}

function canonicalTemplateIdentifierSet(
  name: string,
  input: readonly string[] | undefined,
  limit: number,
): string[] | undefined {
  const source = input ?? []
  if (source.length === 0) {
    return undefined
  }
  if (source.length > limit) {
    throw new Error(`${name} must contain at most ${limit} entries`)
  }
  const values = sortGoStrings(source)
  values.forEach((value, index) => {
    if (!isTemplateIdentifier(value)) {
      throw new Error(`${name} value ${goQuote(value)} is not a canonical lowercase identifier`)
    }
    if (index > 0 && values[index - 1] === value) {
      throw new Error(`${name} repeats ${goQuote(value)}`)
    }
  })
  return values
}

// ---------------------------------------------------------------------------
// Title substitution
// ---------------------------------------------------------------------------

/** Reports whether a pattern is a legal member of the frozen language. */
export function validateTemplateTitlePattern(pattern: string): void {
  if (!isTemplateText(pattern, MAX_TEMPLATE_TITLE_PATTERN_BYTES)) {
    throw new Error(
      `title_pattern must be canonical non-empty UTF-8 no longer than ${MAX_TEMPLATE_TITLE_PATTERN_BYTES} bytes`,
    )
  }
  for (let index = 0; index < pattern.length; index += 1) {
    if (pattern[index] !== '$') {
      continue
    }
    if (index + 1 >= pattern.length || pattern[index + 1] !== '{') {
      // A lone `$` is ordinary text. Only `${` opens a token.
      continue
    }
    const end = pattern.indexOf('}', index)
    if (end < 0) {
      throw new Error('title_pattern has an unclosed substitution token')
    }
    const token = pattern.slice(index, end + 1)
    if (!TEMPLATE_TITLE_TOKENS.includes(token)) {
      throw new Error(`title_pattern names unknown substitution token ${goQuote(token)}`)
    }
    index = end
  }
}

/** Reports whether a pattern names any occurrence token. */
export function titlePatternUsesOccurrence(pattern: string): boolean {
  return TEMPLATE_TITLE_TOKENS.some((token) => pattern.includes(token))
}

/**
 * Exactly one non-recursive pass. A value that itself looks like a token is
 * inserted literally and never re-scanned.
 */
export function expandTemplateTitlePattern(pattern: string, values: ReadonlyMap<string, string>): string {
  validateTemplateTitlePattern(pattern)
  let expanded = ''
  for (let index = 0; index < pattern.length; index += 1) {
    if (pattern[index] !== '$' || index + 1 >= pattern.length || pattern[index + 1] !== '{') {
      expanded += pattern[index]
      continue
    }
    const end = pattern.indexOf('}', index)
    const token = pattern.slice(index, end + 1)
    const value = values.get(token)
    if (value === undefined) {
      throw new Error(`title_pattern names ${token} but no occurrence context was supplied`)
    }
    expanded += value
    index = end
  }
  if (!isTemplateText(expanded, MAX_TEMPLATE_TITLE_PATTERN_BYTES)) {
    throw new Error(
      `expanded title is not canonical non-empty UTF-8 no longer than ${MAX_TEMPLATE_TITLE_PATTERN_BYTES} bytes`,
    )
  }
  return expanded
}

// ---------------------------------------------------------------------------
// Form answers
// ---------------------------------------------------------------------------

/**
 * Whether one raw string answer satisfies one typed field definition.
 *
 * Every intake answer is a string on the wire, so this is the one place a type
 * becomes a rule -- which is what keeps a definition checkable by a
 * relay-direct client that never saw this repository.
 */
export function validateTemplateFormAnswer(field: TemplateFormFieldV1, value: string): void {
  switch (field.type) {
    case 'string': {
      if (!isTemplateText(value, MAX_TEMPLATE_FORM_VALUE_BYTES)) {
        throw new Error(
          `must be canonical non-empty UTF-8 no longer than ${MAX_TEMPLATE_FORM_VALUE_BYTES} bytes`,
        )
      }
      if (field.min_bytes !== undefined && goByteLength(value) < field.min_bytes) {
        throw new Error(`must be at least ${field.min_bytes} bytes`)
      }
      if (field.max_bytes !== undefined && goByteLength(value) > field.max_bytes) {
        throw new Error(`must be at most ${field.max_bytes} bytes`)
      }
      break
    }
    case 'integer': {
      const number = parseCanonicalInt64(value)
      if (number === undefined) {
        throw new Error('must be a canonical decimal integer')
      }
      if ((field.min ?? '') !== '') {
        const minimum = parseCanonicalInt64(field.min as string) ?? 0n
        if (number < minimum) {
          throw new Error(`must be at least ${field.min as string}`)
        }
      }
      if ((field.max ?? '') !== '') {
        const maximum = parseCanonicalInt64(field.max as string) ?? 0n
        if (number > maximum) {
          throw new Error(`must be at most ${field.max as string}`)
        }
      }
      break
    }
    case 'boolean':
      if (value !== 'true' && value !== 'false') {
        throw new Error('must be exactly true or false')
      }
      break
    case 'date':
      if (!isTemplateDate(value)) {
        throw new Error('must be a strict YYYY-MM-DD calendar date')
      }
      if ((field.min ?? '') !== '' && value < (field.min as string)) {
        throw new Error(`must not be earlier than ${field.min as string}`)
      }
      if ((field.max ?? '') !== '' && value > (field.max as string)) {
        throw new Error(`must not be later than ${field.max as string}`)
      }
      break
    default:
      throw new Error(`unknown field type ${goQuote(field.type)}`)
  }
  const enumeration = field.enum ?? []
  if (enumeration.length > 0 && !enumeration.includes(value)) {
    throw new Error(`must be one of the ${enumeration.length} enumerated values`)
  }
}

// ---------------------------------------------------------------------------
// Exact template provenance carried on a task
// ---------------------------------------------------------------------------

const BASE64URL = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_'
const utf8Encoder = new TextEncoder()
const utf8Decoder = new TextDecoder('utf-8', { fatal: true })

function base64RawUrlEncode(value: string): string {
  const bytes = utf8Encoder.encode(value)
  let out = ''
  for (let index = 0; index < bytes.length; index += 3) {
    const first = bytes[index] as number
    const second = index + 1 < bytes.length ? (bytes[index + 1] as number) : undefined
    const third = index + 2 < bytes.length ? (bytes[index + 2] as number) : undefined
    out += BASE64URL[first >> 2] as string
    out += BASE64URL[((first & 0x03) << 4) | ((second ?? 0) >> 4)] as string
    if (second === undefined) {
      break
    }
    out += BASE64URL[((second & 0x0f) << 2) | ((third ?? 0) >> 6)] as string
    if (third === undefined) {
      break
    }
    out += BASE64URL[third & 0x3f] as string
  }
  return out
}

function base64RawUrlDecode(value: string): string {
  const bytes: number[] = []
  let accumulator = 0
  let bits = 0
  for (const character of value) {
    const digit = BASE64URL.indexOf(character)
    if (digit < 0) {
      throw new Error('illegal base64 data')
    }
    accumulator = (accumulator << 6) | digit
    bits += 6
    if (bits >= 8) {
      bits -= 8
      bytes.push((accumulator >> bits) & 0xff)
    }
  }
  return utf8Decoder.decode(new Uint8Array(bytes))
}

/**
 * Encodes an exact template coordinate and event ID as the single atomic value a
 * task's `template_id` carries.
 *
 * The coordinate is base64url encoded because it contains colons: an unencoded
 * coordinate and a delimiter would be ambiguous the first time a scope nested
 * another coordinate, which every team-scoped template does.
 */
export function buildTemplateTaskReference(coordinate: string, eventId: string): string {
  try {
    parseTemplateCoordinate(coordinate)
  } catch (error) {
    throw new Error(`template reference coordinate: ${messageOf(error)}`)
  }
  if (!isLowerHexId(eventId)) {
    throw new Error('template reference event ID must be a lowercase event ID')
  }
  const reference = `${TEMPLATE_TASK_REFERENCE_PREFIX_V1}${base64RawUrlEncode(coordinate)}:${eventId}`
  if (goByteLength(reference) > MAX_FORMULA_FIELD_BYTES) {
    throw new Error(`template reference exceeds ${MAX_FORMULA_FIELD_BYTES} bytes`)
  }
  return reference
}

export interface TemplateTaskReference {
  readonly coordinate: string
  readonly eventId: string
}

/**
 * Decodes an exact template reference, refusing anything that is not one --
 * including a legacy opaque `template_id`. A caller asking for a revision is
 * entitled to a revision or an error, never a guess.
 */
export function parseTemplateTaskReference(value: string): TemplateTaskReference {
  if (!value.startsWith(TEMPLATE_TASK_REFERENCE_PREFIX_V1)) {
    throw new Error(`value is not a ${TEMPLATE_TASK_REFERENCE_PREFIX_V1} template reference`)
  }
  const body = value.slice(TEMPLATE_TASK_REFERENCE_PREFIX_V1.length)
  const separator = body.indexOf(':')
  if (separator < 0) {
    throw new Error('template reference must carry an encoded coordinate and an event ID')
  }
  const encoded = body.slice(0, separator)
  const eventId = body.slice(separator + 1)
  if (eventId.includes(':')) {
    throw new Error('template reference must carry exactly one event ID')
  }
  let coordinate: string
  try {
    coordinate = base64RawUrlDecode(encoded)
  } catch (error) {
    throw new Error(`template reference coordinate is not canonical base64url: ${messageOf(error)}`)
  }
  try {
    parseTemplateCoordinate(coordinate)
  } catch (error) {
    throw new Error(`template reference coordinate: ${messageOf(error)}`)
  }
  if (!isLowerHexId(eventId)) {
    throw new Error('template reference event ID must be a lowercase event ID')
  }
  // The round trip is what makes the encoding canonical: base64url admits
  // non-minimal spellings of the same bytes, and two spellings of one reference
  // would be two provenance values for one revision.
  if (buildTemplateTaskReference(coordinate, eventId) !== value) {
    throw new Error('template reference is not canonically encoded')
  }
  return { coordinate, eventId }
}

/** Whether a task's `template_id` claims to be an exact template reference. */
export function isTemplateTaskReference(value: string): boolean {
  return value.startsWith(TEMPLATE_TASK_REFERENCE_PREFIX_V1)
}
