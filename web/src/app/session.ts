import type { SemanticCoreClient } from './worker-client'
import {
  saveSettings,
  validateClientSettings,
  type LocalClientSettings,
  type LocalClientSettingsDraft,
  type SettingsStorage,
} from '../domain/config/settings'
import type { RelayEnvironment } from '../domain/relay/relays'
import type { FreshnessEvidence } from '../domain/store/evidence'
import type { QueryName, QueryResultResponse, SyncResultResponse } from '../worker/messages'

export const UNPROVEN: FreshnessEvidence = {
  coverage: 'bounded_incomplete', reasons: ['never-observed'], relays: [], relaysAnswering: [],
  filterDigests: [], lastSuccessAt: null, highWaterCreatedAt: null,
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
  signal?: AbortSignal,
): Promise<QueryOutcome<T>> {
  const response = await client.request((requestId) => ({
    type: 'query', requestId, query, ...(params === undefined ? {} : { params }),
  }), { signal })
  if (response.type === 'query-result') {
    const result = response as QueryResultResponse
    return { payload: result.payload as T, evidence: result.evidence, error: null }
  }
  if (response.type === 'domain-error') return { payload: null, evidence: UNPROVEN, error: response.message }
  return { payload: null, evidence: UNPROVEN, error: 'the semantic core answered a different question' }
}

export async function configureCore(
  client: SemanticCoreClient,
  settings: LocalClientSettings,
  recipient: string | null,
  signal?: AbortSignal,
  socketOwner = true,
): Promise<string | null> {
  const response = await client.request((requestId) => ({
    type: 'configure', requestId, repository: settings.repository, relays: settings.relays, recipient, socketOwner,
    stalenessHorizonMs: settings.staleAfterSeconds * 1000,
  }), { signal })
  return response.type === 'domain-error' ? response.message : null
}

/** Validate and activate before persistence. Aborted/invalid attempts have no durable side effects. */
export async function reconfigureSession(options: {
  readonly client: SemanticCoreClient
  readonly draft: LocalClientSettingsDraft
  readonly storage: SettingsStorage
  readonly recipient: string | null
  readonly signal?: AbortSignal
  readonly environment?: RelayEnvironment
  readonly socketOwner?: boolean
}): Promise<LocalClientSettings> {
  const settings = validateClientSettings(options.draft, options.environment)
  const failure = await configureCore(options.client, settings, options.recipient, options.signal, options.socketOwner ?? true)
  if (failure !== null) throw new Error(failure)
  options.signal?.throwIfAborted()
  saveSettings(options.storage, settings)
  return settings
}

export interface SyncOutcome {
  readonly result: SyncResultResponse | null
  readonly error: string | null
}

export async function syncCore(client: SemanticCoreClient): Promise<SyncOutcome> {
  const response = await client.request((requestId) => ({ type: 'sync', requestId }))
  if (response.type === 'sync-result') return { result: response, error: null }
  return { result: null, error: response.type === 'domain-error' ? response.message : 'unexpected reply' }
}
