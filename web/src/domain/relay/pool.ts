import { decodeNostrEvent, type NostrEvent } from '../wire/nostr-event'
import { parseStrictJson } from '../wire/canonical-json'
import { filterToWire, type FilterSet } from '../nostr/filter'
import type { RelaySocket, RelaySocketFactory } from './socket'

export type AuthSigner = (unsigned: Omit<NostrEvent, 'id' | 'sig' | 'pubkey'>) => NostrEvent

/** Socket lifecycle only. Completeness remains a FreshnessEvidence decision. */
export type RelayPhase = 'idle' | 'connecting' | 'subscribed' | 'backing-off' | 'offline' | 'stopped'

export interface RelayHealth {
  readonly relay: string
  readonly phase: RelayPhase
  readonly attempt: number
  readonly nextAttemptAt: number | null
  readonly lastMessageAt: number | null
  readonly lastEOSEAt: number | null
  readonly activeFilterDigests: readonly string[]
  readonly settledFilterDigests: readonly string[]
  readonly openGapCodes: readonly string[]
  readonly lastErrorCode: string | null
}

export type PoolEvent =
  | { readonly type: 'event'; readonly relay: string; readonly digest: string; readonly event: NostrEvent }
  | { readonly type: 'eose'; readonly relay: string; readonly digest: string }
  | { readonly type: 'closed'; readonly relay: string; readonly digest: string; readonly reason: string }
  | { readonly type: 'auth-required'; readonly relay: string; readonly digest: string; readonly reason: string }
  | { readonly type: 'relay-open'; readonly relay: string }
  | { readonly type: 'relay-down'; readonly relay: string; readonly reason: string }
  | { readonly type: 'malformed'; readonly relay: string; readonly reason: string; readonly digest?: string }
  | { readonly type: 'ok'; readonly relay: string; readonly eventId: string; readonly accepted: boolean; readonly reason: string }

export interface RelayPoolOptions {
  readonly relays: readonly string[]
  readonly socketFactory: RelaySocketFactory
  readonly onEvent: (event: PoolEvent) => void
  readonly onHealth?: (health: readonly RelayHealth[]) => void
  readonly setTimeoutFn?: (handler: () => void, ms: number) => unknown
  readonly clearTimeoutFn?: (handle: unknown) => void
  readonly now?: () => number
  readonly random?: () => number
  readonly online?: boolean
  readonly signal?: AbortSignal
  readonly signer?: AuthSigner
}

export interface RelaySubscriptionOptions {
  /** Volatile subscriptions never own a cursor, evidence row, or reconnect settlement. */
  readonly volatile?: boolean
  /** Build the wire request for this relay without changing the logical digest. */
  readonly wireSetForRelay?: (relay: string, logical: FilterSet) => FilterSet
}

interface Subscription {
  readonly id: string
  readonly digest: string
  readonly set: FilterSet
  readonly volatile: boolean
  readonly wireSetForRelay?: (relay: string, logical: FilterSet) => FilterSet
}

interface Connection {
  readonly url: string
  socket: RelaySocket | null
  phase: RelayPhase
  attempts: number
  retryHandle: unknown
  nextAttemptAt: number | null
  generation: number
  lastMessageAt: number | null
  lastEOSEAt: number | null
  lastErrorCode: string | null
  disconnectedGap: boolean
  readonly live: Map<string, Subscription>
  readonly settledDurable: Set<string>
  readonly closedAttempts: Map<string, number>
  readonly closedRetryHandles: Map<string, unknown>
  readonly terminalSubscriptions: Set<string>
  readonly authRetried: Set<string>
  authChallenge?: string
}

const BASE_BACKOFF_MS = 1_000
const MAX_BACKOFF_MS = 60_000

function sortedUnique(values: readonly string[]): string[] {
  return [...new Set(values)].sort()
}

export class RelayPool {
  private readonly options: RelayPoolOptions
  private readonly connections = new Map<string, Connection>()
  private readonly subscriptions = new Map<string, Subscription>()
  private counter = 0
  private stopped = false
  private online: boolean

