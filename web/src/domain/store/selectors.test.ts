import { describe, expect, it } from 'vitest'
import { buildBoard, buildCycles, buildProjects, findRepositoryWorkflow, toSummary } from './selectors'
import { DISPLAY_ALIAS_METADATA_KEY } from '../identity/display-alias'
import { REPOSITORY } from '../../test/relay-fixtures'
import type { EntityProjection, TaskProjection } from './schema'
import type { TaskStateV3 } from '../protocol/task-state'

function projection(state: Partial<TaskStateV3> & { id: string }): TaskProjection {
  return {
    repository: REPOSITORY,
    taskId: state.id,
    state: {
      title: `title ${state.id}`,
      status: 'open',
      status_category: 'unstarted',
      ...state,
    } as TaskStateV3,
    evidence: {
      completeness: 'bounded_incomplete',
      reason: 'materialized from a signed checkpoint',
      frontier: [],
      frontierDigest: 'f'.repeat(64),
    },
    conflicts: [],
    pendingOperations: [],
    foldSource: 'checkpoint-only',
    foldCompleteness: 'bounded_incomplete',
    operationFilterDigest: null,
    sourceEventId: 'e'.repeat(64),
    sourceCreatedAt: 10,
    compatibilityRevision: 'c'.repeat(64),
    status: state.status ?? 'open',
    statusCategory: state.status_category ?? 'unstarted',
    projectionVersion: 1,
  }
}

function entity(overrides: Partial<EntityProjection> & { type: EntityProjection['type'] }): EntityProjection {
  return {
    coordinate: `30910:${'b'.repeat(64)}:${overrides.type}:x:y`,
    scope: REPOSITORY,
    entityId: 'entity',
    author: 'b'.repeat(64),
    data: '{}',
    sourceEventId: 'a'.repeat(64),
    sourceCreatedAt: 1,
    projectionVersion: 1,
    ...overrides,
  }
}

describe('task summaries', () => {
  it('carries the canonical id alongside whatever it shows', () => {
    const summary = toSummary(
      projection({
        id: 'task-1',
        aliases: ['team-a1b2c3d4'],
        metadata: { [DISPLAY_ALIAS_METADATA_KEY]: 'team-a1b2c3d4' },
      }),
    )
    expect(summary.taskId).toBe('task-1')
    expect(summary.displayLabel).toBe('team-a1b2c3d4')
    expect(summary.aliasStanding).toBe('certified')
  })

  it('never presents an uncertified alias as final', () => {
    const summary = toSummary(projection({ id: 'task-2', aliases: ['team-a1b2c3d4'] }))
    expect(summary.aliasStanding).toBe('provisional')
    expect(summary.certifiedAlias).toBeNull()
  })

  it('reflects the fold verdict only while exact operation coverage remains usable', () => {
    const full: TaskProjection = {
      ...projection({ id: 'task-3' }),
      foldSource: 'full-history',
      foldCompleteness: 'pending_parents',
      evidence: {
        completeness: 'pending_parents',
        reason: 'retained operations name missing parents',
        frontier: [],
        frontierDigest: 'f'.repeat(64),
      },
    }
    const evidence = (coverage: 'complete' | 'stale' | 'bounded_incomplete') => ({
      coverage,
      reasons: coverage === 'bounded_incomplete' ? ['no-eose' as const] : [],
      relays: ['wss://relay.a'],
      relaysAnswering: ['wss://relay.a'],
      filterDigests: ['d'.repeat(64)],
      lastSuccessAt: 1,
      highWaterCreatedAt: 1,
    })
    expect(toSummary(full, evidence('complete')).completeness).toBe('pending_parents')
    expect(toSummary(full, evidence('stale')).completeness).toBe('stale')
    expect(toSummary(full, evidence('bounded_incomplete')).completeness).toBe('bounded_incomplete')
  })
})

