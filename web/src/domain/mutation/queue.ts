import type { NostrEvent } from '../wire/nostr-event'
import type { ManifestDatabase } from '../store/schema'
import type { JsonValue } from '../wire/types'

/**
 * The offline mutation queue.
 *
 * Two rules shape all of it, and they are the same two the CLI queue is built
 * on. A queued mutation is an intent, never an outcome: nothing local becomes
 * authoritative by being queued, and the coordinator still decides. And an
 * acknowledgement is not materialization: an entry converges only when this
 * client's own projection proves the acknowledged revision.
 *
 * What is stored is the *exact signed bytes*. A flush republishes them and
 * never rebuilds or re-signs: a rebuilt request would carry a new event id, and
 * a coordinator that had already accepted the first one would apply the
 * mutation twice.
 *
 * No secret is ever stored. The signer's public key is recorded so a flush can
 * refuse before publication if a different identity is now connected.
 */

export type QueueState = 'pending' | 'published' | 'materialized' | 'conflicted' | 'rejected'

/** Sanitized, reviewed presentation context stored on the existing queue row. */
export interface QueuePresentationHint {
  readonly kind: 'field-change' | 'board-move' | 'conflict-resolution' | 'triage-action' | 'admin-action'
  readonly subjectId: string
  readonly label: string
  readonly field?: string
  readonly requestedValue?: string
  readonly targetStateId?: string
  readonly targetStateName?: string
}

/** Frozen states are never retried silently; continuing means an explicit rebase. */
export const FROZEN_STATES: ReadonlySet<QueueState> = new Set(['materialized', 'conflicted', 'rejected'])

export interface QueueEntry {
  readonly queueId: string
  readonly cliOperation: string
  readonly method: string
  readonly repository: string
  readonly resourceId: string | null
  /** The revision this intent was built against, when the method needs one. */
  readonly baseEventId: string | null
  readonly correlationId: string
  readonly requestEventId: string
  /**
   * The rumor's own timestamp.
   *
   * The response query's lower bound is derived from it, not from the wrap's:
   * NIP-59 randomizes the wrap into the past, so it is not a clock.
   */
  readonly requestCreatedAt: number
  readonly wrapEventId: string
  /**
   * The parameters this intent was built from, so a rebase can rebuild it
   * against a newer revision. They contain no secret -- the signature is in the
   * seal, and the seal is not stored in a form this application can produce.
   */
  readonly params: Readonly<Record<string, JsonValue>>
  /** Optional, scalar-only context for reconstructing a presentation overlay. */
  readonly presentation?: QueuePresentationHint
  /** Exact bytes. Retries publish these; nothing rebuilds them. */
  readonly wrap: NostrEvent
  readonly signerPubkey: string
  readonly recipient: string
  readonly state: QueueState
  readonly attempts: number
  readonly createdAt: number
  readonly updatedAt: number
  readonly error: string | null
  readonly errorCode: number | null
  /** Set when a rebase superseded this entry; the original is kept. */
  readonly supersededBy: string | null
  readonly rebasedFrom: string | null
  /** True when publication outcome is unknown: some relay may hold it. */
  readonly ambiguous: boolean
}

export function newQueueId(requestEventId: string): string {
  return `q-${requestEventId.slice(0, 16)}`
}

export async function enqueue(db: ManifestDatabase, entry: QueueEntry): Promise<QueueEntry> {
  await db.put('mutation_queue', entry)
  return entry
}

export async function listQueue(db: ManifestDatabase): Promise<QueueEntry[]> {
  const entries = await db.getAll('mutation_queue')
  return entries.sort((left, right) => left.createdAt - right.createdAt)
}

export async function pendingEntries(db: ManifestDatabase): Promise<QueueEntry[]> {
  const entries = await listQueue(db)
  return entries.filter((entry) => !FROZEN_STATES.has(entry.state))
}

export async function getEntry(db: ManifestDatabase, queueId: string): Promise<QueueEntry | undefined> {
  return db.get('mutation_queue', queueId)
}

export async function updateEntry(
  db: ManifestDatabase,
  queueId: string,
  update: (entry: QueueEntry) => QueueEntry,
  now: number,
): Promise<QueueEntry | undefined> {
  const transaction = db.transaction('mutation_queue', 'readwrite')
  const store = transaction.objectStore('mutation_queue')
  const existing = await store.get(queueId)
  if (existing === undefined) {
    await transaction.done
    return undefined
  }
  const next = { ...update(existing), updatedAt: now }
  await store.put(next)
  await transaction.done
  return next
}

/**
 * Records a rebase.
 *
 * A rebase changes only the base revision, re-runs eligibility, re-signs, and
 * links the replacement to the original. The original keeps its bytes, its
 * state, and its error, so the intent that lost a race stays auditable rather
 * than being quietly overwritten by the one that won.
 */
export async function linkRebase(
  db: ManifestDatabase,
  originalId: string,
  replacement: QueueEntry,
  now: number,
): Promise<void> {
  await enqueue(db, { ...replacement, rebasedFrom: originalId })
  await updateEntry(db, originalId, (entry) => ({ ...entry, supersededBy: replacement.queueId }), now)
}

/**
 * Proves materialization from this client's own projection.
 *
 * An acknowledgement says the coordinator accepted the command. It does not say
 * this client has seen the result, and until it has, presenting the mutation as
 * done would be reporting somebody else's claim as observed fact.
 */
export async function proveMaterialized(
  db: ManifestDatabase,
  entry: QueueEntry,
  now: number,
): Promise<QueueEntry | undefined> {
  if (entry.resourceId === null) {
    return undefined
  }
  const projection = await db.get('projection_tasks', [entry.repository, entry.resourceId])
  if (projection === undefined) {
    return undefined
  }
  if (entry.baseEventId !== null && projection.compatibilityRevision === entry.baseEventId) {
    // The projection still shows the revision this intent was built against, so
    // nothing has moved: the mutation is not yet proven here.
    //
    // The comparison is against the compatibility revision because that is the
    // vocabulary `baseEventId` is recorded in. Comparing it against
    // `sourceEventId` -- the kind 30911 event this projection was decoded from --
    // would compare two different revision spaces, never match, and therefore
    // declare every acknowledged entry materialized the instant a projection
    // existed, whether or not the mutation had actually landed.
    return undefined
  }
  return updateEntry(db, entry.queueId, (current) => ({ ...current, state: 'materialized', error: null }), now)
}
