import type { MutationTransportReceipt } from '../domain/mutation/service'
import type { QueuePresentationHint } from '../domain/mutation/queue'
import type { QueueEntrySummary } from '../worker/messages'

export type PendingIntentPhase =
  | 'signed'
  | 'publishing'
  | 'published'
  | 'acknowledged'
  | 'conflicted'
  | 'rejected'

type IntentBase = {
  readonly id: string
  readonly phase: PendingIntentPhase
  readonly label: string
  readonly createdAt: number
  readonly queueId: string | null
}

export type PendingIntentOverlay =
  | (IntentBase & { readonly kind: 'field-change'; readonly taskId: string; readonly field: string; readonly requestedValue: string })
  | (IntentBase & { readonly kind: 'board-move'; readonly taskId: string; readonly targetStateId: string; readonly targetStateName: string })
  | (IntentBase & { readonly kind: 'conflict-resolution'; readonly taskId: string; readonly field: string; readonly requestedValue: string })
  | (IntentBase & { readonly kind: 'triage-action'; readonly intakeId: string })
  | (IntentBase & { readonly kind: 'admin-action'; readonly subjectId: string })

/** A volatile receipt for an online-only publication which has no queue row. */
export interface VolatileIntentReceipt {
  readonly queueId: null
  readonly id: string
  readonly phase: PendingIntentPhase
  readonly at: number
  readonly presentation: QueuePresentationHint
  readonly baseRevision?: string
}

export type PendingIntentReceipt = MutationTransportReceipt | VolatileIntentReceipt

const PHASE_ORDER: Readonly<Record<PendingIntentPhase, number>> = {
  signed: 0, publishing: 1, published: 2, acknowledged: 3, conflicted: 4, rejected: 4,
}

const phaseFromRow = (row: QueueEntrySummary): PendingIntentPhase | null => {
  if (row.supersededBy !== null || row.state === 'materialized') return null
  if (row.state === 'conflicted' || row.state === 'rejected') return row.state
  if (row.state === 'published') return 'acknowledged'
  return row.attempts === 0 ? 'signed' : 'published'
}

function build(
  id: string,
  queueId: string | null,
  phase: PendingIntentPhase,
  createdAt: number,
  hint: QueuePresentationHint,
): PendingIntentOverlay | null {
  const base = { id, queueId, phase, label: hint.label, createdAt }
  switch (hint.kind) {
    case 'board-move':
      return hint.targetStateId === undefined || hint.targetStateName === undefined
        ? null
        : { ...base, kind: hint.kind, taskId: hint.subjectId, targetStateId: hint.targetStateId, targetStateName: hint.targetStateName }
    case 'field-change':
    case 'conflict-resolution':
      return hint.field === undefined || hint.requestedValue === undefined
        ? null
        : { ...base, kind: hint.kind, taskId: hint.subjectId, field: hint.field, requestedValue: hint.requestedValue }
    case 'triage-action':
      return { ...base, kind: hint.kind, intakeId: hint.subjectId }
    case 'admin-action':
      return { ...base, kind: hint.kind, subjectId: hint.subjectId }
  }
}

/** Pure projection of durable queue rows plus volatile transport receipts. */
export function derivePendingIntentOverlays(
  entries: readonly QueueEntrySummary[],
  receipts: readonly PendingIntentReceipt[] = [],
): readonly PendingIntentOverlay[] {
  const latest = new Map<string, MutationTransportReceipt>()
  for (const receipt of receipts) {
    if (receipt.queueId === null) continue
    const previous = latest.get(receipt.queueId)
    if (previous === undefined
      || receipt.at > previous.at
      || (receipt.at === previous.at && PHASE_ORDER[receipt.phase] >= PHASE_ORDER[previous.phase])) {
      latest.set(receipt.queueId, receipt)
    }
  }
  const overlays: PendingIntentOverlay[] = []
  const rowIds = new Set(entries.map((entry) => entry.queueId))
  for (const row of entries) {
    if (row.presentation === undefined) continue
    const durable = phaseFromRow(row)
    if (durable === null) continue
    const terminal = durable === 'conflicted' || durable === 'rejected'
    const receiptPhase = latest.get(row.queueId)?.phase
    const phase = terminal || receiptPhase === undefined || PHASE_ORDER[durable] >= PHASE_ORDER[receiptPhase]
      ? durable
      : receiptPhase
    const overlay = build(row.queueId, row.queueId, phase, row.createdAt, row.presentation)
    if (overlay !== null) overlays.push(overlay)
  }
  for (const receipt of receipts) {
    if (receipt.queueId === null) {
      const overlay = build(receipt.id, null, receipt.phase, receipt.at, receipt.presentation)
      if (overlay !== null) overlays.push(overlay)
      continue
    }
    if (!rowIds.has(receipt.queueId) && receipt.presentation !== undefined) {
      const overlay = build(receipt.queueId, receipt.queueId, receipt.phase, receipt.at, receipt.presentation)
      if (overlay !== null) overlays.push(overlay)
    }
  }
  return overlays.sort((left, right) => left.createdAt - right.createdAt || left.id.localeCompare(right.id))
}

export function intentsForTask(
  overlays: readonly PendingIntentOverlay[],
  taskId: string,
): readonly PendingIntentOverlay[] {
  return overlays.filter((intent) =>
    (intent.kind === 'field-change' || intent.kind === 'board-move' || intent.kind === 'conflict-resolution')
    && intent.taskId === taskId,
  )
}

export function intentForBoardMove(
  overlays: readonly PendingIntentOverlay[],
  taskId: string,
): Extract<PendingIntentOverlay, { kind: 'board-move' }> | null {
  const moves = overlays.filter((intent): intent is Extract<PendingIntentOverlay, { kind: 'board-move' }> =>
    intent.kind === 'board-move' && intent.taskId === taskId,
  )
  return moves.at(-1) ?? null
}

/**
 * Reconciliation never mutates facts: it simply re-derives from the current
 * queue. Materialized/superseded rows disappear because the ordinary Worker
 * result, not an acknowledgement, proved the canonical outcome.
 */
export function reconcileIntentOverlays(
  _previous: readonly PendingIntentOverlay[],
  entries: readonly QueueEntrySummary[],
  receipts: readonly PendingIntentReceipt[] = [],
): readonly PendingIntentOverlay[] {
  return derivePendingIntentOverlays(entries, receipts)
}
