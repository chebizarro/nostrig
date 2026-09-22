import {
  assertPolicyCoordinate,
  assertRepositoryCoordinate,
  coordinateParts,
  isLowerHex,
  isTeamPolicyIdentifier,
  KIND_COLLABORATION_ENTITY,
  parseDValue,
  parseProjectCoordinate,
  parseTeamCoordinate,
  teamAnchorRepository,
  utf8Length,
} from '../protocol/coordinates'
import { compareGoStrings, encodeGoJson } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import type { JsonValue } from '../wire/types'
import {
  MAX_NOTIFICATION_CANDIDATES,
  MAX_NOTIFICATION_MUTES,
  MAX_NOTIFICATION_PROJECT_FOLLOWS,
  MAX_NOTIFICATION_RECIPIENTS,
  MAX_NOTIFICATION_ROUTES,
  MAX_NOTIFICATION_RULE_FILTERS,
  MAX_NOTIFICATION_SCHEDULE_MINUTE,
  MAX_NOTIFICATION_TARGET_REF_BYTES,
  MAX_NOTIFICATION_TASK_SUBSCRIPTIONS,
  NOTIFICATION_CHANNELS,
  NOTIFICATION_EVALUATOR_REVISION_V1,
  NOTIFICATION_IDEMPOTENCY_FRAMING_V1,
  NOTIFICATION_RULES,
  NOTIFICATION_SOURCE_TYPES,
  SCHEMA_MEMBERSHIP_DELTA_V1,
  SCHEMA_NOTIFICATION_DERIVATION_V1,
  SCHEMA_NOTIFICATION_EVALUATION_V1,
  SCHEMA_NOTIFICATION_PREFERENCES_V1,
  type EvaluationInput,
  type GrantTransition,
  type MembershipDelta,
  type MembershipSide,
  type NotificationCandidate,
  type NotificationChannel,
  type NotificationDerivationEvidence,
  type NotificationEvaluation,
  type NotificationEvaluationEvidence,
  type NotificationEvaluationResult,
  type NotificationFacts,
  type NotificationMute,
  type NotificationPreferences,
  type NotificationRoute,
  type NotificationRule,
  type NotificationRulePins,
  type NotificationSchedule,
  type NotificationSourcePin,
  type NotificationSubjectType,
  type NotificationViewTransition,
  type ProjectHealthFact,
  type RecipientFacts,
  type SourceEvent,
  type TaskTransition,
  type ViewTransitionFact,
  type Visibility,
} from './types'

const REASON_FACTS_INCOMPLETE = 'facts-incomplete'
const REASON_SOURCE_UNAUTHORIZED = 'source-unauthorized'
const REASON_SOURCE_FACTS_INCOMPLETE = 'source-facts-incomplete'
const REASON_RECIPIENT_FACTS_MISSING = 'recipient-facts-missing'
const REASON_VISIBILITY_INCOMPLETE = 'visibility-incomplete'
const REASON_VIEW_EVIDENCE_MISMATCHED = 'view-evidence-mismatched'
const REASON_CANDIDATE_OVERFLOW = 'candidate-overflow'

const OMIT_SELF = 'self-notification'
const OMIT_NOT_VISIBLE = 'recipient-cannot-read-source'
const OMIT_PREFERENCES_DISABLED = 'preferences-disabled'
const OMIT_MUTED = 'muted'
const OMIT_ROUTE_DISABLED = 'route-disabled'
const OMIT_NO_MATCHING_ROUTE = 'no-matching-route'
const OMIT_SCHEDULE_PAUSED = 'schedule-paused'
const OMIT_SCHEDULE_NOT_SUPPORTED = 'schedule-not-supported'
const OMIT_UNSUPPORTED_TARGET = 'unsupported-subscription-target'

interface ViewPins {
  readonly coordinate: string
  readonly eventId: string
  readonly intentEventId: string
  readonly deltaDigest: string
  readonly transition?: NotificationViewTransition
}

interface Match {
  readonly rule: NotificationRule
  readonly recipient: string
  readonly subjectType: NotificationSubjectType
  readonly subject: string
  readonly team: string
  readonly muteTask: string
  readonly muteProject: string
  readonly muteView: string
  readonly view: ViewPins
  readonly unsupportedTarget: boolean
}

const EMPTY_VIEW: ViewPins = { coordinate: '', eventId: '', intentEventId: '', deltaDigest: '' }

function asJson(value: unknown): JsonValue {
  return value as JsonValue
}

function digestJson(value: unknown): string {
  return sha256HexOfString(encodeGoJson(asJson(value)))
}

function compare(left: string, right: string): number {
  return compareGoStrings(left, right)
}

function sortedUnique(values: readonly string[], collection = 'collection'): string[] {
  if (values.length === 0) return []
  const out = [...values].sort(compare)
  for (let index = 0; index < out.length; index += 1) {
    const value = out[index] as string
    if (value.length === 0) throw new Error(`${collection} contains an empty value`)
    if (index > 0 && out[index - 1] === value) throw new Error(`${collection} repeats ${JSON.stringify(value)}`)
  }
  return out
}

function validTaskIdentifier(value: string): boolean {
  if (value.length === 0 || utf8Length(value) > 256 || value.trim() !== value || /[\0\r\n]/.test(value)) return false
  for (let index = 0; index < value.length; index += 1) {
    const code = value.charCodeAt(index)
    if (code >= 0xd800 && code <= 0xdbff) {
      const next = value.charCodeAt(index + 1)
      if (next < 0xdc00 || next > 0xdfff) return false
      index += 1
    } else if (code >= 0xdc00 && code <= 0xdfff) {
      return false
    }
  }
  return true
}

