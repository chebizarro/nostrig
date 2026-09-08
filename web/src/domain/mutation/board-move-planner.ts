import { descriptorFor } from './registry'
import type { BoardTask } from '../../worker/messages'
import type { JsonValue } from '../wire/types'

export interface TargetWorkflowState {
  readonly id: string
  readonly name: string
  readonly category: string
  readonly disabled: boolean
}

export interface ObservedWorkflowRevision {
  readonly eventId: string
  readonly observedTaskCheckpointEventId: string
  readonly online: boolean
}

export interface MutationDraft {
  readonly cliOperation: 'task-update'
  readonly params: Readonly<Record<string, JsonValue>>
  readonly expectedBaseEventId: string
  readonly workflowRevision: string
}

export type BoardMovePlan = MutationDraft | { readonly refusal: string }

/** Pure planning only: no signature, publication, projection write, or optimistic move. */
export function planBoardMove(
  task: BoardTask,
  targetWorkflowState: TargetWorkflowState,
  workflowRevision: ObservedWorkflowRevision,
): BoardMovePlan {
  if (!workflowRevision.online) return { refusal: 'workflow moves are online-only' }
  if (workflowRevision.observedTaskCheckpointEventId !== task.checkpointEventId) {
    return { refusal: 'the task checkpoint changed after this board was observed' }
  }
  if (targetWorkflowState.disabled) return { refusal: 'the target workflow state is disabled' }
  const descriptor = descriptorFor('task-update')
  if (!descriptor.optional.includes('status') || !descriptor.optional.includes('workflow_state_id')) {
    return { refusal: 'the mutation registry does not expose typed workflow movement' }
  }
  return {
    cliOperation: 'task-update',
    params: {
      task_id: task.taskId,
      base_event_id: task.baseRevision,
      status: targetWorkflowState.id,
      workflow_state_id: targetWorkflowState.id,
    },
    // The staleness check above is on the checkpoint EVENT, because that is what
    // "the board I looked at" is identified by. The compare-and-swap base is the
    // task REVISION, which is a different name for a different thing; sending
    // the event id here is what the coordinator refuses as `stale_revision`.
    expectedBaseEventId: task.baseRevision,
    workflowRevision: workflowRevision.eventId,
  }
}
