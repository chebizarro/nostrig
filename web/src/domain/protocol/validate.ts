import type { UnsignedEvent } from '../auth/signer'
import { encodeGoJson, parseStrictJson } from '../wire/canonical-json'
import { sha256HexOfString } from '../wire/digest'
import { requireObject, requireString } from '../wire/strict-json'
import { WireError, type JsonObject, type JsonValue, type ReadonlyJsonValue } from '../wire/types'
import { firstTagValue, tagValues, type NostrEvent } from '../wire/nostr-event'
import {
  KIND_COLLABORATION_ENTITY,
  KIND_OPERATION,
  KIND_TASK_CHECKPOINT,
  assertPolicyCoordinate,
  assertRepositoryCoordinate,
  buildDValue,
  coordinateKind,
  isLowerHex,
  taskCheckpointDValue,
  utf8Length,
} from './coordinates'
import { decodeTaskState } from './decode-task-state'
import {
  encodeFieldConflict,
  encodeTaskState,
  type FieldConflictRecord,
  type TaskStateV3,
} from './task-state'
import {
  MAX_OPERATION_BYTES,
  SCHEMA_OPERATION_V1,
  validateOperationContent,
  type Operation,
} from './operation'
import { ENTITY_NAMESPACES, isEntityType, entityTopic, type EntityType } from '../relay/entity-types'
import { validateDashboardData } from '../entities/dashboard-entities'
import {
  assertConversationOriginsSigner, validateConversationOriginsData, validateCustomerData,
  validateRoutingRulesData, validateSLAPolicyData,
} from '../entities/customer-entities'

/**
 * Structural validation of the two replaceable kinds this client reads.
 *
 * Validation happens after signature verification and before persistence, in
 * that order and never any other. A signature proves who said it; this proves
 * that what they said is a thing this protocol can mean. Both have to hold
 * before a projection is allowed to treat it as state.
 *
 * Tags are checked against content rather than trusted alongside it. A relay
 * indexes tags, so a tag that disagreed with the body would make an event
 * discoverable under a claim it does not actually make.
 */

export { SCHEMA_OPERATION_V1 }
export const SCHEMA_TASK_CHECKPOINT_V3 = 'manifest.task-checkpoint.v3'
export const SCHEMA_COLLABORATION_ENTITY_V1 = 'manifest.collaboration-entity.v1'

export const MAX_CHECKPOINT_BYTES = 512 << 10
export const MAX_ENTITY_BYTES = 256 << 10
export const MAX_ENTITY_DATA_BYTES = 192 << 10
export const MAX_FRONTIER = 1024
export const MAX_CONFLICTS = 256
export const MAX_COLLECTION_VALUES = 512
export const MAX_TAGS = 128
export const MAX_TAG_ELEMENTS = 8
export const MAX_TAG_VALUE_BYTES = 1024

function invalid(message: string): never {
  throw new WireError('event', `invalid manifest protocol event: ${message}`)
}

export function frontierDigest(frontier: readonly string[]): string {
  return sha256HexOfString(frontier.map((id) => `${id.toLowerCase()}\n`).join(''))
}

function requireKindAndSize(event: NostrEvent, kind: number, maxBytes: number): void {
  if (event.kind !== kind) {
    invalid(`unexpected kind ${event.kind}, expected ${kind}`)
  }
  const size = utf8Length(event.content)
  if (size === 0 || size > maxBytes) {
    invalid(`kind ${kind} content must be 1..${maxBytes} bytes`)
  }
}

export function validateTagShape(event: NostrEvent): void {
  if (event.tags.length > MAX_TAGS) {
    invalid(`tags exceed ${MAX_TAGS}`)
  }
  event.tags.forEach((tag, index) => {
    if (tag.length < 2 || tag.length > MAX_TAG_ELEMENTS) {
      invalid(`tag ${index} must contain 2..${MAX_TAG_ELEMENTS} elements`)
    }
    for (const value of tag) {
      if (utf8Length(value) > MAX_TAG_VALUE_BYTES) {
        invalid(`tag ${index} contains an invalid or oversized value`)
      }
    }
  })
}

