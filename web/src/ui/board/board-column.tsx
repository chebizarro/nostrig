import type { BoardModelColumn, BoardTask } from '../../worker/messages'
import { TaskCard } from './task-card'

export function BoardColumnView({ column, tasks, pendingMoves, movable, onOpen, onMove, onDropTask }: {
  column: BoardModelColumn
  tasks: ReadonlyMap<string, BoardTask>
  pendingMoves: Readonly<Record<string, string>>
  movable: boolean
  onOpen: (taskId: string) => void
  onMove: (taskId: string) => void
  onDropTask: (taskId: string, targetStateId: string) => void
}) {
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
          return task === undefined ? null : (
            <li key={taskId}>
              <TaskCard task={task} pendingTarget={pendingMoves[taskId] ?? null} movable={movable && !column.unresolved} onOpen={() => onOpen(taskId)} onMove={() => onMove(taskId)} />
            </li>
          )
        })}
      </ul>
    </section>
  )
}
