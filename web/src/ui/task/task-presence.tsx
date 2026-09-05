import type { TaskPresenceSnapshot } from '../../worker/messages'

export interface TaskPresenceProps {
  readonly snapshot: TaskPresenceSnapshot | null
  readonly sharing: boolean
  readonly sharingAvailable: boolean
  readonly onSharingChange: (enabled: boolean) => void
  readonly displayName?: (rootPubkey: string) => string
}

const shortName = (root: string) => `${root.slice(0, 8)}…${root.slice(-4)}`

/** Qualified, ephemeral roster. It never receives a projection or count. */
export function TaskPresence({ snapshot, sharing, sharingAvailable, onSharingChange, displayName = shortName }: TaskPresenceProps) {
  return (
    <section aria-labelledby="task-presence-heading" class="task-presence">
      <h2 id="task-presence-heading">Task presence</h2>
      <label>
        <input
          type="checkbox"
          checked={sharing}
          disabled={!sharingAvailable}
          onChange={(event) => onSharingChange(event.currentTarget.checked)}
        />{' '}
        Share when I am viewing or typing
      </label>
      <p class="muted">Presence is relay-visible and is not confidential. Sharing is off by default for each session.</p>
      {!sharingAvailable && <p role="status">Connect an authorized signer to share presence.</p>}
      {snapshot?.staleHint === true && <p role="status">Presence may be stale because current visibility evidence is incomplete.</p>}
      <ul aria-label="People on this task">
        {(snapshot?.people ?? []).map((person) => (
          <li key={person.rootPubkey}>
            {person.operation === 'typing'
              ? `${displayName(person.rootPubkey)} is typing on this task`
              : `${displayName(person.rootPubkey)} is viewing this task`}
          </li>
        ))}
      </ul>
    </section>
  )
}
