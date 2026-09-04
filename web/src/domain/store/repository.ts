import type { NostrEvent } from '../wire/nostr-event'
import { verifyEventIdentity } from '../nostr/verify'
import {
  frontierDigest,
  replaceableCoordinate,
  validateCollaborationEntityEvent,
  validateOperationEvent,
  validateTaskCheckpointEvent,
} from '../protocol/validate'
import { checkpointOnlyEvidence, exactQuestionProven, type CoverageRecord } from './evidence'
import {
  PROJECTION_VERSION,
  eventFromStored,
  type EntityProjection,
  type InboxItem,
  type ManifestDatabase,
  type StoredEvent,
  type TaskProjection,
} from './schema'
import { KIND_COLLABORATION_ENTITY, KIND_GIFT_WRAP, KIND_OPERATION, KIND_TASK_CHECKPOINT } from '../protocol/coordinates'
import { firstTagValue } from '../wire/nostr-event'
import { sha256HexOfString } from '../wire/digest'
import {
  foldCheckpointOperations,
  materializedTask,
  observeMaterializer,
  type AuthorizationDecision,
  type OperationAuthorizationResolver,
} from '../materializer'
import type { Operation } from '../protocol/operation'

/**
 * Persistence.
 *
 * Two rules hold everywhere in this file. Nothing is written that has not been
 * signature-verified, and nothing is *read back* as though it were more than
 * what was written. A replaceable event only replaces a stored one when it is
 * genuinely newer under the NIP-01 rule -- greater `created_at`, ties broken by
 * the lexically smaller id -- because relays disagree, deliver out of order, and
 * replay, and "most recently received" is not "latest".
 */

export interface StoreEventOutcome {
  readonly stored: boolean
  readonly duplicate: boolean
  readonly superseded: boolean
  readonly reason?: string
}

export async function putRawEvent(
  db: ManifestDatabase,
  event: NostrEvent,
  relay: string,
  at: number,
): Promise<StoreEventOutcome> {
  const verification = verifyEventIdentity(event)
  if (!verification.ok) {
    return { stored: false, duplicate: false, superseded: false, reason: verification.failure }
  }
  const transaction = db.transaction('raw_events', 'readwrite')
  const store = transaction.objectStore('raw_events')
  const existing = await store.get(event.id)
  if (existing !== undefined) {
    // The same event from a second relay is corroboration, not a new fact.
    const relays = existing.relays.includes(relay) ? existing.relays : [...existing.relays, relay].sort()
    await store.put({ ...existing, relays, lastSeenAt: at })
    await transaction.done
    return { stored: false, duplicate: true, superseded: false }
  }
  const stored: StoredEvent = {
    id: event.id,
    kind: event.kind,
    pubkey: event.pubkey,
    created_at: event.created_at,
    tags: event.tags,
    content: event.content,
    sig: event.sig,
    relays: [relay],
    firstSeenAt: at,
    lastSeenAt: at,
  }
  await store.put(stored)
  await transaction.done
  return { stored: true, duplicate: false, superseded: false }
}

