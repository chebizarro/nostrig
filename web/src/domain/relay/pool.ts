import { decodeNostrEvent, type NostrEvent } from '../wire/nostr-event'
import { parseStrictJson } from '../wire/canonical-json'
import { filterToWire, type FilterSet } from '../nostr/filter'
import type { RelaySocket, RelaySocketFactory } from './socket'

/**
 * The relay pool.
 *
 * Its whole job is to keep "what a relay said" and "what is true" apart. Each
 * relay is an independent, individually unreliable witness: it may vanish
 * mid-stream, replay events, deliver them out of order, or never signal that it
 * has finished. So every observation is reported with the relay that made it and
 * the subscription it answered, and the pool itself decides nothing about
 * completeness -- it only reports what happened, including the silences.
 */

export type PoolEvent =
  | { readonly type: 'event'; readonly relay: string; readonly digest: string; readonly event: NostrEvent }
  | { readonly type: 'eose'; readonly relay: string; readonly digest: string }
  | { readonly type: 'closed'; readonly relay: string; readonly digest: string; readonly reason: string }
  | { readonly type: 'relay-open'; readonly relay: string }
  | { readonly type: 'relay-down'; readonly relay: string; readonly reason: string }
  | { readonly type: 'malformed'; readonly relay: string; readonly reason: string }
  | {
      readonly type: 'ok'
      readonly relay: string
      readonly eventId: string
      readonly accepted: boolean
      readonly reason: string
    }

export interface RelayPoolOptions {
  readonly relays: readonly string[]
  readonly socketFactory: RelaySocketFactory
  readonly onEvent: (event: PoolEvent) => void
  /** Backoff schedule in milliseconds; the last entry repeats. */
  readonly backoffMs?: readonly number[]
  readonly setTimeoutFn?: (handler: () => void, ms: number) => unknown
  readonly clearTimeoutFn?: (handle: unknown) => void
}

interface Subscription {
  readonly id: string
  readonly digest: string
  readonly set: FilterSet
}

interface Connection {
  readonly url: string
  socket: RelaySocket | null
  open: boolean
  attempts: number
  retryHandle: unknown
  closedByUs: boolean
  /** Subscription id -> subscription, as live on this connection. */
  readonly live: Map<string, Subscription>
}

const DEFAULT_BACKOFF: readonly number[] = [500, 1_000, 2_000, 5_000, 15_000]

export class RelayPool {
  private readonly options: RelayPoolOptions
  private readonly connections = new Map<string, Connection>()
  private readonly subscriptions = new Map<string, Subscription>()
  private counter = 0
  private stopped = false

  constructor(options: RelayPoolOptions) {
    this.options = options
    for (const url of options.relays) {
      this.connections.set(url, {
        url,
        socket: null,
        open: false,
        attempts: 0,
        retryHandle: null,
        closedByUs: false,
        live: new Map(),
      })
    }
  }

  get relays(): string[] {
    return [...this.connections.keys()]
  }

  connect(): void {
    for (const connection of this.connections.values()) {
      this.openConnection(connection)
    }
  }

  /**
   * Subscribes every relay to one filter set.
   *
   * The subscription id embeds the filter digest, so a reconnect re-asks
   * exactly the same question. A relay that answers a differently-shaped
   * question would produce evidence filed against a cursor it does not belong
   * to, and the gap would never close.
   */
  subscribe(set: FilterSet): string {
    this.counter += 1
    const id = `${set.stream}-${set.digest.slice(0, 12)}-${this.counter}`
    const subscription: Subscription = { id, digest: set.digest, set }
    this.subscriptions.set(id, subscription)
    for (const connection of this.connections.values()) {
      this.sendRequest(connection, subscription)
    }
    return id
  }

  /**
   * Publishes to every connected relay.
   *
   * It returns which relays were even *asked*. Whether they accepted is an
   * `ok` event, because a relay that took the event and then said no is a
   * different fact from one that never heard the question, and a caller that
   * conflated them would report an accepted command as a failure.
   */
  publishToAll(event: NostrEvent): string[] {
    const asked: string[] = []
    const frame = JSON.stringify(['EVENT', event])
    for (const connection of this.connections.values()) {
      if (connection.open && connection.socket !== null) {
        connection.socket.send(frame)
        asked.push(connection.url)
      }
    }
    return asked
  }

  unsubscribe(id: string): void {
    const subscription = this.subscriptions.get(id)
    if (subscription === undefined) {
      return
    }
    this.subscriptions.delete(id)
    for (const connection of this.connections.values()) {
      if (connection.live.delete(id) && connection.open && connection.socket !== null) {
        connection.socket.send(JSON.stringify(['CLOSE', id]))
      }
    }
  }

  close(): void {
    this.stopped = true
    for (const connection of this.connections.values()) {
      connection.closedByUs = true
      if (connection.retryHandle !== null) {
        this.clearTimeout(connection.retryHandle)
        connection.retryHandle = null
      }
      connection.socket?.close()
      connection.socket = null
      connection.open = false
      connection.live.clear()
    }
  }

