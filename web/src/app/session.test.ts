import { describe, expect, it } from 'vitest'
import { SemanticCoreClient, type WorkerPort } from './worker-client'
import { reconfigureSession } from './session'
import type { SettingsDraft, SettingsStorage } from './settings-client'
import type { WorkerRequest, WorkerResponse } from '../worker/messages'

const repository = `30617:${'a'.repeat(64)}:repo`
const valid: SettingsDraft = { repository, coordinator: '', relays: '', signerMode: 'read-only', staleAfterSeconds: '300', theme: 'system', reducedMotion: false, nip46BunkerUrl: '' }
function harness() {
  let handler: ((event: MessageEvent<WorkerResponse>) => void) | null = null
  const posted: WorkerRequest[] = []
  const port: WorkerPort = { postMessage(request) { posted.push(request) }, addEventListener(_type, next) { handler = next } }
  return { client: new SemanticCoreClient(port), posted, reply(response: WorkerResponse) { handler?.({ data: response } as MessageEvent<WorkerResponse>) } }
}
function storage(): SettingsStorage & { writes: string[] } {
  const map = new Map<string, string>(); const writes: string[] = []
  return { writes, getItem: (key) => map.get(key) ?? null, setItem: (key, value) => { writes.push(value); map.set(key, value) }, removeItem: (key) => void map.delete(key) }
}

describe('abortable session reconfiguration', () => {
  it('refuses invalid settings before Worker or persistence side effects', async () => {
    const h = harness(); const saved = storage()
    await expect(reconfigureSession({ client: h.client, draft: { ...valid, repository: 'bad' }, storage: saved, recipient: null })).rejects.toThrow()
    expect(h.posted).toEqual([]); expect(saved.writes).toEqual([])
  })
  it('persists only after the matching ready response and threads staleness', async () => {
    const h = harness(); const saved = storage()
    const pending = reconfigureSession({ client: h.client, draft: valid, storage: saved, recipient: null })
    expect(saved.writes).toEqual([])
    const request = h.posted[0]!
    expect(request).toMatchObject({ type: 'configure', stalenessHorizonMs: 300_000 })
    h.reply({ type: 'ready', requestId: request.requestId, semanticVersion: 'test', repository, relays: ['wss://relay.sharegap.net'], rebuilt: false })
    await expect(pending).resolves.toMatchObject({ repository })
    expect(saved.writes).toHaveLength(1)
  })
  it('aborts a superseded configuration and drops its late reply', async () => {
    const h = harness(); const saved = storage(); const controller = new AbortController()
    const pending = reconfigureSession({ client: h.client, draft: valid, storage: saved, recipient: null, signal: controller.signal })
    const request = h.posted[0]!; controller.abort()
    await expect(pending).rejects.toMatchObject({ name: 'AbortError' })
    h.reply({ type: 'ready', requestId: request.requestId, semanticVersion: 'test', repository, relays: [], rebuilt: false })
    expect(saved.writes).toEqual([])
  })
})
