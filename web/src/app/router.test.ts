import { describe, expect, it } from 'vitest'
import { matchRoute, normalizePathname, routeHref } from './router'

describe('router', () => {
  it('names the routes the foundation owns', () => {
    expect(matchRoute('/')).toEqual({ name: 'tasks' })
    expect(matchRoute('/board/')).toEqual({ name: 'board' })
    expect(matchRoute('/inbox')).toEqual({ name: 'inbox' })
  })

  it('carries a canonical task id through the path without reinterpreting it', () => {
    expect(matchRoute('/tasks/nostrig-820')).toEqual({ name: 'task', taskId: 'nostrig-820' })
    expect(matchRoute('/tasks/a%2Fb')).toEqual({ name: 'task', taskId: 'a/b' })
    expect(routeHref({ name: 'task', taskId: 'a/b' })).toBe('/tasks/a%2Fb')
  })

  it('refuses to invent a route it does not recognise', () => {
    expect(matchRoute('/nope')).toBeNull()
    expect(matchRoute('/tasks/')).toEqual({ name: 'tasks' })
    expect(matchRoute('/tasks/a/b')).toBeNull()
    expect(normalizePathname('/tasks/')).toBe('/tasks')
  })
})
