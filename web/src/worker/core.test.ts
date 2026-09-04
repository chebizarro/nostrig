import 'fake-indexeddb/auto'
import { describe, expect, it } from 'vitest'
import { WorkerCore } from './core'
import { nextRequestId, type QueryResultResponse, type SyncResultResponse, type TaskSummary } from './messages'
import {
  REPOSITORY,
  TestSigner,
  buildCheckpointEvent,
  buildEntityEvent,
  buildGiftWrapEvent,
  fakeRelayFleet,
} from '../test/relay-fixtures'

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
    const worker = core({ events: [checkpoint, organization, wrap] })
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
    const worker = core({ events: [checkpoint] }, false)
    await configure(worker)
    await worker.handle({ type: 'sync', requestId: nextRequestId() })

    const tasks = (await worker.handle({
      type: 'query',
      requestId: nextRequestId(),
      query: 'tasks',
    })) as QueryResultResponse
    expect(tasks.coverage).toBe('stale')
    await worker.handle({ type: 'shutdown', requestId: nextRequestId() })
  })
})
