import type { BoardTask } from '../../worker/messages'

export function TaskCard({ task, pendingTarget, movable, onOpen, onMove }: {
  task: BoardTask
  pendingTarget: string | null
  movable: boolean
  onOpen: () => void
  onMove: () => void
}) {
  return (
    <article class="task-card" data-testid="task-card" draggable={movable} onDragStart={(event) => {
      event.dataTransfer?.setData('text/manifest-task-id', task.taskId)
    }}>
      <h4><button type="button" onClick={onOpen}>{task.displayLabel}</button></h4>
      <p>{task.title}</p>
      {pendingTarget !== null && <p class="badge" role="status">Pending move to {pendingTarget}; still shown in its observed column.</p>}
      {movable && <button type="button" onClick={onMove} aria-label={`Move ${task.displayLabel}`}>Move</button>}
    </article>
  )
}
