import { describe, expect, it } from 'vitest'
import type { QueueEntrySummary } from '../worker/messages'
import {
  derivePendingIntentOverlays,
  intentForBoardMove,
  intentsForTask,
  reconcileIntentOverlays,
  type PendingIntentReceipt,
} from './pending-intents'

const move = { kind: 'board-move' as const, subjectId: 'task-1', label: 'Move task-1 to Doing', targetStateId: 'doing', targetStateName: 'Doing' }
const field = { kind: 'field-change' as const, subjectId: 'task-1', label: 'Change title', field: 'title', requestedValue: 'Requested' }
function row(changes: Partial<QueueEntrySummary> = {}): QueueEntrySummary {
  return {
    queueId: 'q1', cliOperation: 'task-update', method: 'task/update', resourceId: 'task-1', state: 'pending',
    attempts: 0, ambiguous: false, error: null, supersededBy: null, rebasedFrom: null, createdAt: 1,
    presentation: move, ...changes,
  }
}
const receipt = (phase: PendingIntentReceipt['phase'], at = 2): PendingIntentReceipt => ({ queueId: 'q1', phase, at, presentation: move })

describe('honest pending intent overlays', () => {
  it('maps signed, publishing, published and acknowledged without changing the intent', () => {
    expect(derivePendingIntentOverlays([row()])[0]?.phase).toBe('signed')
    expect(derivePendingIntentOverlays([row()], [receipt('publishing')])[0]?.phase).toBe('publishing')
    expect(derivePendingIntentOverlays([row({ attempts: 1, ambiguous: true })])[0]?.phase).toBe('published')
    expect(derivePendingIntentOverlays([row({ state: 'published' })], [receipt('published')])[0]?.phase).toBe('acknowledged')
  })

  it('treats partial publication and timeout as published but not materialized', () => {
    const overlay = derivePendingIntentOverlays([row({ attempts: 1, ambiguous: true })])[0]
    expect(overlay).toMatchObject({ kind: 'board-move', phase: 'published', targetStateId: 'doing' })
  })

  it('ignores duplicate and reordered equal-time acknowledgements deterministically', () => {
    expect(derivePendingIntentOverlays([row()], [receipt('acknowledged', 3), receipt('published', 3), receipt('acknowledged', 3)]))
      .toMatchObject([{ phase: 'acknowledged' }])
  })

  it('keeps acknowledged work until local materialization and then removes it', () => {
    const acknowledged = derivePendingIntentOverlays([row({ state: 'published' })])
    expect(acknowledged).toHaveLength(1)
    expect(reconcileIntentOverlays(acknowledged, [row({ state: 'materialized' })])).toEqual([])
  })

  it.each(['conflicted', 'rejected'] as const)('retains an inspectable %s outcome', (state) => {
    expect(derivePendingIntentOverlays([row({ state, error: 'raw remote detail' })])).toMatchObject([{ phase: state }])
    expect(JSON.stringify(derivePendingIntentOverlays([row({ state, error: 'raw remote detail' })]))).not.toContain('raw remote detail')
  })

  it('drops a superseded conflict and retains only its rebased replacement', () => {
    const entries = [
      row({ state: 'conflicted', supersededBy: 'q2' }),
      row({ queueId: 'q2', rebasedFrom: 'q1', presentation: field }),
    ]
    expect(derivePendingIntentOverlays(entries)).toMatchObject([{ id: 'q2', kind: 'field-change' }])
  })

  it('can render an in-flight receipt before the Worker returns its queue row', () => {
    expect(derivePendingIntentOverlays([], [receipt('signed')])).toMatchObject([{ id: 'q1', phase: 'signed' }])
  })

  it('selects task and board intents without altering source ordering', () => {
    const overlays = derivePendingIntentOverlays([row(), row({ queueId: 'q2', presentation: field, createdAt: 2 })])
    expect(intentsForTask(overlays, 'task-1')).toHaveLength(2)
    expect(intentForBoardMove(overlays, 'task-1')).toMatchObject({ targetStateName: 'Doing' })
  })
})
