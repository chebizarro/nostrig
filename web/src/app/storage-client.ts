import type { SemanticCoreClient } from './worker-client'
import type { LocalClientSettings } from './settings-client'
import type { StorageDiagnostics, StorageResetMode, StorageResponse } from '../worker/messages'

async function storageRequest(
  client: SemanticCoreClient,
  action: 'diagnostics' | 'export' | 'reset',
  resetMode?: StorageResetMode,
): Promise<StorageResponse> {
  const response = await client.request((requestId) => ({
    type: 'storage', requestId, action, ...(resetMode === undefined ? {} : { resetMode }),
  }))
  if (response.type !== 'storage-result') {
    throw new Error(response.type === 'domain-error' ? response.message : 'unexpected storage reply')
  }
  return response
}

export async function getStorageDiagnostics(client: SemanticCoreClient): Promise<StorageDiagnostics> {
  return (await storageRequest(client, 'diagnostics')).diagnostics
}

export async function resetLocalStorageData(client: SemanticCoreClient, mode: StorageResetMode): Promise<StorageDiagnostics> {
  return (await storageRequest(client, 'reset', mode)).diagnostics
}

export async function exportLocalDiagnostics(client: SemanticCoreClient, settings: LocalClientSettings): Promise<void> {
  const result = await storageRequest(client, 'export')
  const safeSettings = {
    repository: settings.repository, coordinator: settings.coordinator, relays: settings.relays,
    signerMode: settings.signerMode, staleAfterSeconds: settings.staleAfterSeconds,
    theme: settings.theme, reducedMotion: settings.reducedMotion,
    nip46BunkerUrl: settings.nip46BunkerUrl,
  }
  const blob = new Blob([JSON.stringify({ localSettings: safeSettings, storage: result.exported }, null, 2)], { type: 'application/json' })
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = 'manifest-local-diagnostics.json'
  link.click()
  URL.revokeObjectURL(url)
}

export type { StorageDiagnostics, StorageResetMode } from '../worker/messages'
