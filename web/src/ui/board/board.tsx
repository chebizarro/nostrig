import { useMemo, useState } from 'preact/hooks'
import type { BoardModel, BoardTask } from '../../worker/messages'
import type { FreshnessEvidence } from '../../app/view-models'
import type { PendingIntentOverlay } from '../../app/pending-intents'
import { QualifiedView, qualifiedEmptyState } from '../components/qualified-view'
import { EvidencePanel } from '../Evidence'
import { BoardColumnView } from './board-column'
import { BoardMoveDialog } from './board-move-dialog'

export function Board({ model, evidence, intents, onOpen, onPlanMove }: {
  model: BoardModel | null
  evidence: FreshnessEvidence
  intents: readonly PendingIntentOverlay[]
  onOpen: (taskId: string) => void
  onPlanMove: (task: BoardTask, targetStateId: string) => void
}) {
  const [move, setMove] = useState<{ task: BoardTask; target: string | null } | null>(null)
  const tasks = useMemo(() => new Map((model?.tasks ?? []).map((task) => [task.taskId, task])), [model])
  if (model === null) return <QualifiedView state={qualifiedEmptyState(evidence)} />
  const movable = model.kind === 'workflow'
  const openMove = (taskId: string, target: string | null) => {
    const task = tasks.get(taskId)
    if (task !== undefined) setMove({ task, target })
  }
  return (
    <section aria-labelledby="board-heading">
      <header class="view-header">
        <h2 data-route-heading id="board-heading">{model.name}</h2>
        <p data-testid="board-total" data-qualification={model.count.qualification}>
          {model.count.qualification === 'proven' ? 'Proven' : 'Qualified'} count: {model.count.value}
        </p>
      </header>
      <EvidencePanel evidence={evidence} subject={`${model.kind} board revision ${model.sourceRevision}`} />
      {model.truncated && <p class="notice" role="status">This certified saved-view result was truncated.</p>}
      <div class="board" data-testid="board" data-board-kind={model.kind}>
        {model.columns.map((column) => (
          <BoardColumnView
            key={column.id}
            column={column}
            tasks={tasks}
            intents={intents}
            movable={movable}
            onOpen={onOpen}
            onMove={(taskId) => openMove(taskId, null)}
            onDropTask={(taskId, target) => openMove(taskId, target)}
          />
        ))}
      </div>
      {move !== null && (
        <BoardMoveDialog
          task={move.task}
          board={model}
          initialTarget={move.target}
          onClose={() => setMove(null)}
          onConfirm={(target) => { onPlanMove(move.task, target); setMove(null) }}
        />
      )}
    </section>
  )
}