  constructor(options: RelayPoolOptions) {
    this.options = options
    this.online = options.online ?? true
    for (const url of options.relays) {
      this.connections.set(url, {
        url, socket: null, phase: this.online ? 'idle' : 'offline', attempts: 0,
        retryHandle: null, nextAttemptAt: null, generation: 0,
        lastMessageAt: null, lastEOSEAt: null, lastErrorCode: null, disconnectedGap: false,
        live: new Map(), settledDurable: new Set(), closedAttempts: new Map(),
        closedRetryHandles: new Map(), terminalSubscriptions: new Set(),
        authRetried: new Set(),
      })
    }
    options.signal?.addEventListener('abort', () => this.close(), { once: true })
  }

  get relays(): string[] {
    return [...this.connections.keys()]
  }

  connect(): void {
    for (const connection of this.connections.values()) this.openConnection(connection)
    this.emitHealth()
  }

  subscribe(set: FilterSet, options: RelaySubscriptionOptions = {}): string {
    this.counter += 1
    const id = `${set.stream}-${set.digest.slice(0, 12)}-${this.counter}`
    const subscription: Subscription = {
      id, digest: set.digest, set, volatile: options.volatile === true,
      ...(options.wireSetForRelay === undefined ? {} : { wireSetForRelay: options.wireSetForRelay }),
    }
    this.subscriptions.set(id, subscription)
    for (const connection of this.connections.values()) {
      if (!subscription.volatile) connection.settledDurable.delete(id)
      this.sendRequest(connection, subscription)
    }
    this.emitHealth()
    return id
  }

  publishToAll(event: NostrEvent): string[] {
    const asked: string[] = []
    const frame = JSON.stringify(['EVENT', event])
    for (const connection of this.connections.values()) {
      if (connection.phase === 'subscribed' && connection.socket !== null) {
        connection.socket.send(frame)
        asked.push(connection.url)
      }
    }
    return asked
  }

  unsubscribe(id: string): void {
    const subscription = this.subscriptions.get(id)
    if (subscription === undefined) return
    this.subscriptions.delete(id)
    for (const connection of this.connections.values()) {
      connection.settledDurable.delete(id)
      connection.terminalSubscriptions.delete(id)
      this.cancelSubscriptionRetries(connection, id)
      if (connection.live.delete(id) && connection.socket !== null) connection.socket.send(JSON.stringify(['CLOSE', id]))
      this.resetAttemptsIfSettled(connection)
    }
    this.emitHealth()
  }

  setOnline(online: boolean): void {
    if (this.stopped || this.online === online) return
    this.online = online
    if (!online) {
      for (const connection of this.connections.values()) {
        this.cancelRetry(connection)
        const wasActive = connection.socket !== null || connection.phase === 'connecting' || connection.phase === 'subscribed'
        connection.generation += 1
        connection.socket?.close()
        connection.socket = null
        connection.live.clear()
        connection.settledDurable.clear()
        connection.terminalSubscriptions.clear()
        connection.authRetried.clear()
        connection.authChallenge = undefined
        this.cancelSubscriptionRetries(connection)
        connection.phase = 'offline'
        connection.nextAttemptAt = null
        connection.lastErrorCode = 'relay-disconnected'
        connection.disconnectedGap = this.hasDurableSubscriptions()
        if (wasActive) this.options.onEvent({ type: 'relay-down', relay: connection.url, reason: 'browser offline' })
      }
      this.emitHealth()
      return
    }
    for (const connection of this.connections.values()) {
      connection.phase = 'idle'
      connection.nextAttemptAt = null
      this.openConnection(connection)
    }
    this.emitHealth()
  }

