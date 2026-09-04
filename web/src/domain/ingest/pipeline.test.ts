import 'fake-indexeddb/auto'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { IngestSession } from './pipeline'
import { bootstrapRepository, discoverEntities } from './discovery'
import { checkpointFilters, notificationGiftWrapFilters } from '../relay/filter-plan'
import { openManifestDatabase, type ManifestDatabase } from '../store/schema'
import { rebuildProjections } from '../store/repository'
import {
  REPOSITORY,
  TestSigner,
  buildCheckpointEvent,
  buildEntityEvent,
  buildGiftWrapEvent,
  fakeRelayFleet,
  organizationCoordinate,
  teamCoordinate,
} from '../../test/relay-fixtures'
import type { NostrEvent } from '../wire/nostr-event'

const coordinator = new TestSigner(11)
const outsider = new TestSigner(23)
const reader = new TestSigner(31)

let db: ManifestDatabase
let databaseIndex = 0

beforeEach(async () => {
  databaseIndex += 1
  db = await openManifestDatabase(`manifest-test-${databaseIndex}`)
})

afterEach(() => {
  db.close()
})

let clock = 1_000
const now = () => clock

function session(
  specs: readonly { url: string; script: Parameters<typeof fakeRelayFleet>[0][number]['script'] }[],
  recipient: string | null = null,
) {
  const { factory, relays } = fakeRelayFleet(specs)
  const ingest = new IngestSession({
    db,
    relays: specs.map((spec) => spec.url),
    socketFactory: factory,
    recipient,
    now,
    eoseTimeoutMs: 50,
  })
  ingest.connect()
  return { ingest, relays }
}

const RELAY_A = 'wss://relay.a'
const RELAY_B = 'wss://relay.b'

describe('relay ingestion', () => {
  it('stores signature-verified checkpoints and projects them', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const { ingest } = session([{ url: RELAY_A, script: { events: [checkpoint] } }])
    const result = await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()

    expect(result.accepted).toBe(1)
    expect(result.refused).toBe(0)
    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-1'])
    expect(projection?.state.title).toBe('task task-1')
    // Checkpoint-first reading is honest about what it is: state at a frontier,
    // with nothing known about operations published after it.
    expect(projection?.evidence.completeness).toBe('bounded_incomplete')
  })

  it('refuses an event whose signature does not hold, and records the gap', async () => {
    const good = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const forged: NostrEvent = { ...good, content: good.content.replace('task task-1', 'task forged') }
    const { ingest } = session([{ url: RELAY_A, script: { events: [forged] } }])
    const result = await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()

    expect(result.accepted).toBe(0)
    expect(result.refused).toBe(1)
    expect(await db.count('raw_events')).toBe(0)
    expect(await db.count('projection_tasks')).toBe(0)
    const freshness = await ingest.freshness('checkpoints')
    // One bad answer means the rest of that relay's answer is unproven too.
    expect(freshness.coverage).toBe('bounded_incomplete')
    expect(freshness.reasons).toContain('rejected-events')
  })

  it('refuses a structurally invalid checkpoint even when the signature holds', async () => {
    const event = coordinator.sign({
      kind: 30911,
      created_at: 100,
      tags: [['s', 'manifest.task-checkpoint.v3']],
      content: JSON.stringify({ schema: 'manifest.task-checkpoint.v3' }),
    })
    const { ingest } = session([{ url: RELAY_A, script: { events: [event] } }])
    const result = await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()

    expect(result.refused).toBe(1)
    expect(await db.count('projection_tasks')).toBe(0)
    // The raw event is still kept: it is signed, and discarding proven bytes
    // would lose evidence the next schema version might understand.
    expect(await db.count('raw_events')).toBe(1)
  })

  it('treats duplicate delivery as corroboration rather than as two facts', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const { ingest } = session([
      { url: RELAY_A, script: { events: [checkpoint], duplicateEvents: 3 } },
      { url: RELAY_B, script: { events: [checkpoint] } },
    ])
    const result = await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()

    expect(result.accepted).toBe(1)
    expect(await db.count('raw_events')).toBe(1)
    const stored = await db.get('raw_events', checkpoint.id)
    expect(stored?.relays).toEqual([RELAY_A, RELAY_B])
  })

  it('keeps the newest revision whatever order relays deliver it in', async () => {
    const older = buildCheckpointEvent(coordinator, { taskId: 'task-1', title: 'old', createdAt: 100 })
    const newer = buildCheckpointEvent(coordinator, { taskId: 'task-1', title: 'new', createdAt: 200 })
    const { ingest } = session([{ url: RELAY_A, script: { events: [newer, older] } }])
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()

    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-1'])
    expect(projection?.state.title).toBe('new')
  })

  it('breaks an equal-timestamp tie the same way every client does', async () => {
    const left = buildCheckpointEvent(coordinator, { taskId: 'task-1', title: 'left', createdAt: 100 })
    const right = buildCheckpointEvent(coordinator, { taskId: 'task-1', title: 'right', createdAt: 100 })
    const winner = left.id < right.id ? left : right
    const expected = winner === left ? 'left' : 'right'

    for (const order of [[left, right], [right, left]]) {
      await db.clear('projection_tasks')
      await db.clear('raw_events')
      const { ingest } = session([{ url: RELAY_A, script: { events: order } }])
      await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
      ingest.close()
      const projection = await db.get('projection_tasks', [REPOSITORY, 'task-1'])
      expect(projection?.state.title).toBe(expected)
    }
  })

  it('advances the resumption mark forward only, never backwards', async () => {
    const early = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const late = buildCheckpointEvent(coordinator, { taskId: 'task-2', createdAt: 500 })
    const { ingest } = session([{ url: RELAY_A, script: { events: [late, early] } }])
    const set = checkpointFilters(REPOSITORY, {})
    await ingest.run(set, REPOSITORY)
    ingest.close()

    const coverage = await db.get('coverage', [RELAY_A, set.digest])
    expect(coverage?.highWaterCreatedAt).toBe(500)
  })
})

