import { describe, expect, it } from 'vitest'
import {
  EMPTY_SETTINGS, LEGACY_SETTINGS_STORAGE_KEY, SETTINGS_STORAGE_KEY, loadSettings,
  parseSettings, saveSettings, settingsToDraft, validateClientSettings, type SettingsDraft, type SettingsStorage,
} from './settings'
import { CANONICAL_FLEET_RELAYS } from '../relay/relays'
import { WireError } from '../wire/types'

const REPOSITORY = `30617:${'a'.repeat(64)}:manifest/repo`
const draft = (overrides: Partial<SettingsDraft> = {}): SettingsDraft => ({
  repository: REPOSITORY, relays: '', coordinator: '', signerMode: 'read-only',
  staleAfterSeconds: '300', theme: 'system', reducedMotion: false, nip46BunkerUrl: '', ...overrides,
})
function memoryStorage(): SettingsStorage & { map: Map<string, string> } {
  const map = new Map<string, string>()
  return { map, getItem: (key) => map.get(key) ?? null, setItem: (key, value) => void map.set(key, value), removeItem: (key) => void map.delete(key) }
}

describe('local client configuration', () => {
  it('has no default repository and retains ordered fleet relay defaults', () => {
    expect(EMPTY_SETTINGS.repository).toBe('')
    expect(() => parseSettings(draft({ repository: '  ' }))).toThrow(/repository coordinate is required/)
    expect(parseSettings(draft()).relays).toEqual([...CANONICAL_FLEET_RELAYS])
  })
  it('deduplicates normalized relays without reordering', () => {
    expect(parseSettings(draft({ relays: 'wss://b.example\nwss://a.example, wss://b.example/' })).relays)
      .toEqual(['wss://b.example', 'wss://a.example'])
  })
  it('refuses invalid repository, coordinator, enums, and stale thresholds', () => {
    expect(() => parseSettings(draft({ repository: 'nope' }))).toThrow(WireError)
    expect(() => parseSettings(draft({ coordinator: 'not-a-key' }))).toThrow(/lowercase public key/)
    expect(() => validateClientSettings(draft({ staleAfterSeconds: '29' }))).toThrow(/30/)
    expect(() => validateClientSettings(draft({ staleAfterSeconds: '1.5' }))).toThrow(/integer/)
    expect(() => validateClientSettings(draft({ signerMode: 'bad' as never }))).toThrow(/signer mode/)
  })
  it('allows plaintext only on loopback in test/dev and never in production', () => {
    expect(() => parseSettings(draft({ relays: 'ws://localhost:7777' }))).toThrow(/must use wss/)
    expect(parseSettings(draft({ relays: 'ws://127.0.0.2:7777' }), 'development-test').relays).toEqual(['ws://127.0.0.2:7777'])
    expect(() => parseSettings(draft({ relays: 'ws://dev.example' }), 'development-test')).toThrow(/loopback/)
  })
  it('round-trips a whitelisted v2 value', () => {
    const storage = memoryStorage()
    const settings = parseSettings(draft({ relays: 'wss://a.example', coordinator: 'b'.repeat(64), signerMode: 'nip07', theme: 'dark', reducedMotion: true }))
    saveSettings(storage, { ...settings, privateKey: 'forbidden' } as never)
    expect(loadSettings(storage)).toEqual(settings)
    expect(storage.getItem(SETTINGS_STORAGE_KEY)).not.toContain('privateKey')
    expect(settingsToDraft(settings).relays).toBe('wss://a.example')
  })
  it('migrates legacy settings without carrying the insecure preference', () => {
    const storage = memoryStorage()
    storage.setItem(LEGACY_SETTINGS_STORAGE_KEY, JSON.stringify({ repository: REPOSITORY, relays: ['wss://a.example'], coordinator: null, allowInsecureRelays: true }))
    expect(loadSettings(storage)?.signerMode).toBe('read-only')
    expect(storage.getItem(LEGACY_SETTINGS_STORAGE_KEY)).toBeNull()
    expect(storage.getItem(SETTINGS_STORAGE_KEY)).not.toContain('allowInsecure')
  })
  it('never persists a NIP-46 connect secret', () => {
    const storage = memoryStorage()
    const settings = parseSettings(draft({ signerMode: 'nip46', nip46BunkerUrl: `bunker://${'c'.repeat(64)}?relay=wss%3A%2F%2Fa.example&secret=sentinel` }))
    expect(settings.nip46BunkerUrl).toBeNull()
    saveSettings(storage, settings)
    expect(storage.getItem(SETTINGS_STORAGE_KEY)).not.toContain('sentinel')
  })
  it('discards invalid stored settings and starts empty', () => {
    const storage = memoryStorage()
    storage.setItem(SETTINGS_STORAGE_KEY, JSON.stringify({ repository: 'nope', relays: [] }))
    expect(loadSettings(storage)).toBeNull()
    expect(storage.getItem(SETTINGS_STORAGE_KEY)).toBeNull()
    expect(loadSettings(memoryStorage())).toBeNull()
  })
})
