import { describe, expect, it, vi } from 'vitest'
import { unsignedPresence, type Presence } from '../protocol/presence'
import type { NostrEvent } from '../wire/nostr-event'
import { PresenceRegistry } from './presence-registry'

const root = 'a'.repeat(64), other = 'b'.repeat(64), repository = `30617:${root}:manifest`, task = 'task-1'
const signed = (id: string, op: 'viewing' | 'typing', createdAt: number, expiresAt: number, pubkey = root): NostrEvent => ({
  ...unsignedPresence({ schema: 'manifest.presence.v1', op, scope: repository, target: task, recipients: [root], expires_at: expiresAt } as Presence, createdAt),
  id: id.repeat(64), pubkey, sig: '1'.repeat(128),
})
const context = (now: number) => ({ receiptAt: now, configuredRepository: repository, readableRoots: [root], visibleTaskIds: [task], rootForSigner: (_signer: string) => root })

describe('worker-confined presence registry', () => {
  it('deduplicates IDs and uses deterministic greater created_at/event_id replacement', () => {
    let now = 100_000
    const registry = new PresenceRegistry({ now: () => now })
    expect(registry.ingest(signed('2', 'viewing', 99, 175), context(100))).toBe(true)
    expect(registry.ingest(signed('2', 'viewing', 99, 175), context(100))).toBe(false)
    expect(registry.ingest(signed('1', 'viewing', 99, 175), context(100))).toBe(false)
    expect(registry.ingest(signed('3', 'viewing', 99, 175), context(100))).toBe(true)
    expect(registry.ingest(signed('4', 'viewing', 98, 175), context(100))).toBe(false)
    expect(registry.snapshot(repository, task).people[0]?.eventId).toBe('3'.repeat(64))
    now = 176_000
    expect(registry.snapshot(repository, task).people).toEqual([])
  })

  it('collapses devices per root and gives typing display precedence over viewing', () => {
    const registry = new PresenceRegistry({ now: () => 100_000 })
    registry.ingest(signed('1', 'typing', 99, 110, other), context(100))
    registry.ingest(signed('2', 'viewing', 100, 175), context(100))
    expect(registry.snapshot(repository, task).people).toEqual([expect.objectContaining({ rootPubkey: root, operation: 'typing' })])
  })

  it('refuses future-skew through display policy and keeps one scheduled sweep', () => {
    const set = vi.fn(() => 1), clear = vi.fn()
    const registry = new PresenceRegistry({ now: () => 100_000, setTimeoutFn: set, clearTimeoutFn: clear })
    expect(registry.ingest(signed('1', 'viewing', 131, 150), context(100))).toBe(false)
    expect(set).not.toHaveBeenCalled()
    registry.ingest(signed('2', 'viewing', 100, 175), context(100))
    registry.ingest(signed('3', 'typing', 100, 115), context(100))
    expect(set).toHaveBeenCalledTimes(2)
    expect(clear).toHaveBeenCalledTimes(1)
    registry.clear()
    expect(clear).toHaveBeenCalledTimes(2)
  })
})
