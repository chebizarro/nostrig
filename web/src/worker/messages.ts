/**
 * The window/Worker protocol.
 *
 * The Worker owns every semantic decision: relay sessions, validation,
 * authorization resolution, persistence, folding, and selection. The window
 * owns Preact and the signer, because NIP-07 is a window API and a signer
 * secret must never cross into a context that persists anything.
 *
 * Every request carries a monotonically increasing id and every response echoes
 * it. A relay-backed UI reconfigures and re-queries constantly; without an
 * explicit request id a late reply to a superseded question would present stale
 * evidence as current, which is precisely the failure this app exists to avoid.
 */
export type RequestId = number & { readonly __requestId: unique symbol }

export interface ConfigureRequest {
  readonly type: 'configure'
  readonly requestId: RequestId
  readonly repository: string
  readonly relays: readonly string[]
  readonly coordinator?: string
}

export interface RebuildRequest {
  readonly type: 'rebuild'
  readonly requestId: RequestId
  /** Rebuild disposable projections from the cached raw events. */
  readonly reason: 'schema-version' | 'operator-request' | 'corruption'
}

export interface QueryRequest {
  readonly type: 'query'
  readonly requestId: RequestId
  readonly query: string
  readonly params?: Readonly<Record<string, string>>
}

export interface ShutdownRequest {
  readonly type: 'shutdown'
  readonly requestId: RequestId
}

export type WorkerRequest = ConfigureRequest | RebuildRequest | QueryRequest | ShutdownRequest

export interface ReadyResponse {
  readonly type: 'ready'
  readonly requestId: RequestId
  readonly semanticVersion: string
}

export interface QueryResultResponse {
  readonly type: 'query-result'
  readonly requestId: RequestId
  readonly query: string
  readonly payload: unknown
}

/**
 * A refusal, not an exception. The Worker never throws across the boundary: a
 * relay-sourced failure is a fact the UI has to be able to present, and a
 * stack trace is not one.
 */
export interface DomainErrorResponse {
  readonly type: 'domain-error'
  readonly requestId: RequestId
  readonly code: string
  readonly message: string
}

export type WorkerResponse = ReadyResponse | QueryResultResponse | DomainErrorResponse

let counter = 0

export function nextRequestId(): RequestId {
  counter += 1
  return counter as RequestId
}

/** True when a reply answers the request the caller is still waiting on. */
export function isCurrentReply(response: WorkerResponse, awaiting: RequestId): boolean {
  return response.requestId === awaiting
}
