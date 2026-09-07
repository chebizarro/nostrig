import 'fake-indexeddb/auto'
import { describe, expect, it } from 'vitest'
import { WorkerCore } from './core'
import { nextRequestId, type DashboardRenderModel, type DashboardSummary, type QueryResultResponse } from './messages'
import {
  POLICY,
  REPOSITORY,
  TestSigner,
  buildCheckpointFromSnapshot,
  buildEntityEvent,
  buildOperationEvent,
  fakeRelayFleet,
} from '../test/relay-fixtures'
import { applyEvent, createMaterializer, snapshot, type AuthorizationDecision } from '../domain/materializer'
import { buildDValue } from '../domain/protocol/coordinates'
import { allowSignedOperation } from '../domain/store/repository'
import type { NostrEvent } from '../domain/wire/nostr-event'

/**
 * The Phase 3 acceptance criterion at the Worker seam: dashboards are signed
 * questions whose answers derive at render from THIS workspace's own
 * projections — rebuildable from relays after a full local wipe, and honestly
 * declared incomplete when a relay cannot answer.
 */
const owner = new TestSigner(51)

const cycleCoordinate = `30910:${owner.pubkey}:${buildDValue('cycle', REPOSITORY, 'c1')}`
const viewCoordinate = `30910:${owner.pubkey}:${buildDValue('view', REPOSITORY, 'personal.everything')}`
const dashboardCoordinate = `30910:${owner.pubkey}:${buildDValue('dashboard', REPOSITORY, 'personal.delivery')}`

interface StreamCorpus {
  readonly operations: NostrEvent[]
  readonly entities: NostrEvent[]
  readonly checkpoints: NostrEvent[]
}

function corpus(): StreamCorpus {
  const events: NostrEvent[] = []
  const op = (taskId: string, createdAt: number, options: Partial<Parameters<typeof buildOperationEvent>[1]>) =>
    buildOperationEvent(owner, { taskId, createdAt, op: 'field/set', ...options } as Parameters<typeof buildOperationEvent>[1])
  // task-1: team-a, completed inside the stored window.
  events.push(op('task-1', 110, { field: 'title', value: 'One' }))
  events.push(op('task-1', 120, { field: 'team_id', value: 'team-a' }))
  events.push(op('task-1', 130, { field: 'estimate_points', value: 3 }))
  events.push(op('task-1', 170, { field: 'cycle_id', value: cycleCoordinate, targets: [cycleCoordinate] }))
  events.push(op('task-1', 200, { op: 'lifecycle/transition', value: { status: 'in_progress', status_category: 'started' } }))
  events.push(op('task-1', 400, { op: 'lifecycle/transition', value: { status: 'done', status_category: 'completed' } }))
  // task-2: team-a, still started.
  events.push(op('task-2', 150, { field: 'title', value: 'Two' }))
  events.push(op('task-2', 160, { field: 'team_id', value: 'team-a' }))
  events.push(op('task-2', 250, { op: 'lifecycle/transition', value: { status: 'in_progress', status_category: 'started' } }))

  // A closed cycle whose velocity is the SIGNED close snapshot.
  events.push(buildEntityEvent(owner, {
    type: 'cycle', scope: REPOSITORY, id: 'c1', createdAt: 500,
    data: {
      schema: 'manifest.cycle.v1', repository: REPOSITORY, id: 'c1',
      cycle_coordinate: cycleCoordinate, name: 'Cycle one', sequence: 1,
      time_zone: 'UTC', start_date: '1970-01-01', end_date: '1970-01-08',
      close_snapshot: {
        closed_at: 480,
        initial_scope: { tasks: 2, points: 8 },
        final_scope: { tasks: 1, points: 5 },
        completed_scope: { tasks: 1, points: 3 },
        facts_digest: 'd'.repeat(64),
      },
    },
  }))

  // A filterless personal saved view: every task.
  events.push(buildEntityEvent(owner, {
    type: 'saved-view', scope: REPOSITORY, id: 'personal.everything', createdAt: 510,
    data: {
      schema: 'manifest.saved-view.v1', repository: REPOSITORY,
      scope: 'personal', scope_token: REPOSITORY, id: 'everything',
      view_coordinate: viewCoordinate, action: 'create', owner: owner.pubkey,
      visibility: 'personal', policy: POLICY, policy_event_id: 'c'.repeat(64),
      name: 'Everything', time_zone: 'UTC',
      display: { layout: 'list', columns: ['title'], density: 'comfortable' },
    },
  }))

  // The dashboard itself: certified at ingest by the same validator the
  // coordinator runs.
  events.push(buildEntityEvent(owner, {
    type: 'dashboard', scope: REPOSITORY, id: 'personal.delivery', createdAt: 520,
    data: {
      schema: 'manifest.dashboard.v1', repository: REPOSITORY,
      scope: 'personal', scope_token: REPOSITORY, id: 'delivery',
      dashboard_coordinate: dashboardCoordinate, action: 'create', owner: owner.pubkey,
      visibility: 'personal', policy: POLICY, policy_event_id: 'c'.repeat(64),
      name: 'Delivery',
      widgets: [
        { id: 'throughput', title: 'Throughput', chart: 'line', question: {
          kind: 'series', measure: 'throughput', dimension: 'team', bucket: 'day',
          window: { from: 100, to: 100 + 2 * 86_400 },
        } },
        { id: 'velocity', title: 'Velocity', chart: 'line', question: { kind: 'velocity-chain', cycle: cycleCoordinate } },
        { id: 'everything', title: 'Everything', chart: 'number', question: { kind: 'saved-view', view: viewCoordinate, mode: 'count' } },
        { id: 'burnup', title: 'Burnup', chart: 'line', question: { kind: 'burnup-cycle', cycle: cycleCoordinate, bucket: 'day' } },
      ],
    },
  }))
  // Checkpoints derived from the same folds, so projections exist for the
  // saved-view evaluation exactly as they would after a coordinator publish.
  const decision: AuthorizationDecision = { outcome: 'allow', capabilities: ['mutation', 'protected-transition'] }
  const checkpoints: NostrEvent[] = []
  for (const taskId of ['task-1', 'task-2']) {
    let folded = createMaterializer(
      { repository: REPOSITORY, task_id: taskId },
      { protocol_version: '3', materializer_version: 'dashboards-e2e' },
    )
    for (const event of events.filter((candidate) => candidate.kind === 1900 && candidate.content.includes(`"task_id":"${taskId}"`))) {
      folded = applyEvent(folded, event, decision).state
    }
    checkpoints.push(buildCheckpointFromSnapshot(owner, snapshot(folded), 600))
  }
  return {
    operations: events.filter((event) => event.kind === 1900),
    entities: events.filter((event) => event.kind === 30910),
    checkpoints,
  }
}

