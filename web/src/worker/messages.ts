import type { Coverage, FreshnessEvidence, TaskCompleteness } from '../domain/store/evidence'

/**
 * The window/Worker protocol.
 *
 * The Worker owns every semantic decision: relay sessions, signature
 * verification, structural validation, persistence, projection, and selection.
 * The window owns Preact and the signer, because NIP-07 is a window API and a
 * signer secret must never cross into a context that persists anything.
 *
 * Every request carries a monotonically increasing id and every response echoes
 * it. A relay-backed UI reconfigures and re-queries constantly; without an
 * explicit request id a late reply to a superseded question would present stale
 * evidence as current, which is precisely the failure this app exists to avoid.
 *
 * Every reply that carries data also carries the evidence for it. There is no
 * response shape in this protocol that lets the window render a list without
 * being told how complete that list is.
 */
export type RequestId = number & { readonly __requestId: unique symbol }

export interface ConfigureRequest {
  readonly type: 'configure'
  readonly requestId: RequestId
  readonly repository: string
  readonly relays: readonly string[]
  /** The caller's own public key, when a signer has been connected. */
  readonly recipient: string | null
  readonly allowInsecureRelays?: boolean
}

export interface SyncRequest {
  readonly type: 'sync'
  readonly requestId: RequestId
}

export interface RebuildRequest {
  readonly type: 'rebuild'
  readonly requestId: RequestId
  readonly reason: 'schema-version' | 'operator-request' | 'corruption'
}

export type QueryName = 'tasks' | 'entities' | 'inbox' | 'freshness'

export interface QueryRequest {
  readonly type: 'query'
  readonly requestId: RequestId
  readonly query: QueryName
  readonly params?: Readonly<Record<string, string>>
}

export interface ShutdownRequest {
  readonly type: 'shutdown'
  readonly requestId: RequestId
}

export type WorkerRequest =
  | ConfigureRequest
  | SyncRequest
  | RebuildRequest
  | QueryRequest
  | ShutdownRequest

export interface ReadyResponse {
  readonly type: 'ready'
  readonly requestId: RequestId
  readonly semanticVersion: string
  readonly repository: string
  readonly relays: readonly string[]
  readonly rebuilt: boolean
}

export interface TaskSummary {
  readonly taskId: string
  readonly title: string
  readonly status: string
  readonly statusCategory: string
  readonly assignee: string | null
  readonly completeness: TaskCompleteness
  readonly completenessReason: string
}

/**
 * A result is never a bare list. `evidence` says which relays answered which
 * questions and what is still open, and `coverage` is the one-word verdict a
 * view is required to present alongside any count it renders.
 */
export interface QueryResultResponse {
  readonly type: 'query-result'
  readonly requestId: RequestId
  readonly query: QueryName
  readonly payload: unknown
  readonly coverage: Coverage
  readonly evidence: FreshnessEvidence
}

export interface SyncResultResponse {
  readonly type: 'sync-result'
  readonly requestId: RequestId
  readonly checkpoints: FreshnessEvidence
  readonly entities: FreshnessEvidence
  readonly privateNotifications: FreshnessEvidence | null
  readonly organizations: readonly string[]
  readonly teams: readonly string[]
  readonly boundedByRoundLimit: boolean
}

/**
 * A refusal, not an exception. The Worker never throws across the boundary: a
 * relay-sourced failure is a fact the UI has to be able to present, and a stack
 * trace is not one.
 */
export interface DomainErrorResponse {
  readonly type: 'domain-error'
  readonly requestId: RequestId
  readonly code: string
  readonly message: string
}

export type WorkerResponse =
  | ReadyResponse
  | QueryResultResponse
  | SyncResultResponse
  | DomainErrorResponse

let counter = 0

export function nextRequestId(): RequestId {
  counter += 1
  return counter as RequestId
}

/** True when a reply answers the request the caller is still waiting on. */
export function isCurrentReply(response: WorkerResponse, awaiting: RequestId): boolean {
  return response.requestId === awaiting
}