describe('completeness is evidence, never a guess', () => {
  it('reports bounded_incomplete when a relay never signals end of stored events', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const { ingest } = session([
      { url: RELAY_A, script: { events: [checkpoint] } },
      { url: RELAY_B, script: { events: [checkpoint], withholdEose: true } },
    ])
    const result = await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    const freshness = await ingest.freshness('checkpoints')
    ingest.close()

    expect(result.relaysAnswering).toEqual([RELAY_A])
    expect(result.relaysSilent).toEqual([RELAY_B])
    expect(freshness.coverage).toBe('bounded_incomplete')
    expect(freshness.reasons).toContain('no-eose')
  })

  it('reports complete only when every configured relay finished, and says which', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const { ingest } = session([
      { url: RELAY_A, script: { events: [checkpoint] } },
      { url: RELAY_B, script: { events: [checkpoint] } },
    ])
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    const freshness = await ingest.freshness('checkpoints')
    ingest.close()

    expect(freshness.coverage).toBe('complete')
    // "Complete" is bounded by construction and names its own bounds.
    expect(freshness.relays).toEqual([RELAY_A, RELAY_B])
    expect(freshness.filterDigests).toHaveLength(1)
  })

  it('degrades a proven answer to stale offline rather than upgrading it', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const { ingest } = session([{ url: RELAY_A, script: { events: [checkpoint] } }])
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()

    expect((await ingest.freshness('checkpoints', true)).coverage).toBe('complete')
    expect((await ingest.freshness('checkpoints', false)).coverage).toBe('stale')
    // The last proven observation survives going offline; it is never upgraded.
    expect((await ingest.freshness('checkpoints', false)).lastSuccessAt).toBe(clock)
  })

  it('records an unreachable relay as an open gap rather than as silence', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const { ingest } = session([
      { url: RELAY_A, script: { events: [checkpoint] } },
      { url: RELAY_B, script: { unreachable: true } },
    ])
    const result = await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    const freshness = await ingest.freshness('checkpoints')
    ingest.close()

    expect(result.relaysSilent).toEqual([RELAY_B])
    expect(freshness.coverage).toBe('bounded_incomplete')
    expect(freshness.reasons).toContain('relay-unreachable')
  })

  it('records a relay that closes a subscription mid-answer', async () => {
    const { ingest } = session([{ url: RELAY_A, script: { closeSubscriptions: 'rate-limited' } }])
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    const freshness = await ingest.freshness('checkpoints')
    ingest.close()

    expect(freshness.reasons).toContain('relay-closed-subscription')
  })

  it('survives a relay that drops mid-stream and keeps what it proved', async () => {
    const events = [
      buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 }),
      buildCheckpointEvent(coordinator, { taskId: 'task-2', createdAt: 110 }),
      buildCheckpointEvent(coordinator, { taskId: 'task-3', createdAt: 120 }),
    ]
    const { ingest } = session([{ url: RELAY_A, script: { events, dropAfterEvents: 2 } }])
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    const freshness = await ingest.freshness('checkpoints')
    ingest.close()

    expect(await db.count('projection_tasks')).toBe(2)
    expect(freshness.coverage).toBe('bounded_incomplete')
  })

  it('ignores an unparseable relay frame without discarding the round', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const { ingest } = session([{ url: RELAY_A, script: { events: [checkpoint], garbageFirst: true } }])
    const result = await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()
    expect(result.accepted).toBe(1)
  })

  it('has no evidence at all before anything was asked', async () => {
    const { ingest } = session([{ url: RELAY_A, script: {} }])
    const freshness = await ingest.freshness('entities')
    ingest.close()
    expect(freshness.coverage).toBe('bounded_incomplete')
    expect(freshness.reasons).toEqual(['never-observed'])
  })
})

