import { describe, expect, it } from 'vitest'
import { buildSavedViewBoard, buildWorkflowBoard } from './boards'
import type { EntityProjection, TaskProjection } from './schema'
import type { TaskStateV3 } from '../protocol/task-state'
import type { EvaluationResult, SavedViewV1 } from '../savedview'

const repository = `30617:${'a'.repeat(64)}:repo`
const evidence = { coverage: 'complete' as const, reasons: [], relays: [], relaysAnswering: [], filterDigests: [], lastSuccessAt: 1, highWaterCreatedAt: 1 }

function task(id: string, state: Partial<TaskStateV3> = {}): TaskProjection {
  return {
    repository, taskId: id, state: { id, title: id, status: 'open', status_category: 'unstarted', ...state } as TaskStateV3,
    evidence: { completeness: 'complete', reason: 'complete', frontier: [], frontierDigest: 'f'.repeat(64) },
    conflicts: [], pendingOperations: [], foldSource: 'full-history', foldCompleteness: 'complete', operationFilterDigest: null,
    sourceEventId: id.padEnd(64, '0'), sourceCreatedAt: 1, compatibilityRevision: 'c'.repeat(64),
    status: 'open', statusCategory: 'unstarted', projectionVersion: 2,
  }
}

const workflow: EntityProjection = {
  coordinate: 'workflow', type: 'workflow-configuration', scope: repository, entityId: 'current', author: 'a'.repeat(64),
  data: JSON.stringify({ states: [{ id: 'todo', name: 'Todo', category: 'unstarted' }, { id: 'doing', name: 'Doing', category: 'started' }] }),
  sourceEventId: 'e'.repeat(64), sourceCreatedAt: 1, projectionVersion: 2,
}

function result(overrides: Partial<EvaluationResult> = {}): EvaluationResult {
  return {
    matches: [{ task_id: 'b' }, { task_id: 'a' }],
    groups: [{ key: 'Group', task_ids: ['b', 'a'] }],
    evidence: {
      schema: 'manifest.view-evaluation.v1', repository, generation_id: 'g', view_coordinate: 'v', view_event_id: 'e'.repeat(64),
      view_digest: 'd', evaluated_at: 1, time_zone: 'UTC', task_count: 2, match_count: 2, unknown_count: 0,
      complete: true, input_digest: 'i', result_digest: 'r',
    },
    ...overrides,
  }
}

describe('BoardModel', () => {
  it('uses the exact workflow revision and qualifies every count when a task state is unresolved', () => {
    const board = buildWorkflowBoard([task('a', { workflow_state_id: 'todo' }), task('b', { workflow_state_id: 'missing' })], workflow, evidence)
    expect(board?.sourceRevision).toBe(workflow.sourceEventId)
    expect(board?.columns.map((column) => column.id)).toEqual(['todo', 'doing', '__unresolved__'])
    expect(board?.columns[2]?.taskIds).toEqual(['b'])
    expect(board?.columns.every((column) => column.count.qualification === 'qualified')).toBe(true)
    expect(board?.count.qualification).toBe('qualified')
  })

  it('filters deleted tasks before workflow grouping and counting', () => {
    const board = buildWorkflowBoard([
      task('visible', { workflow_state_id: 'todo' }),
      task('hidden', { workflow_state_id: 'todo', deleted_at: 10 }),
    ], workflow, evidence)
    expect(board?.tasks.map((entry) => entry.taskId)).toEqual(['visible'])
    expect(board?.columns[0]?.taskIds).toEqual(['visible'])
    expect(board?.count.value).toBe(1)
  })

  it('copies saved-view membership, grouping, ordering, unknowns, and truncation without reevaluating', () => {
    const evaluated = result({ unknown_task_ids: ['unknown'], truncated: true })
    const board = buildSavedViewBoard({ name: 'Certified' } as SavedViewV1, 'e'.repeat(64), evaluated, [task('a'), task('b'), task('unknown')], evidence)
    expect(board.tasks.map((entry) => entry.taskId)).toEqual(['b', 'a', 'unknown'])
    expect(board.columns[0]?.taskIds).toEqual(['b', 'a'])
    expect(board.columns[1]?.taskIds).toEqual(['unknown'])
    expect(board.unknownTaskIds).toEqual(['unknown'])
    expect(board.truncated).toBe(true)
    expect(board.count.qualification).toBe('qualified')
  })

})