/**
 * The NIP-01 replaceable-event rule.
 *
 * Later `created_at` wins; on a tie the lexically smaller id wins. Both halves
 * matter: without the first, a replayed old revision would overwrite the
 * current one, and without the tie-break two relays could leave two clients
 * permanently disagreeing about which of two same-second revisions is current.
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

export interface ProjectionOutcome {
  readonly applied: boolean
  readonly reason?: string
}

export async function projectCheckpoint(
  db: ManifestDatabase,
  event: NostrEvent,
): Promise<ProjectionOutcome> {
  let checkpoint
  try {
    checkpoint = validateTaskCheckpointEvent(event)
  } catch (error) {
    return { applied: false, reason: (error as Error).message }
  }
  const transaction = db.transaction('projection_tasks', 'readwrite')
  const store = transaction.objectStore('projection_tasks')
  const key: [string, string] = [checkpoint.repository, checkpoint.task.id]
  const existing = await store.get(key)
  if (
    existing !== undefined &&
    !supersedes(event, { created_at: existing.sourceCreatedAt, id: existing.sourceEventId })
  ) {
    await transaction.done
    return { applied: false, reason: 'superseded by a newer checkpoint revision' }
  }
  const projection: TaskProjection = {
    repository: checkpoint.repository,
    taskId: checkpoint.task.id,
    state: checkpoint.task,
    evidence: checkpointOnlyEvidence(checkpoint.frontier, checkpoint.frontier_digest),
    conflicts: checkpoint.conflicts ?? [],
    pendingOperations: [],
    foldSource: 'checkpoint-only',
    foldCompleteness: 'bounded_incomplete',
    operationFilterDigest: null,
    sourceEventId: event.id,
    sourceCreatedAt: event.created_at,
    compatibilityRevision: checkpoint.compatibility_revision,
    status: checkpoint.task.status,
    statusCategory: checkpoint.task.status_category,
    projectionVersion: PROJECTION_VERSION,
  }
  await store.put(projection)
  await transaction.done
  return { applied: true }
}

export async function projectEntity(db: ManifestDatabase, event: NostrEvent): Promise<ProjectionOutcome> {
  let entity
  try {
    entity = validateCollaborationEntityEvent(event)
  } catch (error) {
    return { applied: false, reason: (error as Error).message }
  }
  const coordinate = replaceableCoordinate(event)
  const transaction = db.transaction('projection_entities', 'readwrite')
  const store = transaction.objectStore('projection_entities')
  const existing = await store.get(coordinate)
  if (
    existing !== undefined &&
    !supersedes(event, { created_at: existing.sourceCreatedAt, id: existing.sourceEventId })
  ) {
    await transaction.done
    return { applied: false, reason: 'superseded by a newer entity revision' }
  }
  const projection: EntityProjection = {
    coordinate,
    type: entity.type,
    scope: entity.scope,
    entityId: entity.id,
    author: event.pubkey,
    data: entity.data,
    sourceEventId: event.id,
    sourceCreatedAt: event.created_at,
    projectionVersion: PROJECTION_VERSION,
  }
  await store.put(projection)
  await transaction.done
  return { applied: true }
}

export interface MaterializedOperationOutcome {
  readonly operation?: Operation
  readonly reason?: string
}

/** Structural admission for the task/comment/gate stream; reduction stays in the certified fold. */
export function validateMaterializedOperation(
  event: NostrEvent,
  repository: string,
): MaterializedOperationOutcome {
  try {
    const operation = validateOperationEvent(event)
    if (operation.repository !== repository) {
      return { reason: `operation targets repository ${operation.repository}` }
    }
    if (operation.task_id === undefined || operation.task_id === '') {
      return { reason: 'materialized operation does not name a task' }
    }
    return { operation }
  } catch (error) {
    return { reason: error instanceof Error ? error.message : String(error) }
  }
}

const READ_FOLD_AUTHORIZATION: AuthorizationDecision = {
  outcome: 'allow',
  capabilities: [
    'comment-moderation',
    'coordination',
    'gate',
    'mutation',
    'protected-transition',
    'purge',
    'review',
  ],
}

/** Explicit adapter for tests or callers whose upstream index already authorized the event. */
export const allowSignedOperation: OperationAuthorizationResolver = () => READ_FOLD_AUTHORIZATION

/** The browser is not an authorization oracle; absence of policy evidence fails closed. */
export const unresolvedOperationAuthorization: OperationAuthorizationResolver = () => ({
  outcome: 'unresolved',
  reason: 'no operation authorization resolver is configured',
})

export interface RefoldReport {
  readonly tasks: number
  readonly operations: number
  readonly refused: number
}

/**
 * Recomputes checkpoint-backed tasks from raw signed events.
 *
 * The bounded path always starts from the latest checkpoint and applies the
 * retained tail through `applyEvent`. Once the exact repository operation
 * question is proven, a full-history fold becomes the source of truth and its
 * own completeness verdict is persisted. No reducer logic lives here.
 */
