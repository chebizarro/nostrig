import { describe, expect, it } from 'vitest'
import {
  EMPTY_SETTINGS,
  SETTINGS_STORAGE_KEY,
  loadSettings,
  parseSettings,
  saveSettings,
  settingsToDraft,
  type SettingsStorage,
} from './settings'
import { CANONICAL_FLEET_RELAYS } from '../relay/relays'
import { WireError } from '../wire/types'

const REPOSITORY = `30617:${'a'.repeat(64)}:manifest/repo`

function memoryStorage(): SettingsStorage & { map: Map<string, string> } {
  const map = new Map<string, string>()
  return {
    map,
    getItem: (key) => map.get(key) ?? null,
    setItem: (key, value) => void map.set(key, value),
    removeItem: (key) => void map.delete(key),
  }
}

describe('configuration', () => {
  it('has no default repository', () => {
    // Guessing one would mean reading somebody's project unasked.
    expect(EMPTY_SETTINGS.repository).toBe('')
    expect(() =>
      parseSettings({ repository: '  ', relays: '', coordinator: '', allowInsecureRelays: false }),
    ).toThrow(/repository coordinate is required/)
  })

  it('defaults the relay set to the fleet', () => {
    const settings = parseSettings({
      repository: REPOSITORY,
      relays: '',
      coordinator: '',
      allowInsecureRelays: false,
    })
    expect(settings.relays).toEqual([...CANONICAL_FLEET_RELAYS])
  })

  it('accepts an operator relay list and deduplicates it', () => {
    const settings = parseSettings({
      repository: REPOSITORY,
      relays: 'wss://a.example\nwss://a.example/, wss://b.example',
      coordinator: '',
      allowInsecureRelays: false,
    })
    expect(settings.relays).toEqual(['wss://a.example', 'wss://b.example'])
  })

  it('refuses a repository coordinate that is not one', () => {
    expect(() =>
      parseSettings({ repository: 'nope', relays: '', coordinator: '', allowInsecureRelays: false }),
    ).toThrow(WireError)
  })

  it('refuses a coordinator that is not a public key', () => {
    expect(() =>
      parseSettings({
        repository: REPOSITORY,
        relays: '',
        coordinator: 'not-a-key',
        allowInsecureRelays: false,
      }),
    ).toThrow(/lowercase public key/)
  })

  it('only allows a plaintext relay when the operator asked for one', () => {
    const draft = {
      repository: REPOSITORY,
      relays: 'ws://dev.example',
      coordinator: '',
      allowInsecureRelays: false,
    }
    expect(() => parseSettings(draft)).toThrow(/must use wss/)
    expect(parseSettings({ ...draft, allowInsecureRelays: true }).relays).toEqual(['ws://dev.example'])
  })

  it('round-trips through storage', () => {
    const storage = memoryStorage()
    const settings = parseSettings({
      repository: REPOSITORY,
      relays: 'wss://a.example',
      coordinator: 'b'.repeat(64),
      allowInsecureRelays: false,
    })
    saveSettings(storage, settings)
    expect(loadSettings(storage)).toEqual(settings)
    expect(settingsToDraft(settings).relays).toBe('wss://a.example')
  })

  it('discards stored settings that no longer validate', () => {
    // A half-understood configuration would point this client somewhere
    // nobody chose.
    const storage = memoryStorage()
    storage.setItem(SETTINGS_STORAGE_KEY, JSON.stringify({ repository: 'nope', relays: [] }))
    expect(loadSettings(storage)).toBeNull()
    expect(storage.getItem(SETTINGS_STORAGE_KEY)).toBeNull()
  })

  it('has nothing stored on a fresh browser', () => {
    expect(loadSettings(memoryStorage())).toBeNull()
  })
})
