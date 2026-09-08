import { describe, expect, it } from 'vitest'
import { RelayPool, type PoolEvent } from '../domain/relay/pool'
import { collaborationEntityFilters, checkpointFilters } from '../domain/relay/filter-plan'
import { newFilterSet } from '../domain/nostr/filter'
import {
  REPOSITORY,
  TestSigner,
  buildCheckpointEvent,
  buildEntityEvent,
  eventMatchesWireFilter,
  fakeRelayFleet,
  selectForRequest,
} from './relay-fixtures'
import type { NostrEvent } from '../domain/wire/nostr-event'

/**
 * The fixture's own honesty test.
 *
 * This file exists because the previous fixture answered a subscription by
 * *stream* rather than by *filter*: an event scripted under `entities` was
 * delivered to any entities subscription, whatever topics that subscription
 * actually named. That made the whole client structurally untestable for the
 * one thing a relay query can get wrong -- asking for the wrong thing. A real
 * defect (`manifest:dashboard` entities fetched from no relay at all) sat
 * invisible under every web test as a direct result.
 *
 * So the fixture is now load-bearing, and a load-bearing fixture needs its own
 * tests. If these pass while the fixture silently delivers everything to
 * everyone, the rest of the suite is worth much less than it looks.
 */

const signer = new TestSigner(11)

function flush(times = 8): Promise<void> {
  let chain = Promise.resolve()
  for (let i = 0; i < times; i += 1) chain = chain.then(() => undefined)
  return chain
}

/** Subscribe one filter set against one relay holding `store`; collect what arrives. */
async function ask(
  store: readonly NostrEvent[],
  set: ReturnType<typeof newFilterSet>,
): Promise<string[]> {
  const { factory } = fakeRelayFleet([{ url: 'wss://relay.a', script: { events: store } }])
  const received: string[] = []
  const pool = new RelayPool({
    relays: ['wss://relay.a'],
    socketFactory: factory,
    onEvent: (event: PoolEvent) => {
      if (event.type === 'event') received.push(event.event.id)
    },
  })
  pool.connect()
  await flush()
  pool.subscribe(set)
  await flush()
  pool.close()
  return received
}

describe('the fixture answers by filter, not by stream', () => {
  const dashboard = buildEntityEvent(signer, {
    type: 'dashboard',
    scope: REPOSITORY,
    id: 'dash-1',
    createdAt: 500,
  })

  it('withholds a dashboard from an entities subscription that never names the dashboard topic', async () => {
    // The exact shape of the bug zwdz found: the entity plan asked for a set of
    // repository-anchored topics that omitted `manifest:dashboard`, so dashboards
    // were fetched from nowhere. Under the old stream-keyed fixture this
    // subscription received the dashboard anyway and the bug was invisible.
    const withoutDashboards = collaborationEntityFilters(
      REPOSITORY,
      ['organization', 'project', 'cycle'],
      {},
    )
    expect(await ask([dashboard], withoutDashboards)).toEqual([])
  })

  it('delivers the same dashboard to a subscription that does name the dashboard topic', async () => {
    // The inverse arm. Without it, the assertion above would also pass if the
    // fixture had simply stopped delivering anything at all.
    const withDashboards = collaborationEntityFilters(REPOSITORY, ['dashboard'], {})
    expect(await ask([dashboard], withDashboards)).toEqual([dashboard.id])
  })

  it('withholds an entity from a subscription anchored on a different scope', async () => {
    const otherScope = `30617:${'e'.repeat(64)}:manifest/elsewhere`
    const elsewhere = collaborationEntityFilters(otherScope, ['dashboard'], {})
    expect(await ask([dashboard], elsewhere)).toEqual([])
  })

  it('withholds a checkpoint from an entities subscription, and vice versa', async () => {
    // Kind is a real condition, not decoration: the two families differ by kind
    // (30911 vs 30910) as well as by topic.
    const checkpoint = buildCheckpointEvent(signer, { taskId: 'task-1', createdAt: 400 })
    const entities = collaborationEntityFilters(REPOSITORY, ['dashboard'], {})
    expect(await ask([checkpoint], entities)).toEqual([])
    expect(await ask([dashboard], checkpointFilters(REPOSITORY, {}))).toEqual([])
    expect(await ask([checkpoint], checkpointFilters(REPOSITORY, {}))).toEqual([checkpoint.id])
  })

  it('unions across the filters of one request without duplicating an event', async () => {
    const checkpoint = buildCheckpointEvent(signer, { taskId: 'task-1', createdAt: 400 })
    // Two filters, both matching the same event: it is one fact, delivered once.
    const set = newFilterSet('checkpoints', [
      { kinds: [30911], tags: { a: [REPOSITORY] } },
      { kinds: [30911], tags: { t: ['manifest:task-checkpoint'] } },
    ])
    expect(await ask([checkpoint, dashboard], set)).toEqual([checkpoint.id])
  })
})