describe('staged entity discovery', () => {
  function fleetFor(events: readonly NostrEvent[]) {
    return [{ url: RELAY_A, script: { events } }]
  }

  it('walks repository to organization to team, and stops when nothing new lands', async () => {
    const organization = organizationCoordinate(coordinator.pubkey, 'acme')
    const team = teamCoordinate(coordinator.pubkey, organization, 'core')
    const events = [
      buildEntityEvent(coordinator, { type: 'organization', scope: REPOSITORY, id: 'acme', createdAt: 10 }),
      buildEntityEvent(coordinator, { type: 'team', scope: organization, id: 'core', createdAt: 20 }),
      buildEntityEvent(coordinator, {
        type: 'saved-view',
        scope: team,
        id: 'team-view',
        createdAt: 30,
        data: { schema: 'manifest.saved-view.v1' },
      }),
    ]
    const { ingest } = session(fleetFor(events))
    const report = await discoverEntities(ingest, db, REPOSITORY)
    ingest.close()

    expect(report.organizations).toEqual([organization])
    expect(report.teams).toEqual([team])
    expect(report.boundedByRoundLimit).toBe(false)
    // The team-anchored saved view is only reachable once the team is proven.
    const view = await db.get('projection_entities', `30910:${coordinator.pubkey}:${'view'}:x`)
    expect(view).toBeUndefined()
    expect(await db.count('projection_entities')).toBe(3)
  })

  it('discovers an outsider-authored intake request with no author constraint', async () => {
    // The one family written by people the repository has never seen.
    const intake = buildEntityEvent(outsider, {
      type: 'intake',
      scope: REPOSITORY,
      id: 'request-1',
      createdAt: 40,
      data: { schema: 'manifest.intake.v1' },
    })
    const { ingest } = session(fleetFor([intake]))
    await discoverEntities(ingest, db, REPOSITORY)
    ingest.close()

    const stored = await db.getAllFromIndex('projection_entities', 'by-type', 'intake')
    expect(stored).toHaveLength(1)
    expect(stored[0]?.author).toBe(outsider.pubkey)
  })

  it('keeps each scope its own coverage row so a late team is not covered retroactively', async () => {
    const organization = organizationCoordinate(coordinator.pubkey, 'acme')
    const team = teamCoordinate(coordinator.pubkey, organization, 'core')
    const events = [
      buildEntityEvent(coordinator, { type: 'organization', scope: REPOSITORY, id: 'acme', createdAt: 10 }),
      buildEntityEvent(coordinator, { type: 'team', scope: organization, id: 'core', createdAt: 20 }),
    ]
    const { ingest } = session(fleetFor(events))
    await discoverEntities(ingest, db, REPOSITORY)
    ingest.close()

    const rows = await db.getAllFromIndex('coverage', 'by-stream', 'entities')
    const scopes = new Set(rows.map((row) => row.scope))
    expect(scopes.has(REPOSITORY)).toBe(true)
    expect(scopes.has(organization)).toBe(true)
    expect(scopes.has(team)).toBe(true)
    // Every scope has its own digest, so none inherits another's evidence.
    expect(new Set(rows.map((row) => row.filterDigest)).size).toBe(rows.length)
  })
})