function opaqueReference(value: string, maxBytes: number): boolean {
  if (value.length === 0 || utf8Length(value) > maxBytes) return false
  for (let index = 0; index < value.length; index += 1) {
    const character = value[index] as string
    if (/[a-z0-9]/.test(character)) continue
    if (character === '.' || character === '_' || character === '-' || character === '/') {
      if (index === 0) return false
      continue
    }
    return false
  }
  return true
}

function assertSavedViewCoordinate(value: string): string {
  const { kind, author, d } = coordinateParts(value)
  if (kind !== KIND_COLLABORATION_ENTITY) throw new Error('saved view coordinate must use kind 30910')
  if (!isLowerHex(author, 32)) throw new Error('view coordinate owner must be a lowercase public key')
  const parsed = parseDValue(d)
  if (parsed.namespace !== 'view') throw new Error('saved view coordinate must use the view namespace')
  const separator = parsed.id.indexOf('.')
  if (separator < 1 || !isTeamPolicyIdentifier(parsed.id.slice(separator + 1))) {
    throw new Error('view coordinate id must be canonically composed')
  }
  const scope = parsed.id.slice(0, separator)
  if (scope === 'team') return teamAnchorRepository(parsed.scope)
  if (scope !== 'personal' && scope !== 'repository') {
    throw new Error('view scope must be personal, team, or repository')
  }
  return assertRepositoryCoordinate(parsed.scope)
}

function copyVisibility(value: Visibility): Visibility {
  return {
    readable: value.readable,
    complete: value.complete,
    reason: value.reason === undefined || value.reason === '' ? undefined : value.reason,
  }
}

function copyMembershipSide(value: MembershipSide): MembershipSide {
  return {
    generation_id: value.generation_id,
    evaluated_at: value.evaluated_at,
    input_digest: value.input_digest,
    result_digest: value.result_digest,
    task_count: value.task_count,
    match_count: value.match_count,
  }
}

function canonicalMembershipDelta(value: MembershipDelta): MembershipDelta {
  return {
    schema: value.schema,
    repository: value.repository,
    view_coordinate: value.view_coordinate,
    view_event_id: value.view_event_id,
    view_digest: value.view_digest,
    time_zone: value.time_zone,
    from: copyMembershipSide(value.from),
    to: copyMembershipSide(value.to),
    entered: [...value.entered],
    left: [...value.left],
    unchanged: value.unchanged,
    digest: value.digest,
  }
}

function canonicalTask(value: TaskTransition): TaskTransition {
  return {
    task_id: value.task_id,
    complete: value.complete,
    reason: value.reason === undefined || value.reason === '' ? undefined : value.reason,
    assignee_before: value.assignee_before === undefined || value.assignee_before === '' ? undefined : value.assignee_before,
    assignee_after: value.assignee_after === undefined || value.assignee_after === '' ? undefined : value.assignee_after,
  }
}

function canonicalProjectHealth(value: ProjectHealthFact): ProjectHealthFact {
  return { project: value.project, project_event_id: value.project_event_id }
}

function canonicalGrant(value: GrantTransition): GrantTransition {
  return {
    grant_id: value.grant_id,
    team: value.team,
    principal: value.principal,
    changed: value.changed,
    complete: value.complete,
    reason: value.reason === undefined || value.reason === '' ? undefined : value.reason,
  }
}

function canonicalSourceEvent(input: SourceEvent, repository: string): SourceEvent {
  if (!(NOTIFICATION_SOURCE_TYPES as readonly string[]).includes(input.type)) {
    throw new Error(`source.type ${JSON.stringify(input.type)} is unknown`)
  }
  if (!isLowerHex(input.event_id, 32)) throw new Error('source.event_id must be a lowercase event ID')
  if (!Number.isSafeInteger(input.created_at) || input.created_at <= 0) throw new Error('source.created_at must be positive')
  if (!isLowerHex(input.signer, 32) || !isLowerHex(input.actor_root, 32)) {
    throw new Error('source.signer and source.actor_root must be lowercase public keys')
  }
  const team = input.team ?? ''
  if (team.length !== 0) {
    parseTeamCoordinate(team)
    if (teamAnchorRepository(team) !== repository) {
      throw new Error(`source.team is not anchored in repository ${repository}`)
    }
  }

  const bodies = [input.task, input.comment, input.project_health, input.grant].filter((value) => value !== undefined)
  if (bodies.length !== 1) throw new Error(`source must carry exactly one typed body, found ${bodies.length}`)

  let task: TaskTransition | undefined
  let comment: SourceEvent['comment']
  let projectHealth: ProjectHealthFact | undefined
  let grant: GrantTransition | undefined
  switch (input.type) {
    case 'task-operation':
      if (input.task === undefined) throw new Error('a task-operation source must carry task facts')
      if (!validTaskIdentifier(input.task.task_id)) throw new Error('source.task.task_id must be a canonical task identifier')
      if (input.task.assignee_before !== undefined && input.task.assignee_before !== '' && !isLowerHex(input.task.assignee_before, 32)) {
        throw new Error('source.task.assignee_before must be a lowercase root principal')
      }
      if (input.task.assignee_after !== undefined && input.task.assignee_after !== '' && !isLowerHex(input.task.assignee_after, 32)) {
        throw new Error('source.task.assignee_after must be a lowercase root principal')
      }
      task = canonicalTask(input.task)
      break
    case 'comment-operation':
      if (input.comment === undefined) throw new Error('a comment-operation source must carry comment facts')
      if (!validTaskIdentifier(input.comment.task_id)) throw new Error('source.comment.task_id must be a canonical task identifier')
      if (!(['create', 'edit', 'delete'] as readonly string[]).includes(input.comment.action) ||
          !(['comment', 'note'] as readonly string[]).includes(input.comment.mode)) {
        throw new Error('source.comment action and mode must be known')
      }
      comment = { task_id: input.comment.task_id, action: input.comment.action, mode: input.comment.mode }
      break
    case 'project-health-operation':
      if (input.project_health === undefined) throw new Error('a project-health-operation source must carry project health facts')
      if (parseProjectCoordinate(input.project_health.project).repository !== repository) {
        throw new Error(`source.project_health.project is not anchored in repository ${repository}`)
      }
      if (!isLowerHex(input.project_health.project_event_id, 32)) {
        throw new Error('source.project_health.project_event_id must be a lowercase event ID')
      }
      projectHealth = canonicalProjectHealth(input.project_health)
      break
    case 'security-operation':
      if (input.grant === undefined) throw new Error('a security-operation source must carry grant facts')
      if (!isLowerHex(input.grant.grant_id, 32)) throw new Error('source.grant.grant_id must be a lowercase event ID')
      if (!isLowerHex(input.grant.principal, 32)) throw new Error('source.grant.principal must be a lowercase root principal')
      parseTeamCoordinate(input.grant.team)
      grant = canonicalGrant(input.grant)
      break
  }

  return {
    type: input.type,
    event_id: input.event_id,
    created_at: input.created_at,
    signer: input.signer,
    actor_root: input.actor_root,
    authorized: input.authorized,
    team: team.length === 0 ? undefined : team,
    task,
    comment,
    project_health: projectHealth,
    grant,
  }
}

