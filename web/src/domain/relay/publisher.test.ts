import { describe, expect, it, vi } from 'vitest'
import { RelayPublisher } from './publisher'
import type { RelayPool, PoolEvent } from './pool'
import { TestSigner } from '../../test/relay-fixtures'

const event = new TestSigner(44).sign({ kind: 1, created_at: 10, tags: [], content: 'publish me' })
const ok = (relay: string, accepted: boolean, reason = ''): PoolEvent => ({
  type: 'ok', relay, eventId: event.id, accepted, reason,
})

function publisherFor(relays: readonly string[]) {
  const publishToAll = vi.fn(() => [...relays])
  const pool = { publishToAll } as unknown as RelayPool
  return { publisher: new RelayPublisher({ pool, setTimeoutFn: () => 1, clearTimeoutFn: () => undefined }), publishToAll }
}

describe('relay publisher acknowledgments', () => {
  it('does not let duplicate or unasked OK frames fill another relay slot', async () => {
    const { publisher } = publisherFor(['wss://relay.a', 'wss://relay.b'])
    const outcome = publisher.publish(event)
    let resolved = false
    void outcome.then(() => { resolved = true })

    publisher.handle(ok('wss://relay.a', true))
    publisher.handle(ok('wss://relay.a', true))
    publisher.handle(ok('wss://relay.unasked', true))
    await Promise.resolve()
    expect(resolved).toBe(false)

    publisher.handle(ok('wss://relay.b', true))
    await expect(outcome).resolves.toEqual({
      kind: 'accepted', relays: ['wss://relay.a', 'wss://relay.b'],
    })
  })

  it('preserves each relay refusal reason', async () => {
    const { publisher } = publisherFor(['wss://relay.a', 'wss://relay.b'])
    const outcome = publisher.publish(event)
    publisher.handle(ok('wss://relay.a', false, 'blocked: policy'))
    publisher.handle(ok('wss://relay.b', false, 'rate-limited: slow down'))
    await expect(outcome).resolves.toEqual({
      kind: 'refused',
      reason: 'wss://relay.a: blocked: policy; wss://relay.b: rate-limited: slow down',
    })
  })

  it('fans concurrent publishes of one event id onto one acknowledgment stream', async () => {
    const { publisher, publishToAll } = publisherFor(['wss://relay.a'])
    const first = publisher.publish(event)
    const second = publisher.publish(event)
    expect(publishToAll).toHaveBeenCalledTimes(1)

    publisher.handle(ok('wss://relay.a', true))
    await expect(Promise.all([first, second])).resolves.toEqual([
      { kind: 'accepted', relays: ['wss://relay.a'] },
      { kind: 'accepted', relays: ['wss://relay.a'] },
    ])
  })
})
