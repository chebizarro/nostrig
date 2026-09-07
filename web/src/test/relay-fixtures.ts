import { schnorr } from '@noble/curves/secp256k1'
import { bytesToHex } from '@noble/hashes/utils'
import { computeEventId } from '../domain/nostr/serialize'
import { ZERO_HEX_128, type NostrEvent } from '../domain/wire/nostr-event'
import { frontierDigest, taskCheckpointJson, type TaskCheckpointV3 } from '../domain/protocol/validate'
import { buildDValue, taskCheckpointDValue } from '../domain/protocol/coordinates'
import { ENTITY_NAMESPACES, type EntityType } from '../domain/relay/entity-types'
import type { RelaySocket, RelaySocketFactory, RelaySocketHandlers } from '../domain/relay/socket'
import type { OperationDomain, OperationName } from '../domain/protocol/operation'

/** A deterministic signer, so a fixture event has a real, checkable signature. */
export class TestSigner {
  readonly secret: Uint8Array
  readonly pubkey: string

  constructor(seed: number) {
    this.secret = new Uint8Array(32).fill(seed)
    this.pubkey = bytesToHex(schnorr.getPublicKey(this.secret))
  }

  sign(event: Omit<NostrEvent, 'id' | 'sig' | 'pubkey'>): NostrEvent {
    const unsigned: NostrEvent = { ...event, pubkey: this.pubkey, id: '0'.repeat(64), sig: ZERO_HEX_128 }
    const id = computeEventId(unsigned)
    return { ...unsigned, id, sig: bytesToHex(schnorr.sign(id, this.secret)) }
  }
}

export const REPOSITORY = `30617:${'a'.repeat(64)}:manifest/repo`
export const POLICY_AUTHOR = 'b'.repeat(64)
export const POLICY = `30910:${POLICY_AUTHOR}:${buildDValue('policy', REPOSITORY, 'current')}`

export interface CheckpointFixture {
  readonly taskId: string
  readonly title?: string
  readonly status?: string
  readonly statusCategory?: string
  readonly createdAt: number
  readonly frontier?: readonly string[]
  readonly assignee?: string
  readonly projectIds?: readonly string[]
  readonly compatibilityRevision?: string
}

export function buildCheckpointEvent(signer: TestSigner, fixture: CheckpointFixture): NostrEvent {
  const frontier = [...(fixture.frontier ?? [])].sort()
  const status = fixture.status ?? 'open'
  const statusCategory = fixture.statusCategory ?? 'unstarted'
  const projectIds = [...(fixture.projectIds ?? [])]
  const task: Record<string, unknown> = {
    id: fixture.taskId,
    title: fixture.title ?? `task ${fixture.taskId}`,
    status,
    status_category: statusCategory,
    repository: REPOSITORY,
  }
  if (fixture.assignee !== undefined) task['assignee'] = fixture.assignee
  if (projectIds.length !== 0) task['project_ids'] = projectIds
  const content = JSON.stringify({
    schema: 'manifest.task-checkpoint.v3',
    repository: REPOSITORY,
    policy: POLICY,
    policy_event_id: 'c'.repeat(64),
    protocol_version: '3',
    materializer_version: 'work-item-1',
    frontier,
    frontier_digest: frontierDigest(frontier),
    compatibility_revision: fixture.compatibilityRevision ?? 'd'.repeat(64),
    task,
  })
  const tags: string[][] = [
    ['s', 'manifest.task-checkpoint.v3'],
    ['d', taskCheckpointDValue(REPOSITORY, fixture.taskId)],
    ['t', 'manifest:task-checkpoint'],
    ['a', REPOSITORY],
    ['a', POLICY],
    ['status', status],
    ['status-category', statusCategory],
  ]
  if (fixture.assignee !== undefined) tags.push(['assignee', fixture.assignee])
  for (const project of projectIds) tags.push(['project', project])
  return signer.sign({ kind: 30911, created_at: fixture.createdAt, tags, content })
}