  close(): void {
    if (this.stopped) return
    this.stopped = true
    for (const connection of this.connections.values()) {
      this.cancelRetry(connection)
      connection.generation += 1
      connection.socket?.close()
      connection.socket = null
      connection.live.clear()
      connection.settledDurable.clear()
      connection.terminalSubscriptions.clear()
      connection.authRetried.clear()
      connection.authChallenge = undefined
      this.cancelSubscriptionRetries(connection)
      connection.phase = 'stopped'
      connection.nextAttemptAt = null
    }
    this.emitHealth()
  }

  private retryAfterAuth(connection: Connection): void {
    const retry = new Map<string, Subscription>()
    for (const [id, subscription] of this.subscriptions) {
      if (connection.terminalSubscriptions.has(id) && !connection.authRetried.has(id)) {
        connection.authRetried.add(id)
        connection.closedAttempts.delete(id)
        retry.set(id, subscription)
      }
    }
    for (const [id, subscription] of retry) {
      connection.terminalSubscriptions.delete(id)
      this.sendRequest(connection, subscription)
    }
    this.emitHealth()
  }

  healthSnapshot(): RelayHealth[] {
    const durable = [...this.subscriptions.values()].filter((subscription) => !subscription.volatile)
    return [...this.connections.values()].map((connection) => ({
      relay: connection.url,
      phase: connection.phase,
      attempt: connection.attempts,
      nextAttemptAt: connection.nextAttemptAt,
      lastMessageAt: connection.lastMessageAt,
      lastEOSEAt: connection.lastEOSEAt,
      activeFilterDigests: sortedUnique(durable.filter((subscription) => connection.live.has(subscription.id)).map((subscription) => subscription.digest)),
      settledFilterDigests: sortedUnique(durable.filter((subscription) => connection.settledDurable.has(subscription.id)).map((subscription) => subscription.digest)),
      openGapCodes: [
        ...(connection.disconnectedGap ? ['relay-disconnected'] : []),
        ...(connection.terminalSubscriptions.size === 0 ? [] : ['relay-closed-subscription']),
      ],
      lastErrorCode: connection.lastErrorCode,
    })).sort((left, right) => left.relay.localeCompare(right.relay))
  }

  private now(): number { return (this.options.now ?? Date.now)() }
  private random(): number {
    const value = (this.options.random ?? Math.random)()
    return Math.min(Math.max(value, 0), 0.999999999999)
  }
  private setTimeout(handler: () => void, ms: number): unknown { return (this.options.setTimeoutFn ?? globalThis.setTimeout)(handler, ms) }
  private clearTimeout(handle: unknown): void { ;(this.options.clearTimeoutFn ?? globalThis.clearTimeout)(handle as never) }
  private emitHealth(): void { this.options.onHealth?.(this.healthSnapshot()) }

  private cancelRetry(connection: Connection): void {
    if (connection.retryHandle !== null) this.clearTimeout(connection.retryHandle)
    connection.retryHandle = null
    connection.nextAttemptAt = null
  }

  private cancelSubscriptionRetries(connection: Connection, subscriptionId?: string, resetAttempts = true): void {
    const ids = subscriptionId === undefined ? [...connection.closedRetryHandles.keys()] : [subscriptionId]
    for (const id of ids) {
      const handle = connection.closedRetryHandles.get(id)
      if (handle !== undefined) this.clearTimeout(handle)
      connection.closedRetryHandles.delete(id)
      if (resetAttempts) connection.closedAttempts.delete(id)
    }
    if (subscriptionId === undefined && resetAttempts) connection.closedAttempts.clear()
  }

