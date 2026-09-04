import { useEffect, useRef, useState } from 'preact/hooks'
import type { BoardModel, BoardTask } from '../../worker/messages'

export function BoardMoveDialog({ task, board, initialTarget, onConfirm, onClose }: {
  task: BoardTask
  board: BoardModel
  initialTarget: string | null
  onConfirm: (targetStateId: string) => void
  onClose: () => void
}) {
  const choices = board.workflowStates.filter((state) => !state.disabled && state.id !== task.workflowStateId)
  const [target, setTarget] = useState(initialTarget ?? choices[0]?.id ?? '')
  const dialog = useRef<HTMLElement>(null)
  const cancel = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    const opener = document.activeElement as HTMLElement | null
    cancel.current?.focus()
    return () => opener?.focus()
  }, [])
  return (
    <div class="dialog-backdrop">
      <section ref={dialog} role="dialog" aria-modal="true" aria-labelledby="board-move-heading" class="conflict-dialog" onKeyDown={(event) => {
        if (event.key === 'Escape') { event.preventDefault(); onClose(); return }
        if (event.key !== 'Tab') return
        const controls = [...(dialog.current?.querySelectorAll<HTMLElement>('button:not([disabled]), select:not([disabled])') ?? [])]
        const first = controls[0]
        const last = controls[controls.length - 1]
        if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last?.focus() }
        else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first?.focus() }
      }}>
        <h3 id="board-move-heading">Move {task.displayLabel}</h3>
        <p>The task stays in its observed column until the signed move is locally materialized.</p>
        <label>Target workflow state
          <select value={target} onChange={(event) => setTarget(event.currentTarget.value)}>
            {choices.map((state) => <option key={state.id} value={state.id}>{state.name}</option>)}
          </select>
        </label>
        <div class="dialog-actions">
          <button ref={cancel} type="button" onClick={onClose}>Cancel</button>
          <button type="button" disabled={target === ''} onClick={() => onConfirm(target)}>Sign move</button>
        </div>
      </section>
    </div>
  )
}