function requireSingleTag(event: NostrEvent, name: string, expected: string): void {
  const values = tagValues(event, name)
  if (values.length !== 1 || values[0] !== expected) {
    invalid(`tag ${JSON.stringify(name)} must occur once and equal ${JSON.stringify(expected)}`)
  }
}

function requireOptionalIndexedTag(event: NostrEvent, name: string, expected: string): void {
  const values = tagValues(event, name)
  if (expected === '') {
    if (values.length !== 0) {
      invalid(`tag ${JSON.stringify(name)} is forbidden when content value is empty`)
    }
    return
  }
  if (values.length !== 1 || values[0] !== expected) {
    invalid(`tag ${JSON.stringify(name)} must occur once and agree with content`)
  }
}

function requireManifestTopic(event: NostrEvent, expected: string): void {
  const manifest = tagValues(event, 't').filter((value) => value.startsWith('manifest:'))
  if (manifest.length !== 1 || manifest[0] !== expected) {
    invalid(`manifest t tag must occur once and equal ${JSON.stringify(expected)}`)
  }
}

function requireTagSet(event: NostrEvent, name: string, expected: readonly string[]): void {
  const actual = tagValues(event, name)
  if (!sameStringSet(actual, expected)) {
    invalid(`tag ${JSON.stringify(name)} values do not agree with content`)
  }
}

function sameStringSet(left: readonly string[], right: readonly string[]): boolean {
  if (left.length !== right.length) {
    return false
  }
  const leftSet = new Set(left)
  const rightSet = new Set(right)
  if (leftSet.size !== left.length || rightSet.size !== right.length) {
    return false
  }
  if (left.some((value) => value === '') || right.some((value) => value === '')) {
    return false
  }
  for (const value of leftSet) {
    if (!rightSet.has(value)) {
      return false
    }
  }
  return true
}

function sortedUniqueHexIds(values: readonly string[]): boolean {
  for (let index = 0; index < values.length; index += 1) {
    const value = values[index] as string
    if (!isLowerHex(value, 32)) {
      return false
    }
    if (index > 0 && (values[index - 1] as string) >= value) {
      return false
    }
  }
  return true
}

function validIdentifier(value: string): boolean {
  return (
    value.length !== 0 &&
    utf8Length(value) <= 256 &&
    value.trim() === value &&
    !/[\0\r\n]/.test(value)
  )
}

/** Refuses duplicate object keys the way Go's strict decoder does. */
export function decodeStrictContent(content: string, field: string): Record<string, unknown> {
  let value: unknown
  try {
    value = parseStrictJson(content, true)
  } catch (error) {
    invalid(`decode ${field} content: ${(error as Error).message}`)
  }
  return requireObject(value, field)
}

export interface TaskCheckpointV3 {
  readonly schema: string
  readonly repository: string
  readonly policy: string
  readonly policy_event_id: string
  readonly protocol_version: string
  readonly materializer_version: string
  readonly frontier: readonly string[]
  readonly frontier_digest: string
  readonly compatibility_revision: string
  readonly task: TaskStateV3
  readonly conflicts?: readonly FieldConflictRecord[]
}

/** Encodes the checkpoint body in Go TaskCheckpointV3 declaration order. */
export function encodeTaskCheckpoint(checkpoint: TaskCheckpointV3): JsonObject {
  return {
    schema: checkpoint.schema,
    repository: checkpoint.repository,
    policy: checkpoint.policy,
    policy_event_id: checkpoint.policy_event_id,
    protocol_version: checkpoint.protocol_version,
    materializer_version: checkpoint.materializer_version,
    frontier: [...checkpoint.frontier],
    frontier_digest: checkpoint.frontier_digest,
    compatibility_revision: checkpoint.compatibility_revision,
    task: encodeTaskState(checkpoint.task),
    conflicts: checkpoint.conflicts === undefined || checkpoint.conflicts.length === 0
      ? undefined
      : checkpoint.conflicts.map(encodeFieldConflict),
  }
}