  private openConnection(connection: Connection): void {
    if (this.stopped || !this.online || connection.socket !== null || connection.phase === 'connecting') return
    this.cancelRetry(connection)
    connection.phase = 'connecting'
    const generation = ++connection.generation
    this.emitHealth()
    const socket = this.options.socketFactory(connection.url, {
      onOpen: () => {
        if (!this.current(connection, generation)) return
        connection.phase = 'subscribed'
        connection.live.clear()
        connection.settledDurable.clear()
        connection.terminalSubscriptions.clear()
        connection.authRetried.clear()
        connection.authChallenge = undefined
        this.cancelSubscriptionRetries(connection)
        this.options.onEvent({ type: 'relay-open', relay: connection.url })
        for (const subscription of this.subscriptions.values()) this.sendRequest(connection, subscription)
        this.resetAttemptsIfSettled(connection)
        this.emitHealth()
      },
      onMessage: (payload) => {
        if (!this.current(connection, generation)) return
        this.handleMessage(connection, payload)
      },
      onClose: (reason) => {
        if (!this.current(connection, generation)) return
        this.handleDown(connection, reason)
      },
      onError: (reason) => {
        if (!this.current(connection, generation)) return
        this.handleDown(connection, reason)
      },
    })
    connection.socket = socket
  }

  private current(connection: Connection, generation: number): boolean {
    return !this.stopped && connection.generation === generation
  }

  private handleDown(connection: Connection, reason: string): void {
    connection.generation += 1
    connection.socket?.close()
    connection.socket = null
    connection.live.clear()
    connection.settledDurable.clear()
    connection.terminalSubscriptions.clear()
    connection.authRetried.clear()
    connection.authChallenge = undefined
    this.cancelSubscriptionRetries(connection)
    connection.lastErrorCode = 'relay-disconnected'
    connection.disconnectedGap = this.hasDurableSubscriptions()
    this.options.onEvent({ type: 'relay-down', relay: connection.url, reason })
    if (!this.online) {
      connection.phase = 'offline'
      this.emitHealth()
      return
    }
    const bound = Math.min(MAX_BACKOFF_MS, BASE_BACKOFF_MS * (2 ** Math.min(connection.attempts, 16)))
    const delay = Math.floor(this.random() * bound)
    connection.attempts += 1
    connection.phase = 'backing-off'
    this.cancelRetry(connection)
    connection.nextAttemptAt = this.now() + delay
    connection.retryHandle = this.setTimeout(() => {
      connection.retryHandle = null
      connection.nextAttemptAt = null
      this.openConnection(connection)
    }, delay)
    this.emitHealth()
  }

  private sendRequest(connection: Connection, subscription: Subscription): void {
    if (connection.phase !== 'subscribed' || connection.socket === null) return
    connection.live.set(subscription.id, subscription)
    const wireSet = subscription.wireSetForRelay?.(connection.url, subscription.set) ?? subscription.set
    connection.socket.send(JSON.stringify(['REQ', subscription.id, ...wireSet.filters.map((filter) => filterToWire(filter))]))
  }

  private hasDurableSubscriptions(): boolean {
    return [...this.subscriptions.values()].some((subscription) => !subscription.volatile)
  }

  private resetAttemptsIfSettled(connection: Connection): void {
    const durable = [...this.subscriptions.values()].filter((subscription) => !subscription.volatile)
    if (durable.every((subscription) => connection.settledDurable.has(subscription.id))) {
      connection.attempts = 0
      connection.nextAttemptAt = null
      connection.disconnectedGap = false
    }
  }

