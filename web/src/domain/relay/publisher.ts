import { RelayPool, type PoolEvent } from './pool'
import type { FilterSet } from '../nostr/filter'
import type { NostrEvent } from '../wire/nostr-event'
import type { Publisher, PublishOutcome } from '../mutation/transport'

/**
 * The relay-backed publisher.
 *
 * Its whole subtlety is the difference between "no relay took this" and "some
 * relay took this and I do not know what happened next". The first is a
 * refusal a caller can act on; the second is ambiguous, and reporting it as
 * failure is how the same command gets submitted twice.
 */
export interface RelayPublisherOptions {
  readonly pool: RelayPool
  readonly okTimeoutMs?: number
  readonly setTimeoutFn?: (handler: () => void, ms: number) => unknown
  readonly clearTimeoutFn?: (handle: unknown) => void
}

export class RelayPublisher implements Publisher {
  private readonly options: RelayPublisherOptions
  private readonly waiting = new Map<string, (event: Extract<PoolEvent, { type: 'ok' }>) => void>()
  private readonly publishing = new Map<string, Promise<PublishOutcome>>()
  private readonly listeners = new Map<string, (event: NostrEvent) => void>()

  constructor(options: RelayPublisherOptions) {
    this.options = options
  }

  /** Routes pool traffic; call from the single pool event handler. */
  handle(event: PoolEvent): void {
    if (event.type === 'ok') {
      this.waiting.get(event.eventId)?.(event)
      return
    }
    if (event.type === 'event') {
      this.listeners.get(event.digest)?.(event.event)
    }
  }

  subscribe(set: FilterSet, onEvent: (event: NostrEvent) => void): () => void {
    this.listeners.set(set.digest, onEvent)
    const id = this.options.pool.subscribe(set)
    return () => {
      this.listeners.delete(set.digest)
      this.options.pool.unsubscribe(id)
    }
  }

  async publish(event: NostrEvent): Promise<PublishOutcome> {
    const existing = this.publishing.get(event.id)
    if (existing !== undefined) return existing
    const pending = this.publishOnce(event)
    this.publishing.set(event.id, pending)
    try {
      return await pending
    } finally {
      if (this.publishing.get(event.id) === pending) this.publishing.delete(event.id)
    }
  }

  private async publishOnce(event: NostrEvent): Promise<PublishOutcome> {
    const asked = [...new Set(this.options.pool.publishToAll(event))]
    if (asked.length === 0) {
      // Nothing heard it, so nothing can be holding it. This is the one
      // outcome that is safely a refusal.
      return { kind: 'refused', reason: 'no relay is connected' }
    }
    const states = new Map<string, 'pending' | 'accepted' | 'refused'>(asked.map((relay) => [relay, 'pending']))
    const refusalReasons = new Map<string, string>()
    await new Promise<void>((resolve) => {
      const setTimeoutFn = this.options.setTimeoutFn ?? globalThis.setTimeout
      const clearTimeoutFn = this.options.clearTimeoutFn ?? globalThis.clearTimeout
      let settled = false
      let timer: unknown = null
      const finish = () => {
        if (settled) return
        settled = true
        this.waiting.delete(event.id)
        if (timer !== null) clearTimeoutFn(timer as never)
        resolve()
      }
      this.waiting.set(event.id, (ok) => {
        if (states.get(ok.relay) !== 'pending') return
        states.set(ok.relay, ok.accepted ? 'accepted' : 'refused')
        if (!ok.accepted) refusalReasons.set(ok.relay, ok.reason)
        if (![...states.values()].includes('pending')) finish()
      })
      timer = setTimeoutFn(finish, this.options.okTimeoutMs ?? 5_000)
    })

    const accepted = asked.filter((relay) => states.get(relay) === 'accepted')
    const refused = asked.filter((relay) => states.get(relay) === 'refused')
    if (accepted.length === asked.length) return { kind: 'accepted', relays: accepted }
    if (refused.length === asked.length) {
      return { kind: 'refused', reason: refused.map((relay) => `${relay}: ${refusalReasons.get(relay) ?? ''}`).join('; ') }
    }
    // Partial, or some relay never answered: some relay may hold the command.
    return {
      kind: 'ambiguous',
      relays: accepted,
      reason:
        accepted.length === 0
          ? 'no relay confirmed the publication before the timeout'
          : `${accepted.length} of ${asked.length} relays accepted the command`,
    }
  }
}