export function buildOperationEvent(
  signer: TestSigner,
  options: {
    readonly taskId: string
    readonly createdAt: number
    readonly domain?: OperationDomain
    readonly op: OperationName
    readonly parents?: readonly string[]
    readonly field?: string
    readonly value?: unknown
    readonly elementId?: string
    readonly targets?: readonly string[]
  },
): NostrEvent {
  const domain = options.domain ?? 'task'
  const body: Record<string, unknown> = {
    schema: 'manifest.operation.v1',
    domain,
    op: options.op,
    repository: REPOSITORY,
    task_id: options.taskId,
    policy: POLICY,
    policy_event_id: 'c'.repeat(64),
  }
  if (options.parents !== undefined) body['parents'] = [...options.parents]
  if (options.field !== undefined) body['field'] = options.field
  if (options.elementId !== undefined) body['element_id'] = options.elementId
  if (options.value !== undefined) body['value'] = options.value
  if (options.targets !== undefined) body['targets'] = [...options.targets]
  return signer.sign({
    kind: 1900,
    created_at: options.createdAt,
    tags: [
      ['s', 'manifest.operation.v1'],
      ['t', `manifest:${domain}`],
      ['o', options.op],
      ['a', REPOSITORY],
      ['a', POLICY],
      ...(options.targets ?? []).map((target) => ['a', target]),
    ],
    content: JSON.stringify(body),
  })
}

export function buildCheckpointFromSnapshot(
  signer: TestSigner,
  checkpoint: TaskCheckpointV3,
  createdAt: number,
): NostrEvent {
  const tags: string[][] = [
    ['s', checkpoint.schema],
    ['d', taskCheckpointDValue(checkpoint.repository, checkpoint.task.id)],
    ['t', 'manifest:task-checkpoint'],
    ['a', checkpoint.repository],
    ['a', checkpoint.policy],
    ['status', checkpoint.task.status],
    ['status-category', checkpoint.task.status_category],
  ]
  for (const [name, value] of [
    ['team', checkpoint.task.team_id],
    ['workflow-state', checkpoint.task.workflow_state_id],
    ['assignee', checkpoint.task.assignee],
    ['cycle', checkpoint.task.cycle_id],
  ] as const) {
    if (value !== undefined && value !== '') tags.push([name, value])
  }
  for (const project of checkpoint.task.project_ids ?? []) tags.push(['project', project])
  return signer.sign({ kind: 30911, created_at: createdAt, tags, content: taskCheckpointJson(checkpoint) })
}

export function buildEntityEvent(
  signer: TestSigner,
  options: {
    readonly type: EntityType
    readonly scope: string
    readonly id: string
    readonly createdAt: number
    readonly data?: Record<string, unknown>
  },
): NostrEvent {
  const content = JSON.stringify({
    schema: 'manifest.collaboration-entity.v1',
    type: options.type,
    scope: options.scope,
    id: options.id,
    data: options.data ?? { schema: 'manifest.organization-team.v1', id: options.id },
  })
  return signer.sign({
    kind: 30910,
    created_at: options.createdAt,
    tags: [
      ['s', 'manifest.collaboration-entity.v1'],
      ['d', buildDValue(ENTITY_NAMESPACES[options.type], options.scope, options.id)],
      ['t', `manifest:${options.type}`],
      ['a', options.scope],
    ],
    content,
  })
}

export function organizationCoordinate(author: string, id: string): string {
  return `30910:${author}:${buildDValue('org', REPOSITORY, id)}`
}

export function teamCoordinate(author: string, organization: string, id: string): string {
  return `30910:${author}:${buildDValue('team', organization, id)}`
}

export function buildGiftWrapEvent(
  signer: TestSigner,
  recipient: string,
  createdAt: number,
  sealed: string,
): NostrEvent {
  return signer.sign({
    kind: 1059,
    created_at: createdAt,
    tags: [['p', recipient]],
    content: sealed,
  })
}