export function taskCheckpointJson(checkpoint: TaskCheckpointV3): string {
  return encodeGoJson(encodeTaskCheckpoint(checkpoint))
}

const CHECKPOINT_FIELDS = [
  'schema', 'repository', 'policy', 'policy_event_id', 'protocol_version',
  'materializer_version', 'frontier', 'frontier_digest', 'compatibility_revision',
  'task', 'conflicts',
]

function validateTaskCollections(task: TaskStateV3): void {
  const collections: Record<string, readonly string[] | undefined> = {
    skills: task.skills, spec_ids: task.spec_ids, project_ids: task.project_ids,
    label_ids: task.label_ids, labels: task.labels, depends_on: task.depends_on,
    commits: task.commits, pull_requests: task.pull_requests,
    customer_request_refs: task.customer_request_refs,
    intake_request_refs: task.intake_request_refs, aliases: task.aliases,
  }
  for (const [name, values] of Object.entries(collections)) {
    if (values === undefined) {
      continue
    }
    if (values.length > MAX_COLLECTION_VALUES || new Set(values).size !== values.length) {
      invalid(`${name} must be unique and contain at most ${MAX_COLLECTION_VALUES} values`)
    }
  }
  const counts: Record<string, number> = {
    dependencies: task.dependencies?.length ?? 0,
    checkpoints: task.checkpoints?.length ?? 0,
    patches: task.patches?.length ?? 0,
    evidence: task.evidence?.length ?? 0,
    execution_attempts: task.execution_attempts?.length ?? 0,
    agent_sessions: task.agent_sessions?.length ?? 0,
    metadata: Object.keys(task.metadata ?? {}).length,
  }
  for (const [name, count] of Object.entries(counts)) {
    if (count > MAX_COLLECTION_VALUES) {
      invalid(`${name} must contain at most ${MAX_COLLECTION_VALUES} values`)
    }
  }
  ;(task.dependencies ?? []).forEach((dependency, index) => {
    if (
      dependency.edge_id === '' ||
      dependency.source === '' ||
      dependency.target === '' ||
      dependency.type === ''
    ) {
      invalid(`dependency ${index} is malformed`)
    }
  })
  for (const count of [task.dependency_count, task.dependent_count, task.comment_count]) {
    if (count !== undefined && count < 0) {
      invalid('task counts must be non-negative')
    }
  }
  if (task.estimate_points !== undefined && task.estimate_points < 0) {
    invalid('estimate_points must be non-negative')
  }
}

/** Strict structural validation for the task/comment/gate subset of kind 1900. */
export function validateOperationEvent(event: NostrEvent): Operation {
  requireKindAndSize(event, KIND_OPERATION, MAX_OPERATION_BYTES)
  validateTagShape(event)
  const operation = validateOperationContent(event.content)
  requireSingleTag(event, 's', operation.schema)
  requireManifestTopic(event, `manifest:${operation.domain}`)
  requireSingleTag(event, 'o', operation.op)
  const addresses = [
    operation.repository,
    operation.policy,
    ...(operation.targets ?? []),
    ...(operation.workflow === undefined ? [] : [operation.workflow]),
  ]
  requireTagSet(event, 'a', addresses)
  return operation
}

