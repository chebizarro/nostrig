import { describe, expect, it, vi } from 'vitest'
import { RelayPool } from './pool'
import { checkpointFilters } from './filter-plan'
import { REPOSITORY, TestSigner, buildCheckpointEvent, fakeRelayFleet } from '../../test/relay-fixtures'

const signer = new TestSigner(3)

function flush(times = 6): Promise<void> {
  let chain = Promise.resolve()
  for (let i = 0; i < times; i += 1) {
    chain = chain.then(() => undefined)
  }
  return chain
}

describe('relay pool', () => {
  it('re-asks the identical question after a reconnect', async () => {
    const { factory, relays } = fakeRelayFleet([
      { url: 'wss://relay.a', script: { unreachable: true } },
    ])
    const timers: (() => void)[] = []
    const pool = new RelayPool({
      relays: ['wss://relay.a'],
      socketFactory: factory,
      onEvent: () => undefined,
      backoffMs: [1],
      setTimeoutFn: (handler) => {
        timers.push(handler)
        return timers.length
      },
      clearTimeoutFn: () => undefined,
    })
    pool.connect()
    const set = checkpointFilters(REPOSITORY, {})
    pool.subscribe(set)
    await flush()

    const relay = relays.get('wss://relay.a')
    expect(relay?.connections).toBe(1)
    expect(relay?.requests).toHaveLength(0)

    relay?.recover()
    timers.shift()?.()
    await flush()
    pool.close()

    expect(relay?.connections).toBe(2)
    // The subscription id carries the filter digest, so the resumed question is
    // provably the same one the recorded cursor belongs to.
    expect(relay?.requests).toHaveLength(1)
    expect(relay?.requests[0]?.[0]).toContain(set.digest.slice(0, 12))
  })

  it('reports a relay message it cannot parse instead of acting on it', async () => {
    const events: string[] = []
    const { factory } = fakeRelayFleet([
      { url: 'wss://relay.a', script: { garbageFirst: true, events: [] } },
    ])
    const pool = new RelayPool({
      relays: ['wss://relay.a'],
      socketFactory: factory,
      onEvent: (event) => events.push(event.type),
    })
    pool.connect()
    pool.subscribe(checkpointFilters(REPOSITORY, {}))
    await flush()
    pool.close()

    expect(events).toContain('malformed')
    expect(events).toContain('eose')
  })

  it('ignores an event for a subscription it does not hold', async () => {
    const stray = buildCheckpointEvent(signer, { taskId: 'task-1', createdAt: 10 })
    const captured: string[] = []
    const factory = vi.fn((url: string, handlers) => {
      queueMicrotask(() => {
        handlers.onOpen()
        handlers.onMessage(JSON.stringify(['EVENT', 'never-subscribed', stray]))
      })
      return { url, send: () => undefined, close: () => undefined }
    })
    const pool = new RelayPool({
      relays: ['wss://relay.a'],
      socketFactory: factory as never,
      onEvent: (event) => captured.push(event.type),
    })
    pool.connect()
    await flush()
    pool.close()

    // There is no cursor to file it against, so it is evidence for nothing.
    expect(captured).not.toContain('event')
    expect(captured).toContain('malformed')
  })
})
