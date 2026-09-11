import { describe, expect, it, vi } from 'vitest'
import { RelayPool } from './pool'
import { checkpointFilters } from './filter-plan'
import { newFilterSet } from '../nostr/filter'
import type { RelaySocketHandlers } from './socket'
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
      random: () => 0,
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

  it('uses deterministic full jitter with exponential bounds capped at sixty seconds', async () => {
    const delays: number[] = []
    const timers: (() => void)[] = []
    const factory = vi.fn((url: string, handlers) => {
      queueMicrotask(() => handlers.onError('down'))
      return { url, send: () => undefined, close: () => undefined }
    })
    const pool = new RelayPool({
      relays: ['wss://relay.a'], socketFactory: factory as never, onEvent: () => undefined,
      random: () => 0.5,
      setTimeoutFn: (handler, delay) => { timers.push(handler); delays.push(delay); return handler },
      clearTimeoutFn: () => undefined,
    })
    pool.subscribe(checkpointFilters(REPOSITORY, {}))
    pool.connect()
    for (let index = 0; index < 8; index += 1) { await flush(); timers.shift()?.() }
    await flush()
    expect(delays.slice(0, 8)).toEqual([500, 1_000, 2_000, 4_000, 8_000, 16_000, 30_000, 30_000])
    expect(delays.every((delay) => delay >= 0 && delay < 60_000)).toBe(true)
    pool.close()
  })

  it('pauses its one retry offline and resumes immediately online', async () => {
    const { factory, relays } = fakeRelayFleet([{ url: 'wss://relay.a', script: { unreachable: true } }])
    const timers = new Map<unknown, () => void>()
    let id = 0
    const pool = new RelayPool({
      relays: ['wss://relay.a'], socketFactory: factory, onEvent: () => undefined, random: () => 0.5,
      setTimeoutFn: (handler) => { id += 1; timers.set(id, handler); return id },
      clearTimeoutFn: (handle) => { timers.delete(handle) },
    })
    pool.connect()
    await flush()
    expect(timers.size).toBe(1)
    pool.setOnline(false)
    expect(timers.size).toBe(0)
    expect(pool.healthSnapshot()[0]?.phase).toBe('offline')
    relays.get('wss://relay.a')?.recover()
    pool.setOnline(true)
    await flush()
    expect(relays.get('wss://relay.a')?.connections).toBe(2)
    expect(pool.healthSnapshot()[0]?.phase).toBe('subscribed')
    pool.close()
  })

  it('resets attempts only after every durable subscription reaches EOSE, excluding presence', async () => {
    let handlers: RelaySocketHandlers | undefined
    const sent: string[] = []
    const timers: (() => void)[] = []
    const factory = ((url: string, next: RelaySocketHandlers) => {
      handlers = next
      queueMicrotask(() => next.onOpen())
      return { url, send: (payload: string) => sent.push(payload), close: () => undefined }
    }) as never
    const pool = new RelayPool({ relays: ['wss://relay.a'], socketFactory: factory, onEvent: () => undefined, random: () => 0, setTimeoutFn: (handler) => { timers.push(handler); return handler } })
    const first = checkpointFilters(REPOSITORY, {})
    const second = checkpointFilters(`${REPOSITORY}-other`, {})
    const firstId = pool.subscribe(first)
    const secondId = pool.subscribe(second)
    const presence = newFilterSet('presence', [{ kinds: [20900], since: 123 }])
    pool.subscribe(presence, { volatile: true })
    pool.connect()
    await flush()
    handlers!.onClose('drop')
    timers.shift()?.()
    await flush()
    const ids = sent.map((payload) => JSON.parse(payload) as unknown[]).filter((frame) => frame[0] === 'REQ').slice(-3).map((frame) => frame[1] as string)
    const volatileId = ids.find((id) => id !== firstId && id !== secondId)!
    expect(pool.healthSnapshot()[0]?.activeFilterDigests).not.toContain(presence.digest)
    const presenceRequest = sent.map((payload) => JSON.parse(payload) as unknown[]).find((frame) => frame[1] === volatileId)!
    expect((presenceRequest[2] as { since?: number }).since).toBe(123)
    handlers!.onMessage(JSON.stringify(['EOSE', volatileId]))
    handlers!.onMessage(JSON.stringify(['EOSE', firstId]))
    expect(pool.healthSnapshot()[0]?.attempt).toBe(1)
    handlers!.onMessage(JSON.stringify(['EOSE', secondId]))
    expect(pool.healthSnapshot()[0]?.attempt).toBe(0)
    pool.close()
  })

  it('aborts timers and ignores callbacks from the stopped generation', async () => {
    const controller = new AbortController()
    const timers = new Map<unknown, () => void>()
    let next = 0
    const { factory, relays } = fakeRelayFleet([{ url: 'wss://relay.a', script: { unreachable: true } }])
    const pool = new RelayPool({
      relays: ['wss://relay.a'], socketFactory: factory, onEvent: () => undefined, signal: controller.signal,
      setTimeoutFn: (handler) => { next += 1; timers.set(next, handler); return next },
      clearTimeoutFn: (handle) => { timers.delete(handle) },
    })
    pool.connect()
    await flush()
    const stale = [...timers.values()][0]!
    controller.abort()
    expect(pool.healthSnapshot()[0]?.phase).toBe('stopped')
    expect(timers.size).toBe(0)
    stale()
    await flush()
    expect(relays.get('wss://relay.a')?.connections).toBe(1)
  })

  it('retries a temporary CLOSED with the inclusive relay cursor retained', async () => {
    let handlers: RelaySocketHandlers | undefined
    const sent: unknown[][] = []
    const timers: (() => void)[] = []
    const pool = new RelayPool({
      relays: ['wss://relay.a'], onEvent: () => undefined, random: () => 0.5,
      socketFactory: ((url: string, next: RelaySocketHandlers) => {
        handlers = next
        queueMicrotask(next.onOpen)
        return { url, send: (payload: string) => sent.push(JSON.parse(payload) as unknown[]), close: () => undefined }
      }) as never,
      setTimeoutFn: (handler) => { timers.push(handler); return handler }, clearTimeoutFn: () => undefined,
    })
    const logical = checkpointFilters(REPOSITORY, {})
    const id = pool.subscribe(logical, {
      wireSetForRelay: (_relay, set) => ({ ...set, filters: set.filters.map((filter) => ({ ...filter, since: 41 })) }),
    })
    pool.connect()
    await flush()
    handlers!.onMessage(JSON.stringify(['CLOSED', id, 'rate-limited: slow down']))
    expect(timers).toHaveLength(1)
    timers.shift()?.()
    expect(sent.filter((frame) => frame[0] === 'REQ')).toHaveLength(2)
    expect(sent.filter((frame) => frame[0] === 'REQ').map((frame) => (frame[2] as { since: number }).since)).toEqual([41, 41])
    pool.close()
  })

  it('classifies auth-required CLOSED without a blind retry', async () => {
    let handlers: RelaySocketHandlers | undefined
    const events: string[] = []
    const timers: (() => void)[] = []
    const pool = new RelayPool({
      relays: ['wss://relay.a'], onEvent: (event) => events.push(event.type),
      socketFactory: ((url: string, next: RelaySocketHandlers) => {
        handlers = next; queueMicrotask(next.onOpen)
        return { url, send: () => undefined, close: () => undefined }
      }) as never,
      setTimeoutFn: (handler) => { timers.push(handler); return handler }, clearTimeoutFn: () => undefined,
    })
    const set = checkpointFilters(REPOSITORY, {})
    const id = pool.subscribe(set)
    pool.connect()
    await flush()
    handlers!.onMessage(JSON.stringify(['CLOSED', id, 'auth-required: sign a challenge']))
    expect(events).toContain('auth-required')
    expect(events).not.toContain('closed')
    expect(timers).toHaveLength(0)
    expect(pool.healthSnapshot()[0]).toMatchObject({ activeFilterDigests: [], lastErrorCode: 'relay-auth-required' })
    pool.close()
  })

  it('makes a non-retryable CLOSED terminal and visibly non-active', async () => {
    let handlers: RelaySocketHandlers | undefined
    const timers: (() => void)[] = []
    const pool = new RelayPool({
      relays: ['wss://relay.a'], onEvent: () => undefined,
      socketFactory: ((url: string, next: RelaySocketHandlers) => {
        handlers = next; queueMicrotask(next.onOpen)
        return { url, send: () => undefined, close: () => undefined }
      }) as never,
      setTimeoutFn: (handler) => { timers.push(handler); return handler }, clearTimeoutFn: () => undefined,
    })
    const set = checkpointFilters(REPOSITORY, {})
    const id = pool.subscribe(set)
    pool.connect()
    await flush()
    handlers!.onMessage(JSON.stringify(['CLOSED', id, 'blocked: policy']))
    expect(timers).toHaveLength(0)
    expect(pool.healthSnapshot()[0]).toMatchObject({
      activeFilterDigests: [], openGapCodes: ['relay-closed-subscription'], lastErrorCode: 'relay-closed-subscription',
    })
    pool.close()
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

  it('handles an AUTH challenge frame from the relay without crashing', async () => {
    const events: string[] = []
    const { factory } = fakeRelayFleet([
      { url: 'wss://relay.a', script: { authChallenge: true, events: [] } },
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
    expect(events).toContain('eose')
    expect(pool.healthSnapshot()[0]?.phase).toBe('stopped')
  })


  it('signs and sends a kind-22242 AUTH event and retries the auth-required REQ once', async () => {
    const sent: string[] = []
    const timers: (() => void)[] = []
    let handlers: RelaySocketHandlers | undefined
    const pool = new RelayPool({
      relays: ['wss://relay.a'],
      onEvent: () => undefined,
      random: () => 0.5,
      signer: (unsigned) => signer.sign(unsigned),
      socketFactory: ((url: string, next: RelaySocketHandlers) => {
        handlers = next
        queueMicrotask(() => {
          next.onOpen()
          next.onMessage(JSON.stringify(['AUTH', 'challenge-token']))
        })
        return { url, send: (payload: string) => sent.push(payload), close: () => undefined }
      }) as never,
      setTimeoutFn: (handler) => { timers.push(handler); return handler }, clearTimeoutFn: () => undefined,
    })
    const set = checkpointFilters(REPOSITORY, {})
    const subId = pool.subscribe(set)
    pool.connect()
    await flush()

    handlers!.onMessage(JSON.stringify(['CLOSED', subId, 'auth-required: sign a challenge']))
    await flush()

    handlers!.onMessage(JSON.stringify(['CLOSED', subId, 'auth-required: sign a challenge']))
    await flush()

    const frames = sent.map((payload) => JSON.parse(payload) as unknown[])
    const authFrames = frames.filter((frame) => frame[0] === 'AUTH')
    expect(authFrames).toHaveLength(1)
    const authEvent = (authFrames[0] as unknown[])[1] as Record<string, unknown>
    expect(authEvent['kind']).toBe(22242)
    expect((authEvent['tags'] as string[][]).some((tag) => tag[0] === 'relay' && tag[1] === 'wss://relay.a')).toBe(true)
    expect((authEvent['tags'] as string[][]).some((tag) => tag[0] === 'challenge' && tag[1] === 'challenge-token')).toBe(true)

    const reqFrames = frames.filter((frame) => frame[0] === 'REQ')
    expect(reqFrames).toHaveLength(2) // initial + one retry after AUTH

    expect(pool.healthSnapshot()[0]?.lastErrorCode).toBe('relay-auth-required')
    pool.close()
  })

  it('a signerless pool does not retry auth-required subscriptions', async () => {
    const sent: string[] = []
    let handlers: RelaySocketHandlers | undefined
    const pool = new RelayPool({
      relays: ['wss://relay.a'],
      onEvent: () => undefined,
      socketFactory: ((url: string, next: RelaySocketHandlers) => {
        handlers = next
        queueMicrotask(() => {
          next.onOpen()
          next.onMessage(JSON.stringify(['AUTH', 'challenge-token']))
        })
        return { url, send: (payload: string) => sent.push(payload), close: () => undefined }
      }) as never,
    })
    const set = checkpointFilters(REPOSITORY, {})
    const subId = pool.subscribe(set)
    pool.connect()
    await flush()

    handlers!.onMessage(JSON.stringify(['CLOSED', subId, 'auth-required: sign a challenge']))
    await flush()

    const frames = sent.map((payload) => JSON.parse(payload) as unknown[])
    expect(frames.filter((frame) => frame[0] === 'AUTH')).toHaveLength(0)
    expect(frames.filter((frame) => frame[0] === 'REQ')).toHaveLength(1) // no retry

    pool.close()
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
