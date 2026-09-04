/** A closed set of product locations. Routes never imply that data exists. */
export type ProductRoute =
  | { readonly name: 'tasks' }
  | { readonly name: 'task'; readonly taskId: string }
  | { readonly name: 'board'; readonly view?: string }
  | { readonly name: 'roadmap' }
  | { readonly name: 'project'; readonly projectId: string }
  | { readonly name: 'cycle'; readonly cycleId: string }
  | { readonly name: 'inbox' }
  | { readonly name: 'triage' }
  | { readonly name: 'admin'; readonly section?: string }
  | { readonly name: 'settings'; readonly section?: string }
  // Phase 2 index and delivery surfaces remain first-class, reachable routes.
  | { readonly name: 'projects' }
  | { readonly name: 'cycles' }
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
  ['/inbox', { name: 'inbox' }],
  ['/triage', { name: 'triage' }],
  ['/admin', { name: 'admin' }],
  ['/outbox', { name: 'outbox' }],
  ['/settings', { name: 'settings' }],
])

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
    case 'admin': return { name: 'admin', section: identifier }
    case 'settings': return { name: 'settings', section: identifier }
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
    case 'inbox': return '/inbox'
    case 'triage': return '/triage'
    case 'admin': return route.section === undefined ? '/admin' : `/admin/${encodedIdentifier(route.section)}`
    case 'outbox': return '/outbox'
    case 'settings': return route.section === undefined ? '/settings' : `/settings/${encodedIdentifier(route.section)}`
  }
}
