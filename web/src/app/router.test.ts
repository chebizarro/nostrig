import { describe, expect, it } from 'vitest'
import { matchRoute, normalizePathname, routeHref, type ProductRoute } from './router'

const routes: readonly ProductRoute[] = [
  { name: 'tasks' },
  { name: 'task', taskId: 'nostrig-820' },
  { name: 'board' },
  { name: 'board', view: 'team/active' },
  { name: 'roadmap' },
  { name: 'projects' },
  { name: 'project', projectId: 'alpha' },
  { name: 'cycles' },
  { name: 'cycle', cycleId: '2026.3' },
  { name: 'inbox' },
  { name: 'triage' },
  { name: 'triage', intakeId: `30910:${'a'.repeat(64)}:intake:${encodeURIComponent(`30617:${'b'.repeat(64)}:manifest`)}:${'c'.repeat(64)}` },
  { name: 'admin' },
  { name: 'admin', section: 'hierarchy' },
  { name: 'outbox' },
  { name: 'settings' },
  { name: 'settings', section: 'identity' },
  { name: 'settings', section: 'connection' },
  { name: 'settings', section: 'evidence' },
  { name: 'settings', section: 'appearance' },
  { name: 'settings', section: 'storage' },
  { name: 'settings', section: 'service-worker' },
  { name: 'settings', section: 'queue' },
]

describe('product router', () => {
  it.each(routes)('round-trips $name routes', (route) => {
    expect(matchRoute(routeHref(route))).toEqual(route)
  })

  it('keeps the root alias and trailing slash normalization', () => {
    expect(matchRoute('/')).toEqual({ name: 'tasks' })
    expect(matchRoute('/board/')).toEqual({ name: 'board' })
    expect(normalizePathname('/tasks/')).toBe('/tasks')
  })

  it('carries a canonical task id without reinterpreting it', () => {
    expect(matchRoute('/tasks/a%2Fb')).toEqual({ name: 'task', taskId: 'a/b' })
    expect(routeHref({ name: 'task', taskId: 'a/b' })).toBe('/tasks/a%2Fb')
  })

  it.each([
    '/nope',
    '/tasks/a/b',
    '/tasks/%',
    '/tasks/%00',
    '/tasks/%0A',
    '/tasks/%20trimmed',
      '/roadmap/extra',
      '/triage/extra',
    '/admin/a/b',
    '/admin/unknown',
    '/settings/unknown',
  ])('rejects malformed or unknown path %s before it can name a query', (path) => {
    expect(matchRoute(path)).toBeNull()
  })

  it('refuses to serialize malformed identifiers', () => {
    expect(() => routeHref({ name: 'task', taskId: '\n' })).toThrow('malformed')
    expect(() => routeHref({ name: 'project', projectId: ' '.repeat(2) })).toThrow('malformed')
  })
})