function canonicalRuleFilter(input: readonly NotificationRule[] | undefined): NotificationRule[] {
  const values = input ?? []
  if (values.length > MAX_NOTIFICATION_RULE_FILTERS) {
    throw new Error(`rule filter exceeds ${MAX_NOTIFICATION_RULE_FILTERS} rules`)
  }
  const rules = [...values].sort(compare)
  for (let index = 0; index < rules.length; index += 1) {
    const rule = rules[index] as NotificationRule
    if (!(NOTIFICATION_RULES as readonly string[]).includes(rule)) throw new Error(`unknown notification rule ${JSON.stringify(rule)}`)
    if (index > 0 && rules[index - 1] === rule) throw new Error(`rule ${JSON.stringify(rule)} is repeated`)
  }
  return rules
}

function canonicalSchedule(input: NotificationSchedule): NotificationSchedule {
  if (!(['immediate', 'paused', 'daily', 'weekly'] as readonly string[]).includes(input.mode)) {
    throw new Error('mode must be one of immediate, paused, daily, or weekly')
  }
  const timeZone = input.time_zone ?? ''
  const weekday = input.weekday ?? ''
  if (input.mode === 'immediate' || input.mode === 'paused') {
    if (timeZone !== '' || input.minute !== undefined || weekday !== '') {
      throw new Error(`mode ${JSON.stringify(input.mode)} forbids time_zone, minute, and weekday`)
    }
  } else {
    if (timeZone.length === 0) throw new Error('time_zone: time_zone is required')
    if (timeZone.trim() !== timeZone) throw new Error('time_zone: time_zone must not carry surrounding whitespace')
    if (timeZone === 'Local') throw new Error("time_zone: time_zone must name an IANA zone, not the reader's local zone")
    try {
      new Intl.DateTimeFormat('en-US', { timeZone })
    } catch {
      throw new Error(`time_zone: time_zone ${JSON.stringify(timeZone)} is not a known IANA zone`)
    }
    if (!Number.isInteger(input.minute) || (input.minute as number) < 0 || (input.minute as number) > MAX_NOTIFICATION_SCHEDULE_MINUTE) {
      throw new Error(`minute must be 0..${MAX_NOTIFICATION_SCHEDULE_MINUTE}`)
    }
    if (input.mode === 'weekly') {
      if (!(['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun'] as readonly string[]).includes(weekday)) {
        throw new Error('a weekly schedule must name a weekday')
      }
    } else if (weekday !== '') {
      throw new Error('a daily schedule forbids a weekday')
    }
  }
  return {
    mode: input.mode,
    time_zone: timeZone === '' ? undefined : timeZone,
    minute: input.minute,
    weekday: weekday === '' ? undefined : input.weekday,
  }
}

function canonicalRoutes(input: readonly NotificationRoute[] | undefined): NotificationRoute[] {
  const values = input ?? []
  if (values.length > MAX_NOTIFICATION_ROUTES) throw new Error(`routes exceed ${MAX_NOTIFICATION_ROUTES}`)
  const routes = values.map((inputRoute): NotificationRoute => {
    if (!(NOTIFICATION_CHANNELS as readonly string[]).includes(inputRoute.channel)) {
      throw new Error(`route channel ${JSON.stringify(inputRoute.channel)} is unknown`)
    }
    const target = inputRoute.target_ref ?? ''
    if (inputRoute.channel === 'inbox') {
      if (target !== '') throw new Error('route channel "inbox" addresses the owner and forbids a target_ref')
    } else if (!opaqueReference(target, MAX_NOTIFICATION_TARGET_REF_BYTES)) {
      throw new Error(`route channel ${JSON.stringify(inputRoute.channel)} requires an opaque lowercase target_ref no longer than ${MAX_NOTIFICATION_TARGET_REF_BYTES} bytes`)
    }
    const rules = canonicalRuleFilter(inputRoute.rules)
    return {
      channel: inputRoute.channel,
      target_ref: target === '' ? undefined : target,
      enabled: inputRoute.enabled,
      rules: rules.length === 0 ? undefined : rules,
      schedule: canonicalSchedule(inputRoute.schedule),
    }
  }).sort((left, right) => compare(left.channel, right.channel) || compare(left.target_ref ?? '', right.target_ref ?? ''))
  for (let index = 1; index < routes.length; index += 1) {
    const previous = routes[index - 1] as NotificationRoute
    const current = routes[index] as NotificationRoute
    if (previous.channel === current.channel && (previous.target_ref ?? '') === (current.target_ref ?? '')) {
      throw new Error(`route ${current.channel} is declared twice`)
    }
  }
  return routes
}