export function validateTaskCheckpointEvent(event: NostrEvent): TaskCheckpointV3 {
  requireKindAndSize(event, KIND_TASK_CHECKPOINT, MAX_CHECKPOINT_BYTES)
  validateTagShape(event)
  const body = decodeStrictContent(event.content, 'checkpoint')
  for (const key of Object.keys(body)) {
    if (!CHECKPOINT_FIELDS.includes(key)) {
      invalid(`decode checkpoint content: unknown field ${JSON.stringify(key)}`)
    }
  }
  const schema = requireString(body['schema'], 'checkpoint.schema')
  if (schema !== SCHEMA_TASK_CHECKPOINT_V3) {
    throw new WireError('event', `unsupported manifest schema: ${JSON.stringify(schema)}`)
  }
  const repository = requireString(body['repository'], 'checkpoint.repository')
  assertRepositoryCoordinate(repository)
  const policy = requireString(body['policy'], 'checkpoint.policy')
  assertPolicyCoordinate(policy, repository)
  const policyEventId = requireString(body['policy_event_id'], 'checkpoint.policy_event_id')
  if (!isLowerHex(policyEventId, 32)) {
    invalid('policy_event_id must be an event ID')
  }
  const protocolVersion = requireString(body['protocol_version'], 'checkpoint.protocol_version')
  const materializerVersion = requireString(body['materializer_version'], 'checkpoint.materializer_version')
  const compatibilityRevision = requireString(body['compatibility_revision'], 'checkpoint.compatibility_revision')
  if (protocolVersion === '' || materializerVersion === '' || compatibilityRevision === '') {
    invalid('protocol, materializer, and compatibility versions are required')
  }
  const task = decodeTaskState(body['task'], 'checkpoint.task')
  if (!validIdentifier(task.id) || task.title === '' || task.status === '' || task.status_category === '') {
    invalid('checkpoint task identity, title, status, and status_category are required')
  }
  const frontier = (body['frontier'] ?? []) as unknown
  if (!Array.isArray(frontier)) {
    throw new WireError('checkpoint.frontier', 'expected an array')
  }
  const frontierIds = frontier.map((entry, index) => requireString(entry, `checkpoint.frontier[${index}]`))
  if (frontierIds.length > MAX_FRONTIER || !sortedUniqueHexIds(frontierIds)) {
    invalid(`frontier must be at most ${MAX_FRONTIER} sorted unique event IDs`)
  }
  const storedDigest = requireString(body['frontier_digest'], 'checkpoint.frontier_digest')
  if (storedDigest !== frontierDigest(frontierIds)) {
    invalid('frontier_digest does not match frontier')
  }
  const conflicts = decodeConflicts(body['conflicts'])
  if (task.repository !== undefined && task.repository !== '' && task.repository !== repository) {
    invalid('task repository does not match checkpoint repository')
  }
  validateTaskCollections(task)

  requireSingleTag(event, 's', schema)
  requireSingleTag(event, 'd', taskCheckpointDValue(repository, task.id))
  requireManifestTopic(event, 'manifest:task-checkpoint')
  requireTagSet(event, 'a', [repository, policy])
  requireOptionalIndexedTag(event, 'status', task.status)
  requireOptionalIndexedTag(event, 'status-category', task.status_category)
  requireOptionalIndexedTag(event, 'team', task.team_id ?? '')
  requireOptionalIndexedTag(event, 'workflow-state', task.workflow_state_id ?? '')
  requireOptionalIndexedTag(event, 'assignee', task.assignee ?? '')
  requireOptionalIndexedTag(event, 'cycle', task.cycle_id ?? '')
  requireTagSet(event, 'project', task.project_ids ?? [])

  const checkpoint: TaskCheckpointV3 = {
    schema,
    repository,
    policy,
    policy_event_id: policyEventId,
    protocol_version: protocolVersion,
    materializer_version: materializerVersion,
    frontier: frontierIds,
    frontier_digest: storedDigest,
    compatibility_revision: compatibilityRevision,
    task,
    ...(conflicts.length === 0 ? {} : { conflicts }),
  }
  return checkpoint
}

