import { describe, expect, it } from 'vitest'
import { planBoardMove } from './board-move-planner'
import type { BoardTask } from '../../worker/messages'

const task = {
  // The two revision names are deliberately different strings: the staleness
  // check is on the checkpoint EVENT, the compare-and-swap base is the
  // REVISION, and a fixture where they matched could not tell them apart.
  taskId: 'task-1', checkpointEventId: 'c'.repeat(64), baseRevision: 'd'.repeat(64), workflowStateId: 'todo',
} as BoardTask
const target = { id: 'doing', name: 'Doing', category: 'started', disabled: false }
const revision = { eventId: 'e'.repeat(64), observedTaskCheckpointEventId: task.checkpointEventId, online: true }

describe('planBoardMove', () => {
  it('produces the same typed draft for pointer and keyboard input', () => {
    const pointer = planBoardMove(task, target, revision)
    const keyboard = planBoardMove(task, target, revision)
    expect(pointer).toEqual(keyboard)
    expect(pointer).toMatchObject({
      cliOperation: 'task-update', expectedBaseEventId: task.baseRevision,
      params: { task_id: 'task-1', base_event_id: task.baseRevision, status: 'doing', workflow_state_id: 'doing' },
    })
  })

  it('refuses offline before a mutation can be signed', () => {
    expect(planBoardMove(task, target, { ...revision, online: false })).toEqual({ refusal: 'workflow moves are online-only' })
  })

  it('refuses a stale task CAS before a mutation can be signed', () => {
    expect(planBoardMove(task, target, { ...revision, observedTaskCheckpointEventId: 'f'.repeat(64) })).toMatchObject({ refusal: expect.stringContaining('checkpoint changed') })
  })

  it('refuses disabled workflow states', () => {
    expect(planBoardMove(task, { ...target, disabled: true }, revision)).toMatchObject({ refusal: expect.stringContaining('disabled') })
  })
})
