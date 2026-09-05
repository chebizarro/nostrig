import { describe, expect, it } from 'vitest'
import { SemanticCoreClient, type WorkerPort } from './worker-client'
import type { WorkerMessage, WorkerRequest } from '../worker/messages'

function fakePort() {
  const handlers: ((event: MessageEvent<WorkerMessage>) => void)[] = []
  const sent: WorkerRequest[] = []
  const port: WorkerPort = {
    postMessage: (request) => sent.push(request),
    addEventListener: (_type, handler) => handlers.push(handler),
  }
  const deliver = (response: WorkerMessage) => {
    for (const handler of handlers) {
      handler({ data: response } as MessageEvent<WorkerMessage>)
    }
  }
  return { port, sent, deliver }
}

describe('the window side of the worker boundary', () => {
  it('resolves a request with its own reply', async () => {
    const { port, sent, deliver } = fakePort()
    const client = new SemanticCoreClient(port)
    const pending = client.request((requestId) => ({ type: 'sync', requestId }))
    const requestId = sent[0]?.requestId as never
    deliver({ type: 'domain-error', requestId, code: 'refused', message: 'not configured' })
    await expect(pending).resolves.toMatchObject({ code: 'refused' })
  })

  it('delivers relay-health pushes without resolving an unrelated request', async () => {
    const { port, sent, deliver } = fakePort()
    const client = new SemanticCoreClient(port)
    const observed: WorkerMessage[] = []
    client.observe((message) => observed.push(message))
    const pending = client.request((requestId) => ({ type: 'sync', requestId }))
    deliver({ type: 'relay-health', health: [] })
    expect(observed).toEqual([{ type: 'relay-health', health: [] }])
    const requestId = sent[0]?.requestId as never
    deliver({ type: 'domain-error', requestId, code: 'current', message: 'current' })
    await expect(pending).resolves.toMatchObject({ code: 'current' })
  })

  it('drops a reply to a question nobody is waiting on', async () => {
    const { port, sent, deliver } = fakePort()
    const client = new SemanticCoreClient(port)
    const pending = client.request((requestId) => ({ type: 'sync', requestId }))
    // A superseded question's late answer must not be mistaken for the current
    // one; the current request is still outstanding afterwards.
    deliver({ type: 'domain-error', requestId: 9999 as never, code: 'x', message: 'stale' })
    const requestId = sent[0]?.requestId as never
    deliver({ type: 'domain-error', requestId, code: 'current', message: 'current' })
    await expect(pending).resolves.toMatchObject({ code: 'current' })
  })
})
