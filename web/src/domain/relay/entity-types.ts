/**
 * The kind-30910 collaboration entity vocabulary and its topics.
 *
 * A topic is `manifest:<type>`; a d-value namespace is a separate, shorter
 * token. Both are needed and they are not interchangeable: the topic is what a
 * relay filters on, the namespace is what the addressable coordinate is built
 * from.
 */
export type EntityType =
  | 'policy'
  | 'project'
  | 'initiative'
  | 'cycle'
  | 'saved-view'
  | 'view-user-intent'
  | 'organization'
  | 'team'
  | 'role-grant-snapshot'
  | 'template'
  | 'intake'
  | 'intake-configuration'
  | 'formula'
  | 'molecule-run'
  | 'memory-snapshot'
  | 'workflow-configuration'
  | 'notification-preferences'
  | 'inbox-state'
  | 'customer'
  | 'conversation-origins'
  | 'sla-policy'
  | 'routing-rules'
  | 'dashboard'
  | 'identity-authority'
  | 'identity-binding'
  | 'app-registration'

export const ENTITY_NAMESPACES: Readonly<Record<EntityType, string>> = {
  policy: 'policy',
  project: 'project',
  initiative: 'initiative',
  cycle: 'cycle',
  'saved-view': 'view',
  dashboard: 'dashboard',
  'view-user-intent': 'view-intent',
  organization: 'org',
  team: 'team',
  'role-grant-snapshot': 'grant',
  template: 'template',
  intake: 'intake',
  'intake-configuration': 'intake-config',
  formula: 'formula',
  'molecule-run': 'molecule',
  'memory-snapshot': 'memory',
  'workflow-configuration': 'workflow',
  'notification-preferences': 'notification-prefs',
  'inbox-state': 'inbox',
  customer: 'customer',
  'conversation-origins': 'conversation-origins',
  'sla-policy': 'sla-policy',
  'routing-rules': 'routing-rules',
  'identity-authority': 'identity-authority',
  'identity-binding': 'identity-binding',
  'app-registration': 'app',
}

export function isEntityType(value: string): value is EntityType {
  return Object.prototype.hasOwnProperty.call(ENTITY_NAMESPACES, value)
}

export function entityTopic(type: EntityType): string {
  return `manifest:${type}`
}

export const WORKFLOW_CONFIGURATION_ENTITY_ID = 'current'
export const INTAKE_CONFIGURATION_ENTITY_ID = 'current'
