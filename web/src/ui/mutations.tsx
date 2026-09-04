import { useState } from 'preact/hooks'
import type { QueueEntrySummary, TaskSummary } from '../worker/messages'

/**
 * Foundation-grade mutation surface.
 *
 * Three actions, chosen because between them they exercise both sides of the
 * offline policy: creating a task and commenting on one may be signed now and
 * submitted later; moving a task through its workflow may not, because a status
 * is an authority decision rather than a field edit. A queue whose refusals are
 * never exercised is an allowlist nobody has checked.
 *
 * Nothing here reports success on its own authority. Every outcome the service
 * returns is shown verbatim, including "the outcome is unknown".
 */

export function MutationOutcomeNotice({ outcome }: { outcome: string | null }) {
  if (outcome === null) {
    return null
  }
  return (
    <p class="notice" role="status" data-testid="mutation-outcome">
      {outcome}
    </p>
  )
}

export function CreateTaskForm({
  disabled,
  disabledReason,
  onCreate,
}: {
  disabled: boolean
  disabledReason: string | null
  onCreate: (input: { taskId: string; title: string; description: string }) => void
}) {
  const [taskId, setTaskId] = useState('')
  const [title, setTitle] = useState('')
  const [description, setDescription] = useState('')

  return (
    <form
      class="mutation-form"
      data-testid="create-task-form"
      onSubmit={(event) => {
        event.preventDefault()
        onCreate({ taskId, title, description })
      }}
    >
      <h3>New task</h3>
      {disabled && disabledReason !== null && (
        <p class="notice" data-testid="create-disabled">
          {disabledReason}
        </p>
      )}
      <label>
        Canonical id
        <input
          type="text"
          data-testid="create-task-id"
          value={taskId}
          onInput={(event) => setTaskId((event.target as HTMLInputElement).value)}
        />
      </label>
      <p class="notice">
        The canonical id is proposed here and never changes. A display alias is a scarce name only the
        coordinator allocates, so this client cannot ask for one.
      </p>
      <label>
        Title
        <input
          type="text"
          data-testid="create-title"
          value={title}
          onInput={(event) => setTitle((event.target as HTMLInputElement).value)}
        />
      </label>
      <label>
        Description
        <textarea
          rows={2}
          data-testid="create-description"
          value={description}
          onInput={(event) => setDescription((event.target as HTMLTextAreaElement).value)}
        />
      </label>
      <button type="submit" disabled={disabled} data-testid="create-submit">
        Sign and submit
      </button>
    </form>
  )
}

export function CommentForm({
  disabled,
  onComment,
}: {
  disabled: boolean
  onComment: (body: string) => void
}) {
  const [body, setBody] = useState('')
  return (
    <form
      class="mutation-form"
      data-testid="comment-form"
      onSubmit={(event) => {
        event.preventDefault()
        onComment(body)
      }}
    >
      <h3>Comment</h3>
      <label>
        Body
        <textarea
          rows={2}
          data-testid="comment-body"
          value={body}
          onInput={(event) => setBody((event.target as HTMLTextAreaElement).value)}
        />
      </label>
      <button type="submit" disabled={disabled} data-testid="comment-submit">
        Sign and submit
      </button>
    </form>
  )
}

/**
 * A workflow transition.
 *
 * It is disabled offline with the reason stated, rather than hidden: hiding it
 * would leave somebody wondering where the control went, and enabling it would
 * let them believe a status change had been accepted when only the authority
 * can accept one.
 */
export function TransitionControl({
  task,
  states,
  online,
  disabled,
  onTransition,
}: {
  task: TaskSummary
  states: readonly { id: string; name: string }[]
  online: boolean
  disabled: boolean
  onTransition: (status: string) => void
}) {
  const [status, setStatus] = useState('')
  return (
    <form
      class="mutation-form"
      data-testid="transition-form"
      onSubmit={(event) => {
        event.preventDefault()
        onTransition(status)
      }}
    >
      <h3>Move {task.displayLabel}</h3>
      {!online && (
        <p class="notice" data-testid="transition-offline">
          A status change is an authority decision, so it cannot be signed now and submitted later. It
          needs a reachable coordinator.
        </p>
      )}
      <label>
        Status
        <input
          type="text"
          list="workflow-states"
          data-testid="transition-status"
          value={status}
          onInput={(event) => setStatus((event.target as HTMLInputElement).value)}
        />
      </label>
      <datalist id="workflow-states">
        {states.map((state) => (
          <option key={state.id} value={state.name} />
        ))}
      </datalist>
      <button type="submit" disabled={disabled || !online} data-testid="transition-submit">
        Sign and submit
      </button>
    </form>
  )
}

const STATE_MEANING: Readonly<Record<string, string>> = {
  pending: 'signed and held locally; no authoritative response yet',
  published: 'acknowledged by the coordinator, but not yet proven here',
  materialized: 'proven by this client own projection',
  conflicted: 'the task moved past the revision it was built against',
  rejected: 'the coordinator refused it on policy or validation grounds',
}

export function QueueView({
  entries,
  onFlush,
  onRebase,
  busy,
}: {
  entries: readonly QueueEntrySummary[]
  onFlush: () => void
  onRebase: (queueId: string) => void
  busy: boolean
}) {
  return (
    <section aria-labelledby="queue-heading">
      <header class="view-header">
        <h2 id="queue-heading" data-route-heading>Outbox</h2>
        <button type="button" onClick={onFlush} disabled={busy} data-testid="flush-queue">
          {busy ? 'flushing…' : 'flush'}
        </button>
      </header>
      <p class="notice">
        These are signed intents, not outcomes. An acknowledgement is not materialization: an entry
        converges only when this client observes the result for itself.
      </p>
      {entries.length === 0 ? (
        <p class="empty" data-testid="queue-empty">
          Nothing is waiting to be submitted.
        </p>
      ) : (
        <ul class="queue" data-testid="queue-list">
          {entries.map((entry) => (
            <li key={entry.queueId} data-testid="queue-row" data-state={entry.state}>
              <code>{entry.queueId}</code> <strong>{entry.cliOperation}</strong>
              <span> {entry.resourceId ?? '—'}</span>
              <span class="queue-state"> {entry.state}</span>
              <span class="notice"> {STATE_MEANING[entry.state] ?? ''}</span>
              {entry.ambiguous && (
                <span class="notice" data-testid="queue-ambiguous">
                  {' '}
                  outcome unknown — some relay may already hold it, so it is not resubmitted
                  automatically
                </span>
              )}
              {entry.error !== null && <span class="error"> {entry.error}</span>}
              {entry.supersededBy !== null && (
                <span class="notice"> superseded by {entry.supersededBy}</span>
              )}
              {entry.state === 'conflicted' && entry.supersededBy === null && (
                <button
                  type="button"
                  data-testid="rebase"
                  onClick={() => onRebase(entry.queueId)}
                  disabled={busy}
                >
                  rebase onto the current revision
                </button>
              )}
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}
