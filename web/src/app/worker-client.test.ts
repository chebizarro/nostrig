import { describe, expect, it } from 'vitest'
import { SemanticCoreClient, type WorkerPort } from './worker-client'
import type { WorkerRequest, WorkerResponse } from '../worker/messages'

function fakePort() {
  const handlers: ((event: MessageEvent<WorkerResponse>) => void)[] = []
  const sent: WorkerRequest[] = []
  const port: WorkerPort = {
    postMessage: (request) => sent.push(request),
    addEventListener: (_type, handler) => handlers.push(handler),
  }
  const deliver = (response: WorkerResponse) => {
    for (const handler of handlers) {
      handler({ data: response } as MessageEvent<WorkerResponse>)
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
