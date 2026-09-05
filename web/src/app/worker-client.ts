import {
  isCurrentReply,
  nextRequestId,
  type RequestId,
  type WorkerMessage,
  type WorkerRequest,
  type WorkerResponse,
} from '../worker/messages'

export interface WorkerPort {
  postMessage(request: WorkerRequest): void
  addEventListener(type: 'message', handler: (event: MessageEvent<WorkerMessage>) => void): void
  terminate?(): void
}

interface PendingRequest {
  readonly resolve: (response: WorkerResponse) => void
  readonly reject: (error: Error) => void
  readonly signal?: AbortSignal
  readonly onAbort?: () => void
}

function abortError(): Error {
  return new DOMException('The operation was aborted', 'AbortError')
}

/** Request-id and cancellation discipline for the window/Worker boundary. */
export class SemanticCoreClient {
  private readonly port: WorkerPort
  private readonly pending = new Map<RequestId, PendingRequest>()
  private readonly observers = new Set<(message: WorkerMessage) => void>()

  constructor(port: WorkerPort) {
    this.port = port
    this.port.addEventListener('message', (event) => {
      const response = event.data
      for (const observer of this.observers) observer(response)
      for (const [requestId, pending] of this.pending) {
        if (!isCurrentReply(response, requestId)) continue
        this.pending.delete(requestId)
        if (pending.signal !== undefined && pending.onAbort !== undefined) {
          pending.signal.removeEventListener('abort', pending.onAbort)
        }
        pending.resolve(response)
        return
      }
    })
  }

  observe(observer: (message: WorkerMessage) => void): () => void {
    this.observers.add(observer)
    return () => this.observers.delete(observer)
  }

  request(
    build: (requestId: RequestId) => WorkerRequest,
    options: { readonly signal?: AbortSignal } = {},
  ): Promise<WorkerResponse> {
    const requestId = nextRequestId()
    if (options.signal?.aborted === true) return Promise.reject(abortError())
    return new Promise<WorkerResponse>((resolve, reject) => {
      const onAbort = () => {
        this.pending.delete(requestId)
        reject(abortError())
      }
      const pending: PendingRequest = {
        resolve,
        reject,
        ...(options.signal === undefined ? {} : { signal: options.signal, onAbort }),
      }
      this.pending.set(requestId, pending)
      options.signal?.addEventListener('abort', onAbort, { once: true })
      this.port.postMessage(build(requestId))
    })
  }

  close(): void {
    for (const pending of this.pending.values()) {
      if (pending.signal !== undefined && pending.onAbort !== undefined) {
        pending.signal.removeEventListener('abort', pending.onAbort)
      }
      pending.reject(abortError())
    }
    this.pending.clear()
    this.observers.clear()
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
