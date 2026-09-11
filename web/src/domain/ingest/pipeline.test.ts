import 'fake-indexeddb/auto'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { IngestSession } from './pipeline'
import { bootstrapRepository, discoverEntities } from './discovery'
import { checkpointFilters, collaborationEntityFilters, intakeDecisionFilters, materializedOperationFilters, notificationGiftWrapFilters, securityOperationFilters } from '../relay/filter-plan'
import { openManifestDatabase, type ManifestDatabase } from '../store/schema'
import { allowSignedOperation, rebuildProjections } from '../store/repository'
import {
  POLICY,
  REPOSITORY,
  TestSigner,
  buildCheckpointEvent,
  buildCheckpointFromSnapshot,
  buildEntityEvent,
  buildGiftWrapEvent,
  buildOperationEvent,
  fakeRelayFleet,
  organizationCoordinate,
  teamCoordinate,
} from '../../test/relay-fixtures'
import type { NostrEvent } from '../wire/nostr-event'
import { applyEvent, createMaterializer, snapshot, type AuthorizationDecision } from '../materializer'
import { frontierDigest } from '../protocol/validate'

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
  authorize = true,
) {
  const { factory, relays } = fakeRelayFleet(specs)
  const ingest = new IngestSession({
    db,
    relays: specs.map((spec) => spec.url),
    socketFactory: factory,
    recipient,
    now,
    eoseTimeoutMs: 50,
    ...(authorize ? { authorizeOperation: allowSignedOperation } : {}),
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
    // Unsolicited: this event carries neither the repository `a` tag nor the
    // checkpoint `t` tag, so no honest relay would match it to this filter.
    // The client still has to refuse it -- a relay is not trusted to send only
    // what was asked for.
    const { ingest } = session([{ url: RELAY_A, script: { unsolicitedEvents: [event] } }])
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
    expect(freshness.reasons).toContain('relay-disconnected')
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

describe('checkpoint-first operation folding', () => {
  const decision: AuthorizationDecision = {
    outcome: 'allow',
    capabilities: ['comment-moderation', 'coordination', 'gate', 'mutation', 'protected-transition', 'purge', 'review'],
  }

  function operationHistory() {
    const title = buildOperationEvent(coordinator, {
      taskId: 'task-ops', createdAt: 10, op: 'field/set', field: 'title', value: 'folded title',
    })
    const lifecycle = buildOperationEvent(coordinator, {
      taskId: 'task-ops', createdAt: 20, op: 'lifecycle/transition', parents: [title.id],
      value: { status: 'open', status_category: 'unstarted' },
    })
    return { title, lifecycle }
  }

  function exactCheckpoint(title: NostrEvent, lifecycle: NostrEvent): NostrEvent {
    let state = createMaterializer(
      { repository: REPOSITORY, task_id: 'task-ops' },
      { protocol_version: '3', materializer_version: 'work-item-1' },
    )
    state = applyEvent(state, title, decision).state
    state = applyEvent(state, lifecycle, decision).state
    return buildCheckpointFromSnapshot(coordinator, snapshot(state), 100)
  }

  it('upgrades to the certified fold verdict only after its own operation round reaches EOSE', async () => {
    const { title, lifecycle } = operationHistory()
    const checkpoint = exactCheckpoint(title, lifecycle)
    const { ingest } = session([{
      url: RELAY_A,
      script: { eventsByStream: { checkpoints: [checkpoint], operations: [lifecycle, title] } },
    }])
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    expect((await db.get('projection_tasks', [REPOSITORY, 'task-ops']))?.evidence.completeness)
      .toBe('bounded_incomplete')

    const set = materializedOperationFilters(REPOSITORY, {})
    await ingest.run(set, REPOSITORY)
    ingest.close()

    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-ops'])
    expect(projection?.state.title).toBe('folded title')
    expect(projection?.foldSource).toBe('full-history')
    expect(projection?.evidence.completeness).toBe('complete')
    expect(projection?.operationFilterDigest).toBe(set.digest)
    expect((await ingest.freshnessFor(set, REPOSITORY)).coverage).toBe('complete')
  })

  it('stays bounded when complete coverage cannot reconstruct the signed checkpoint', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, {
      taskId: 'task-ops', title: 'checkpoint title', createdAt: 100,
    })
    const { title, lifecycle } = operationHistory()
    const { ingest } = session([{
      url: RELAY_A,
      script: { eventsByStream: { checkpoints: [checkpoint], operations: [title, lifecycle] } },
    }])
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    await ingest.run(materializedOperationFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()

    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-ops'])
    expect(projection?.state.title).toBe('folded title')
    expect(projection?.foldSource).toBe('checkpoint-tail')
    expect(projection?.evidence.completeness).toBe('bounded_incomplete')
    expect(projection?.evidence.reason).toContain('does not reconstruct')
  })

  it('fails closed when no operation authorization resolver is configured', async () => {
    const { title, lifecycle } = operationHistory()
    const checkpoint = exactCheckpoint(title, lifecycle)
    const { ingest } = session([{
      url: RELAY_A,
      script: { eventsByStream: { checkpoints: [checkpoint], operations: [title, lifecycle] } },
    }], null, false)
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    await ingest.run(materializedOperationFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()

    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-ops'])
    expect(projection?.foldSource).toBe('checkpoint-only')
    expect(projection?.evidence.completeness).toBe('bounded_incomplete')
    expect(projection?.evidence.reason).toContain('authorization is unresolved')
  })

  it('folds a retained tail but keeps it bounded when EOSE is missing', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, {
      taskId: 'task-ops', title: 'checkpoint title', createdAt: 100,
    })
    const { title, lifecycle } = operationHistory()
    // A separate answering session establishes the checkpoint baseline before
    // the operation relay goes silent.
    const baseline = session([{
      url: RELAY_A,
      script: { eventsByStream: { checkpoints: [checkpoint] } },
    }])
    await baseline.ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    baseline.ingest.close()
    const incomplete = session([{
      url: RELAY_A,
      script: { eventsByStream: { operations: [title, lifecycle] }, withholdEose: true },
    }])
    await incomplete.ingest.run(materializedOperationFilters(REPOSITORY, {}), REPOSITORY)
    incomplete.ingest.close()

    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-ops'])
    expect(projection?.state.title).toBe('folded title')
    expect(projection?.foldSource).toBe('checkpoint-tail')
    expect(projection?.evidence.completeness).toBe('bounded_incomplete')
  })

  it('matches checkpoint-plus-operations with operations-only-from-genesis when the checkpoint vector agrees', async () => {
    const { title, lifecycle } = operationHistory()
    const checkpoint = exactCheckpoint(title, lifecycle)
    const { ingest } = session([{
      url: RELAY_A,
      script: { eventsByStream: { checkpoints: [checkpoint], operations: [lifecycle, title] } },
    }])
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    await ingest.run(materializedOperationFilters(REPOSITORY, { limit: 50 }), REPOSITORY)
    const checkpointTail = await db.get('projection_tasks', [REPOSITORY, 'task-ops'])
    // A bounded query proves none of the retained prefix is post-checkpoint tail.
    expect(checkpointTail?.foldSource).toBe('checkpoint-only')

    await ingest.run(materializedOperationFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()
    const full = await db.get('projection_tasks', [REPOSITORY, 'task-ops'])
    expect(full?.foldSource).toBe('full-history')
    expect(full?.state).toEqual(checkpointTail?.state)
    expect(full?.evidence.frontier).toEqual(checkpointTail?.evidence.frontier)
  })

  it('persists conflict losers and missing-parent quarantine from the fold', async () => {
    const { title, lifecycle } = operationHistory()
    const checkpoint = exactCheckpoint(title, lifecycle)
    const left = buildOperationEvent(coordinator, {
      taskId: 'task-ops', createdAt: 30, op: 'field/set', parents: [lifecycle.id],
      field: 'description', value: 'left',
    })
    const right = buildOperationEvent(outsider, {
      taskId: 'task-ops', createdAt: 30, op: 'field/set', parents: [lifecycle.id],
      field: 'description', value: 'right',
    })
    const missing = buildOperationEvent(coordinator, {
      taskId: 'task-ops', createdAt: 40, op: 'field/set', parents: ['f'.repeat(64)],
      field: 'assignee', value: 'nobody',
    })
    const { ingest } = session([{
      url: RELAY_A,
      script: { eventsByStream: { checkpoints: [checkpoint], operations: [missing, right, lifecycle, left, title] } },
    }])
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    await ingest.run(materializedOperationFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()

    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-ops'])
    expect(projection?.foldCompleteness).toBe('pending_parents')
    expect(projection?.pendingOperations.map((operation) => operation.context.event_id)).toEqual([missing.id])
    expect(projection?.pendingOperations[0]?.missing_parents).toEqual(['f'.repeat(64)])
    expect(projection?.conflicts.some((conflict) =>
      conflict.field === 'description' && [left.id, right.id].includes(conflict.loser_event_id)
    )).toBe(true)
  })

  it('retains a signed malformed operation as raw evidence and opens a coverage gap', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-ops', createdAt: 100 })
    const malformed = coordinator.sign({
      kind: 1900,
      created_at: 30,
      tags: [['s', 'manifest.operation.v1'], ['t', 'manifest:task'], ['o', 'field/set']],
      content: JSON.stringify({ schema: 'manifest.operation.v1' }),
    })
    const { ingest } = session([{
      url: RELAY_A,
      // The malformed operation names no repository, so it is unsolicited by
      // construction: the relay is volunteering it, and the client must still
      // retain it as raw evidence and open the gap.
      script: { eventsByStream: { checkpoints: [checkpoint] }, unsolicitedEvents: [malformed] },
    }])
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    const set = materializedOperationFilters(REPOSITORY, {})
    const result = await ingest.run(set, REPOSITORY)
    const freshness = await ingest.freshnessFor(set, REPOSITORY)
    ingest.close()

    expect(result.refused).toBe(1)
    expect(await db.get('raw_events', malformed.id)).toBeDefined()
    expect(freshness.reasons).toContain('rejected-events')
    expect((await db.get('projection_tasks', [REPOSITORY, 'task-ops']))?.evidence.completeness)
      .toBe('bounded_incomplete')
  })

  it('rebuilds the identical folded projection from raw events and operation coverage', async () => {
    const { title, lifecycle } = operationHistory()
    const checkpoint = exactCheckpoint(title, lifecycle)
    const set = materializedOperationFilters(REPOSITORY, {})
    const { ingest } = session([{
      url: RELAY_A,
      script: { eventsByStream: { checkpoints: [checkpoint], operations: [lifecycle, title] }, duplicateEvents: 2 },
    }])
    await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    await ingest.run(set, REPOSITORY)
    ingest.close()
    const before = await db.get('projection_tasks', [REPOSITORY, 'task-ops'])

    await db.clear('projection_tasks')
    const report = await rebuildProjections(db, null, {
      repository: REPOSITORY,
      operationFilterDigest: set.digest,
      relays: [RELAY_A],
      authorizeOperation: allowSignedOperation,
    })
    const after = await db.get('projection_tasks', [REPOSITORY, 'task-ops'])
    expect(report.operations).toBe(2)
    expect(after).toEqual(before)
  })

  it('keeps a mid-stream drop qualified while retaining the operation it did prove', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, {
      taskId: 'task-ops', title: 'checkpoint title', createdAt: 100,
    })
    const { title, lifecycle } = operationHistory()
    const baseline = session([{
      url: RELAY_A,
      script: { eventsByStream: { checkpoints: [checkpoint] } },
    }])
    await baseline.ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    baseline.ingest.close()

    const dropped = session([{
      url: RELAY_A,
      script: { eventsByStream: { operations: [title, lifecycle] }, dropAfterEvents: 1 },
    }])
    const set = materializedOperationFilters(REPOSITORY, {})
    await dropped.ingest.run(set, REPOSITORY)
    const freshness = await dropped.ingest.freshnessFor(set, REPOSITORY)
    dropped.ingest.close()

    const projection = await db.get('projection_tasks', [REPOSITORY, 'task-ops'])
    expect(projection?.state.title).toBe('folded title')
    expect(projection?.foldSource).toBe('checkpoint-tail')
    expect(projection?.evidence.completeness).toBe('bounded_incomplete')
    expect(freshness.coverage).toBe('bounded_incomplete')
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
      id: '1'.repeat(64),
      createdAt: 40,
      data: {
        schema: 'manifest.intake-request.v1', repository: REPOSITORY,
        policy: `30910:${coordinator.pubkey}:policy:${encodeURIComponent(REPOSITORY)}:current`,
        policy_event_id: 'f'.repeat(64), intake_id: '1'.repeat(64), source: 'self-service',
        requester: { type: 'principal', pubkey: outsider.pubkey }, title: 'Outside report', form: {},
      },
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

describe('kind-1900 protocol dispatch', () => {
  it('retains valid security evidence, still validates triage, and completes both rounds', async () => {
    const organization = organizationCoordinate(coordinator.pubkey, 'acme')
    const team = teamCoordinate(coordinator.pubkey, organization, 'core')
    const security = coordinator.sign({
      kind: 1900, created_at: 50,
      tags: [['s', 'manifest.operation.v1'], ['t', 'manifest:security'], ['o', 'security/grant'], ['a', REPOSITORY], ['a', POLICY], ['a', team]],
      content: JSON.stringify({
        schema: 'manifest.operation.v1', domain: 'security', op: 'security/grant', repository: REPOSITORY,
        targets: [team], policy: POLICY, policy_event_id: 'c'.repeat(64),
        value: { schema: 'manifest.security-grant.v1', team, principal: reader.pubkey, roles: ['team-member'], repository_scopes: [REPOSITORY] },
      }),
    })
    const intake = `30910:${outsider.pubkey}:manifest/intake:${'1'.repeat(64)}`
    const triage = coordinator.sign({
      kind: 1900, created_at: 60,
      tags: [['s', 'manifest.operation.v1'], ['t', 'manifest:triage'], ['o', 'triage/decline'], ['a', REPOSITORY], ['a', POLICY], ['a', intake]],
      content: JSON.stringify({
        schema: 'manifest.operation.v1', domain: 'triage', op: 'triage/decline', repository: REPOSITORY,
        targets: [intake], policy: POLICY, policy_event_id: 'c'.repeat(64),
        value: { schema: 'manifest.intake-decision.v1', intake, intake_event_id: '1'.repeat(64), previous_frontier_digest: frontierDigest([]), reason: 'out-of-scope' },
      }),
    })
    const { ingest } = session([{ url: RELAY_A, script: { events: [security, triage] } }])
    const securityRound = await ingest.run(securityOperationFilters(team, {}), team)
    const triageRound = await ingest.run(intakeDecisionFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()

    expect(securityRound).toMatchObject({ accepted: 1, refused: 0, relaysAnswering: [RELAY_A] })
    expect(triageRound).toMatchObject({ accepted: 1, refused: 0, relaysAnswering: [RELAY_A] })
    expect(await db.get('raw_events', security.id)).toBeDefined()
    expect(await db.get('raw_events', triage.id)).toBeDefined()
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
    // Deliberately unsolicited: the filter asks for `#p: [reader]` and this wrap
    // is addressed to the outsider, so a correct relay would never send it. The
    // client must not infer "it arrived on my subscription, therefore it is
    // mine" -- it re-checks the recipient itself.
    const { ingest } = session([{ url: RELAY_A, script: { unsolicitedEvents: [wrap] } }], reader.pubkey)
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

  it('records a malformed EVENT frame as a rejection on the coverage chain', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const { ingest } = session([{ url: RELAY_A, script: { events: [checkpoint], malformedEventPayload: true } }])
    const result = await ingest.run(checkpointFilters(REPOSITORY, {}), REPOSITORY)
    ingest.close()
    expect(result.refused).toBeGreaterThan(0)
    const coverage = await db.get('coverage', [RELAY_A, checkpointFilters(REPOSITORY, {}).digest])
    expect(coverage?.rejected).toBeGreaterThan(0)
  })

  it('traps a throwing projection as a refusal rather than letting the promise reject', async () => {
    const event = coordinator.sign({
      kind: 30910,
      created_at: 100,
      tags: [['s', 'manifest.collaboration-entity.v1'], ['t', 'manifest:intake'], ['d', 'dummy']],
      content: JSON.stringify({ not: 'valid' }),
    })
    const { ingest } = session([{ url: RELAY_A, script: { unsolicitedEvents: [event] } }])
    const result = await ingest.run(collaborationEntityFilters(REPOSITORY, ['intake'], {}), REPOSITORY)
    ingest.close()
    expect(result.refused).toBeGreaterThan(0)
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
