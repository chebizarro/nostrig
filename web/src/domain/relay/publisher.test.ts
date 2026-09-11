import { describe, expect, it, vi } from 'vitest'
import { RelayPublisher } from './publisher'
import { RelayPool, type PoolEvent } from './pool'
import { TestSigner, fakeRelayFleet } from '../../test/relay-fixtures'

async function publisherWithFixture(spec: { url: string; script: Parameters<typeof fakeRelayFleet>[0][number]['script'] }) {
  const { factory } = fakeRelayFleet([spec])
  const timers: Map<unknown, () => void> = new Map()
  let next = 0
  let publisher: RelayPublisher
  const pool = new RelayPool({
    relays: [spec.url],
    socketFactory: factory,
    onEvent: (event) => publisher!.handle(event),
    setTimeoutFn: (handler, _ms) => { next += 1; timers.set(next, handler); return next },
    clearTimeoutFn: (handle) => { timers.delete(handle) },
  })
  publisher = new RelayPublisher({
    pool,
    okTimeoutMs: 5,
    setTimeoutFn: (handler, _ms) => {
      // Defer by one microtask tick so the fixture's OK frame (queued before
      // publishToAll returned) arrives before the timeout fires.
      void Promise.resolve().then(() => handler())
      return 1
    },
    clearTimeoutFn: () => {},
  })
  pool.connect()
  await new Promise<void>((resolve) => setTimeout(resolve, 10))
  return { publisher, pool }
}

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

  describe('fixture-backed publisher OK modes', () => {
  it('records a refusal reason per relay on OK-false', async () => {
    const { publisher } = await publisherWithFixture({
      url: 'wss://relay.a',
      script: { okMode: 'refuse', okRefuseReason: 'blocked: policy' },
    })
    const outcome = await publisher.publish(event)
    expect(outcome).toEqual({ kind: 'refused', reason: 'wss://relay.a: blocked: policy' })
  })

  it('ignores a duplicate OK and waits for every relay to answer', async () => {
    // duplicate OK on one-relay fleet: the first OK fills the slot and the
    // duplicate must not trigger an early resolve.
    const { publisher } = await publisherWithFixture({
      url: 'wss://relay.a',
      script: { okMode: 'duplicate' },
    })
    const promise = publisher.publish(event)
    // The fixture sends two OK frames but only one relay is configured, so the
    // duplicate must not satisfy the pending set.
    const outcome = await promise
    expect(outcome).toEqual({ kind: 'accepted', relays: ['wss://relay.a'] })
  })

  it('treats a silent relay that never sends OK as ambiguous after timeout', async () => {
    const { publisher } = await publisherWithFixture({
      url: 'wss://relay.a',
      script: { okMode: 'silent' },
    })
    const outcome = await publisher.publish(event)
    expect(outcome).toEqual({ kind: 'ambiguous', relays: [], reason: 'no relay confirmed the publication before the timeout' })
  })

  it('treats a disconnect-before-OK as ambiguous', async () => {
    const { publisher } = await publisherWithFixture({
      url: 'wss://relay.a',
      script: { okMode: 'disconnect' },
    })
    const outcome = await publisher.publish(event)
    expect(outcome.kind).toBe('ambiguous')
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
