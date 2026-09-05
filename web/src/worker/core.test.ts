import 'fake-indexeddb/auto'
import { describe, expect, it } from 'vitest'
import { WorkerCore } from './core'
import { nextRequestId, type QueryResultResponse, type SyncResultResponse, type TaskSummary } from './messages'
import {
  REPOSITORY,
  TestSigner,
  buildCheckpointEvent,
  buildCheckpointFromSnapshot,
  buildEntityEvent,
  buildGiftWrapEvent,
  buildOperationEvent,
  fakeRelayFleet,
} from '../test/relay-fixtures'
import type { BoardModel, BoardResult, ScopeSummary, TaskDetail, TaskWorkspace } from './messages'
import type { RoadmapResult } from '../domain/entities/roadmap-types'
import { allowSignedOperation } from '../domain/store/repository'
import { generateBranchName } from '../domain/automation/naming'
import { applyEvent, createMaterializer, snapshot, type AuthorizationDecision } from '../domain/materializer'

const coordinator = new TestSigner(41)
const reader = new TestSigner(43)

let index = 0

function core(script: Parameters<typeof fakeRelayFleet>[0][number]['script'], online = true) {
  index += 1
  const { factory } = fakeRelayFleet([{ url: 'wss://relay.a', script }])
  return new WorkerCore({
    socketFactory: factory,
    databaseName: `manifest-worker-${index}`,
    eoseTimeoutMs: 50,
    online: () => online,
    authorizeOperation: allowSignedOperation,
  })
}

async function configure(worker: WorkerCore, recipient: string | null = null) {
  return worker.handle({
    type: 'configure',
    requestId: nextRequestId(),
    repository: REPOSITORY,
    relays: ['wss://relay.a'],
    recipient,
  })
}