export async function refoldRepositoryTasks(
  db: ManifestDatabase,
  repository: string,
  operationFilterDigest: string,
  fullHistoryProven: boolean,
  authorizeOperation: OperationAuthorizationResolver = unresolvedOperationAuthorization,
): Promise<RefoldReport> {
  const projections = await db.getAllFromIndex('projection_tasks', 'by-repository', repository)
  const raw = await db.getAll('raw_events')
  const operationsByTask = new Map<string, { event: NostrEvent; operation: Operation }[]>()
  let refused = 0

  for (const stored of raw) {
    if (stored.kind !== KIND_OPERATION) continue
    const event = eventFromStored(stored)
    const admitted = validateMaterializedOperation(event, repository)
    if (admitted.operation === undefined) {
      refused += 1
      continue
    }
    const taskId = admitted.operation.task_id as string
    const group = operationsByTask.get(taskId) ?? []
    group.push({ event, operation: admitted.operation })
    operationsByTask.set(taskId, group)
  }
  for (const group of operationsByTask.values()) {
    group.sort((left, right) =>
      left.event.created_at === right.event.created_at
        ? left.event.id < right.event.id ? -1 : left.event.id > right.event.id ? 1 : 0
        : left.event.created_at - right.event.created_at,
    )
  }

  const replacements: TaskProjection[] = []
  let operationCount = 0
  for (const projection of projections) {
    const storedCheckpoint = await db.get('raw_events', projection.sourceEventId)
    if (storedCheckpoint === undefined) {
      refused += 1
      continue
    }
    const checkpointEvent = eventFromStored(storedCheckpoint)
    let checkpoint
    try {
      checkpoint = validateTaskCheckpointEvent(checkpointEvent)
    } catch {
      refused += 1
      continue
    }
    const group = operationsByTask.get(projection.taskId) ?? []
    operationCount += group.length
    const decisions = await Promise.all(
      group.map(async ({ event, operation }) => ({ event, decision: await authorizeOperation(event, operation) })),
    )
    const authorizationComplete = decisions.every(({ decision }) => decision.outcome !== 'unresolved')
    const config = {
      protocol_version: checkpoint.protocol_version,
      materializer_version: checkpoint.materializer_version,
    }

    const folded = foldCheckpointOperations(
      config,
      checkpointEvent,
      decisions.map(({ event, decision }) => ({ event, authorization: decision })),
      fullHistoryProven,
    )
    const observation = observeMaterializer(folded.state)
    const foldCompleteness = folded.source === 'full-history'
      ? observation.state_info.completeness
      : 'bounded_incomplete'
    const reason = folded.source === 'full-history'
      ? foldCompleteness === 'pending_parents'
        ? 'the complete operation stream was folded, but retained operations still name missing parents'
        : 'the complete operation stream reconstructed the checkpoint and was folded from genesis'
      : !authorizationComplete
        ? 'operation authorization is unresolved; retained operations cannot establish a complete fold'
        : fullHistoryProven && !folded.checkpoint_reconstructed
          ? 'operation coverage is complete, but retained history does not reconstruct the signed checkpoint'
          : 'folded from the latest checkpoint and retained operations; the operation stream still has an open gap'
    const task = materializedTask(folded.state)
    replacements.push({
      ...projection,
      state: task,
      evidence: {
        completeness: foldCompleteness,
        reason,
        frontier: [...observation.frontier],
        frontierDigest: frontierDigest(observation.frontier),
      },
      conflicts: observation.snapshot?.conflicts ?? checkpoint.conflicts ?? [],
      pendingOperations: observation.pending,
      foldSource: folded.source,
      foldCompleteness,
      operationFilterDigest,
      compatibilityRevision: observation.v2_compatibility_revision ?? checkpoint.compatibility_revision,
      status: task.status,
      statusCategory: task.status_category,
      projectionVersion: PROJECTION_VERSION,
    })
  }

  const transaction = db.transaction('projection_tasks', 'readwrite')
  for (const replacement of replacements) {
    await transaction.store.put(replacement)
  }
  await transaction.done
  return { tasks: replacements.length, operations: operationCount, refused }
}

/**
 * The idempotency key a received delivery coalesces on.
 *
 * It is derived from the sealed wrap itself, so the same delivery observed on
 * three relays is one inbox item. When local derivation lands it computes the
 * same key from the source facts, and the two halves of the dual-derivation
 * contract meet here rather than producing two entries for one notification.
 */
export function giftWrapIdempotencyKey(event: NostrEvent, recipient: string): string {
  return sha256HexOfString(`nip59:${recipient}:${event.id}`)
}

export async function receiveGiftWrap(
  db: ManifestDatabase,
  event: NostrEvent,
  recipient: string,
  at: number,
): Promise<ProjectionOutcome> {
  const addressed = firstTagValue(event, 'p')
  if (addressed !== recipient) {
    // A wrap not addressed to this client is not this client's mail. It is
    // refused rather than stored, because storing it would put somebody else's
    // routing metadata in this browser for no purpose it could serve.
    return { applied: false, reason: 'gift wrap is not addressed to this recipient' }
  }
  const idempotencyKey = giftWrapIdempotencyKey(event, recipient)
  const transaction = db.transaction('inbox', 'readwrite')
  const store = transaction.objectStore('inbox')
  const existing = await store.get(idempotencyKey)
  if (existing !== undefined) {
    await transaction.done
    return { applied: false, reason: 'already received' }
  }
  const item: InboxItem = {
    idempotencyKey,
    source: 'received',
    wrapEventId: event.id,
    recipient,
    createdAt: event.created_at,
    firstSeenAt: at,
    sealed: event.content,
    opened: false,
  }
  await store.put(item)
  await transaction.done
  return { applied: true }
}