describe('filter matching follows NIP-01', () => {
  const event = buildCheckpointEvent(signer, { taskId: 'task-1', createdAt: 100 })

  it('requires every named field, and any one value within a field', () => {
    expect(eventMatchesWireFilter(event, {})).toBe(true)
    expect(eventMatchesWireFilter(event, { kinds: [30911] })).toBe(true)
    expect(eventMatchesWireFilter(event, { kinds: [30910] })).toBe(false)
    expect(eventMatchesWireFilter(event, { kinds: [30910, 30911] })).toBe(true)
    // AND across fields: the kind holds, the author does not.
    expect(eventMatchesWireFilter(event, { kinds: [30911], authors: ['f'.repeat(64)] })).toBe(false)
    expect(eventMatchesWireFilter(event, { authors: [signer.pubkey] })).toBe(true)
    expect(eventMatchesWireFilter(event, { ids: [event.id] })).toBe(true)
    expect(eventMatchesWireFilter(event, { ids: ['0'.repeat(64)] })).toBe(false)
  })

  it('matches `#`-prefixed tag conditions against the event tags', () => {
    expect(eventMatchesWireFilter(event, { '#t': ['manifest:task-checkpoint'] })).toBe(true)
    expect(eventMatchesWireFilter(event, { '#t': ['manifest:dashboard'] })).toBe(false)
    // The event carries two `a` tags; naming either one is enough.
    expect(eventMatchesWireFilter(event, { '#a': [REPOSITORY] })).toBe(true)
    expect(eventMatchesWireFilter(event, { '#a': ['30617:' + 'f'.repeat(64) + ':nope'] })).toBe(false)
    // A tag name the event does not carry at all cannot be satisfied.
    expect(eventMatchesWireFilter(event, { '#p': [signer.pubkey] })).toBe(false)
  })

  it('honours since and until as inclusive bounds', () => {
    expect(eventMatchesWireFilter(event, { since: 100 })).toBe(true)
    expect(eventMatchesWireFilter(event, { since: 101 })).toBe(false)
    expect(eventMatchesWireFilter(event, { until: 100 })).toBe(true)
    expect(eventMatchesWireFilter(event, { until: 99 })).toBe(false)
  })

  it('applies limit as the newest N, per filter', () => {
    const older = buildCheckpointEvent(signer, { taskId: 'task-old', createdAt: 10 })
    const newer = buildCheckpointEvent(signer, { taskId: 'task-new', createdAt: 900 })
    const store = [older, event, newer]
    // Store order is preserved on the wire; it is the selection that is by age.
    expect(selectForRequest(store, [{ kinds: [30911], limit: 2 }]).map((e) => e.id))
      .toEqual([event.id, newer.id])
    expect(selectForRequest(store, [{ kinds: [30911], limit: 1 }]).map((e) => e.id))
      .toEqual([newer.id])
    expect(selectForRequest(store, [{ kinds: [30911] }])).toHaveLength(3)
  })
})

describe('an unsolicited event has to be asked for by name', () => {
  it('reaches a subscription whose filter plainly excludes it', async () => {
    // The escape hatch that models a buggy or hostile relay. It is the only way
    // an unmatched event crosses the wire, so a test that depends on relay
    // misbehaviour has to say so at the call site.
    const stray = buildEntityEvent(signer, {
      type: 'dashboard', scope: REPOSITORY, id: 'stray', createdAt: 700,
    })
    const { factory } = fakeRelayFleet([
      { url: 'wss://relay.a', script: { unsolicitedEvents: [stray] } },
    ])
    const received: string[] = []
    const pool = new RelayPool({
      relays: ['wss://relay.a'],
      socketFactory: factory,
      onEvent: (event: PoolEvent) => {
        if (event.type === 'event') received.push(event.event.id)
      },
    })
    pool.connect()
    await flush()
    pool.subscribe(checkpointFilters(REPOSITORY, {}))
    await flush()
    pool.close()
    // A checkpoint filter, a kind-30910 entity: matched by nothing, sent anyway.
    expect(received).toEqual([stray.id])
  })
})
