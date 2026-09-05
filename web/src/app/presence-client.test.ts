import { describe, expect, it, vi } from 'vitest'
import type { Signer, UnsignedEvent } from '../domain/auth/signer'
import type { NostrEvent } from '../domain/wire/nostr-event'
import type { SemanticCoreClient } from './worker-client'
import { PresenceClient } from './presence-client'

const root = 'a'.repeat(64), repository = `30617:${root}:manifest`
const unsigned: UnsignedEvent = { kind: 20900, created_at: 1, tags: [], content: '{}' }
const signed: NostrEvent = { ...unsigned, id: '1'.repeat(64), pubkey: root, sig: '2'.repeat(128) }
const signer = (sign = vi.fn(async () => signed)): Signer => ({ kind: 'nip07', pubkey: root, label: 'test', sign, nip44Encrypt: vi.fn(), nip44Decrypt: vi.fn(), disconnect: vi.fn() })

function core(requests: unknown[]): SemanticCoreClient {
  return { request: vi.fn(async (build) => {
    const request = build(1 as never); requests.push(request)
    if (request.type === 'prepare-presence') return { type: 'presence-prepared', requestId: request.requestId, unsignedEvent: unsigned, authorityEventIds: ['3'.repeat(64)] }
    if (request.type === 'publish-presence') return { type: 'presence-published', requestId: request.requestId, eventId: signed.id, relaysAsked: ['wss://relay.example'] }
    if (request.type === 'presence-snapshot') return { type: 'presence-snapshot', requestId: request.requestId, snapshot: { taskId: request.taskId, people: [], observedAt: 1, staleHint: false } }
    return { type: 'presence-cleared', requestId: request.requestId }
  }) } as unknown as SemanticCoreClient
}

class Visibility {
  hidden = false
  handler: (() => void) | null = null
  addEventListener(_type: 'visibilitychange', handler: () => void) { this.handler = handler }
  removeEventListener() { this.handler = null }
}

describe('window presence client', () => {
  it('defaults off, uses 30s viewing and 5s typing refreshes, and stops while hidden', async () => {
    const requests: unknown[] = [], visibility = new Visibility(), timers: Array<{ handler: () => void; ms: number }> = []
    const client = new PresenceClient(core(requests), signer(), repository, { visibility, setTimeoutFn: (handler, ms) => { timers.push({ handler, ms }); return timers.length }, clearTimeoutFn: vi.fn() })
    client.viewTask('task-1')
    expect(client.sharing).toBe(false)
    client.setSharing(true)
    await Promise.resolve(); await Promise.resolve()
    expect(timers.map((timer) => timer.ms)).toContain(30_000)
    client.typingStarted()
    await Promise.resolve(); await Promise.resolve()
    expect(timers.map((timer) => timer.ms)).toContain(5_000)
    visibility.hidden = true; visibility.handler?.()
    const before = requests.length
    client.typingStarted()
    await Promise.resolve()
    expect(requests.length).toBe(before)
    client.close()
  })

  it('cancels a pending signature on account/repository change', async () => {
    const requests: unknown[] = []
    let finish!: (event: NostrEvent) => void
    const waiting = new Promise<NostrEvent>((resolve) => { finish = resolve })
    const client = new PresenceClient(core(requests), signer(vi.fn(() => waiting)), repository)
    client.viewTask('task-1'); client.setSharing(true)
    await Promise.resolve(); await Promise.resolve()
    client.reconfigure(signer(), `30617:${'b'.repeat(64)}:other`)
    finish(signed)
    await Promise.resolve(); await Promise.resolve()
    expect(requests.filter((request) => (request as { type: string }).type === 'publish-presence')).toHaveLength(0)
  })

  it('a signer refusal disables only presence sharing for the session', async () => {
    const disabled = vi.fn(), requests: unknown[] = []
    const refusing = signer(vi.fn(async () => { throw new Error('user refused') }))
    const client = new PresenceClient(core(requests), refusing, repository, { onSharingDisabled: disabled })
    client.viewTask('task-1'); client.setSharing(true)
    await Promise.resolve(); await Promise.resolve(); await Promise.resolve()
    expect(client.sharing).toBe(false)
    expect(disabled).toHaveBeenCalledWith(expect.stringContaining('user refused'))
  })
})
