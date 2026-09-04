import type { SemanticCoreClient } from './worker-client'
import type { Settings } from '../domain/config/settings'
import type { FreshnessEvidence } from '../domain/store/evidence'
import type { QueryName, QueryResultResponse, SyncResultResponse } from '../worker/messages'

/**
 * The window's view of the semantic core.
 *
 * Every answer arrives with its evidence, so this layer never has to invent one.
 * When a query fails the failure is returned as data with an explicitly
 * unproven verdict, rather than thrown: a view that cannot render an error state
 * will render a confident empty list instead, which is the worst possible
 * outcome for an app whose whole point is not overclaiming.
 */

export const UNPROVEN: FreshnessEvidence = {
  coverage: 'bounded_incomplete',
  reasons: ['never-observed'],
  relays: [],
  relaysAnswering: [],
  filterDigests: [],
  lastSuccessAt: null,
  highWaterCreatedAt: null,
}

export interface QueryOutcome<T> {
  readonly payload: T | null
  readonly evidence: FreshnessEvidence
  readonly error: string | null
}

export async function runQuery<T>(
  client: SemanticCoreClient,
  query: QueryName,
  params?: Readonly<Record<string, string>>,
): Promise<QueryOutcome<T>> {
  const response = await client.request((requestId) => ({
    type: 'query',
    requestId,
    query,
    ...(params === undefined ? {} : { params }),
  }))
  if (response.type === 'query-result') {
    const result = response as QueryResultResponse
    return { payload: result.payload as T, evidence: result.evidence, error: null }
  }
  if (response.type === 'domain-error') {
    return { payload: null, evidence: UNPROVEN, error: response.message }
  }
  return { payload: null, evidence: UNPROVEN, error: 'the semantic core answered a different question' }
}

export async function configureCore(
  client: SemanticCoreClient,
  settings: Settings,
  recipient: string | null,
): Promise<string | null> {
  const response = await client.request((requestId) => ({
    type: 'configure',
    requestId,
    repository: settings.repository,
    relays: settings.relays,
    recipient,
    allowInsecureRelays: settings.allowInsecureRelays,
  }))
  return response.type === 'domain-error' ? response.message : null
}

export interface SyncOutcome {
  readonly result: SyncResultResponse | null
  readonly error: string | null
}

export async function syncCore(client: SemanticCoreClient): Promise<SyncOutcome> {
  const response = await client.request((requestId) => ({ type: 'sync', requestId }))
  if (response.type === 'sync-result') {
    return { result: response, error: null }
  }
  return { result: null, error: response.type === 'domain-error' ? response.message : 'unexpected reply' }
}
