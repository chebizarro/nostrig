export const ADMIN_SECTIONS = ['hierarchy', 'identity', 'grants', 'workflows', 'templates', 'apps', 'customer-ops'] as const
export type AdminSection = typeof ADMIN_SECTIONS[number]

export const SETTINGS_SECTIONS = [
  'identity',
  'connection',
  'evidence',
  'appearance',
  'storage',
  'service-worker',
  'queue',
] as const
export type SettingsSection = typeof SETTINGS_SECTIONS[number]