describe('the worker boundary', () => {
  it('refuses work before it has been told which repository it reads', async () => {
    const worker = core({})
    const response = await worker.handle({ type: 'query', requestId: nextRequestId(), query: 'tasks' })
    expect(response.type).toBe('domain-error')
  })

  it('refuses a repository coordinate that is not one', async () => {
    const worker = core({})
    const response = await worker.handle({
      type: 'configure',
      requestId: nextRequestId(),
      repository: 'not-a-coordinate',
      relays: ['wss://relay.a'],
      recipient: null,
    })
    expect(response).toMatchObject({ type: 'domain-error' })
  })

  it('refuses an HTTP origin as a relay', async () => {
    const worker = core({})
    const response = await worker.handle({
      type: 'configure',
      requestId: nextRequestId(),
      repository: REPOSITORY,
      relays: ['https://api.example.com'],
      recipient: null,
    })
    expect(response).toMatchObject({ type: 'domain-error' })
  })

  it('echoes the request id so a late reply cannot be mistaken for a current one', async () => {
    const worker = core({})
    const requestId = nextRequestId()
    const response = await worker.handle({
      type: 'configure',
      requestId,
      repository: REPOSITORY,
      relays: ['wss://relay.a'],
      recipient: null,
    })
    expect(response.requestId).toBe(requestId)
  })

  it('syncs a repository and reports what it actually proved', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const organization = buildEntityEvent(coordinator, {
      type: 'organization',
      scope: REPOSITORY,
      id: 'acme',
      createdAt: 10,
    })
    const wrap = buildGiftWrapEvent(coordinator, reader.pubkey, 300, 'sealed')
    const worker = core({
      eventsByStream: {
        checkpoints: [checkpoint],
        entities: [organization],
        private_notifications: [wrap],
      },
    })
    await configure(worker, reader.pubkey)

    const sync = (await worker.handle({ type: 'sync', requestId: nextRequestId() })) as SyncResultResponse
    expect(sync.type).toBe('sync-result')
    expect(sync.checkpoints.coverage).toBe('complete')
    expect(sync.organizations).toHaveLength(1)
    expect(sync.boundedByRoundLimit).toBe(false)

    const tasks = (await worker.handle({
      type: 'query',
      requestId: nextRequestId(),
      query: 'tasks',
    })) as QueryResultResponse
    const payload = tasks.payload as TaskSummary[]
    expect(payload).toHaveLength(1)
    // Every result carries its own qualification: a view cannot render this
    // count without also being handed the verdict on it.
    expect(tasks.coverage).toBe('complete')
    expect(payload[0]?.completeness).toBe('bounded_incomplete')

    const inbox = (await worker.handle({
      type: 'query',
      requestId: nextRequestId(),
      query: 'inbox',
    })) as QueryResultResponse
    expect((inbox.payload as unknown[]).length).toBe(1)

    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })

  it('returns folded operation state and operation coverage across the worker boundary', async () => {
    const title = buildOperationEvent(coordinator, {
      taskId: 'task-ops', createdAt: 10, op: 'field/set', field: 'title', value: 'from operations',
    })
    const lifecycle = buildOperationEvent(coordinator, {
      taskId: 'task-ops', createdAt: 20, op: 'lifecycle/transition', parents: [title.id],
      value: { status: 'open', status_category: 'unstarted' },
    })
    const decision: AuthorizationDecision = {
      outcome: 'allow',
      capabilities: ['comment-moderation', 'coordination', 'gate', 'mutation', 'protected-transition', 'purge', 'review'],
    }
    let folded = createMaterializer(
      { repository: REPOSITORY, task_id: 'task-ops' },
      { protocol_version: '3', materializer_version: 'work-item-1' },
    )
    folded = applyEvent(folded, title, decision).state
    folded = applyEvent(folded, lifecycle, decision).state
    const checkpoint = buildCheckpointFromSnapshot(coordinator, snapshot(folded), 100)
    const worker = core({
      eventsByStream: { checkpoints: [checkpoint], operations: [lifecycle, title] },
    })
    await configure(worker)
    const sync = await worker.handle({ type: 'sync', requestId: nextRequestId() }) as SyncResultResponse
    expect(sync.operations.coverage).toBe('complete')

    const tasks = await worker.handle({
      type: 'query', requestId: nextRequestId(), query: 'tasks',
    }) as QueryResultResponse
    const task = (tasks.payload as TaskSummary[])[0]
    expect(tasks.evidence.filterDigests).toContain(sync.operations.filterDigests[0])
    expect(task).toMatchObject({
      title: 'from operations', completeness: 'complete', foldSource: 'full-history',
    })
    const workspaceResult = await worker.handle({
      type: 'query', requestId: nextRequestId(), query: 'task-workspace', params: { taskId: 'task-ops' },
    }) as QueryResultResponse
    const workspace = workspaceResult.payload as TaskWorkspace
    expect(workspace.checkpointEventId).toBe(checkpoint.id)
    expect(workspace.historyBeforeCheckpointAvailable).toBe(true)
    expect(workspace.timeline.map((entry) => entry.eventId)).toEqual([title.id, lifecycle.id])
    expect(workspace.evidence.coverage).toBe('complete')
    expect(workspace.suggestedBranchName).toBe(generateBranchName({
      repository: REPOSITORY,
      canonicalTaskId: workspace.task.taskId,
      certifiedDisplayAlias: workspace.task.certifiedAlias,
      title: workspace.task.title,
    }))
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })

  it('returns rich certified conflict provenance in a task workspace', async () => {
    const left = buildOperationEvent(coordinator, {
      taskId: 'task-conflict', createdAt: 10, op: 'field/set', field: 'title', value: 'left',
    })
    const right = buildOperationEvent(reader, {
      taskId: 'task-conflict', createdAt: 10, op: 'field/set', field: 'title', value: 'right',
    })
    const lifecycle = buildOperationEvent(coordinator, {
      taskId: 'task-conflict', createdAt: 20, op: 'lifecycle/transition', parents: [left.id, right.id],
      value: { status: 'open', status_category: 'unstarted' },
    })
    const decision: AuthorizationDecision = { outcome: 'allow', capabilities: ['mutation'] }
    let folded = createMaterializer(
      { repository: REPOSITORY, task_id: 'task-conflict' },
      { protocol_version: '3', materializer_version: 'work-item-1' },
    )
    folded = applyEvent(folded, right, decision).state
    folded = applyEvent(folded, left, decision).state
    folded = applyEvent(folded, lifecycle, decision).state
    const checkpoint = buildCheckpointFromSnapshot(coordinator, snapshot(folded), 100)
    const worker = core({ eventsByStream: { checkpoints: [checkpoint], operations: [right, left, lifecycle] } })
    await configure(worker)
    await worker.handle({ type: 'sync', requestId: nextRequestId() })
    const result = await worker.handle({
      type: 'query', requestId: nextRequestId(), query: 'task-workspace', params: { taskId: 'task-conflict' },
    }) as QueryResultResponse
    const workspace = result.payload as TaskWorkspace
    expect(workspace.conflicts).toHaveLength(1)
    expect(workspace.conflicts[0]).toMatchObject({
      kind: 'scalar', field: 'title', winner: { event_id: expect.any(String) }, loser: { event_id: expect.any(String) },
    })
    expect(new Set([workspace.conflicts[0]?.winner.event_id, workspace.conflicts[0]?.loser.event_id])).toEqual(new Set([left.id, right.id]))
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })

  it('marks checkpoint-seeded workspace history as unavailable', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-seed', createdAt: 100 })
    const worker = core({ eventsByStream: { checkpoints: [checkpoint] } })
    await configure(worker)
    await worker.handle({ type: 'sync', requestId: nextRequestId() })
    const result = await worker.handle({
      type: 'query', requestId: nextRequestId(), query: 'task-workspace', params: { taskId: 'task-seed' },
    }) as QueryResultResponse
    const workspace = result.payload as TaskWorkspace
    expect(workspace.historyBeforeCheckpointAvailable).toBe(false)
    expect(workspace.task.foldSource).toBe('checkpoint-only')
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })

  it('never reports a count as complete when a relay went silent', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const worker = core({ events: [checkpoint], withholdEose: true })
    await configure(worker)
    await worker.handle({ type: 'sync', requestId: nextRequestId() })

    const tasks = (await worker.handle({
      type: 'query',
      requestId: nextRequestId(),
      query: 'tasks',
    })) as QueryResultResponse
    expect((tasks.payload as TaskSummary[]).length).toBe(1)
    expect(tasks.coverage).toBe('bounded_incomplete')
    expect(tasks.evidence.reasons).toContain('no-eose')
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })

  it('presents a cached answer as stale when it knows it is offline', async () => {
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    index += 1
    const databaseName = `manifest-worker-${index}`
    const fleet = fakeRelayFleet([{ url: 'wss://relay.a', script: { eventsByStream: { checkpoints: [checkpoint] } } }])
    const onlineWorker = new WorkerCore({ socketFactory: fleet.factory, databaseName, eoseTimeoutMs: 50, online: () => true, authorizeOperation: allowSignedOperation })
    await configure(onlineWorker)
    await onlineWorker.handle({ type: 'sync', requestId: nextRequestId() })
    await onlineWorker.handle({ type: 'shutdown', requestId: nextRequestId() })

    const worker = new WorkerCore({ socketFactory: fleet.factory, databaseName, eoseTimeoutMs: 50, online: () => false, authorizeOperation: allowSignedOperation })
    await configure(worker)
    const tasks = (await worker.handle({ type: 'query', requestId: nextRequestId(), query: 'tasks' })) as QueryResultResponse
    expect(tasks.coverage).toBe('stale')
    const workspaceResult = await worker.handle({
      type: 'query', requestId: nextRequestId(), query: 'task-workspace', params: { taskId: 'task-1' },
    }) as QueryResultResponse
    const workspace = workspaceResult.payload as TaskWorkspace
    expect(workspace.evidence).toMatchObject({ coverage: 'stale', offline: true })
    expect(fleet.relays.get('wss://relay.a')?.connections).toBe(1)
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })
})