  private handleMessage(connection: Connection, payload: string): void {
    connection.lastMessageAt = this.now()
    let message: unknown
    try { message = parseStrictJson(payload) } catch (error) {
      connection.lastErrorCode = 'malformed-relay-message'
      this.options.onEvent({ type: 'malformed', relay: connection.url, reason: `unparseable relay message: ${(error as Error).message}` })
      this.emitHealth()
      return
    }
    if (!Array.isArray(message) || message.length === 0 || typeof message[0] !== 'string') {
      connection.lastErrorCode = 'malformed-relay-message'
      this.options.onEvent({ type: 'malformed', relay: connection.url, reason: 'relay message is not a frame' })
      this.emitHealth()
      return
    }
    const [verb, subscriptionId] = message as [string, unknown]
    switch (verb) {
      case 'EVENT': {
        const subscription = this.lookup(connection, subscriptionId)
        if (subscription === undefined) {
          this.options.onEvent({ type: 'malformed', relay: connection.url, reason: 'EVENT for an unknown subscription' })
          break
        }
        try {
          this.options.onEvent({ type: 'event', relay: connection.url, digest: subscription.digest, event: decodeNostrEvent(message[2]) })
        } catch (error) {
          this.options.onEvent({ type: 'malformed', relay: connection.url, reason: `EVENT payload: ${(error as Error).message}`, digest: subscription.digest })
        }
        break
      }
      case 'EOSE': {
        const subscription = this.lookup(connection, subscriptionId)
        if (subscription !== undefined) {
          connection.lastEOSEAt = this.now()
          if (!subscription.volatile) connection.settledDurable.add(subscription.id)
          connection.closedAttempts.delete(subscription.id)
          connection.terminalSubscriptions.delete(subscription.id)
          connection.authRetried.delete(subscription.id)
          this.options.onEvent({ type: 'eose', relay: connection.url, digest: subscription.digest })
          this.resetAttemptsIfSettled(connection)
        }
        break
      }
      case 'CLOSED': {
        const subscription = this.lookup(connection, subscriptionId)
        if (subscription !== undefined) {
          const reason = typeof message[2] === 'string' ? message[2] : 'closed'
          connection.live.delete(subscription.id)
          connection.settledDurable.delete(subscription.id)
          this.cancelSubscriptionRetries(connection, subscription.id, false)
          if (reason.startsWith('auth-required:')) {
            connection.terminalSubscriptions.add(subscription.id)
            connection.lastErrorCode = 'relay-auth-required'
            this.options.onEvent({ type: 'auth-required', relay: connection.url, digest: subscription.digest, reason })
            if (connection.authChallenge !== undefined) {
              this.retryAfterAuth(connection)
            }
          } else {
            connection.lastErrorCode = 'relay-closed-subscription'
            this.options.onEvent({ type: 'closed', relay: connection.url, digest: subscription.digest, reason })
            if (!subscription.volatile && (reason.startsWith('error:') || reason.startsWith('rate-limited:'))) {
              const attempt = connection.closedAttempts.get(subscription.id) ?? 0
              const bound = Math.min(MAX_BACKOFF_MS, BASE_BACKOFF_MS * (2 ** Math.min(attempt, 16)))
              const delay = Math.floor(this.random() * bound)
              connection.closedAttempts.set(subscription.id, attempt + 1)
              const handle = this.setTimeout(() => {
                connection.closedRetryHandles.delete(subscription.id)
                if (this.online && this.subscriptions.get(subscription.id) === subscription) this.sendRequest(connection, subscription)
              }, delay)
              connection.closedRetryHandles.set(subscription.id, handle)
            } else {
              connection.terminalSubscriptions.add(subscription.id)
            }
          }
        }
        break
      }
      case 'OK':
        this.options.onEvent({ type: 'ok', relay: connection.url, eventId: typeof message[1] === 'string' ? message[1] : '', accepted: message[2] === true, reason: typeof message[3] === 'string' ? message[3] : '' })
        break
      case 'AUTH': {
        const challenge = typeof message[1] === 'string' ? message[1] : ''
        if (this.options.signer === undefined || challenge === '') break
        connection.authChallenge = challenge
        const unsignedAuth: Omit<NostrEvent, 'id' | 'sig' | 'pubkey'> = {
          kind: 22242,
          created_at: Math.floor(this.now() / 1000),
          tags: [['relay', connection.url], ['challenge', challenge]],
          content: '',
        }
        const signed = this.options.signer(unsignedAuth)
        connection.socket?.send(JSON.stringify(['AUTH', signed]))
        this.retryAfterAuth(connection)
        break
      }
      case 'NOTICE':
        break
      default:
        this.options.onEvent({ type: 'malformed', relay: connection.url, reason: `unknown relay verb ${JSON.stringify(verb)}` })
    }
    this.emitHealth()
  }

  private lookup(connection: Connection, subscriptionId: unknown): Subscription | undefined {
    return typeof subscriptionId === 'string' ? connection.live.get(subscriptionId) : undefined
  }
}
