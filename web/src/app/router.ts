import { coordinateParts, KIND_COLLABORATION_ENTITY, parseDValue } from '../domain/protocol/coordinates'
import { ADMIN_SECTIONS, SETTINGS_SECTIONS, type AdminSection, type SettingsSection } from './route-sections'

/** A closed set of product locations. Routes never imply that data exists. */
export type ProductRoute =
  | { readonly name: 'tasks' }
  | { readonly name: 'task'; readonly taskId: string }
  | { readonly name: 'board'; readonly view?: string }
  | { readonly name: 'roadmap' }
  | { readonly name: 'project'; readonly projectId: string }
  | { readonly name: 'cycle'; readonly cycleId: string }
  | { readonly name: 'inbox' }
  | { readonly name: 'triage'; readonly intakeId?: string }
  | { readonly name: 'customers'; readonly customerId?: string }
  | { readonly name: 'admin'; readonly section?: AdminSection }
  | { readonly name: 'settings'; readonly section?: SettingsSection }
  // Phase 2 index and delivery surfaces remain first-class, reachable routes.
  | { readonly name: 'projects' }
  | { readonly name: 'cycles' }
  | { readonly name: 'dashboards' }
  | { readonly name: 'dashboard'; readonly dashboardId: string }
  | { readonly name: 'outbox' }

/** Compatibility name for the existing application imports. */
export type Route = ProductRoute
export type RouteName = ProductRoute['name']

const staticRoutes: ReadonlyMap<string, ProductRoute> = new Map([
  ['/', { name: 'tasks' }],
  ['/tasks', { name: 'tasks' }],
  ['/board', { name: 'board' }],
  ['/roadmap', { name: 'roadmap' }],
  ['/projects', { name: 'projects' }],
  ['/cycles', { name: 'cycles' }],
  ['/dashboards', { name: 'dashboards' }],
  ['/inbox', { name: 'inbox' }],
  ['/triage', { name: 'triage' }],
  ['/customers', { name: 'customers' }],
  ['/admin', { name: 'admin' }],
  ['/outbox', { name: 'outbox' }],
  ['/settings', { name: 'settings' }],
])

/**
 * The owner-facing product paths the router serves without a path parameter.
 *
 * Every route in this application is owner-facing: the whole product renders
 * inside one ProductShell for the repository operator and their collaborators.
 * The "guest" surface is these same routes viewed under an authorization-limited
 * identity, not a separate route set. `/` is omitted because it is an alias that
 * renders identically to `/tasks`, which the accessibility sweep already covers.
 *
 * The accessibility sweep manifest (`a11y-routes.ts`) is fenced against this
 * list: a new owner-facing route added here that the manifest does not sweep
 * fails `a11y-routes.test.ts`.
 */
export function ownerFacingRoutePaths(): readonly string[] {
  return [...staticRoutes.keys()].filter((path) => path !== '/')
}

export function normalizePathname(pathname: string): string {
  if (pathname.length > 1 && pathname.endsWith('/')) return pathname.slice(0, -1)
  return pathname
}

function decodeIdentifier(segment: string): string | null {
  try {
    const value = decodeURIComponent(segment)
    const bytes = new TextEncoder().encode(value).length
    if (
      value.length === 0 ||
      bytes > 256 ||
      value.trim() !== value ||
      value === '.' ||
      value === '..' ||
      /[\0\r\n]/.test(value)
    ) {
      return null
    }
    return value
  } catch {
    return null
  }
}

function isIntakeCoordinate(value: string): boolean {
  try {
    const parts = coordinateParts(value)
    const d = parseDValue(parts.d)
    return parts.kind === KIND_COLLABORATION_ENTITY && /^[0-9a-f]{64}$/.test(parts.author) && d.namespace === 'intake' && /^[0-9a-f]{64}$/.test(d.id)
  } catch { return false }
}

export function matchRoute(pathname: string): ProductRoute | null {
  const normalized = normalizePathname(pathname)
  const known = staticRoutes.get(normalized)
  if (known) return known

  const segments = normalized.split('/').filter((segment) => segment.length !== 0)
  if (segments.length !== 2) return null
  const identifier = decodeIdentifier(segments[1] as string)
  if (identifier === null) return null

  switch (segments[0]) {
    case 'tasks': return { name: 'task', taskId: identifier }
    case 'board': return { name: 'board', view: identifier }
    case 'projects': return { name: 'project', projectId: identifier }
    case 'cycles': return { name: 'cycle', cycleId: identifier }
    case 'dashboards': return { name: 'dashboard', dashboardId: identifier }
    case 'triage': return isIntakeCoordinate(identifier) ? { name: 'triage', intakeId: identifier } : null
    case 'customers': return /^[a-z0-9][a-z0-9-]*$/.test(identifier) ? { name: 'customers', customerId: identifier } : null
    case 'admin': return ADMIN_SECTIONS.includes(identifier as AdminSection) ? { name: 'admin', section: identifier as AdminSection } : null
    case 'settings': return SETTINGS_SECTIONS.includes(identifier as SettingsSection) ? { name: 'settings', section: identifier as SettingsSection } : null
    default: return null
  }
}

function encodedIdentifier(value: string): string {
  const valid = decodeIdentifier(encodeURIComponent(value))
  if (valid === null) throw new TypeError('route identifier is malformed')
  return encodeURIComponent(valid)
}

export function routeHref(route: ProductRoute): string {
  switch (route.name) {
    case 'tasks': return '/tasks'
    case 'task': return `/tasks/${encodedIdentifier(route.taskId)}`
    case 'board': return route.view === undefined ? '/board' : `/board/${encodedIdentifier(route.view)}`
    case 'roadmap': return '/roadmap'
    case 'projects': return '/projects'
    case 'project': return `/projects/${encodedIdentifier(route.projectId)}`
    case 'cycles': return '/cycles'
    case 'cycle': return `/cycles/${encodedIdentifier(route.cycleId)}`
    case 'dashboards': return '/dashboards'
    case 'dashboard': return `/dashboards/${encodedIdentifier(route.dashboardId)}`
    case 'inbox': return '/inbox'
    case 'triage':
      if (route.intakeId === undefined) return '/triage'
      if (!isIntakeCoordinate(route.intakeId)) throw new TypeError('route identifier is malformed')
      return `/triage/${encodedIdentifier(route.intakeId)}`
    case 'customers':
      return route.customerId === undefined ? '/customers' : `/customers/${encodedIdentifier(route.customerId)}`
    case 'admin': return route.section === undefined ? '/admin' : `/admin/${encodedIdentifier(route.section)}`
    case 'outbox': return '/outbox'
    case 'settings': return route.section === undefined ? '/settings' : `/settings/${encodedIdentifier(route.section)}`
  }
}
