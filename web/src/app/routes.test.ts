import { describe, expect, it } from 'vitest'
import { routeMetadata } from './routes'
import type { ProductRoute } from './router'

const routes: readonly ProductRoute[] = [
  { name: 'tasks' }, { name: 'task', taskId: 't1' }, { name: 'board' },
  { name: 'roadmap' }, { name: 'projects' }, { name: 'project', projectId: 'p1' },
  { name: 'cycles' }, { name: 'cycle', cycleId: 'c1' }, { name: 'inbox' },
    { name: 'triage' }, { name: 'triage', intakeId: 'request-1' }, { name: 'admin' }, { name: 'outbox' }, { name: 'settings' },
]

describe('route metadata', () => {
  it.each(routes)('labels $name and declares its identity requirement', (route) => {
    const metadata = routeMetadata(route)
    expect(metadata.label.length).toBeGreaterThan(0)
    expect(['anonymous', 'optional', 'required']).toContain(metadata.requiredIdentity)
  })

  it('provides parent breadcrumbs for detail routes', () => {
    expect(routeMetadata({ name: 'task', taskId: 't1' }).breadcrumbs).toMatchObject([{ label: 'Tasks' }])
    expect(routeMetadata({ name: 'project', projectId: 'p1' }).breadcrumbs).toMatchObject([{ label: 'Projects' }])
    expect(routeMetadata({ name: 'cycle', cycleId: 'c1' }).breadcrumbs).toMatchObject([{ label: 'Cycles' }])
  })
})
