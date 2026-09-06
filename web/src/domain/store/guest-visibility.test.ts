import { describe, expect, it } from 'vitest'
import type { TaskSummary } from '../../worker/messages'
import { buildDValue } from '../protocol/coordinates'
import type { EntityProjection, StoredEvent } from './schema'
import { deriveGuestVisibility, guestCanReadTask, guestVisibleTasks } from './guest-visibility'

const owner = 'a'.repeat(64)
const guest = 'b'.repeat(64)
const coordinator = 'c'.repeat(64)
const eventId = 'd'.repeat(64)
const repository = `30617:${owner}:repo`
const policy = `30910:${owner}:${buildDValue('policy', repository, 'current')}`
const organization = `30910:${owner}:${buildDValue('org', repository, 'org')}`
const team = `30910:${owner}:${buildDValue('team', organization, 'team')}`
const project = `30910:${owner}:${buildDValue('project', repository, 'project-1')}`
const entity = (type: EntityProjection['type'], coordinate: string, scope: string, entityId: string, author: string, data: unknown): EntityProjection => ({
  coordinate, type, scope, entityId, author, data: JSON.stringify(data), sourceEventId: eventId, sourceCreatedAt: 1, projectionVersion: 1,
})
const authority = [
  entity('policy', policy, repository, 'current', owner, { schema: 'manifest.repository-policy.v1', coordination: { mode: 'coordinated', authorities: [coordinator] } }),
  entity('team', team, organization, 'team', owner, { schema: 'manifest.organization-team.v1', id: 'team', display_name: 'Team', authority_repository: repository, organization, visibility: 'public' }),
]
const grant = (data: Record<string, unknown>): EntityProjection => entity(
  'role-grant-snapshot', `30910:${coordinator}:${buildDValue('grant', team, guest)}`, team, guest, coordinator,
  { schema: 'manifest.role-grant-snapshot.v2', team, principal: guest, grant_id: eventId, state: 'active', roles: ['team-guest'], repository_scopes: [repository], policy, policy_event_id: eventId, grant_operation_frontier: [eventId], ...data },
)
const stored = (id: string, op: string, value: Record<string, unknown>, parents: string[] = []): StoredEvent => ({
  id, kind: 1900, pubkey: coordinator, created_at: 1, sig: 'f'.repeat(128),
  tags: [['s', 'manifest.operation.v1'], ['t', 'manifest:security'], ['o', op], ['a', repository], ['a', policy], ['a', team]],
  relays: ['wss://relay'], firstSeenAt: 1, lastSeenAt: 1,
  content: JSON.stringify({ schema: 'manifest.operation.v1', domain: 'security', op, repository, targets: [team], policy, policy_event_id: eventId, ...(parents.length ? { parents } : {}), value }),
})
const visibility = (row: EntityProjection, complete = true, extra: StoredEvent[] = []) => {
  const data = JSON.parse(row.data) as Record<string, unknown>
  const operation = stored(eventId, 'security/grant', {
    schema: data['schema'] === 'manifest.role-grant-snapshot.v2' ? 'manifest.security-grant.v2' : 'manifest.security-grant.v1',
    team, principal: data['principal'], roles: data['roles'], repository_scopes: data['repository_scopes'],
    ...(data['project_scopes'] === undefined ? {} : { project_scopes: data['project_scopes'] }),
    ...(data['task_scopes'] === undefined ? {} : { task_scopes: data['task_scopes'] }),
    ...(data['method_scopes'] === undefined ? {} : { method_scopes: data['method_scopes'] }),
  })
  return deriveGuestVisibility([...authority, row], repository, guest, 10, complete, [operation, ...extra])
}
const task = (taskId: string): TaskSummary => ({ taskId, projectIds: [], title: taskId } as unknown as TaskSummary)

describe('guest visibility before counts', () => {
  it('shows exactly the two signed task scopes and no unrelated tasks', () => {
    const result = visibility(grant({ task_scopes: ['task-2', 'task-1'], project_scopes: [project] }))
    expect(result).not.toBeNull()
    const visible = guestVisibleTasks([task('task-0'), task('task-1'), task('task-2'), task('task-3')], result)
    expect(visible.map((item) => item.taskId)).toEqual(['task-1', 'task-2'])
    expect(visible).toHaveLength(2)
  })

  it('does not let incomplete, malformed, expired, foreign-author, or revoked rows grant visibility', () => {
    expect(visibility(grant({ task_scopes: ['task-1'] }), false)).toMatchObject({ kind: 'denied' })
    expect(deriveGuestVisibility([...authority, grant({ task_scopes: ['task-1'] })], repository, guest, 10, true)).toMatchObject({ kind: 'denied' })
    const missingParent = stored(eventId, 'security/grant', { schema: 'manifest.security-grant.v2', team, principal: guest, roles: ['team-guest'], repository_scopes: [repository], task_scopes: ['task-1'] }, ['0'.repeat(64)])
    expect(deriveGuestVisibility([...authority, grant({ task_scopes: ['task-1'] })], repository, guest, 10, true, [missingParent])).toMatchObject({ kind: 'denied' })
    const v1Row = grant({ schema: 'manifest.role-grant-snapshot.v1', project_scopes: [project] })
    const forbiddenV1Field = stored(eventId, 'security/grant', { schema: 'manifest.security-grant.v1', team, principal: guest, roles: ['team-guest'], repository_scopes: [repository], project_scopes: [project], task_scopes: [] })
    expect(deriveGuestVisibility([...authority, v1Row], repository, guest, 10, true, [forbiddenV1Field])).toMatchObject({ kind: 'denied' })
    expect(visibility(grant({ task_scopes: ['task-1'] }), true, [
      stored('e'.repeat(64), 'security/revoke', { schema: 'manifest.security-revoke.v1', team, grant_id: eventId }, [eventId]),
    ])).toMatchObject({ kind: 'denied' })
    for (const row of [
      grant({ schema: 'wrong', task_scopes: ['task-1'] }),
      grant({ schema: 'manifest.role-grant-snapshot.v1', task_scopes: ['task-1'] }),
      grant({ state: 'revoked', task_scopes: ['task-1'] }),
      grant({ expires_at: 10, task_scopes: ['task-1'] }),
      { ...grant({ task_scopes: ['task-1'] }), author: 'e'.repeat(64) },
    ]) expect(visibility(row)).toMatchObject({ kind: 'denied' })
  })

  it('enforces exact methods and keeps task ceilings on broader roles', () => {
    const projectOnly = visibility(grant({ task_scopes: ['task-1'], method_scopes: ['project/get'] }))
    expect(guestVisibleTasks([task('task-1')], projectOnly)).toHaveLength(0)
    const getOnly = visibility(grant({ task_scopes: ['task-1'], method_scopes: ['task/get'] }))
    expect(guestCanReadTask(getOnly, 'task/get', 'task-1')).toBe(true)
    expect(guestVisibleTasks([task('task-1')], getOnly, 'task/list')).toHaveLength(0)
    const result = visibility(grant({ roles: ['team-guest', 'team-member'], task_scopes: ['task-1'] }))
    expect(guestVisibleTasks([task('task-1'), task('task-2')], result)).toEqual([task('task-1')])
  })
})
