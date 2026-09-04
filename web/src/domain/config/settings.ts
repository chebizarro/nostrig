import { assertRepositoryCoordinate, isLowerHex } from '../protocol/coordinates'
import { CANONICAL_FLEET_RELAYS, resolveRelaySet } from '../relay/relays'
import { WireError } from '../wire/types'

/**
 * What this client has been told to read, and where from.
 *
 * A relay-only peer with a guessed repository would be reading somebody's
 * project unasked, so there is no default repository -- the app is explicitly
 * unconfigured until an operator names one. There *is* a default relay set,
 * because the fleet's canonical relays are policy rather than preference, and a
 * client that silently chose different ones would be reading a different
 * repository than the rest of the fleet.
 */

export const SETTINGS_STORAGE_KEY = 'manifest.web.settings.v1'

export interface Settings {
  readonly repository: string
  readonly relays: readonly string[]
  /** Where caller-signed commands are addressed. Unused until mutations land. */
  readonly coordinator: string | null
  readonly allowInsecureRelays: boolean
}

export const EMPTY_SETTINGS: Settings = {
  repository: '',
  relays: [...CANONICAL_FLEET_RELAYS],
  coordinator: null,
  allowInsecureRelays: false,
}

export interface SettingsDraft {
  readonly repository: string
  /** Newline- or comma-separated, exactly as an operator typed it. */
  readonly relays: string
  readonly coordinator: string
  readonly allowInsecureRelays: boolean
}

export function settingsToDraft(settings: Settings): SettingsDraft {
  return {
    repository: settings.repository,
    relays: settings.relays.join('\n'),
    coordinator: settings.coordinator ?? '',
    allowInsecureRelays: settings.allowInsecureRelays,
  }
}

/**
 * Validates a draft, refusing rather than repairing.
 *
 * Every failure names the field and says what was wrong, because the operator is
 * the only one who can fix it and a silently-normalized coordinate would point
 * this client at the wrong repository without anyone noticing.
 */
export function parseSettings(draft: SettingsDraft): Settings {
  const repository = draft.repository.trim()
  if (repository.length === 0) {
    throw new WireError('repository', 'a repository coordinate is required')
  }
  assertRepositoryCoordinate(repository)
  const relayCandidates = draft.relays
    .split(/[\n,]/)
    .map((entry) => entry.trim())
    .filter((entry) => entry.length !== 0)
  const relays = resolveRelaySet(relayCandidates, { allowInsecure: draft.allowInsecureRelays })
  const coordinator = draft.coordinator.trim()
  if (coordinator.length !== 0 && !isLowerHex(coordinator, 32)) {
    throw new WireError('coordinator', 'the coordinator must be a lowercase public key')
  }
  return {
    repository,
    relays,
    coordinator: coordinator.length === 0 ? null : coordinator,
    allowInsecureRelays: draft.allowInsecureRelays,
  }
}

export interface SettingsStorage {
  getItem(key: string): string | null
  setItem(key: string, value: string): void
  removeItem(key: string): void
}

export function loadSettings(storage: SettingsStorage): Settings | null {
  const raw = storage.getItem(SETTINGS_STORAGE_KEY)
  if (raw === null) {
    return null
  }
  try {
    const parsed = JSON.parse(raw) as Partial<SettingsDraft> & { relays?: unknown }
    const relays = Array.isArray(parsed.relays) ? parsed.relays.join('\n') : String(parsed.relays ?? '')
    return parseSettings({
      repository: String(parsed.repository ?? ''),
      relays,
      coordinator: String(parsed.coordinator ?? ''),
      allowInsecureRelays: parsed.allowInsecureRelays === true,
    })
  } catch {
    // Stored settings that no longer validate are discarded rather than
    // partially applied: a half-understood configuration would point this
    // client somewhere nobody chose.
    storage.removeItem(SETTINGS_STORAGE_KEY)
    return null
  }
}

export function saveSettings(storage: SettingsStorage, settings: Settings): void {
  storage.setItem(SETTINGS_STORAGE_KEY, JSON.stringify(settings))
}

export function clearSettings(storage: SettingsStorage): void {
  storage.removeItem(SETTINGS_STORAGE_KEY)
}
