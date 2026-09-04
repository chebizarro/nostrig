import type { NostrEvent } from '../wire/nostr-event'
import { verifyEventIdentity } from '../nostr/verify'
import { replaceableCoordinate, validateCollaborationEntityEvent, validateTaskCheckpointEvent } from '../protocol/validate'
import { checkpointOnlyEvidence, type CoverageRecord } from './evidence'
import {
  PROJECTION_VERSION,
  eventFromStored,
  type EntityProjection,
  type InboxItem,
  type ManifestDatabase,
  type StoredEvent,
  type TaskProjection,
} from './schema'
import { KIND_COLLABORATION_ENTITY, KIND_GIFT_WRAP, KIND_TASK_CHECKPOINT } from '../protocol/coordinates'
import { firstTagValue } from '../wire/nostr-event'
import { sha256HexOfString } from '../wire/digest'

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
export async function rebuildProjections(db: ManifestDatabase, recipient: string | null): Promise<{
  checkpoints: number
  entities: number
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
  await writeMeta(db, 'projectionVersion', PROJECTION_VERSION)
  return { checkpoints, entities, refused }
}

/** True when the stored projections were written under different rules. */
export async function projectionsAreStale(db: ManifestDatabase): Promise<boolean> {
  const version = await readMeta<number>(db, 'projectionVersion')
  return version !== PROJECTION_VERSION
}
