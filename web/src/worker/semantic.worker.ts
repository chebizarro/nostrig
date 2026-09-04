/// <reference lib="webworker" />
import { SEMANTIC_CORE_VERSION } from '../domain/version'
import type { WorkerRequest, WorkerResponse } from './messages'

/**
 * The single semantic-core entry point.
 *
 * Work item 1 establishes the boundary and the certified core behind it.
 * Relay sessions, IndexedDB, and selectors arrive with the ingestion work; what
 * matters now is that there is exactly one place semantics run, and it is not
 * the render thread.
 */
const scope = self as unknown as DedicatedWorkerGlobalScope

function reply(response: WorkerResponse): void {
  scope.postMessage(response)
}

scope.addEventListener('message', (event: MessageEvent<WorkerRequest>) => {
  const request = event.data
  switch (request.type) {
    case 'configure':
      reply({ type: 'ready', requestId: request.requestId, semanticVersion: SEMANTIC_CORE_VERSION })
      return
    case 'rebuild':
    case 'query':
      reply({
        type: 'domain-error',
        requestId: request.requestId,
        code: 'not_observed',
        message: 'no relay observation has been recorded yet',
      })
      return
    case 'shutdown':
      scope.close()
      return
  }
})