export async function putCoverage(db: ManifestDatabase, record: CoverageRecord): Promise<void> {
  await db.put('coverage', record)
}

export async function getCoverage(
  db: ManifestDatabase,
  relay: string,
  filterDigest: string,
): Promise<CoverageRecord | undefined> {
  return db.get('coverage', [relay, filterDigest])
}

export async function coverageForStream(
  db: ManifestDatabase,
  stream: string,
): Promise<CoverageRecord[]> {
  return db.getAllFromIndex('coverage', 'by-stream', stream)
}

export async function readMeta<T>(db: ManifestDatabase, key: string): Promise<T | undefined> {
  const record = await db.get('meta', key)
  return record === undefined ? undefined : (record.value as T)
}

export async function writeMeta(db: ManifestDatabase, key: string, value: unknown): Promise<void> {
  await db.put('meta', { key, value })
}

/**
 * Rebuilds every disposable projection from the verified events on hand.
 *
 * This is the operation that makes a projection safe to change: the shape can
 * be redefined at will because nothing depends on the old rows surviving. It is
 * also the recovery path for corruption and for a quota eviction that took the
 * projections but left the events.
 */
export interface RebuildProjectionOptions {
  readonly repository: string
  readonly operationFilterDigest: string
  readonly relays: readonly string[]
  readonly authorizeOperation?: OperationAuthorizationResolver
}

export async function rebuildProjections(
  db: ManifestDatabase,
  recipient: string | null,
  options?: RebuildProjectionOptions,
): Promise<{
  checkpoints: number
  entities: number
  operations: number
  refused: number
}> {
  const clearing = db.transaction(['projection_tasks', 'projection_entities'], 'readwrite')
  await clearing.objectStore('projection_tasks').clear()
  await clearing.objectStore('projection_entities').clear()
  await clearing.done

  const events = await db.getAll('raw_events')
  // Ascending order lets the ordinary supersede rule decide the winner, so a
  // rebuild reaches the same answer as live ingestion did.
  events.sort((left, right) =>
    left.created_at === right.created_at
      ? left.id < right.id
        ? 1
        : -1
      : left.created_at - right.created_at,
  )
  let checkpoints = 0
  let entities = 0
  let refused = 0
  for (const stored of events) {
    const event = eventFromStored(stored)
    if (event.kind === KIND_TASK_CHECKPOINT) {
      const outcome = await projectCheckpoint(db, event)
      if (outcome.applied) checkpoints += 1
      else if (outcome.reason !== 'superseded by a newer checkpoint revision') refused += 1
      continue
    }
    if (event.kind === KIND_COLLABORATION_ENTITY) {
      const outcome = await projectEntity(db, event)
      if (outcome.applied) entities += 1
      else if (outcome.reason !== 'superseded by a newer entity revision') refused += 1
      continue
    }
    if (event.kind === KIND_GIFT_WRAP && recipient !== null) {
      await receiveGiftWrap(db, event, recipient, stored.firstSeenAt)
    }
  }
  let operations = 0
  if (options !== undefined) {
    const coverage = await coverageForStream(db, 'operations')
    const proven = exactQuestionProven(
      coverage,
      options.relays,
      options.operationFilterDigest,
      options.repository,
    )
    const refold = await refoldRepositoryTasks(
      db,
      options.repository,
      options.operationFilterDigest,
      proven,
      options.authorizeOperation ?? unresolvedOperationAuthorization,
    )
    operations = refold.operations
    refused += refold.refused
  }
  await writeMeta(db, 'projectionVersion', PROJECTION_VERSION)
  return { checkpoints, entities, operations, refused }
}

/** True when the stored projections were written under different rules. */
export async function projectionsAreStale(db: ManifestDatabase): Promise<boolean> {
  const version = await readMeta<number>(db, 'projectionVersion')
  return version !== PROJECTION_VERSION
}
