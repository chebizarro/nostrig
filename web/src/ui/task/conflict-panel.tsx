import { useState } from 'preact/hooks'
import type { TaskWorkspace } from '../../worker/messages'
import type { PendingIntentOverlay } from '../../app/pending-intents'
import { PendingIntentReceipt } from '../pending-intent'
import {
  ConflictResolutionDialog,
  type ResolutionAvailability,
  type WorkspaceConflict,
} from './conflict-resolution-dialog'

export function ConflictPanel({
  workspace,
  availabilityFor,
  onResolve,
  intents = [],
}: {
  workspace: TaskWorkspace
  availabilityFor: (conflict: WorkspaceConflict) => ResolutionAvailability
  onResolve: (conflict: WorkspaceConflict, side: 'winner' | 'loser') => void
  intents?: readonly PendingIntentOverlay[]
}) {
  const [selected, setSelected] = useState<WorkspaceConflict | null>(null)
  return (
    <section aria-labelledby="conflicts-heading">
      <h3 id="conflicts-heading">Conflicts</h3>
      {workspace.conflicts.length === 0 ? <p>No retained conflicts.</p> : (
        <ul class="conflict-list" data-testid="conflict-list">
          {workspace.conflicts.map((conflict) => {
            const availability = availabilityFor(conflict)
            const automatic = availability.winner.automatic || availability.loser.automatic
            return (
              <li key={`${conflict.kind}:${conflict.field}:${conflict.loser.event_id}`}>
                <h4>{conflict.field} <small>({conflict.kind})</small></h4>
                <dl>
                  <dt>Certified winner</dt>
                  <dd><code>{conflict.winner.event_id}</code> by <code>{conflict.winner.signer}</code> at {conflict.winner.created_at}</dd>
                  <dt>Winner value</dt><dd><code>{renderValue(conflict.winner_value)}</code></dd>
                  <dt>Retained loser</dt>
                  <dd><code>{conflict.loser.event_id}</code> by <code>{conflict.loser.signer}</code> at {conflict.loser.created_at}</dd>
                  <dt>Loser value</dt><dd><code>{renderValue(conflict.loser_value)}</code></dd>
                </dl>
                {intents.filter((intent) => intent.kind === 'conflict-resolution' && intent.field === conflict.field).map((intent) => <PendingIntentReceipt key={intent.id} intent={intent} />)}
                {automatic ? (
                  <button type="button" onClick={() => setSelected(conflict)}>Plan resolution</button>
                ) : (
                  <p class="notice" data-testid="manual-conflict">Manual resolution only: {availability.winner.reason}</p>
                )}
              </li>
            )
          })}
        </ul>
      )}
      {selected !== null && (
        <ConflictResolutionDialog
          conflict={selected}
          availability={availabilityFor(selected)}
          onClose={() => setSelected(null)}
          onConfirm={(side) => { onResolve(selected, side); setSelected(null) }}
        />
      )}
    </section>
  )
}

function renderValue(value: unknown): string {
  if (value === undefined) return 'unavailable'
  return typeof value === 'string' ? value : JSON.stringify(value)
}