function canonicalMutes(input: readonly NotificationMute[] | undefined): NotificationMute[] {
  const values = input ?? []
  if (values.length > MAX_NOTIFICATION_MUTES) throw new Error(`mutes exceed ${MAX_NOTIFICATION_MUTES}`)
  const mutes = values.map((inputMute): NotificationMute => {
    const subject = inputMute.subject ?? ''
    switch (inputMute.subject_type) {
      case 'all':
        if (subject !== '') throw new Error('an all mute forbids a subject')
        break
      case 'task':
        if (!validTaskIdentifier(subject)) throw new Error('a task mute subject must be a canonical task identifier')
        break
      case 'project':
        parseProjectCoordinate(subject)
        break
      case 'view':
        assertSavedViewCoordinate(subject)
        break
      case 'team':
        parseTeamCoordinate(subject)
        break
      case 'actor':
        if (!isLowerHex(subject, 32)) throw new Error('an actor mute subject must be a lowercase public key')
        break
      default:
        throw new Error(`mute subject_type ${JSON.stringify(inputMute.subject_type)} is unknown`)
    }
    const rules = canonicalRuleFilter(inputMute.rules)
    return {
      subject_type: inputMute.subject_type,
      subject: subject === '' ? undefined : subject,
      rules: rules.length === 0 ? undefined : rules,
    }
  }).sort((left, right) =>
    compare(left.subject_type, right.subject_type) ||
    compare(left.subject ?? '', right.subject ?? '') ||
    compare((left.rules ?? []).join(','), (right.rules ?? []).join(',')),
  )
  for (let index = 1; index < mutes.length; index += 1) {
    if (encodeGoJson(asJson(mutes[index - 1])) === encodeGoJson(asJson(mutes[index]))) {
      throw new Error(`mute ${(mutes[index] as NotificationMute).subject_type} is declared twice`)
    }
  }
  return mutes
}

/** Validates and deterministically orders one signed or virtual preference revision. */
export function canonicalNotificationPreferences(input: NotificationPreferences): NotificationPreferences {
  if (input.schema !== SCHEMA_NOTIFICATION_PREFERENCES_V1) {
    throw new Error(`notification preferences schema must be ${SCHEMA_NOTIFICATION_PREFERENCES_V1}`)
  }
  if (input.action !== 'set') throw new Error('action must be set')
  assertRepositoryCoordinate(input.repository)
  assertPolicyCoordinate(input.policy, input.repository)
  if (!isLowerHex(input.policy_event_id, 32)) throw new Error('policy_event_id must be a lowercase event ID')
  if (!isLowerHex(input.owner, 32)) throw new Error('owner must be a lowercase public key')
  const previousEventId = input.previous_event_id ?? ''
  if (previousEventId !== '' && !isLowerHex(previousEventId, 32)) {
    throw new Error('previous_event_id must be a lowercase event ID')
  }
  const routes = canonicalRoutes(input.routes)
  if (input.enabled && routes.length === 0) throw new Error('enabled preferences must declare at least one route')
  const mutes = canonicalMutes(input.mutes)
  const subscriptions = sortedUnique(input.task_subscriptions ?? [], 'task_subscriptions')
  if (subscriptions.length > MAX_NOTIFICATION_TASK_SUBSCRIPTIONS) {
    throw new Error(`task_subscriptions exceed ${MAX_NOTIFICATION_TASK_SUBSCRIPTIONS}`)
  }
  for (const subscription of subscriptions) {
    if (!validTaskIdentifier(subscription)) throw new Error(`task_subscriptions: ${JSON.stringify(subscription)} is not a canonical task identifier`)
  }
  const follows = sortedUnique(input.project_follows ?? [], 'project_follows')
  if (follows.length > MAX_NOTIFICATION_PROJECT_FOLLOWS) {
    throw new Error(`project_follows exceed ${MAX_NOTIFICATION_PROJECT_FOLLOWS}`)
  }
  for (const follow of follows) {
    if (parseProjectCoordinate(follow).repository !== input.repository) {
      throw new Error(`project follow ${follow} is not anchored in repository ${input.repository}`)
    }
  }
  return {
    schema: input.schema,
    repository: input.repository,
    owner: input.owner,
    action: input.action,
    policy: input.policy,
    policy_event_id: input.policy_event_id,
    previous_event_id: previousEventId === '' ? undefined : previousEventId,
    enabled: input.enabled,
    routes: routes.length === 0 ? undefined : routes,
    mutes: mutes.length === 0 ? undefined : mutes,
    task_subscriptions: subscriptions.length === 0 ? undefined : subscriptions,
    project_follows: follows.length === 0 ? undefined : follows,
  }
}

