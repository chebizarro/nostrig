import {
  isCurrentReply,
  nextRequestId,
  type RequestId,
  type WorkerRequest,
  type WorkerResponse,
} from '../worker/messages'

/**
 * The window side of the Worker boundary.
 *
 * Its one real job is request-id discipline. A relay-backed UI reconfigures and
 * re-queries constantly, and replies arrive out of order; without matching each
 * reply to the request still outstanding, a slow answer to a superseded
 * question would be rendered as current evidence. That failure is invisible in
 * a demo and permanent in production, so it is handled at the seam rather than
 * in each view.
 */
export interface WorkerPort {
  postMessage(request: WorkerRequest): void
  addEventListener(type: 'message', handler: (event: MessageEvent<WorkerResponse>) => void): void
  terminate?(): void
}

export class SemanticCoreClient {
  private readonly port: WorkerPort
  private readonly pending = new Map<RequestId, (response: WorkerResponse) => void>()

  constructor(port: WorkerPort) {
    this.port = port
    this.port.addEventListener('message', (event) => {
      const response = event.data
      for (const [requestId, resolve] of this.pending) {
        if (isCurrentReply(response, requestId)) {
          this.pending.delete(requestId)
          resolve(response)
          return
        }
      }
      // A reply nobody is waiting for answers a question already superseded.
      // Dropping it is the point: rendering it would present stale evidence.
    })
  }

  request(build: (requestId: RequestId) => WorkerRequest): Promise<WorkerResponse> {
    const requestId = nextRequestId()
    return new Promise<WorkerResponse>((resolve) => {
      this.pending.set(requestId, resolve)
      this.port.postMessage(build(requestId))
    })
  }

  close(): void {
    this.pending.clear()
    this.port.terminate?.()
  }
}

export function createSemanticCoreWorker(): SemanticCoreClient {
  const worker = new Worker(new URL('../worker/semantic.worker.ts', import.meta.url), {
    type: 'module',
    name: 'manifest-semantic-core',
  })
  return new SemanticCoreClient(worker)
}