/** What one fake relay will do when a subscription arrives. */
export interface RelayScript {
  /** Events served for any subscription, in the order given. */
  readonly events?: readonly NostrEvent[]
  /** Per-filter-digest overrides, matched on the subscription id. */
  readonly eventsByStream?: Readonly<Record<string, readonly NostrEvent[]>>
  /** Omit EOSE entirely: the relay never says it reached the end of its store. */
  readonly withholdEose?: boolean
  /** Answer a subscription with CLOSED instead. */
  readonly closeSubscriptions?: string
  /** Fail to connect at all. */
  readonly unreachable?: boolean
  /** Drop the connection after this many delivered events. */
  readonly dropAfterEvents?: number
  /** Deliver each event this many times. */
  readonly duplicateEvents?: number
  /** Deliver events in reverse order. */
  readonly reverse?: boolean
  /** Emit a frame the client cannot parse before anything else. */
  readonly garbageFirst?: boolean
}

export interface FakeRelay {
  readonly url: string
  script: RelayScript
  connections: number
  readonly requests: string[][]
  /** Bring a previously unreachable relay back up. */
  recover(): void
  /** Drop the currently active socket as though the relay vanished. */
  disconnect(reason?: string): void
}

/**
 * A scripted relay fleet.
 *
 * Real relays fail in specific, boring ways -- they replay, they reorder, they
 * go quiet without ever sending EOSE, they close a subscription mid-answer, they
 * disappear. Each of those changes what this client is entitled to claim, so
 * each one is scripted here rather than hoped for against a live relay.
 */
export function fakeRelayFleet(specs: readonly { url: string; script: RelayScript }[]): {
  factory: RelaySocketFactory
  relays: Map<string, FakeRelay>
} {
  const relays = new Map<string, FakeRelay>()
  for (const spec of specs) {
    relays.set(spec.url, {
      url: spec.url,
      script: spec.script,
      connections: 0,
      requests: [],
      recover() {
        this.script = { ...this.script, unreachable: false }
      },
      disconnect() { /* replaced when a socket is opened */ },
    })
  }

  const factory: RelaySocketFactory = (url, handlers: RelaySocketHandlers) => {
    const relay = relays.get(url)
    if (relay === undefined) {
      throw new Error(`no fake relay for ${url}`)
    }
    relay.connections += 1
    let closed = false
    relay.disconnect = (reason = 'relay dropped the connection') => {
      if (closed) return
      closed = true
      handlers.onClose(reason)
    }
    const socket: RelaySocket = {
      url,
      send(payload: string) {
        if (closed) {
          return
        }
        const frame = JSON.parse(payload) as unknown[]
        if (frame[0] !== 'REQ') {
          return
        }
        const subscriptionId = frame[1] as string
        relay.requests.push([subscriptionId, JSON.stringify(frame.slice(2))])
        queueMicrotask(() => {
          if (closed) {
            return
          }
          const script = relay.script
          if (script.garbageFirst === true) {
            handlers.onMessage('not json at all')
          }
          if (script.closeSubscriptions !== undefined) {
            handlers.onMessage(JSON.stringify(['CLOSED', subscriptionId, script.closeSubscriptions]))
            return
          }
          const stream = subscriptionId.split('-')[0] as string
          const scripted = script.eventsByStream?.[stream] ?? script.events ?? []
          const ordered = script.reverse === true ? [...scripted].reverse() : scripted
          let delivered = 0
          for (const event of ordered) {
            for (let copy = 0; copy < (script.duplicateEvents ?? 1); copy += 1) {
              if (closed) {
                return
              }
              handlers.onMessage(JSON.stringify(['EVENT', subscriptionId, event]))
              delivered += 1
              if (script.dropAfterEvents !== undefined && delivered >= script.dropAfterEvents) {
                closed = true
                handlers.onClose('relay dropped the connection')
                return
              }
            }
          }
          if (script.withholdEose !== true) {
            handlers.onMessage(JSON.stringify(['EOSE', subscriptionId]))
          }
        })
      },
      close() {
        closed = true
      },
    }
    queueMicrotask(() => {
      if (relay.script.unreachable === true) {
        handlers.onError('connection refused')
        return
      }
      if (!closed) {
        handlers.onOpen()
      }
    })
    return socket
  }

  return { factory, relays }
}