export function defaultNotificationPreferences(
  repository: string,
  owner: string,
  policy: string,
  policyEventId: string,
): NotificationPreferences {
  return canonicalNotificationPreferences({
    schema: SCHEMA_NOTIFICATION_PREFERENCES_V1,
    repository,
    owner,
    action: 'set',
    policy,
    policy_event_id: policyEventId,
    enabled: true,
    routes: [{ channel: 'inbox', enabled: true, schedule: { mode: 'immediate' } }],
  })
}

export function notificationPreferencesDigest(preferences: NotificationPreferences): string {
  return digestJson(canonicalNotificationPreferences(preferences))
}

function validateViewTransition(input: ViewTransitionFact, repository: string): ViewTransitionFact {
  if (!isLowerHex(input.owner, 32)) throw new Error('view transition owner must be a lowercase public key')
  if (!isLowerHex(input.intent_event_id, 32)) throw new Error('view transition intent_event_id must be a lowercase event ID')
  if (!isLowerHex(input.view_event_id, 32)) throw new Error('view transition view_event_id must be a lowercase event ID')
  if (assertSavedViewCoordinate(input.view_coordinate) !== repository) {
    throw new Error(`view transition ${input.view_coordinate} is not anchored in repository ${repository}`)
  }
  if (input.target_type !== 'principal' && input.target_type !== 'slack-channel') {
    throw new Error(`view transition target_type ${JSON.stringify(input.target_type)} is unknown`)
  }
  const channelRef = input.channel_ref ?? ''
  if (input.target_type === 'slack-channel') {
    if (!opaqueReference(channelRef, 128)) throw new Error('view transition channel_ref must be an opaque lowercase reference')
  } else if (channelRef !== '') {
    throw new Error('a principal view subscription forbids a channel_ref')
  }
  const delta = canonicalMembershipDelta(input.delta)
  if (delta.schema !== SCHEMA_MEMBERSHIP_DELTA_V1) {
    throw new Error(`view transition delta schema must be ${SCHEMA_MEMBERSHIP_DELTA_V1}`)
  }
  if (delta.repository !== repository) throw new Error('view transition delta is for another repository')
  if (delta.view_coordinate !== input.view_coordinate) throw new Error('view transition delta names another view')
  if (delta.view_event_id !== input.view_event_id) {
    throw new Error('view transition delta was computed against another view revision')
  }
  if (!isLowerHex(delta.digest, 32)) throw new Error('view transition delta digest must be a lowercase digest')
  for (const [name, ids] of [['entered', delta.entered], ['left', delta.left]] as const) {
    const sorted = sortedUnique(ids)
    if (sorted.length !== ids.length || sorted.some((id, index) => id !== ids[index])) {
      throw new Error(`view transition delta ${name} is not canonically ordered`)
    }
    for (const id of ids) {
      if (!validTaskIdentifier(id)) {
        throw new Error(`view transition delta ${name} contains a non-canonical task identifier`)
      }
    }
  }
  return {
    owner: input.owner,
    intent_event_id: input.intent_event_id,
    view_coordinate: input.view_coordinate,
    view_event_id: input.view_event_id,
    target_type: input.target_type,
    channel_ref: channelRef === '' ? undefined : channelRef,
    delta,
  }
}

function canonicalFacts(input: NotificationFacts, repository: string): NotificationFacts {
  const reasons = sortedUnique(input.reasons ?? [], 'facts.reasons')
  const inputRecipients = input.recipients ?? []
  if (inputRecipients.length > MAX_NOTIFICATION_RECIPIENTS) {
    throw new Error(`facts.recipients exceed ${MAX_NOTIFICATION_RECIPIENTS}`)
  }
  const recipients = [...inputRecipients].sort((left, right) => compare(left.principal, right.principal)).map((inputRecipient): RecipientFacts => {
    if (!isLowerHex(inputRecipient.principal, 32)) {
      throw new Error('facts.recipients contains a principal that is not a lowercase public key')
    }
    if (!isLowerHex(inputRecipient.visibility_revision, 32)) {
      throw new Error(`recipient ${inputRecipient.principal}: visibility_revision must be a lowercase digest`)
    }
    const eventId = inputRecipient.preference_event_id ?? ''
    let preferences: NotificationPreferences | undefined
    if (inputRecipient.preferences !== undefined) {
      preferences = canonicalNotificationPreferences(inputRecipient.preferences)
      if (preferences.owner !== inputRecipient.principal) {
        throw new Error(`recipient ${inputRecipient.principal} carries preferences owned by ${preferences.owner}`)
      }
      if (preferences.repository !== repository) {
        throw new Error(`recipient ${inputRecipient.principal} carries preferences for another repository`)
      }
      if (!isLowerHex(eventId, 32)) {
        throw new Error(`recipient ${inputRecipient.principal}: signed preferences must name their event ID`)
      }
    } else if (eventId !== '') {
      throw new Error(`recipient ${inputRecipient.principal} names a preference event with no preference document`)
    }
    return {
      principal: inputRecipient.principal,
      preferences,
      preference_event_id: eventId === '' ? undefined : eventId,
      source_visibility: copyVisibility(inputRecipient.source_visibility),
      current_visibility: copyVisibility(inputRecipient.current_visibility),
      visibility_revision: inputRecipient.visibility_revision,
    }
  })
  for (let index = 1; index < recipients.length; index += 1) {
    if ((recipients[index - 1] as RecipientFacts).principal === (recipients[index] as RecipientFacts).principal) {
      throw new Error(`facts.recipients repeats principal ${(recipients[index] as RecipientFacts).principal}`)
    }
  }
  const transitions = [...(input.view_transitions ?? [])]
    .sort((left, right) => compare(left.owner, right.owner) || compare(left.view_coordinate, right.view_coordinate))
    .map((transition) => validateViewTransition(transition, repository))
  for (let index = 1; index < transitions.length; index += 1) {
    const previous = transitions[index - 1] as ViewTransitionFact
    const current = transitions[index] as ViewTransitionFact
    if (previous.owner === current.owner && previous.view_coordinate === current.view_coordinate) {
      throw new Error(`facts.view_transitions repeats view ${current.view_coordinate} for owner ${current.owner}`)
    }
  }
  return {
    complete: input.complete,
    reasons: reasons.length === 0 ? undefined : reasons,
    recipients: recipients.length === 0 ? undefined : recipients,
    view_transitions: transitions.length === 0 ? undefined : transitions,
  }
}

