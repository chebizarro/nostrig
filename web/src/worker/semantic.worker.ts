/// <reference lib="webworker" />
import { WorkerCore } from './core'
import type { DomainErrorResponse, WorkerRequest } from './messages'

/**
 * The sole semantic-core entry point.
 *
 * Nothing here decides anything. It exists to keep semantics off the render
 * thread and to keep the signer out of the context that persists state.
 */
const scope = self as unknown as DedicatedWorkerGlobalScope
const core = new WorkerCore({
  online: () => scope.navigator.onLine,
  relayEnvironment: import.meta.env.PROD ? 'production' : 'development-test',
  onPush: (push) => scope.postMessage(push),
})

scope.addEventListener('message', (event: MessageEvent<WorkerRequest>) => {
  const request = event.data
  void core.handle(request).then((response) => {
    scope.postMessage(response)
    if (request.type === 'shutdown') {
      scope.close()
    }
  }).catch((error: unknown) => {
    // core.handle resolves every dispatch failure into a domain-error, so a
    // rejection here is a fault in the reply itself (a non-cloneable response,
    // or a non-Error thrown past handle's own catch). Post a typed error frame
    // rather than leaving it as an unhandled rejection: the caller resolves its
    // pending request on the echoed id instead of hanging on a promise that
    // never settles, the way a ~9s worker-boot hang once did (nostrig-0sls).
    const failure: DomainErrorResponse = {
      type: 'domain-error',
      requestId: request.requestId,
      code: 'worker-fault',
      message: error instanceof Error ? error.message : String(error),
    }
    scope.postMessage(failure)
  })
})
