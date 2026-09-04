/** Window configuration facade. Relay policy stays outside Preact modules. */
export {
  EMPTY_SETTINGS,
  loadSettings,
  parseSettings,
  saveSettings,
  settingsToDraft,
} from '../domain/config/settings'
export type { Settings, SettingsDraft } from '../domain/config/settings'
export { CANONICAL_FLEET_RELAYS } from '../domain/relay/relays'
