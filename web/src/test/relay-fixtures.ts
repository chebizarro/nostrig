import { schnorr } from '@noble/curves/secp256k1'
import { bytesToHex } from '@noble/hashes/utils'
import { generateSecretKey, getPublicKey, nip44 as nostrToolsNip44 } from 'nostr-tools'
import { computeEventId } from '../domain/nostr/serialize'
import { ZERO_HEX_128, ZERO_HEX_64, type NostrEvent } from '../domain/wire/nostr-event'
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

/**
 * Builds a full three-layer NIP-59 notification delivery wrap.
 *
 * Layer 1: rumor (kind 1900, unsigned) — the operation envelope carrying the
 *   NotificationDeliveryV1 payload.
 * Layer 2: seal (kind 13, signed by the worker, NIP-44 encrypted to the
 *   recipient).
 * Layer 3: gift wrap (kind 1059, ephemeral key).
 *
 * This mirrors the Go notificationworker delivery path so that tests exercise
 * the real NIP-59 structure rather than a stripped-down convenience.
 */
export async function buildNotificationDeliveryWrap(
  worker: { sign(event: { kind: number; created_at: number; tags: readonly (readonly string[])[]; content: string }): Promise<NostrEvent>; nip44Encrypt(peerPubkey: string, plaintext: string): Promise<string>; pubkey: string },
  recipient: string,
  deliveryPayload: Record<string, unknown>,
  repository: string,
  policyEventId: string,
  options: { createdAt: number; randomSeconds?: () => number },
): Promise<{ wrap: NostrEvent; rumor: NostrEvent }> {
  const random = options.randomSeconds ?? (() => Math.floor(Math.random() * 2 * 24 * 60 * 60))
  const now = Math.floor(options.createdAt / 1000)

  const operationEnvelope: Record<string, unknown> = {
    schema: 'manifest.operation.v1',
    domain: 'notification',
    op: 'notification/deliver',
    repository,
    policy: `30910:${'c'.repeat(64)}:${repository}:policy:current`,
    policy_event_id: policyEventId,
    value: deliveryPayload,
  }
  const operationTags: string[][] = [
    ['s', 'manifest.operation.v1'],
    ['t', 'manifest:notification'],
    ['o', 'notification/deliver'],
    ['a', repository],
    ['a', operationEnvelope['policy'] as string],
  ]

  const rumorBase: NostrEvent = {
    kind: 1900,
    id: ZERO_HEX_64,
    pubkey: worker.pubkey,
    created_at: options.createdAt,
    tags: operationTags,
    content: JSON.stringify(operationEnvelope),
    sig: ZERO_HEX_128,
  }
  const rumorId = computeEventId(rumorBase)
  const rumor: NostrEvent = { ...rumorBase, id: rumorId }

  const sealContent = await worker.nip44Encrypt(recipient, JSON.stringify({
    id: rumor.id,
    pubkey: rumor.pubkey,
    created_at: rumor.created_at,
    kind: rumor.kind,
    tags: rumor.tags,
    content: rumor.content,
  }))
  const seal = await worker.sign({
    kind: 13,
    created_at: Math.max(0, now - random()),
    tags: [],
    content: sealContent,
  })

  const ephemeralSecret = generateSecretKey()
  const ephemeralPubkey = getPublicKey(ephemeralSecret)
  const conversation = nostrToolsNip44.getConversationKey(ephemeralSecret, recipient)
  const wrapContent = nostrToolsNip44.encrypt(JSON.stringify(seal), conversation)
  const unsignedWrap: NostrEvent = {
    kind: 1059,
    id: ZERO_HEX_64,
    pubkey: ephemeralPubkey,
    created_at: Math.max(0, now - random()),
    tags: [['p', recipient]],
    content: wrapContent,
    sig: ZERO_HEX_128,
  }
const wrapId = computeEventId(unsignedWrap)
  const wrap: NostrEvent = {
    ...unsignedWrap,
    id: wrapId,
    sig: bytesToHex(schnorr.sign(wrapId, ephemeralSecret)),
  }
  return { wrap, rumor }
}

/**
 * NIP-01 filter matching, as a relay actually performs it.
 *
 * This is deliberately the wire shape -- the object a relay receives inside a
 * REQ frame, with `#`-prefixed tag keys -- and not the client's internal
 * `Filter` type. The fixture must answer the question the client actually put on
 * the wire, because the whole class of bug worth catching here is the client
 * asking a different question than it meant to.
 */
