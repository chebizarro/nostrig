/**
 * An explicit pathname router.
 *
 * A framework router would decide navigation, data loading, and rendering
 * together. This app has to keep those apart: what it knows comes from relay
 * observations held in a worker, and a route must never be able to imply that
 * data exists. So the router does exactly one thing -- turn a pathname into a
 * named route -- and returns `null` when it does not recognise one.
 */
export type Route =
  | { readonly name: 'tasks' }
  | { readonly name: 'task'; readonly taskId: string }
  | { readonly name: 'board' }
  | { readonly name: 'projects' }
  | { readonly name: 'cycles' }
  | { readonly name: 'inbox' }
  | { readonly name: 'outbox' }
  | { readonly name: 'settings' }

export type RouteName = Route['name']

const staticRoutes: ReadonlyMap<string, Route> = new Map<string, Route>([
  ['/', { name: 'tasks' }],
  ['/tasks', { name: 'tasks' }],
  ['/board', { name: 'board' }],
  ['/projects', { name: 'projects' }],
  ['/cycles', { name: 'cycles' }],
  ['/inbox', { name: 'inbox' }],
  ['/outbox', { name: 'outbox' }],
  ['/settings', { name: 'settings' }],
])

export function normalizePathname(pathname: string): string {
  if (pathname.length > 1 && pathname.endsWith('/')) {
    return pathname.slice(0, -1)
  }
  return pathname
}

export function matchRoute(pathname: string): Route | null {
  const normalized = normalizePathname(pathname)
  const known = staticRoutes.get(normalized)
  if (known) {
    return known
  }
  const segments = normalized.split('/').filter((segment) => segment.length !== 0)
  if (segments.length === 2 && segments[0] === 'tasks') {
    const taskId = decodeURIComponent(segments[1] as string)
    if (taskId.length !== 0) {
      return { name: 'task', taskId }
    }
  }
  return null
}

export function routeHref(route: Route): string {
  switch (route.name) {
    case 'tasks':
      return '/tasks'
    case 'task':
      return `/tasks/${encodeURIComponent(route.taskId)}`
    case 'board':
      return '/board'
    case 'projects':
      return '/projects'
    case 'cycles':
      return '/cycles'
    case 'inbox':
      return '/inbox'
    case 'outbox':
      return '/outbox'
    case 'settings':
      return '/settings'
  }
}