let databaseIndex = 0

function coreWith(relays: readonly { url: string; script: Parameters<typeof fakeRelayFleet>[0][number]['script'] }[]) {
  databaseIndex += 1
  const { factory } = fakeRelayFleet([...relays])
  return {
    worker: new WorkerCore({
      socketFactory: factory,
      databaseName: `manifest-dashboards-${databaseIndex}`,
      eoseTimeoutMs: 50,
      online: () => true,
      authorizeOperation: allowSignedOperation,
    }),
    relayUrls: relays.map((relay) => relay.url),
  }
}

async function boot(worker: WorkerCore, relayUrls: readonly string[]) {
  const configured = await worker.handle({
    type: 'configure', requestId: nextRequestId(), repository: REPOSITORY, relays: [...relayUrls], recipient: null,
  })
  expect(configured.type).toBe('ready')
  const synced = await worker.handle({ type: 'sync', requestId: nextRequestId() })
  if (synced.type !== 'sync-result') throw new Error(`sync failed: ${JSON.stringify(synced)}`)
}

async function renderDashboard(worker: WorkerCore): Promise<QueryResultResponse> {
  return (await worker.handle({
    type: 'query', requestId: nextRequestId(), query: 'dashboard-render',
    params: { dashboard: dashboardCoordinate },
  })) as QueryResultResponse
}