export type WireFilter = Record<string, unknown>

function asStringArray(value: unknown): string[] | undefined {
  return Array.isArray(value) ? value.filter((entry): entry is string => typeof entry === 'string') : undefined
}

function asNumberArray(value: unknown): number[] | undefined {
  return Array.isArray(value) ? value.filter((entry): entry is number => typeof entry === 'number') : undefined
}

/**
 * Does one event satisfy one wire filter?
 *
 * NIP-01: every named condition must hold (AND across fields), and within a
 * field any listed value suffices (OR within a field). A tag condition `#x`
 * holds when the event carries at least one tag whose name is `x` and whose
 * first value is listed. `limit` is not a match condition -- it caps the
 * result set -- so it is handled by the caller.
 *
 * `search` (NIP-50) is intentionally ignored: relays without NIP-50 ignore it
 * too, and treating it as a hard condition would make the fixture stricter than
 * the network it stands in for.
 */
export function eventMatchesWireFilter(event: NostrEvent, filter: WireFilter): boolean {
  const ids = asStringArray(filter['ids'])
  if (ids !== undefined && ids.length !== 0 && !ids.includes(event.id)) return false

  const authors = asStringArray(filter['authors'])
  if (authors !== undefined && authors.length !== 0 && !authors.includes(event.pubkey)) return false

  const kinds = asNumberArray(filter['kinds'])
  if (kinds !== undefined && kinds.length !== 0 && !kinds.includes(event.kind)) return false

  const since = filter['since']
  if (typeof since === 'number' && event.created_at < since) return false

  const until = filter['until']
  if (typeof until === 'number' && event.created_at > until) return false

  for (const [key, raw] of Object.entries(filter)) {
    if (!key.startsWith('#')) continue
    const wanted = asStringArray(raw)
    if (wanted === undefined || wanted.length === 0) continue
    const name = key.slice(1)
    const satisfied = event.tags.some(
      (tag) => tag.length >= 2 && tag[0] === name && wanted.includes(tag[1] as string),
    )
    if (!satisfied) return false
  }

  return true
}

/**
 * The events one REQ is entitled to, in the store's order.
 *
 * A REQ carries one or more filters and the subscription receives the union of
 * what each filter matches. `limit` is per-filter and means "the newest N", so
 * it is applied per filter against `created_at` before the union -- but the
 * surviving events are then emitted in store order, because several tests
 * depend on scripted delivery order and a relay is free to choose it anyway.
 */
export function selectForRequest(
  store: readonly NostrEvent[],
  filters: readonly WireFilter[],
): NostrEvent[] {
  const chosen = new Set<number>()
  for (const filter of filters) {
    const indices: number[] = []
    for (let index = 0; index < store.length; index += 1) {
      if (eventMatchesWireFilter(store[index] as NostrEvent, filter)) indices.push(index)
    }
    const limit = filter['limit']
    const capped =
      typeof limit === 'number' && limit > 0 && indices.length > limit
        ? [...indices]
            .sort((left, right) => {
              const delta = (store[right] as NostrEvent).created_at - (store[left] as NostrEvent).created_at
              return delta !== 0 ? delta : left - right
            })
            .slice(0, limit)
        : indices
    for (const index of capped) chosen.add(index)
  }
  return [...chosen].sort((left, right) => left - right).map((index) => store[index] as NostrEvent)
}

/** What one fake relay will do when a subscription arrives. */
export interface RelayScript {
  /**
   * The relay's store. A subscription receives the subset its filters match --
   * never the whole list because it happened to be scripted here.
   */
  readonly events?: readonly NostrEvent[]
  /**
   * The same store, written per stream for readability at the call site.
   *
   * The grouping is documentation, not routing: every group is unioned into one
   * store and delivery is decided by filter match alone. Scripting an event
   * under `entities` does not make an entities subscription receive it -- the
   * subscription's filter has to actually name its kind and tags. That is the
   * point: a client that asks for the wrong topic gets nothing here, exactly as
   * it would from a real relay.
   */
  readonly eventsByStream?: Readonly<Record<string, readonly NostrEvent[]>>
  /**
   * Events delivered to every subscription regardless of its filter.
   *
   * This models a relay that answers a question nobody asked -- buggy, or
   * hostile. It is the only way to get an unmatched event across the wire, and
   * it has to be asked for by name, because a client is not entitled to assume
   * a relay is honest: it must validate what arrives rather than trust that it
   * arrived. Tests that pin "the client refuses X" use this deliberately, and a
   * reader can see at the call site that the relay is the misbehaving party.
   */
  readonly unsolicitedEvents?: readonly NostrEvent[]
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
  /** How the relay responds to EVENT (publish) frames. */
  readonly okMode?: 'accept' | 'refuse' | 'duplicate' | 'silent' | 'disconnect'
  /** The reason string for a refusal OK frame. */
  readonly okRefuseReason?: string
  /** Emit an AUTH challenge frame after connection opens. */
  readonly authChallenge?: boolean
  /** Send a deliberately malformed EVENT frame (triggers EVENT-decode catch). */
  readonly malformedEventPayload?: boolean
}

