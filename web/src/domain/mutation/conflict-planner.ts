import type { Conflict } from '../materializer'
import type { JsonValue } from '../wire/types'
import type { TaskWorkspace } from '../../worker/messages'
import { descriptorFor, type MutationDescriptor } from './registry'

export interface ConflictResolutionChoice {
  readonly side: 'winner' | 'loser'
  readonly observedCheckpointEventId: string
  readonly online: boolean
}

export type ConflictResolutionPlan =
  | {
      readonly kind: 'task-update'
      readonly descriptor: MutationDescriptor
      readonly cliOperation: 'task-update'
      readonly params: Readonly<Record<string, JsonValue>>
      readonly chosenEventId: string
    }
  | { readonly kind: 'manual-only'; readonly reason: string }

const PROTECTED_FIELDS = new Set([
  'status', 'status_category', 'workflow_state_id', 'assignee', 'owner', 'created_at', 'created_by',
  'updated_at', 'started_at', 'claimed_at', 'blocked_at', 'reviewed_at', 'closed_at', 'archived_at',
  'deleted_at', 'recover_until', 'superseded_by', 'duplicate_of',
])

/** Plan only. This function never signs, writes, publishes, or mutates the workspace. */
export function planConflictResolution(
  workspace: TaskWorkspace,
  conflict: Conflict,
  choice: ConflictResolutionChoice,
): ConflictResolutionPlan {
  if (!choice.online || workspace.evidence.offline === true) {
    return { kind: 'manual-only', reason: 'conflict resolution is online-only' }
  }
  if (choice.observedCheckpointEventId !== workspace.checkpointEventId) {
    return { kind: 'manual-only', reason: 'the observed checkpoint is stale; refresh before resolving' }
  }
  if (conflict.kind !== 'scalar') {
    return { kind: 'manual-only', reason: `${conflict.kind} conflicts have no registry-typed automatic resolution` }
  }
  if (PROTECTED_FIELDS.has(conflict.field)) {
    return { kind: 'manual-only', reason: `${conflict.field} is protected and requires manual resolution` }
  }
  const descriptor = descriptorFor('task-update')
  if (!descriptor.optional.includes(conflict.field)) {
    return { kind: 'manual-only', reason: `${conflict.field} has no typed task-update parameter` }
  }
  const selected = choice.side === 'winner' ? conflict.winner : conflict.loser
  const value = choice.side === 'winner' ? conflict.winner_value : conflict.loser_value
  if (value === undefined || value === null || typeof value === 'object') {
    return { kind: 'manual-only', reason: `${conflict.field} cannot be represented by the typed task-update parameter` }
  }
  return {
    kind: 'task-update',
    descriptor,
    cliOperation: 'task-update',
    params: {
      task_id: workspace.task.taskId,
      // The observed-checkpoint check above guards "the view moved under me";
      // this names the revision the coordinator compares against, which is the
      // compatibility revision rather than the checkpoint event id.
      base_event_id: workspace.baseRevision,
      [conflict.field]: value,
    },
    chosenEventId: selected.event_id,
  }
}