describe('dashboards across the worker boundary', () => {
  it('derives every widget from its own projections at one qualified frontier', async () => {
    const fixture = corpus()
    const { worker, relayUrls } = coreWith([{ url: 'wss://relay.a', script: { eventsByStream: { operations: fixture.operations, entities: fixture.entities, checkpoints: fixture.checkpoints } } }])
    await boot(worker, relayUrls)

    const listing = (await worker.handle({
      type: 'query', requestId: nextRequestId(), query: 'dashboards',
    })) as QueryResultResponse
    const summaries = listing.payload as DashboardSummary[]
    expect(summaries).toHaveLength(1)
    expect(summaries[0]).toMatchObject({ name: 'Delivery', widgets: 4, valid: true, deleted: false })

    const rendered = await renderDashboard(worker)
    const render = rendered.payload as DashboardRenderModel
    expect(render.widgets).toHaveLength(4)

    const throughput = render.widgets[0]!
    expect(throughput.series?.totals.reduce((sum, bucket) => sum + bucket.tasks, 0)).toBe(1)
    expect(throughput.series?.factsDigest).toHaveLength(64)

    // The closed cycle's velocity is the SIGNED snapshot, copied not derived.
    const velocity = render.widgets[1]!
    expect(velocity.velocity?.points[0]).toMatchObject({
      closed: true, initial: { tasks: 2, points: 8 }, completed: { tasks: 1, points: 3 },
      factsDigest: 'd'.repeat(64),
    })

    const count = render.widgets[2]!
    expect(count.view?.count).toBe(2)

    // FAIL-IF-IMPROVED: burnup was a stated v1 deferral, refused with "not
    // ported to the browser in v1". nostrig-3uc moved that boundary, so this
    // asserts the derivation is LIVE. If it ever refuses again, or the old
    // deferral wording comes back, that is a regression in a shipped
    // capability and this fails rather than quietly accepting the refusal.
    const burnup = render.widgets[3]!
    expect(burnup.refused).toBeUndefined()
    expect(JSON.stringify(burnup)).not.toContain('not ported to the browser in v1')
    expect(burnup.burnup?.factsDigest).toHaveLength(64)
    expect(burnup.burnup?.timeZone).toBe('UTC')
    // The cycle's own signed dates, resolved by the browser rather than
    // handed to it.
    expect(burnup.burnup?.windowFrom).toBe(0)
    expect(burnup.burnup?.windowTo).toBe(7 * 86_400)
    expect(burnup.burnup?.buckets).toHaveLength(7)
    // task-1 joined the cycle and completed inside the first day.
    expect(burnup.burnup?.buckets[0]).toMatchObject({ scopeTasks: 1, completedTasks: 1, remainingTasks: 0 })
  })

  it('rebuilds an identical render from relays after a full local wipe', async () => {
    const fixture = corpus()
    const { worker, relayUrls } = coreWith([{ url: 'wss://relay.a', script: { eventsByStream: { operations: fixture.operations, entities: fixture.entities, checkpoints: fixture.checkpoints } } }])
    await boot(worker, relayUrls)
    const before = (await renderDashboard(worker)).payload as DashboardRenderModel

    // Wipe every local byte, then resync from the relay protocol alone.
    const reset = await worker.handle({
      type: 'storage', requestId: nextRequestId(), action: 'reset', resetMode: 'all-local-data',
    })
    expect(reset.type).toBe('storage-result')
    await boot(worker, relayUrls)
    const after = (await renderDashboard(worker)).payload as DashboardRenderModel

    // The same signed corpus at the same frontier renders the same answers —
    // including every widget's facts digest.
    expect(after).toEqual(before)
  })

  it('declares a failed relay as bounded incomplete with the gap named', async () => {
    const fixture = corpus()
    const { worker, relayUrls } = coreWith([
      { url: 'wss://relay.a', script: { eventsByStream: { operations: fixture.operations, entities: fixture.entities, checkpoints: fixture.checkpoints } } },
      { url: 'wss://relay.b', script: { unreachable: true } },
    ])
    await boot(worker, relayUrls)
    const rendered = await renderDashboard(worker)
    expect(rendered.evidence.coverage).toBe('bounded_incomplete')
    // The gap is named: the failed relay is visibly absent from the answering
    // set, and the reasons state why the coverage is bounded.
    expect(rendered.evidence.relays).toContain('wss://relay.b')
    expect(rendered.evidence.relaysAnswering).not.toContain('wss://relay.b')
    expect(rendered.evidence.reasons.length).toBeGreaterThan(0)
    // The widgets flip to DECLARED incomplete rather than claiming clean
    // answers over unproven coverage: the saved-view count refuses to count
    // membership it cannot prove, and names every unsettled task.
    const render = rendered.payload as DashboardRenderModel
    expect(render.widgets).toHaveLength(4)
    const count = render.widgets[2]!
    expect(count.complete).toBe(false)
    expect(count.reasons).toContain('view-membership-unsettled:task-1')
    expect(count.reasons).toContain('view-membership-unsettled:task-2')
  })
})