function decodeConflicts(value: unknown): FieldConflictRecord[] {
  if (value === undefined) {
    return []
  }
  if (!Array.isArray(value)) {
    throw new WireError('checkpoint.conflicts', 'expected an array')
  }
  if (value.length > MAX_CONFLICTS) {
    invalid(`conflicts exceed ${MAX_CONFLICTS}`)
  }
  return value.map((entry, index) => {
    const source = requireObject(entry, `checkpoint.conflicts[${index}]`)
    const field = requireString(source['field'], `checkpoint.conflicts[${index}].field`)
    const winner = requireString(source['winner_event_id'], `checkpoint.conflicts[${index}].winner_event_id`)
    const loser = requireString(source['loser_event_id'], `checkpoint.conflicts[${index}].loser_event_id`)
    if (field === '' || !isLowerHex(winner, 32) || !isLowerHex(loser, 32)) {
      invalid(`conflict ${index} is malformed`)
    }
    // The two conflict values are carried verbatim, not narrowed: they are the
    // arbitrary field payloads the two revisions disagreed on. `source` came from
    // `parseStrictJson`, so each is plain JSON and the `as ReadonlyJsonValue` is a
    // sound re-type of `unknown`, not a check bypassed. See nostrig-g76k.
    const record: FieldConflictRecord = {
      field,
      winner_event_id: winner,
      loser_event_id: loser,
      ...(source['winner_value'] === undefined
        ? {}
        : { winner_value: encodeGoJson(source['winner_value'] as ReadonlyJsonValue) }),
      ...(source['loser_value'] === undefined
        ? {}
        : { loser_value: encodeGoJson(source['loser_value'] as ReadonlyJsonValue) }),
    }
    return record
  })
}

export interface CollaborationEntity {
  readonly schema: string
  readonly type: EntityType
  readonly scope: string
  readonly id: string
  /** The raw canonical `data` object, carried verbatim. */
  readonly data: string
}

/**
 * The unsigned kind-30910 collaboration entity a planner publishes -- the exact
 * inverse of `validateCollaborationEntityEvent`, deriving the `d` namespace and
 * `t` topic from `ENTITY_NAMESPACES`/`entityTopic` so the envelope has one source.
 */
export function unsignedCollaborationEntity(
  type: EntityType,
  scope: string,
  id: string,
  data: JsonValue,
  createdAt: number,
): UnsignedEvent {
  const content: JsonObject = { schema: SCHEMA_COLLABORATION_ENTITY_V1, type, scope, id, data }
  return {
    kind: KIND_COLLABORATION_ENTITY,
    created_at: createdAt,
    tags: [
      ['s', SCHEMA_COLLABORATION_ENTITY_V1],
      ['d', buildDValue(ENTITY_NAMESPACES[type], scope, id)],
      ['t', entityTopic(type)],
      ['a', scope],
    ],
    content: encodeGoJson(content),
  }
}

/**
 * Envelope validation for a kind-30910 entity.
 *
 * The per-family `data` payloads are deliberately *not* decoded here. Each has
 * its own closed schema and its own reference validator, and they arrive with
 * the features that read them. Storing the envelope plus the verbatim canonical
 * `data` keeps that a strict addition: nothing here has to be re-decided when a
 * family's decoder lands, and no family is silently half-validated in the
 * meantime.
 */