/** Returns a defensive, Go-field-ordered canonical copy of one evaluation question. */
export function canonicalEvaluationInput(input: EvaluationInput): EvaluationInput {
  assertRepositoryCoordinate(input.repository)
  assertPolicyCoordinate(input.policy.coordinate, input.repository)
  if (!isLowerHex(input.policy.event_id, 32)) throw new Error('policy.event_id must be a lowercase event ID')
  if (!Number.isSafeInteger(input.evaluated_at) || input.evaluated_at <= 0) {
    throw new Error('evaluated_at must be a positive Unix second')
  }
  const source = canonicalSourceEvent(input.source, input.repository)
  if (input.evaluated_at < source.created_at) throw new Error('evaluated_at precedes the source event')
  return {
    repository: input.repository,
    policy: { coordinate: input.policy.coordinate, event_id: input.policy.event_id },
    source,
    facts: canonicalFacts(input.facts, input.repository),
    evaluated_at: input.evaluated_at,
  }
}

export function evaluationInputDigest(input: EvaluationInput): string {
  return digestJson(canonicalEvaluationInput(input))
}

function effectivePreferences(recipient: RecipientFacts, input: EvaluationInput): NotificationPreferences {
  return recipient.preferences ?? defaultNotificationPreferences(
    input.repository,
    recipient.principal,
    input.policy.coordinate,
    input.policy.event_id,
  )
}

function match(
  rule: NotificationRule,
  recipient: string,
  subjectType: NotificationSubjectType,
  subject: string,
  team: string,
  details: Partial<Pick<Match, 'muteTask' | 'muteProject' | 'muteView' | 'view' | 'unsupportedTarget'>> = {},
): Match {
  return {
    rule,
    recipient,
    subjectType,
    subject,
    team,
    muteTask: details.muteTask ?? '',
    muteProject: details.muteProject ?? '',
    muteView: details.muteView ?? '',
    view: details.view ?? EMPTY_VIEW,
    unsupportedTarget: details.unsupportedTarget ?? false,
  }
}

function deriveViewMatches(input: EvaluationInput): { matches: Match[]; incomplete: string[] } {
  const transitions = input.facts.view_transitions ?? []
  if (transitions.length === 0) return { matches: [], incomplete: [] }
  if (input.source.type !== 'task-operation' && input.source.type !== 'comment-operation') {
    return { matches: [], incomplete: [REASON_VIEW_EVIDENCE_MISMATCHED] }
  }
  const matches: Match[] = []
  for (const transition of transitions) {
    const pins: ViewPins = {
      coordinate: transition.view_coordinate,
      eventId: transition.view_event_id,
      intentEventId: transition.intent_event_id,
      deltaDigest: transition.delta.digest,
    }
    for (const [ids, direction, rule] of [
      [transition.delta.entered, 'entered', 'view-task-entered'],
      [transition.delta.left, 'left', 'view-task-left'],
    ] as const) {
      for (const taskId of ids) {
        matches.push(match(rule, transition.owner, 'view-task', taskId, input.source.team ?? '', {
          muteTask: taskId,
          muteView: transition.view_coordinate,
          view: { ...pins, transition: direction },
          unsupportedTarget: transition.target_type !== 'principal',
        }))
      }
    }
  }
  return { matches, incomplete: [] }
}

function deriveMatches(input: EvaluationInput): { matches: Match[]; incomplete: string[] } {
  const matches: Match[] = []
  const incomplete: string[] = []
  const source = input.source
  switch (source.type) {
    case 'task-operation': {
      const task = source.task as TaskTransition
      if (!task.complete) {
        incomplete.push(REASON_SOURCE_FACTS_INCOMPLETE)
      } else if ((task.assignee_after ?? '') !== '' && task.assignee_after !== task.assignee_before) {
        matches.push(match('task-assigned', task.assignee_after as string, 'task', task.task_id, source.team ?? '', {
          muteTask: task.task_id,
        }))
      }
      break
    }
    case 'comment-operation': {
      const comment = source.comment as NonNullable<SourceEvent['comment']>
      if (comment.action === 'create' && comment.mode === 'comment') {
        for (const recipient of input.facts.recipients ?? []) {
          if ((effectivePreferences(recipient, input).task_subscriptions ?? []).includes(comment.task_id)) {
            matches.push(match('task-comment-created', recipient.principal, 'task', comment.task_id, source.team ?? '', {
              muteTask: comment.task_id,
            }))
          }
        }
      }
      break
    }
    case 'project-health-operation': {
      const health = source.project_health as ProjectHealthFact
      for (const recipient of input.facts.recipients ?? []) {
        if ((effectivePreferences(recipient, input).project_follows ?? []).includes(health.project)) {
          matches.push(match('project-health-updated', recipient.principal, 'project', health.project, source.team ?? '', {
            muteProject: health.project,
          }))
        }
      }
      break
    }
    case 'security-operation': {
      const grant = source.grant as GrantTransition
      if (!grant.complete) {
        incomplete.push(REASON_SOURCE_FACTS_INCOMPLETE)
      } else if (grant.changed) {
        matches.push(match('grant-changed', grant.principal, 'grant', grant.grant_id, grant.team))
      }
      break
    }
  }
  const view = deriveViewMatches(input)
  matches.push(...view.matches)
  incomplete.push(...view.incomplete)
  matches.sort((left, right) =>
    compare(left.recipient, right.recipient) ||
    compare(left.rule, right.rule) ||
    compare(left.subject, right.subject) ||
    compare(left.view.coordinate, right.view.coordinate),
  )
  return { matches, incomplete }
}

