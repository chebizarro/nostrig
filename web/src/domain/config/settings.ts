import { assertRepositoryCoordinate, isLowerHex } from '../protocol/coordinates'
import {
  CANONICAL_FLEET_RELAYS,
  resolveRelaySet,
  type RelayEnvironment,
} from '../relay/relays'
import { WireError } from '../wire/types'

export const SETTINGS_STORAGE_KEY = 'manifest.web.settings.v2'
export const LEGACY_SETTINGS_STORAGE_KEY = 'manifest.web.settings.v1'
export const DEFAULT_STALE_AFTER_SECONDS = 300
export const MIN_STALE_AFTER_SECONDS = 30
export const MAX_STALE_AFTER_SECONDS = 86_400

export type SignerMode = 'read-only' | 'nip07' | 'nip46'
export type ClientTheme = 'system' | 'light' | 'dark'

/** Local preferences only. None of these fields grants repository authority. */
export interface LocalClientSettings {
  readonly repository: string
  readonly coordinator: string | null
  readonly relays: readonly string[]
  readonly signerMode: SignerMode
  readonly staleAfterSeconds: number
  readonly theme: ClientTheme
  readonly reducedMotion: boolean
  /** Persisted only when the URI carries no NIP-46 connect secret. */
  readonly nip46BunkerUrl: string | null
}

export const EMPTY_SETTINGS: LocalClientSettings = {
  repository: '',
  coordinator: null,
  relays: [...CANONICAL_FLEET_RELAYS],
  signerMode: 'read-only',
  staleAfterSeconds: DEFAULT_STALE_AFTER_SECONDS,
  theme: 'system',
  reducedMotion: false,
  nip46BunkerUrl: null,
}

export interface LocalClientSettingsDraft {
  readonly repository: string
  readonly coordinator: string
  readonly relays: string
  readonly signerMode: SignerMode
  readonly staleAfterSeconds: string
  readonly theme: ClientTheme
  readonly reducedMotion: boolean
  readonly nip46BunkerUrl: string
}

export type Settings = LocalClientSettings
export type SettingsDraft = LocalClientSettingsDraft

export function settingsToDraft(settings: LocalClientSettings): LocalClientSettingsDraft {
  return {
    repository: settings.repository,
    coordinator: settings.coordinator ?? '',
    relays: settings.relays.join('\n'),
    signerMode: settings.signerMode,
    staleAfterSeconds: String(settings.staleAfterSeconds),
    theme: settings.theme,
    reducedMotion: settings.reducedMotion,
    nip46BunkerUrl: settings.nip46BunkerUrl ?? '',
  }
}

function safeBunkerUrl(input: string): string | null {
  const trimmed = input.trim()
  if (trimmed === '') return null
  let url: URL
  try { url = new URL(trimmed) } catch { throw new WireError('nip46BunkerUrl', 'the bunker URL is invalid') }
  if (url.protocol !== 'bunker:') throw new WireError('nip46BunkerUrl', 'the bunker URL must use bunker://')
  if (url.searchParams.has('secret')) return null
  return url.toString()
}

export function validateClientSettings(
  draft: LocalClientSettingsDraft,
  environment: RelayEnvironment = 'production',
): LocalClientSettings {
  const repository = draft.repository.trim()
  if (repository.length === 0) throw new WireError('repository', 'a repository coordinate is required')
  assertRepositoryCoordinate(repository)
  const coordinator = draft.coordinator.trim()
  if (coordinator !== '' && !isLowerHex(coordinator, 32)) {
    throw new WireError('coordinator', 'the coordinator must be a lowercase public key')
  }
  const candidates = draft.relays.split(/[\n,]/).map((value) => value.trim()).filter(Boolean)
  const relays = resolveRelaySet(candidates, { environment })
  if (!['read-only', 'nip07', 'nip46'].includes(draft.signerMode)) {
    throw new WireError('signerMode', 'the signer mode is invalid')
  }
  if (!['system', 'light', 'dark'].includes(draft.theme)) {
    throw new WireError('theme', 'the theme is invalid')
  }
  if (!/^\d+$/.test(draft.staleAfterSeconds)) {
    throw new WireError('staleAfterSeconds', 'stale-after seconds must be an integer')
  }
  const staleAfterSeconds = Number(draft.staleAfterSeconds)
  if (staleAfterSeconds < MIN_STALE_AFTER_SECONDS || staleAfterSeconds > MAX_STALE_AFTER_SECONDS) {
    throw new WireError('staleAfterSeconds', `stale-after seconds must be ${MIN_STALE_AFTER_SECONDS}–${MAX_STALE_AFTER_SECONDS}`)
  }
  return {
    repository,
    coordinator: coordinator === '' ? null : coordinator,
    relays,
    signerMode: draft.signerMode,
    staleAfterSeconds,
    theme: draft.theme,
    reducedMotion: draft.reducedMotion,
    nip46BunkerUrl: safeBunkerUrl(draft.nip46BunkerUrl),
  }
}

export const parseSettings = validateClientSettings

export interface SettingsStorage {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem(key: string): void
}

function storedDraft(value: unknown): LocalClientSettingsDraft {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) throw new Error('invalid settings')
  const row = value as Record<string, unknown>
  return {
    repository: String(row.repository ?? ''),
    coordinator: String(row.coordinator ?? ''),
    relays: Array.isArray(row.relays) ? row.relays.join('\n') : '',
    signerMode: String(row.signerMode ?? 'read-only') as SignerMode,
    staleAfterSeconds: String(row.staleAfterSeconds ?? DEFAULT_STALE_AFTER_SECONDS),
    theme: String(row.theme ?? 'system') as ClientTheme,
    reducedMotion: row.reducedMotion === true,
    nip46BunkerUrl: String(row.nip46BunkerUrl ?? ''),
  }
}

export function loadSettings(
  storage: SettingsStorage,
  environment: RelayEnvironment = 'production',
): LocalClientSettings | null {
  const v2 = storage.getItem(SETTINGS_STORAGE_KEY)
  const legacy = storage.getItem(LEGACY_SETTINGS_STORAGE_KEY)
  const key = v2 === null ? LEGACY_SETTINGS_STORAGE_KEY : SETTINGS_STORAGE_KEY
  const raw = v2 ?? legacy
  if (raw === null) return null
  try {
    const settings = validateClientSettings(storedDraft(JSON.parse(raw)), environment)
    if (key === LEGACY_SETTINGS_STORAGE_KEY) {
      saveSettings(storage, settings)
      storage.removeItem(LEGACY_SETTINGS_STORAGE_KEY)
    }
    return settings
  } catch {
    storage.removeItem(key)
    return null
  }
}

/** Whitelist serialization prevents signer handles and connect secrets escaping memory. */
export function saveSettings(storage: SettingsStorage, settings: LocalClientSettings): void {
  storage.setItem(SETTINGS_STORAGE_KEY, JSON.stringify({
    repository: settings.repository,
    coordinator: settings.coordinator,
    relays: [...settings.relays],
    signerMode: settings.signerMode,
    staleAfterSeconds: settings.staleAfterSeconds,
    theme: settings.theme,
    reducedMotion: settings.reducedMotion,
    nip46BunkerUrl: settings.nip46BunkerUrl,
  }))
}

export function clearSettings(storage: SettingsStorage): void {
  storage.removeItem(SETTINGS_STORAGE_KEY)
  storage.removeItem(LEGACY_SETTINGS_STORAGE_KEY)
}