export function validateCollaborationEntityEvent(event: NostrEvent): CollaborationEntity {
  requireKindAndSize(event, KIND_COLLABORATION_ENTITY, MAX_ENTITY_BYTES)
  validateTagShape(event)
  const body = decodeStrictContent(event.content, 'entity')
  for (const key of Object.keys(body)) {
    if (!['schema', 'type', 'scope', 'id', 'data'].includes(key)) {
      invalid(`decode entity content: unknown field ${JSON.stringify(key)}`)
    }
  }
  const schema = requireString(body['schema'], 'entity.schema')
  if (schema !== SCHEMA_COLLABORATION_ENTITY_V1) {
    throw new WireError('event', `unsupported manifest schema: ${JSON.stringify(schema)}`)
  }
  const type = requireString(body['type'], 'entity.type')
  if (!isEntityType(type)) {
    invalid(`unknown entity type ${JSON.stringify(type)}`)
  }
  const scope = requireString(body['scope'], 'entity.scope')
  coordinateKind(scope)
  const id = requireString(body['id'], 'entity.id')
  if (!validIdentifier(id)) {
    invalid('invalid entity id')
  }
  if (type === 'policy' && id !== 'current') {
    invalid('policy entity id must be current')
  }
  if (type === 'identity-authority' && id !== 'current') {
    invalid('identity authority entity id must be current')
  }
  if (type === 'identity-binding' && !/^[0-9a-f]{64}$/.test(id)) {
    invalid('identity binding entity id must be a lowercase subject hash')
  }
  if (type === 'workflow-configuration' && id !== 'current') {
    invalid('workflow configuration entity id must be current')
  }
  if (type === 'intake-configuration' && id !== 'current') {
    invalid('intake configuration entity id must be current')
  }
  if (type === 'conversation-origins' && id !== 'current') {
    invalid('conversation origins entity id must be current')
  }
  if (type === 'sla-policy' && id !== 'current') {
    invalid('sla policy entity id must be current')
  }
  if (type === 'routing-rules' && id !== 'current') {
    invalid('routing rules entity id must be current')
  }
  const rawData = body['data']
  if (rawData === undefined || rawData === null || typeof rawData !== 'object' || Array.isArray(rawData)) {
    invalid(`entity data must be a JSON object no larger than ${MAX_ENTITY_DATA_BYTES} bytes`)
  }
  // `rawData` came from `parseStrictJson` and was just checked to be a non-null
  // non-array object, so it is a plain-JSON object: the `as ReadonlyJsonValue`
  // re-types `unknown`, it does not skip validation. The payload is stored
  // verbatim rather than field-narrowed (see the doc comment above). nostrig-g76k.
  const data = encodeGoJson(rawData as ReadonlyJsonValue)
  if (utf8Length(data) > MAX_ENTITY_DATA_BYTES) {
    invalid(`entity data must be a JSON object no larger than ${MAX_ENTITY_DATA_BYTES} bytes`)
  }

  requireSingleTag(event, 's', schema)
  requireSingleTag(event, 'd', buildDValue(ENTITY_NAMESPACES[type], scope, id))
  requireManifestTopic(event, entityTopic(type))
  requireTagSet(event, 'a', [scope])

  // The customer-requests families carry typed validation certified against
  // the Go corpus: the browser must refuse exactly what the coordinator
  // refuses, with the same words.
  try {
    switch (type) {
      case 'customer':
        validateCustomerData(data, scope, id)
        break
      case 'conversation-origins': {
        const origins = validateConversationOriginsData(data, scope)
        assertConversationOriginsSigner(origins.value.repository, event.pubkey)
        break
      }
      case 'sla-policy':
        validateSLAPolicyData(data, scope)
        break
      case 'routing-rules':
        validateRoutingRulesData(data, scope)
        break
      case 'dashboard':
        validateDashboardData(data, scope, id)
        break
    }
  } catch (error) {
    const family = type === 'customer' ? 'customer' : type === 'conversation-origins' ? 'conversation origins' : type === 'sla-policy' ? 'sla policy' : type === 'dashboard' ? 'dashboard' : 'routing rules'
    invalid(`${family} data: ${(error as Error).message}`)
  }

  return { schema, type, scope, id, data }
}

/** The addressable coordinate a replaceable event replaces. */
export function replaceableCoordinate(event: NostrEvent): string {
  const d = firstTagValue(event, 'd') ?? ''
  return `${event.kind}:${event.pubkey}:${d}`
}

/**
 * The NIP-01 replaceable-event rule.
 *
 * Later `created_at` wins; on a tie the lexically smaller id wins. Both halves
 * matter: without the first, a replayed old revision would overwrite the
 * current one, and without the tie-break two relays could leave two clients
 * permanently disagreeing about which of two same-second revisions is current.
 *
 * It lives in the protocol layer because it is a protocol rule, not a storage
 * one: the analytics derivations resolve the same revisions from retained
 * events without going anywhere near IndexedDB, and two copies of this rule
 * would be two chances for a projection and a derivation to disagree about
 * which revision is current.
 */
export function supersedes(
  candidate: { created_at: number; id: string },
  incumbent: { created_at: number; id: string } | undefined,
): boolean {
  if (incumbent === undefined) {
    return true
  }
  if (candidate.created_at !== incumbent.created_at) {
    return candidate.created_at > incumbent.created_at
  }
  return candidate.id < incumbent.id
}