function routeApplies(route: NotificationRoute, rule: NotificationRule): boolean {
  return route.rules === undefined || route.rules.length === 0 || route.rules.includes(rule)
}

function muteMatches(mute: NotificationMute, current: Match, actorRoot: string): boolean {
  if (mute.rules !== undefined && mute.rules.length !== 0 && !mute.rules.includes(current.rule)) return false
  switch (mute.subject_type) {
    case 'all': return true
    case 'task': return current.muteTask !== '' && mute.subject === current.muteTask
    case 'project': return current.muteProject !== '' && mute.subject === current.muteProject
    case 'view': return current.muteView !== '' && mute.subject === current.muteView
    case 'team': return current.team !== '' && mute.subject === current.team
    case 'actor': return actorRoot !== '' && mute.subject === actorRoot
  }
}

function omission(current: Match, reason: string, channel?: NotificationChannel, targetRef?: string) {
  return {
    recipient: current.recipient,
    rule: current.rule,
    subject: current.subject,
    channel,
    target_ref: targetRef === undefined || targetRef === '' ? undefined : targetRef,
    reason,
  }
}

function sourcePin(source: SourceEvent): NotificationSourcePin {
  return { type: source.type, event_id: source.event_id, created_at: source.created_at }
}

export function notificationRuleRevision(pins: NotificationRulePins): string {
  return digestJson(pins)
}

export function notificationIdempotencyKey(
  recipient: string,
  sourceEventId: string,
  ruleRevision: string,
  channel: NotificationChannel,
): string {
  if (!isLowerHex(recipient, 32)) throw new Error('idempotency recipient must be a lowercase public key')
  if (!isLowerHex(sourceEventId, 32)) throw new Error('idempotency source_event_id must be a lowercase event ID')
  if (!isLowerHex(ruleRevision, 32)) throw new Error('idempotency rule_revision must be a lowercase SHA-256 digest')
  if (!(NOTIFICATION_CHANNELS as readonly string[]).includes(channel)) {
    throw new Error(`idempotency channel ${JSON.stringify(channel)} is unknown`)
  }
  const fields = [
    ['recipient', recipient],
    ['source_event_id', sourceEventId],
    ['rule_revision', ruleRevision],
    ['channel', channel],
  ] as const
  let framed = `${NOTIFICATION_IDEMPOTENCY_FRAMING_V1}\n`
  for (const [name, value] of fields) framed += `${name}=${utf8Length(value)}:${value}\n`
  return sha256HexOfString(framed)
}

function buildCandidate(
  input: EvaluationInput,
  current: Match,
  facts: RecipientFacts,
  route: NotificationRoute,
  preferenceDigest: string,
): NotificationCandidate {
  const pins: NotificationRulePins = {
    evaluator_revision: NOTIFICATION_EVALUATOR_REVISION_V1,
    rule: current.rule,
    subject_type: current.subjectType,
    subject: current.subject,
    team: current.team === '' ? undefined : current.team,
    target_ref: route.target_ref,
    actor_root: input.source.actor_root,
    policy_event_id: input.policy.event_id,
    preference_event_id: facts.preference_event_id,
    preference_digest: preferenceDigest,
    view_coordinate: current.view.coordinate === '' ? undefined : current.view.coordinate,
    view_event_id: current.view.eventId === '' ? undefined : current.view.eventId,
    view_intent_event_id: current.view.intentEventId === '' ? undefined : current.view.intentEventId,
    membership_delta_digest: current.view.deltaDigest === '' ? undefined : current.view.deltaDigest,
    transition: current.view.transition,
  }
  const ruleRevision = notificationRuleRevision(pins)
  const idempotencyKey = notificationIdempotencyKey(current.recipient, input.source.event_id, ruleRevision, route.channel)
  const evidence: NotificationDerivationEvidence = {
    schema: SCHEMA_NOTIFICATION_DERIVATION_V1,
    repository: input.repository,
    source: sourcePin(input.source),
    pins,
    visibility_revision: facts.visibility_revision,
    evaluated_at: input.evaluated_at,
    complete: true,
  }
  return {
    recipient: current.recipient,
    rule: current.rule,
    channel: route.channel,
    target_ref: route.target_ref,
    subject_type: current.subjectType,
    subject: current.subject,
    team: current.team === '' ? undefined : current.team,
    source_type: input.source.type,
    source_event_id: input.source.event_id,
    source_created_at: input.source.created_at,
    rule_revision: ruleRevision,
    idempotency_key: idempotencyKey,
    evidence,
  }
}

