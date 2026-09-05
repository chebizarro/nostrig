import type { PendingIntentOverlay } from '../../app/pending-intents'
import type { BoardModelColumn, BoardTask } from '../../worker/messages'
import { intentForBoardMove } from '../../app/pending-intents'
import { TaskCard } from './task-card'

export function BoardColumnView({ column, tasks, intents, movable, onOpen, onMove, onDropTask }: {
  column: BoardModelColumn
  tasks: ReadonlyMap<string, BoardTask>
  intents: readonly PendingIntentOverlay[]
  movable: boolean
  onOpen: (taskId: string) => void
  onMove: (taskId: string) => void
  onDropTask: (taskId: string, targetStateId: string) => void
}) {
  const ghosts = intents.filter((intent): intent is Extract<PendingIntentOverlay, { kind: 'board-move' }> =>
    intent.kind === 'board-move'
      && intent.targetStateId === column.id
      && tasks.get(intent.taskId)?.workflowStateId !== column.id,
  )
  return (
    <section
      class="board-column"
      data-testid="board-column"
      aria-labelledby={`board-column-${column.id}`}
      onDragOver={(event) => { if (movable && !column.disabled) event.preventDefault() }}
      onDrop={(event) => {
        event.preventDefault()
        const taskId = event.dataTransfer?.getData('text/manifest-task-id') ?? ''
        if (taskId !== '' && movable && !column.disabled) onDropTask(taskId, column.id)
      }}
    >
      <h3 id={`board-column-${column.id}`}>{column.name}{column.unresolved && ' — qualified'}</h3>
      <p data-testid="board-count" data-qualification={column.count.qualification}>
        {column.count.qualification === 'proven' ? '' : 'qualified '}{column.count.value} task{column.count.value === 1 ? '' : 's'}
      </p>
      {column.count.reasons.length !== 0 && <p class="notice">{column.count.reasons.join('; ')}</p>}
      <ul>
        {column.taskIds.map((taskId) => {
          const task = tasks.get(taskId)
          const pending = intentForBoardMove(intents, taskId)
          return task === undefined ? null : (
            <li key={taskId}>
              <TaskCard task={task} pendingTarget={pending?.targetStateName ?? null} movable={movable && !column.unresolved} onOpen={() => onOpen(taskId)} onMove={() => onMove(taskId)} />
            </li>
          )
        })}
        {ghosts.map((intent) => {
          const task = tasks.get(intent.taskId)
          return task === undefined ? null : (
            <li key={`ghost-${intent.id}`}>
              <article
                class="task-card pending-ghost"
                data-testid="board-move-ghost"
                tabIndex={0}
                aria-label={`${task.displayLabel}: requested destination ${intent.targetStateName}; non-counting ghost. The authoritative card remains in its current observed column.`}
              >
                <h4>{task.displayLabel}</h4>
                <p>{task.title}</p>
                <p class="badge"><strong>NON-COUNTING</strong> requested move to {intent.targetStateName}</p>
                <p>{intent.phase === 'acknowledged' ? 'Acknowledged; awaiting local observation.' : 'Pending relay receipt; certified state is unchanged.'}</p>
              </article>
            </li>
          )
        })}
      </ul>
    </section>
  )
}