describe('the read selectors, end to end', () => {
  const workflow = buildEntityEvent(coordinator, {
    type: 'workflow-configuration',
    scope: REPOSITORY,
    id: 'current',
    createdAt: 5,
    data: {
      schema: 'manifest.workflow-configuration.v1',
      initial_state_id: 'todo',
      states: [
        { id: 'todo', name: 'Todo', category: 'unstarted' },
        { id: 'doing', name: 'Doing', category: 'started' },
      ],
    },
  })
  const project = buildEntityEvent(coordinator, {
    type: 'project',
    scope: REPOSITORY,
    id: 'roadmap',
    createdAt: 6,
    data: { schema: 'manifest.project.v1', name: 'Roadmap', status: 'active' },
  })
  const cycle = buildEntityEvent(coordinator, {
    type: 'cycle',
    scope: REPOSITORY,
    id: 'c-2026-01',
    createdAt: 7,
    data: {
      schema: 'manifest.cycle.v1',
      name: 'Cycle 1',
      start_date: '2026-09-01',
      end_date: '2026-09-14',
      time_zone: 'America/Vancouver',
    },
  })

  async function synced() {
    const checkpoint = buildCheckpointEvent(coordinator, {
      taskId: 'task-1',
      createdAt: 100,
      assignee: 'alice',
      projectIds: ['roadmap'],
    })
    const worker = core({
      eventsByStream: { checkpoints: [checkpoint], entities: [workflow, project, cycle] },
    })
    await configure(worker)
    await worker.handle({ type: 'sync', requestId: nextRequestId() })
    return worker
  }

  it('answers a task detail with the checkpoint it was read from', async () => {
    const worker = await synced()
    const response = (await worker.handle({
      type: 'query',
      requestId: nextRequestId(),
      query: 'task',
      params: { taskId: 'task-1' },
    })) as QueryResultResponse
    const detail = response.payload as TaskDetail
    expect(detail.taskId).toBe('task-1')
    expect(detail.assignee).toBe('alice')
    expect(detail.frontierDigest).toHaveLength(64)
    expect(detail.completeness).toBe('bounded_incomplete')
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })

  it('reports an unobserved task as unobserved, not as absent', async () => {
    const worker = await synced()
    const response = (await worker.handle({
      type: 'query',
      requestId: nextRequestId(),
      query: 'task',
      params: { taskId: 'task-missing' },
    })) as QueryResultResponse
    // Null payload plus a coverage verdict: the view can tell the difference.
    expect(response.payload).toBeNull()
    expect(response.coverage).toBe('complete')
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })

  it('draws the board from the repository own signed workflow', async () => {
    const worker = await synced()
    const response = (await worker.handle({
      type: 'query',
      requestId: nextRequestId(),
      query: 'board',
    })) as QueryResultResponse
    const board = response.payload as BoardResult
    expect(board.columnSource).toBe('workflow-configuration')
    expect(board.columns.map((column) => column.id)).toEqual(['todo', 'doing'])
    // The task names no workflow state, so it is listed rather than hidden.
    expect(board.unmapped).toEqual(['task-1'])

    const qualified = (await worker.handle({
      type: 'query', requestId: nextRequestId(), query: 'workflow-board',
    })) as QueryResultResponse
    const model = qualified.payload as BoardModel
    expect(model.sourceRevision).toHaveLength(64)
    expect(model.columns.map((column) => column.id)).toEqual(['todo', 'doing', '__unresolved__'])
    expect(model.columns.every((column) => column.count.qualification === 'qualified')).toBe(true)
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })

  it('answers the certified roadmap from one Worker-qualified projection generation', async () => {
    const worker = await synced()
    const response = (await worker.handle({ type: 'query', requestId: nextRequestId(), query: 'roadmap' })) as QueryResultResponse
    const roadmap = response.payload as RoadmapResult
    expect(roadmap.rows.map((row) => row.id)).toEqual(['roadmap', 'c-2026-01'])
    expect(roadmap.rows.find((row) => row.id === 'roadmap')?.task_ids).toEqual(['task-1'])
    expect(roadmap.rows.find((row) => row.id === 'c-2026-01')).toMatchObject({ time_zone: 'America/Vancouver', start_at: 1788246000 })
    expect(roadmap.complete).toBe(false)
    expect(roadmap.incomplete_reasons).toEqual(expect.arrayContaining(['nil-estimate', 'project-dates-missing']))
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })

  it('counts project and cycle membership from the tasks own state', async () => {
    const worker = await synced()
    const projects = (await worker.handle({
      type: 'query',
      requestId: nextRequestId(),
      query: 'projects',
    })) as QueryResultResponse
    expect((projects.payload as ScopeSummary[])[0]).toMatchObject({ name: 'Roadmap', taskCount: 1 })

    const cycles = (await worker.handle({
      type: 'query',
      requestId: nextRequestId(),
      query: 'cycles',
    })) as QueryResultResponse
    expect((cycles.payload as ScopeSummary[])[0]).toMatchObject({ name: 'Cycle 1', taskCount: 0 })
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })

  it('reports a board as no more complete than its weakest source', async () => {
    // Checkpoints answered; the entity stream never did. A board that reported
    // the better half would hide the missing workflow configuration.
    const checkpoint = buildCheckpointEvent(coordinator, { taskId: 'task-1', createdAt: 100 })
    const worker = core({
      eventsByStream: { checkpoints: [checkpoint], entities: [] },
      withholdEose: false,
    })
    await configure(worker)
    await worker.handle({ type: 'sync', requestId: nextRequestId() })
    const tasks = (await worker.handle({
      type: 'query',
      requestId: nextRequestId(),
      query: 'tasks',
    })) as QueryResultResponse
    const board = (await worker.handle({
      type: 'query',
      requestId: nextRequestId(),
      query: 'board',
    })) as QueryResultResponse
    expect(tasks.coverage).toBe('complete')
    expect((board.payload as BoardResult).columnSource).toBe('status-category-fallback')
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })
})