describe('the workflow board', () => {
  const workflow = entity({
    type: 'workflow-configuration',
    entityId: 'current',
    data: JSON.stringify({
      initial_state_id: 'todo',
      states: [
        { id: 'todo', name: 'Todo', category: 'unstarted' },
        { id: 'doing', name: 'Doing', category: 'started' },
        { id: 'done', name: 'Done', category: 'completed', disabled: true },
      ],
    }),
  })

  it('takes its column order from the signed configuration, not from a sort', () => {
    const board = buildBoard(
      [
        toSummary(projection({ id: 'task-1', workflow_state_id: 'doing' })),
        toSummary(projection({ id: 'task-2', workflow_state_id: 'todo' })),
      ],
      workflow,
    )
    expect(board.columnSource).toBe('workflow-configuration')
    expect(board.columns.map((column) => column.id)).toEqual(['todo', 'doing', 'done'])
    expect(board.columns[0]?.taskIds).toEqual(['task-2'])
    expect(board.columns[1]?.taskIds).toEqual(['task-1'])
    expect(board.columns[2]?.disabled).toBe(true)
  })

  it('lists a task no observed state defines instead of hiding it', () => {
    // A task that silently vanished from a board is the exact failure a board
    // is supposed to prevent.
    const board = buildBoard(
      [
        toSummary(projection({ id: 'task-1', workflow_state_id: 'invented' })),
        toSummary(projection({ id: 'task-2' })),
      ],
      workflow,
    )
    expect(board.unmapped).toEqual(['task-1', 'task-2'])
    expect(board.columns.every((column) => column.taskIds.length === 0)).toBe(true)
  })

  it('falls back to the closed status vocabulary and says that is what it did', () => {
    const board = buildBoard([toSummary(projection({ id: 'task-1' }))], undefined)
    expect(board.columnSource).toBe('status-category-fallback')
    expect(board.columns.map((column) => column.id)).toEqual([
      'triage',
      'backlog',
      'unstarted',
      'started',
      'completed',
      'canceled',
    ])
    expect(board.columns[2]?.taskIds).toEqual(['task-1'])
  })

  it('falls back when the configuration payload carries no usable states', () => {
    const broken = entity({ type: 'workflow-configuration', data: '{"states":"nope"}' })
    expect(buildBoard([], broken).columnSource).toBe('status-category-fallback')
  })

  it('finds only the repository own configuration, not a team one', () => {
    const teamWorkflow = entity({ type: 'workflow-configuration', scope: 'team-scope' })
    expect(findRepositoryWorkflow([teamWorkflow], REPOSITORY)).toBeUndefined()
    expect(findRepositoryWorkflow([teamWorkflow, workflow], REPOSITORY)).toBe(workflow)
  })
})

describe('project and cycle views', () => {
  it('counts membership from the tasks own signed state', () => {
    const projects = buildProjects(
      [
        entity({
          type: 'project',
          entityId: 'roadmap',
          data: JSON.stringify({ name: 'Roadmap', status: 'active', health: 'on-track' }),
        }),
      ],
      [
        toSummary(projection({ id: 'task-1', project_ids: ['roadmap'] })),
        toSummary(projection({ id: 'task-2', project_ids: ['roadmap', 'other'] })),
        toSummary(projection({ id: 'task-3' })),
      ],
    )
    expect(projects).toHaveLength(1)
    expect(projects[0]?.name).toBe('Roadmap')
    expect(projects[0]?.taskCount).toBe(2)
    expect(projects[0]?.payloadComplete).toBe(true)
  })

  it('admits when a payload did not carry what the view wanted', () => {
    const projects = buildProjects([entity({ type: 'project', entityId: 'p', data: '{}' })], [])
    expect(projects[0]?.name).toBeNull()
    expect(projects[0]?.payloadComplete).toBe(false)
  })

  it('reads cycle dates and keeps the end date exclusive in its own name', () => {
    const cycles = buildCycles(
      [
        entity({
          type: 'cycle',
          entityId: 'c-2026-01',
          data: JSON.stringify({
            name: 'Cycle 1',
            start_date: '2026-09-01',
            end_date: '2026-09-14',
            time_zone: 'America/Vancouver',
          }),
        }),
      ],
      [toSummary(projection({ id: 'task-1', cycle_id: 'c-2026-01' }))],
    )
    expect(cycles[0]?.taskCount).toBe(1)
    expect(cycles[0]?.extra['end_date_exclusive']).toBe('2026-09-14')
    expect(cycles[0]?.payloadComplete).toBe(true)
  })
})
