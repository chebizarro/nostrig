import { openDB, type DBSchema, type IDBPDatabase } from 'idb'
import type { NostrEvent } from '../wire/nostr-event'
import type { FieldConflictRecord, TaskStateV3 } from '../protocol/task-state'
import type { FoldSource, PendingOperation, Completeness as FoldCompleteness } from '../materializer'
import type { CoverageRecord, TaskEvidence } from './evidence'
import type { QueueEntry } from '../mutation/queue'
import type { EntityType } from '../relay/entity-types'

/**
 * The local cache, and what is authoritative in it.
 *
 * Exactly one store is durable truth: `raw_events` holds signature-verified
 * events, which are self-authenticating and therefore safe to keep. Everything
 * else -- projections, evidence -- is disposable and rebuildable from them. That
 * split is what makes a schema change a rebuild rather than a migration
 * negotiation, and it is why a corrupted projection can never become a claim
 * about the repository that outlives the events supporting it.
 *
 * IndexedDB is never authoritative. It is a cache of what relays proved.
 */

export const DATABASE_NAME = 'manifest-web'
export const DATABASE_VERSION = 2

/**
 * Bumped whenever a projection's *shape or meaning* changes without the
 * database schema changing. A mismatch triggers a rebuild from `raw_events`
 * rather than a reinterpretation of rows written under older rules.
 */
export const PROJECTION_VERSION = 2

export interface StoredEvent {
  readonly id: string
  readonly kind: number
  readonly pubkey: string
  readonly created_at: number
  readonly tags: readonly (readonly string[])[]
  readonly content: string
  readonly sig: string
  /** Every relay this exact event was seen on. Corroboration, not a count. */
  readonly relays: readonly string[]
  readonly firstSeenAt: number
  readonly lastSeenAt: number
}

export interface TaskProjection {
  readonly repository: string
  readonly taskId: string
  readonly state: TaskStateV3
  readonly evidence: TaskEvidence
  /** The certified fold's retained semantic diagnostics. */
  readonly conflicts: readonly FieldConflictRecord[]
  readonly pendingOperations: readonly PendingOperation[]
  readonly foldSource: FoldSource
  readonly foldCompleteness: FoldCompleteness
  readonly operationFilterDigest: string | null
  /** The checkpoint event this projection was seeded from. */
  readonly sourceEventId: string
  readonly sourceCreatedAt: number
  readonly compatibilityRevision: string
  readonly status: string
  readonly statusCategory: string
  readonly projectionVersion: number
}

export interface EntityProjection {
  readonly coordinate: string
  readonly type: EntityType
  readonly scope: string
  readonly entityId: string
  readonly author: string
  /** Canonical `data` bytes, carried verbatim until a family decoder lands. */
  readonly data: string
  readonly sourceEventId: string
  readonly sourceCreatedAt: number
  readonly projectionVersion: number
}

export interface InboxItem {
  /**
   * The dual-derivation idempotency key. A received worker delivery and a
   * locally derived candidate coalesce here rather than appearing twice, which
   * is what makes receive-only reading safe before local derivation lands.
   */
  readonly idempotencyKey: string
  readonly source: 'received' | 'derived'
  readonly wrapEventId: string
  readonly recipient: string
  readonly createdAt: number
  readonly firstSeenAt: number
  /** Sealed bytes. Nothing is opened without the signer, which lives in the window. */
  readonly sealed: string
  readonly opened: boolean
}

export interface MetaRecord {
  readonly key: string
  readonly value: unknown
}

export interface ManifestSchema extends DBSchema {
  raw_events: {
    key: string
    value: StoredEvent
    indexes: { 'by-kind-created_at': [number, number] }
  }
  coverage: {
    key: [string, string]
    value: CoverageRecord
    indexes: { 'by-stream': string }
  }
  projection_tasks: {
    key: [string, string]
    value: TaskProjection
    indexes: { 'by-status-category': string; 'by-repository': string }
  }
  projection_entities: {
    key: string
    value: EntityProjection
    indexes: { 'by-type': string; 'by-scope': string }
  }
  inbox: {
    key: string
    value: InboxItem
    indexes: { 'by-created_at': number }
  }
  meta: {
    key: string
    value: MetaRecord
  }
  /**
   * Signed mutation intents awaiting an authoritative outcome.
   *
   * This store is durable and is *not* a projection: it holds bytes a caller
   * signed, which cannot be rebuilt from anything else. A rebuild must never
   * clear it.
   */
  mutation_queue: {
    key: string
    value: QueueEntry
    indexes: { 'by-state': string; 'by-resource': string }
  }
}

export type ManifestDatabase = IDBPDatabase<ManifestSchema>

/** The stores that are rebuilt rather than migrated. */
export const DISPOSABLE_STORES = ['projection_tasks', 'projection_entities'] as const

export async function openManifestDatabase(name: string = DATABASE_NAME): Promise<ManifestDatabase> {
  return openDB<ManifestSchema>(name, DATABASE_VERSION, {
    upgrade(db) {
      if (!db.objectStoreNames.contains('raw_events')) {
        const events = db.createObjectStore('raw_events', { keyPath: 'id' })
        events.createIndex('by-kind-created_at', ['kind', 'created_at'])
      }
      if (!db.objectStoreNames.contains('coverage')) {
        const coverage = db.createObjectStore('coverage', { keyPath: ['relay', 'filterDigest'] })
        coverage.createIndex('by-stream', 'stream')
      }
      if (!db.objectStoreNames.contains('projection_tasks')) {
        const tasks = db.createObjectStore('projection_tasks', { keyPath: ['repository', 'taskId'] })
        tasks.createIndex('by-status-category', 'statusCategory')
        tasks.createIndex('by-repository', 'repository')
      }
      if (!db.objectStoreNames.contains('projection_entities')) {
        const entities = db.createObjectStore('projection_entities', { keyPath: 'coordinate' })
        entities.createIndex('by-type', 'type')
        entities.createIndex('by-scope', 'scope')
      }
      if (!db.objectStoreNames.contains('inbox')) {
        const inbox = db.createObjectStore('inbox', { keyPath: 'idempotencyKey' })
        inbox.createIndex('by-created_at', 'createdAt')
      }
      if (!db.objectStoreNames.contains('meta')) {
        db.createObjectStore('meta', { keyPath: 'key' })
      }
      if (!db.objectStoreNames.contains('mutation_queue')) {
        const queue = db.createObjectStore('mutation_queue', { keyPath: 'queueId' })
        queue.createIndex('by-state', 'state')
        queue.createIndex('by-resource', 'resourceId')
      }
    },
    blocked() {
      // Another tab holds an older version open. Saying so beats silently
      // running against a schema this build does not understand.
      console.warn('manifest: a database upgrade is blocked by another tab')
    },
  })
}

export function eventFromStored(stored: StoredEvent): NostrEvent {
  return {
    kind: stored.kind,
    id: stored.id,
    pubkey: stored.pubkey,
    created_at: stored.created_at,
    tags: stored.tags,
    content: stored.content,
    sig: stored.sig,
  }
}
