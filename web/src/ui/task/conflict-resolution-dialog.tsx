import { useEffect, useRef, useState } from 'preact/hooks'
import type { TaskWorkspace } from '../../worker/messages'

export type WorkspaceConflict = TaskWorkspace['conflicts'][number]
export interface ResolutionAvailability {
  readonly winner: { readonly automatic: boolean; readonly reason: string | null }
  readonly loser: { readonly automatic: boolean; readonly reason: string | null }
}

export function ConflictResolutionDialog({
  conflict,
  availability,
  onConfirm,
  onClose,
}: {
  conflict: WorkspaceConflict
  availability: ResolutionAvailability
  onConfirm: (side: 'winner' | 'loser') => void
  onClose: () => void
}) {
  const [side, setSide] = useState<'winner' | 'loser'>('winner')
  const dialog = useRef<HTMLElement>(null)
  const close = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    const opener = document.activeElement as HTMLElement | null
    close.current?.focus()
    return () => opener?.focus()
  }, [])
  const selected = availability[side]
  return (
    <div class="dialog-backdrop">
      <section
        ref={dialog}
        class="conflict-dialog"
        role="dialog"
        aria-modal="true"
        aria-labelledby="conflict-dialog-heading"
        onKeyDown={(event) => {
          if (event.key === 'Escape') {
            event.preventDefault()
            onClose()
            return
          }
          if (event.key !== 'Tab') return
          const controls = [...(dialog.current?.querySelectorAll<HTMLElement>(
            'button:not([disabled]), input:not([disabled])',
          ) ?? [])]
          if (controls.length === 0) return
          const first = controls[0]
          const last = controls[controls.length - 1]
          if (event.shiftKey && document.activeElement === first) {
            event.preventDefault()
            last?.focus()
          } else if (!event.shiftKey && document.activeElement === last) {
            event.preventDefault()
            first?.focus()
          }
        }}
      >
        <h3 id="conflict-dialog-heading">Resolve {conflict.field}</h3>
        <p>This signs a new task update against the observed checkpoint. It never edits either historical event.</p>
        <fieldset>
          <legend>Value to affirm</legend>
          {(['winner', 'loser'] as const).map((candidate) => (
            <label key={candidate}>
              <input
                type="radio"
                name="resolution-side"
                value={candidate}
                checked={side === candidate}
                onChange={() => setSide(candidate)}
              />
              {candidate}: <code>{renderValue(conflict[`${candidate}_value`])}</code>
            </label>
          ))}
        </fieldset>
        {!selected.automatic && <p class="notice" role="note">Manual resolution only: {selected.reason}</p>}
        <div class="dialog-actions">
          <button ref={close} type="button" onClick={onClose}>Cancel</button>
          <button type="button" disabled={!selected.automatic} onClick={() => onConfirm(side)}>Sign resolution</button>
        </div>
      </section>
    </div>
  )
}

function renderValue(value: unknown): string {
  if (value === undefined) return 'unavailable'
  return typeof value === 'string' ? value : JSON.stringify(value)
}
