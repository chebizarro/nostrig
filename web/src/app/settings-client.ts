/** Window configuration facade. Relay policy stays outside Preact modules. */
export {
  DEFAULT_STALE_AFTER_SECONDS,
  EMPTY_SETTINGS,
  MAX_STALE_AFTER_SECONDS,
  MIN_STALE_AFTER_SECONDS,
  clearSettings,
  loadSettings,
  parseSettings,
  saveSettings,
  settingsToDraft,
  validateClientSettings,
} from '../domain/config/settings'
export type {
  ClientTheme,
  LocalClientSettings,
  LocalClientSettingsDraft,
  Settings,
  SettingsDraft,
  SettingsStorage,
  SignerMode,
} from '../domain/config/settings'
export { CANONICAL_FLEET_RELAYS } from '../domain/relay/relays'