describe('the private notification stream', () => {
  it('asks only for the caller own mail and stores what arrives once', async () => {
    const wrap = buildGiftWrapEvent(coordinator, reader.pubkey, 300, 'sealed-payload')
    const { ingest, relays } = session(
      [{ url: RELAY_A, script: { events: [wrap], duplicateEvents: 2 } }],
      reader.pubkey,
    )
    await ingest.run(notificationGiftWrapFilters(reader.pubkey, {}), null)
    ingest.close()

    const items = await db.getAll('inbox')
    expect(items).toHaveLength(1)
    expect(items[0]?.source).toBe('received')
    expect(items[0]?.opened).toBe(false)
    // The relay learns only that somebody is fetching their own mail.
    const [, filters] = relays.get(RELAY_A)?.requests[0] ?? []
    expect(JSON.parse(filters ?? '[]')).toEqual([{ kinds: [1059], '#p': [reader.pubkey] }])
  })

  it('refuses a wrap addressed to somebody else', async () => {
    const wrap = buildGiftWrapEvent(coordinator, outsider.pubkey, 300, 'sealed-payload')
    const { ingest } = session([{ url: RELAY_A, script: { events: [wrap] } }], reader.pubkey)
    const result = await ingest.run(notificationGiftWrapFilters(reader.pubkey, {}), null)
    ingest.close()

    expect(result.refused).toBe(1)
    expect(await db.count('inbox')).toBe(0)
  })
})

describe('projections are disposable', () => {
  it('rebuilds every projection from the verified events on hand', async () => {
    const organization = organizationCoordinate(coordinator.pubkey, 'acme')
    const events = [
      buildCheckpointEvent(coordinator, { taskId: 'task-1', title: 'old', createdAt: 100 }),
      buildCheckpointEvent(coordinator, { taskId: 'task-1', title: 'new', createdAt: 200 }),
      buildEntityEvent(coordinator, { type: 'organization', scope: REPOSITORY, id: 'acme', createdAt: 10 }),
    ]
    const { ingest } = session([{ url: RELAY_A, script: { events } }], reader.pubkey)
    await bootstrapRepository(ingest, db, REPOSITORY, reader.pubkey)
    ingest.close()

    await db.clear('projection_tasks')
    await db.clear('projection_entities')
    const report = await rebuildProjections(db, reader.pubkey)

    expect(report.checkpoints).toBeGreaterThan(0)
    expect(report.entities).toBe(1)
    // A rebuild reaches the same answer live ingestion did, including the
    // supersede rule.
    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-1'])
    expect(projection?.state.title).toBe('new')
    expect(await db.get('projection_entities', organization)).toBeDefined()
  })

  it('boots offline from the cache and presents it as stale, not fresh', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const online = session([{ url: RELAY_A, script: { events: [checkpoint] } }])
    await online.ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    online.ingest.close()

    const offline = session([{ url: RELAY_A, script: { unreachable: true } }])
    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-1'])
    const freshness = await offline.ingest.freshness('checkpoints', false)
    offline.ingest.close()

    expect(projection?.state.title).toBe('task task-1')
    expect(freshness.coverage).toBe('stale')
  })
})