export interface FakeRelay {
  readonly url: string
  script: RelayScript
  connections: number
  readonly requests: string[][]
  /** Every REQ this relay answered, with what it actually matched. */
  readonly answered: { subscriptionId: string; filters: WireFilter[]; delivered: string[] }[]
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
 *
 * They also answer the question they were asked, and only that question. This
 * fleet matches each stored event against the REQ's actual filters, so a
 * subscription that names the wrong kind, the wrong topic or the wrong anchor
 * receives nothing -- which is the entire value of the fixture. An earlier
 * version keyed delivery off the subscription id's stream prefix instead, which
 * made every test structurally blind to a mis-addressed query: dashboards were
 * being fetched from no relay at all and the whole suite stayed green. A relay
 * that answers regardless of what it was asked proves only that the client can
 * parse a frame.
 */
/** One relay's store: `events` and every `eventsByStream` group, unioned by event id. */
function relayStore(script: RelayScript): NostrEvent[] {
  const store: NostrEvent[] = []
  const seen = new Set<string>()
  const push = (event: NostrEvent): void => {
    if (seen.has(event.id)) return
    seen.add(event.id)
    store.push(event)
  }
  for (const event of script.events ?? []) push(event)
  for (const group of Object.values(script.eventsByStream ?? {})) {
    for (const event of group) push(event)
  }
  return store
}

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
      answered: [],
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
          if (frame[0] === 'EVENT') {
            queueMicrotask(() => {
              if (closed) return
              const okMode = relay.script.okMode ?? 'accept'
              const eventId = typeof frame[1] === 'object' && frame[1] !== null && typeof (frame[1] as Record<string, unknown>)['id'] === 'string'
                ? (frame[1] as Record<string, unknown>)['id'] as string
                : ''
              if (okMode === 'silent') return
              if (okMode === 'disconnect') {
                closed = true
                handlers.onClose('relay dropped the connection')
                return
              }
              const reason = okMode === 'refuse' ? (relay.script.okRefuseReason ?? 'blocked') : ''
              const accepted = okMode !== 'refuse'
              handlers.onMessage(JSON.stringify(['OK', eventId, accepted, reason]))
              if (okMode === 'duplicate') {
                handlers.onMessage(JSON.stringify(['OK', eventId, accepted, reason]))
              }
            })
          }
          return
        }
        const subscriptionId = frame[1] as string
        const filters = frame.slice(2) as WireFilter[]
        relay.requests.push([subscriptionId, JSON.stringify(filters)])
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
          const store = relayStore(script)
          const scripted = [...selectForRequest(store, filters), ...(script.unsolicitedEvents ?? [])]
          relay.answered.push({ subscriptionId, filters, delivered: scripted.map((event) => event.id) })
          const ordered = script.reverse === true ? [...scripted].reverse() : scripted
          let delivered = 0
          for (const event of ordered) {
            for (let copy = 0; copy < (script.duplicateEvents ?? 1); copy += 1) {
              if (closed) {
                return
              }
                if (script.malformedEventPayload === true) {
                handlers.onMessage(JSON.stringify(['EVENT', subscriptionId, 'not-a-valid-event-object']))
              } else {
                handlers.onMessage(JSON.stringify(['EVENT', subscriptionId, event]))
              }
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
        if (relay.script.authChallenge === true) {
          handlers.onMessage(JSON.stringify(['AUTH', 'challenge-token']))
        }
      }
    })
    return socket
  }

  return { factory, relays }
}