  private setTimeout(handler: () => void, ms: number): unknown {
    return (this.options.setTimeoutFn ?? globalThis.setTimeout)(handler, ms)
  }

  private clearTimeout(handle: unknown): void {
    ;(this.options.clearTimeoutFn ?? globalThis.clearTimeout)(handle as never)
  }

  private openConnection(connection: Connection): void {
    if (this.stopped || connection.socket !== null) {
      return
    }
    connection.closedByUs = false
    connection.socket = this.options.socketFactory(connection.url, {
      onOpen: () => {
        connection.open = true
        connection.attempts = 0
        this.options.onEvent({ type: 'relay-open', relay: connection.url })
        // Every subscription is re-asked on reconnect. A relay that dropped mid
        // stream owes the same answer it owed before, and only the cursor
        // recorded against the digest decides where to resume from.
        for (const subscription of this.subscriptions.values()) {
          this.sendRequest(connection, subscription)
        }
      },
      onMessage: (payload) => this.handleMessage(connection, payload),
      onClose: (reason) => this.handleDown(connection, reason),
      onError: (reason) => this.handleDown(connection, reason),
    })
  }

  private handleDown(connection: Connection, reason: string): void {
    if (connection.socket === null && !connection.open) {
      return
    }
    connection.socket = null
    connection.open = false
    connection.live.clear()
    if (this.stopped || connection.closedByUs) {
      return
    }
    this.options.onEvent({ type: 'relay-down', relay: connection.url, reason })
    const schedule = this.options.backoffMs ?? DEFAULT_BACKOFF
    const delay = schedule[Math.min(connection.attempts, schedule.length - 1)] ?? 15_000
    connection.attempts += 1
    connection.retryHandle = this.setTimeout(() => {
      connection.retryHandle = null
      this.openConnection(connection)
    }, delay)
  }

  private sendRequest(connection: Connection, subscription: Subscription): void {
    if (!connection.open || connection.socket === null) {
      return
    }
    connection.live.set(subscription.id, subscription)
    const payload = JSON.stringify([
      'REQ',
      subscription.id,
      ...subscription.set.filters.map((filter) => filterToWire(filter)),
    ])
    connection.socket.send(payload)
  }

  private handleMessage(connection: Connection, payload: string): void {
    let message: unknown
    try {
      message = parseStrictJson(payload)
    } catch (error) {
      this.options.onEvent({
        type: 'malformed',
        relay: connection.url,
        reason: `unparseable relay message: ${(error as Error).message}`,
      })
      return
    }
    if (!Array.isArray(message) || message.length === 0 || typeof message[0] !== 'string') {
      this.options.onEvent({ type: 'malformed', relay: connection.url, reason: 'relay message is not a frame' })
      return
    }
    const [verb, subscriptionId] = message as [string, unknown]
    switch (verb) {
      case 'EVENT': {
        const subscription = this.lookup(connection, subscriptionId)
        if (subscription === undefined) {
          // An event for a subscription this client does not hold is not
          // evidence for anything: there is no cursor to file it against.
          this.options.onEvent({
            type: 'malformed',
            relay: connection.url,
            reason: 'EVENT for an unknown subscription',
          })
          return
        }
        try {
          const event = decodeNostrEvent(message[2])
          this.options.onEvent({ type: 'event', relay: connection.url, digest: subscription.digest, event })
        } catch (error) {
          this.options.onEvent({
            type: 'malformed',
            relay: connection.url,
            reason: `EVENT payload: ${(error as Error).message}`,
          })
        }
        return
      }
      case 'EOSE': {
        const subscription = this.lookup(connection, subscriptionId)
        if (subscription !== undefined) {
          this.options.onEvent({ type: 'eose', relay: connection.url, digest: subscription.digest })
        }
        return
      }
      case 'CLOSED': {
        const subscription = this.lookup(connection, subscriptionId)
        if (subscription !== undefined) {
          connection.live.delete(subscription.id)
          this.options.onEvent({
            type: 'closed',
            relay: connection.url,
            digest: subscription.digest,
            reason: typeof message[2] === 'string' ? message[2] : 'closed',
          })
        }
        return
      }
      case 'OK': {
        // A relay's verdict on something this client published. It is reported
        // rather than acted on here: whether a partial acceptance is good
        // enough is a decision for the caller who knows what was published.
        const eventId = typeof message[1] === 'string' ? message[1] : ''
        this.options.onEvent({
          type: 'ok',
          relay: connection.url,
          eventId,
          accepted: message[2] === true,
          reason: typeof message[3] === 'string' ? message[3] : '',
        })
        return
      }
      case 'NOTICE':
      case 'AUTH':
        return
      default:
        this.options.onEvent({
          type: 'malformed',
          relay: connection.url,
          reason: `unknown relay verb ${JSON.stringify(verb)}`,
        })
    }
  }

  private lookup(connection: Connection, subscriptionId: unknown): Subscription | undefined {
    if (typeof subscriptionId !== 'string') {
      return undefined
    }
    return connection.live.get(subscriptionId) ?? this.subscriptions.get(subscriptionId)
  }
}