function buildEvidence(
  input: EvaluationInput,
  candidates: readonly NotificationCandidate[],
  omissions: readonly ReturnType<typeof omission>[],
  inputDigest: string,
  complete: boolean,
  reasons: readonly string[],
): NotificationEvaluationEvidence {
  const resultDigest = digestJson({
    candidates: candidates.length === 0 ? null : candidates,
    omissions: omissions.length === 0 ? null : omissions,
  })
  return {
    schema: SCHEMA_NOTIFICATION_EVALUATION_V1,
    repository: input.repository,
    source: sourcePin(input.source),
    evaluator_revision: NOTIFICATION_EVALUATOR_REVISION_V1,
    evaluated_at: input.evaluated_at,
    recipient_count: input.facts.recipients?.length ?? 0,
    candidate_count: candidates.length,
    omission_count: omissions.length,
    complete,
    incomplete_reasons: reasons.length === 0 ? undefined : [...reasons],
    input_digest: inputDigest,
    result_digest: resultDigest,
  }
}

/**
 * Pure dual-derivation rule engine. It reads only the supplied source, facts,
 * policy pin, and evaluation instant, and preserves Go's result-plus-error shape.
 */
export function evaluateNotification(input: EvaluationInput): NotificationEvaluation {
  const canonical = canonicalEvaluationInput(input)
  const inputDigest = digestJson(canonical)
  const incomplete: string[] = []
  if (!canonical.facts.complete) {
    incomplete.push(REASON_FACTS_INCOMPLETE, ...(canonical.facts.reasons ?? []))
  }
  if (!canonical.source.authorized) incomplete.push(REASON_SOURCE_UNAUTHORIZED)
  const derived = deriveMatches(canonical)
  incomplete.push(...derived.incomplete)

  const recipients = new Map((canonical.facts.recipients ?? []).map((facts) => [facts.principal, facts]))
  const preferenceDigests = new Map<string, string>()
  const candidates: NotificationCandidate[] = []
  const omissions: ReturnType<typeof omission>[] = []
  for (const current of derived.matches) {
    if (current.unsupportedTarget) {
      omissions.push(omission(current, OMIT_UNSUPPORTED_TARGET))
      continue
    }
    const facts = recipients.get(current.recipient)
    if (facts === undefined) {
      incomplete.push(REASON_RECIPIENT_FACTS_MISSING)
      continue
    }
    if (!facts.source_visibility.complete || !facts.current_visibility.complete) {
      incomplete.push(REASON_VISIBILITY_INCOMPLETE)
      continue
    }
    if (!facts.source_visibility.readable || !facts.current_visibility.readable) {
      omissions.push(omission(current, OMIT_NOT_VISIBLE))
      continue
    }
    if (current.recipient === canonical.source.actor_root) {
      omissions.push(omission(current, OMIT_SELF))
      continue
    }
    const preferences = effectivePreferences(facts, canonical)
    if (!preferences.enabled) {
      omissions.push(omission(current, OMIT_PREFERENCES_DISABLED))
      continue
    }
    if ((preferences.mutes ?? []).some((mute) => muteMatches(mute, current, canonical.source.actor_root))) {
      omissions.push(omission(current, OMIT_MUTED))
      continue
    }
    let preferenceDigest = preferenceDigests.get(current.recipient)
    if (preferenceDigest === undefined) {
      preferenceDigest = notificationPreferencesDigest(preferences)
      preferenceDigests.set(current.recipient, preferenceDigest)
    }
    let applied = false
    for (const route of preferences.routes ?? []) {
      if (!routeApplies(route, current.rule)) continue
      applied = true
      if (!route.enabled) {
        omissions.push(omission(current, OMIT_ROUTE_DISABLED, route.channel, route.target_ref))
      } else if (route.schedule.mode === 'paused') {
        omissions.push(omission(current, OMIT_SCHEDULE_PAUSED, route.channel, route.target_ref))
      } else if (route.schedule.mode !== 'immediate') {
        omissions.push(omission(current, OMIT_SCHEDULE_NOT_SUPPORTED, route.channel, route.target_ref))
      } else {
        candidates.push(buildCandidate(canonical, current, facts, route, preferenceDigest))
      }
    }
    if (!applied) omissions.push(omission(current, OMIT_NO_MATCHING_ROUTE))
  }
  if (candidates.length > MAX_NOTIFICATION_CANDIDATES) incomplete.push(REASON_CANDIDATE_OVERFLOW)

  candidates.sort((left, right) =>
    compare(left.recipient, right.recipient) ||
    compare(left.source_event_id, right.source_event_id) ||
    compare(left.rule_revision, right.rule_revision) ||
    compare(left.channel, right.channel) ||
    compare(left.target_ref ?? '', right.target_ref ?? '') ||
    compare(left.subject, right.subject),
  )
  omissions.sort((left, right) =>
    compare(left.recipient, right.recipient) ||
    compare(left.rule, right.rule) ||
    compare(left.subject, right.subject) ||
    compare(left.channel ?? '', right.channel ?? '') ||
    compare(left.target_ref ?? '', right.target_ref ?? '') ||
    compare(left.reason, right.reason),
  )

  const reasons = sortedUnique(incomplete)
  if (reasons.length !== 0) {
    const result: NotificationEvaluationResult = {
      evidence: buildEvidence(canonical, [], [], inputDigest, false, reasons),
    }
    return {
      result,
      error: `notification derivation evidence is incomplete: [${reasons.join(' ')}]`,
    }
  }
  return {
    result: {
      candidates: candidates.length === 0 ? undefined : candidates,
      omissions: omissions.length === 0 ? undefined : omissions,
      evidence: buildEvidence(canonical, candidates, omissions, inputDigest, true, []),
    },
  }
}
