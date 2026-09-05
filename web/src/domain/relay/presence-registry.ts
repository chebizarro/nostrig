import { presenceDisplayDecision, type Presence, type PresenceDisplayContext } from '../protocol/presence'
import type { NostrEvent } from '../wire/nostr-event'

export interface TaskPresencePerson {
  readonly rootPubkey: string
  readonly operation: 'viewing' | 'typing'
  readonly createdAt: number
  readonly expiresAt: number
  readonly eventId: string
}

export interface TaskPresenceSnapshot {
  readonly taskId: string
  readonly people: readonly TaskPresencePerson[]
  readonly observedAt: number
  readonly staleHint: boolean
}

export interface PresenceRegistryOptions {
  readonly now?: () => number
  readonly setTimeoutFn?: (handler: () => void, ms: number) => unknown
  readonly clearTimeoutFn?: (handle: unknown) => void
  readonly onChange?: () => void
}

interface Entry {
  readonly event: NostrEvent
  readonly presence: Presence
  readonly rootPubkey: string
}

const keyFor = (root: string, presence: Presence) => `${root}\u0000${presence.scope}\u0000${presence.target ?? ''}\u0000${presence.op}`
const newer = (left: NostrEvent, right: NostrEvent) => left.created_at > right.created_at || (left.created_at === right.created_at && left.id > right.id)

/** Worker-owned, session-only presence. No persistence API is accepted here. */
export class PresenceRegistry {
  private readonly options: PresenceRegistryOptions
  private readonly entries = new Map<string, Entry>()
  private readonly seen = new Set<string>()
  private sweepHandle: unknown = null

  constructor(options: PresenceRegistryOptions = {}) { this.options = options }

  private nowMs(): number { return (this.options.now ?? Date.now)() }

  ingest(event: NostrEvent, context: PresenceDisplayContext): boolean {
    if (this.seen.has(event.id)) return false
    const decision = presenceDisplayDecision(event, context)
    this.seen.add(event.id)
    if (!decision.display || decision.rootPubkey === null) return false
    const key = keyFor(decision.rootPubkey, decision.presence)
    const current = this.entries.get(key)
    if (current !== undefined && !newer(event, current.event)) return false
    this.entries.set(key, { event, presence: decision.presence, rootPubkey: decision.rootPubkey })
    this.scheduleSweep()
    this.options.onChange?.()
    return true
  }

  snapshot(scope: string, taskId: string, staleHint = false): TaskPresenceSnapshot {
    this.sweep()
    const perRoot = new Map<string, TaskPresencePerson>()
    for (const entry of this.entries.values()) {
      if (entry.presence.scope !== scope || entry.presence.target !== taskId || entry.presence.op === 'frontier') continue
      const candidate: TaskPresencePerson = {
        rootPubkey: entry.rootPubkey,
        operation: entry.presence.op,
        createdAt: entry.event.created_at,
        expiresAt: entry.presence.expires_at,
        eventId: entry.event.id,
      }
      const current = perRoot.get(entry.rootPubkey)
      if (current === undefined || candidate.operation === 'typing' || (current.operation === candidate.operation && (candidate.createdAt > current.createdAt || (candidate.createdAt === current.createdAt && candidate.eventId > current.eventId)))) {
        perRoot.set(entry.rootPubkey, candidate)
      }
    }
    return { taskId, people: [...perRoot.values()].sort((a, b) => a.rootPubkey.localeCompare(b.rootPubkey)), observedAt: Math.floor(this.nowMs() / 1000), staleHint }
  }

  clear(): void {
    this.entries.clear()
    this.seen.clear()
    if (this.sweepHandle !== null) {
      ;(this.options.clearTimeoutFn ?? globalThis.clearTimeout)(this.sweepHandle as never)
      this.sweepHandle = null
    }
    this.options.onChange?.()
  }

  close(): void { this.clear() }

  private sweep(): void {
    const now = Math.floor(this.nowMs() / 1000)
    let changed = false
    for (const [key, entry] of this.entries) {
      if (entry.presence.expires_at <= now) {
        this.entries.delete(key)
        changed = true
      }
    }
    if (changed) this.options.onChange?.()
    this.scheduleSweep()
  }

  private scheduleSweep(): void {
    if (this.sweepHandle !== null) {
      ;(this.options.clearTimeoutFn ?? globalThis.clearTimeout)(this.sweepHandle as never)
      this.sweepHandle = null
    }
    let earliest = Number.POSITIVE_INFINITY
    for (const entry of this.entries.values()) earliest = Math.min(earliest, entry.presence.expires_at)
    if (!Number.isFinite(earliest)) return
    const delay = Math.max(0, earliest * 1000 - this.nowMs())
    this.sweepHandle = (this.options.setTimeoutFn ?? globalThis.setTimeout)(() => {
      this.sweepHandle = null
      this.sweep()
    }, delay)
  }
}
