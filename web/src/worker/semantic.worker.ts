/// <reference lib="webworker" />
import { WorkerCore } from './core'
import type { WorkerRequest } from './messages'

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
  void core.handle(event.data).then((response) => {
    scope.postMessage(response)
    if (event.data.type === 'shutdown') {
      scope.close()
    }
  })
})
